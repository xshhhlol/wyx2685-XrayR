package controller

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/wyx2685/XrayR/api"
	"github.com/wyx2685/XrayR/app/mydispatcher"
	_ "github.com/wyx2685/XrayR/cmd/distro/all"
	"github.com/xtls/xray-core/app/proxyman"
	"github.com/xtls/xray-core/app/stats"
	"github.com/xtls/xray-core/common/serial"
	"github.com/xtls/xray-core/core"
	"github.com/xtls/xray-core/features/inbound"
	"github.com/xtls/xray-core/proxy"
)

// Simulate the manager having published a partially started handler.
type failingInbound struct {
	inbound.Manager
	failures int
}

func (m *failingInbound) AddHandler(ctx context.Context, h inbound.Handler) error {
	if err := m.Manager.AddHandler(ctx, h); err != nil {
		return err
	}
	if m.failures > 0 {
		m.failures--
		return errors.New("forced start failure")
	}
	return nil
}

type offlinePanel struct{ api.API }

func (offlinePanel) Describe() api.ClientInfo            { return api.ClientInfo{NodeType: "Vless"} }
func (offlinePanel) GetNodeInfo() (*api.NodeInfo, error) { return nil, errors.New("offline") }

func availablePort(t *testing.T) net.Listener {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestReloadBindings(t *testing.T) {
	cfg := &core.Config{App: []*serial.TypedMessage{
		serial.ToTypedMessage(&mydispatcher.Config{}),
		serial.ToTypedMessage(&stats.Config{}),
		serial.ToTypedMessage(&proxyman.InboundConfig{}),
		serial.ToTypedMessage(&proxyman.OutboundConfig{}),
	}}
	server, err := core.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	if err := server.Start(); err != nil {
		t.Fatal(err)
	}
	c := New(server, offlinePanel{}, &Config{ListenIP: "127.0.0.1", SendIP: "127.0.0.1"}, "test")
	manager := &failingInbound{Manager: c.ibm}
	c.ibm = manager
	port := availablePort(t)
	node := &api.NodeInfo{NodeType: "Vless", EnableVless: true, TransportProtocol: "tcp", Port: uint32(port.Addr().(*net.TCPAddr).Port)}
	port.Close()
	users := []api.UserInfo{{UID: 7, UUID: "test-user", Email: "test"}}
	if err := c.replaceBindings(node, &users, nil); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		if !c.healthy() || c.nodeInfo != node || c.userList != &users || len(c.active) != 1 {
			t.Fatal("lost last working state")
		}
		if _, ok := c.dispatcher.Limiter.InboundInfo.Load(c.Tag); !ok {
			t.Fatal("lost limiter")
		}
		m := c.active[0].in.(proxy.GetInbound).GetInbound().(proxy.UserManager)
		if m.GetUser(context.Background(), c.buildUserTag(&users[0])) == nil {
			t.Fatal("lost user")
		}
		conn, err := net.DialTimeout("tcp4", port.Addr().String(), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		conn.Close()
	}
	original := c.active[0].in
	check()
	other := New(server, offlinePanel{}, c.config, "test")
	if err := other.replaceBindings(node, &users, nil); err == nil {
		t.Fatal("second controller stole an occupied tag")
	}
	check()
	bad := *node
	bad.Port = 65536
	if err := c.replaceBindings(&bad, &users, nil); err == nil {
		t.Fatal("accepted invalid listen port")
	}
	if err := c.replaceBindings(node, &[]api.UserInfo{{UID: 8}}, nil); err == nil {
		t.Fatal("accepted invalid user")
	}
	occupied := availablePort(t)
	defer occupied.Close()
	moved := *node
	moved.Port = uint32(occupied.Addr().(*net.TCPAddr).Port)
	if err := c.replaceBindings(&moved, &users, nil); err == nil {
		t.Fatal("busy port succeeded")
	}
	if c.active[0].in != original || len(c.ibm.ListHandlers(context.Background())) != 1 {
		t.Fatal("disturbed live handler or leaked candidate")
	}
	check()
	manager.failures = 1
	if err := c.replaceBindings(node, &users, nil); err == nil {
		t.Fatal("missed start failure")
	}
	check()
	manager.failures = 2
	if err := c.replaceBindings(node, &users, nil); err == nil || c.healthy() {
		t.Fatal("missed failed rollback")
	}
	if err := c.nodeInfoMonitor(); err != nil {
		t.Fatal(err)
	}
	check()
	if err := c.ibm.RemoveHandler(context.Background(), c.Tag); err != nil {
		t.Fatal(err)
	}
	if c.healthy() {
		t.Fatal("missed removed handler")
	}
	if err := c.nodeInfoMonitor(); err != nil {
		t.Fatal(err)
	}
	check()
	if _, ok := c.active[0].in.(interface{ Listening() bool }); ok {
		// The tag is still in the manager, but the actual accept loop has exited.
		_ = c.active[0].in.Close()
		until := time.Now().Add(2 * time.Second)
		for c.healthy() && time.Now().Before(until) {
			time.Sleep(time.Millisecond)
		}
		if c.healthy() {
			t.Fatal("missed stopped accept loop")
		}
		if err := c.nodeInfoMonitor(); err != nil {
			t.Fatal(err)
		}
		check()
	}
	occupied.Close()
	if err := c.replaceBindings(&moved, &users, nil); err != nil {
		t.Fatal(err)
	}
	if !c.healthy() || c.nodeInfo != &moved || len(c.ibm.ListHandlers(context.Background())) != 1 {
		t.Fatal("port move failed")
	}
}

func TestBuildRouteOnly(t *testing.T) {
	for _, opt := range []bool{false, true} {
		cfg, err := InboundBuilder(&Config{ListenIP: "127.0.0.1", SniffingRouteOnly: opt}, &api.NodeInfo{NodeType: "Vless", Port: 443, TransportProtocol: "tcp"}, "n")
		if err != nil {
			t.Fatal(err)
		}
		r, err := cfg.ReceiverSettings.GetInstance()
		if err != nil {
			t.Fatal(err)
		}
		sniff := r.(*proxyman.ReceiverConfig).SniffingSettings
		if !sniff.Enabled || sniff.RouteOnly != opt {
			t.Fatal("route-only setting lost")
		}
	}
}
