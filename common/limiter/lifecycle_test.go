package limiter

import (
	"context"
	"errors"
	"github.com/wyx2685/XrayR/api"
	"github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/common/session"
	"golang.org/x/time/rate"
	"net"
	"testing"
	"time"
)

func TestDeviceWindow(t *testing.T) {
	l := New()
	users := []api.UserInfo{{Email: "one", UID: 1, DeviceLimit: 1}, {Email: "two", UID: 2, DeviceLimit: 1}}
	if err := l.AddInboundLimiter("t", 0, &users, nil); err != nil {
		t.Fatal(err)
	}
	one, two := "t|one|1", "t|two|2"
	p, _, reject := l.GetUserBucket("t", one, "::1", true)
	if reject || p.bucket.Load() != nil {
		t.Fatal("initial device")
	}
	v, _ := l.InboundInfo.Load("t")
	v.(*InboundInfo).SetAliveList(map[int]int{1: 1, 2: 1})
	if rows, _ := l.GetOnlineDevice("t"); len(*rows) != 1 {
		t.Fatal("lost device")
	}
	if _, _, reject = l.GetUserBucket("t", two, "::1", true); !reject {
		t.Fatal("previous IP shared across users")
	}
	if _, _, reject = l.GetUserBucket("t", one, "::1", true); reject {
		t.Fatal("lost previous window")
	}
	l.GetOnlineDevice("t")
	l.GetOnlineDevice("t")
	if _, _, reject = l.GetUserBucket("t", one, "::1", true); !reject {
		t.Fatal("expired IP exempt")
	}
	users[0].SpeedLimit = 123
	l.UpdateInboundLimiter("t", &users)
	if p.bucket.Load().Burst() != 123 {
		t.Fatal("live limit not applied")
	}
	users[0].SpeedLimit = 0
	l.UpdateInboundLimiter("t", &users)
	if p.bucket.Load() != nil {
		t.Fatal("live limit not removed")
	}
}
func TestSessionRemoval(t *testing.T) {
	l := New()
	users := []api.UserInfo{{Email: "one", UID: 1}}
	l.AddInboundLimiter("t", 0, &users, nil)
	a, b := net.Pipe()
	defer b.Close()
	in := &session.Inbound{Tag: "t", User: &protocol.MemoryUser{Email: "t|one|1"}, Conn: a}
	ctx, release, ok := l.Track(context.Background(), in)
	if !ok {
		t.Fatal("not registered")
	}
	users[0].SpeedLimit = 1
	l.UpdateInboundLimiter("t", &users)
	if ctx.Err() != nil {
		t.Fatal("limit update revoked account")
	}
	l.RemoveUsers("t", []string{in.User.Email})
	if ctx.Err() == nil {
		t.Fatal("still connected")
	}
	b.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := b.Read(make([]byte, 1)); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("pipe open")
	}
	if _, _, ok = l.Track(context.Background(), in); ok {
		t.Fatal("late registration")
	}
	l.UpdateInboundLimiter("t", &users)
	in.Conn = nil
	next, done, ok := l.Track(context.Background(), in)
	if !ok {
		t.Fatal("failed to re-register")
	}
	defer done()
	release()
	l.DeleteInboundLimiter("t")
	if next.Err() == nil {
		t.Fatal("old release detached new link")
	}
}
func TestRateWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := waitBytes(ctx, rate.NewLimiter(1, 1), 4); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if err := waitBytes(context.Background(), rate.NewLimiter(rate.Inf, 2), 9); err != nil {
		t.Fatal(err)
	}
}
