package mydispatcher

import (
	"context"
	"sync"
	"testing"

	"github.com/xtls/xray-core/app/dispatcher"
	corestats "github.com/xtls/xray-core/app/stats"
	"github.com/xtls/xray-core/common"
	"github.com/xtls/xray-core/common/buf"
	"github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/common/session"
	"github.com/xtls/xray-core/features/policy"
	"github.com/xtls/xray-core/features/stats"
	"github.com/xtls/xray-core/transport"

	"github.com/wyx2685/XrayR/api"
)

type countingPolicy struct{ policy.Manager }

func (countingPolicy) ForLevel(uint32) policy.Session {
	p := policy.SessionDefault()
	p.Stats.UserUplink, p.Stats.UserDownlink = true, true
	return p
}

// Force both paths to miss the first lookup, as happens on concurrent first use.
type coldStats struct {
	stats.Manager
	misses sync.WaitGroup
}

func (m *coldStats) GetCounter(name string) stats.Counter {
	counter := m.Manager.GetCounter(name)
	if counter == nil && name == "user>>>test>>>traffic>>>uplink" {
		m.misses.Done()
		m.misses.Wait()
	}
	return counter
}

func TestConcurrentLinkCounters(t *testing.T) {
	const workers = 32
	m, err := corestats.NewManager(context.Background(), &corestats.Config{})
	if err != nil {
		t.Fatal(err)
	}
	sm := &coldStats{Manager: m}
	sm.misses.Add(workers)
	d := new(DefaultDispatcher)
	if err := d.Init(&Config{}, nil, nil, countingPolicy{}, sm, nil); err != nil {
		t.Fatal(err)
	}
	if err := d.Limiter.AddInboundLimiter("local", 0, &[]api.UserInfo{}, nil); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			in := &session.Inbound{Tag: "local", Source: net.TCPDestination(net.LocalHostIP, 1234), User: &protocol.MemoryUser{Email: "test"}}
			ctx := session.ContextWithInbound(context.Background(), in)
			var up, down stats.Counter
			if i%2 == 0 {
				a, b, err := d.getLink(ctx)
				if err != nil {
					t.Error(err)
					return
				}
				defer common.Close(a.Writer)
				defer common.Close(b.Writer)
				if w, ok := a.Writer.(*dispatcher.SizeStatWriter); ok {
					up = w.Counter
				}
				if w, ok := b.Writer.(*dispatcher.SizeStatWriter); ok {
					down = w.Counter
				}
			} else {
				b, err := d.wrapLink(ctx, &transport.Link{Writer: buf.Discard})
				if err != nil {
					t.Error(err)
					return
				}
				up = b.Reader.(*buf.TimeoutWrapperReader).Counter
				if w, ok := b.Writer.(*dispatcher.SizeStatWriter); ok {
					down = w.Counter
				}
			}
			if up == nil || down == nil {
				t.Error("missing link counter")
				return
			}
			up.Add(2)
			down.Add(3)
		}()
	}
	wg.Wait()
	for key, want := range map[string]int64{"uplink": 2 * workers, "downlink": 3 * workers} {
		if got := m.GetCounter("user>>>test>>>traffic>>>" + key).Value(); got != want {
			t.Errorf("%s = %d, want %d", key, got, want)
		}
	}
}

func TestQUICSniffUnrelatedDatagram(t *testing.T) {
	if _, err := sniffQUIC(context.Background(), nil); err != common.ErrNoClue {
		t.Fatal(err)
	}
	if _, err := sniffQUIC(context.Background(), []byte("hello")); err != errUnknownContent {
		t.Fatal(err)
	}
	if _, err := sniffQUIC(context.Background(), []byte{0xc0}); err == nil {
		t.Fatal("accepted a truncated packet")
	}
}
