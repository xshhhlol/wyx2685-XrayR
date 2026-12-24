package limiter

import (
	"testing"

	"github.com/wyx2685/XrayR/api"
)

func TestAliveSnapshot(t *testing.T) {
	l := New()
	u := []api.UserInfo{{UID: 1, Email: "test", DeviceLimit: 1}}
	if err := l.AddInboundLimiter("local", 10, &u, nil); err != nil {
		t.Fatal(err)
	}
	v, _ := l.InboundInfo.Load("local")
	info := v.(*InboundInfo)
	info.SetAliveList(map[int]int{1: 1})
	if _, _, reject := l.GetUserBucket("local", "local|test|1", "127.0.0.1", true); !reject {
		t.Fatal("expected device limit")
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 500; i++ {
			info.SetAliveList(map[int]int{1: 0})
		}
	}()
	for i := 0; i < 500; i++ {
		l.GetUserBucket("local", "local|test|1", "127.0.0.1", true)
	}
	<-done
	a, ok, reject := l.GetUserBucket("local", "local|test|1", "127.0.0.1", true)
	b, _, _ := l.GetUserBucket("local", "local|test|1", "127.0.0.1", true)
	if reject || !ok || a == nil || a != b {
		t.Fatal("unexpected limit or bucket change")
	}
}
