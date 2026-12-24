package controller

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wyx2685/XrayR/api"
	"github.com/wyx2685/XrayR/api/newV2board"
	corestats "github.com/xtls/xray-core/app/stats"
)

func TestTrafficRetryAndRemoval(t *testing.T) {
	var count atomic.Int32
	var first atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Report-ID")
		body, _ := io.ReadAll(r.Body)
		switch count.Add(1) {
		case 1:
			if id == "" || string(body) != `{"7":[5,0]}` {
				t.Errorf("initial %s %s", id, body)
			}
			first.Store(id)
			fmt.Fprint(w, `{"data":false}`)
			return
		case 2:
			if id != first.Load() || string(body) != `{"7":[5,0]}` {
				t.Errorf("retry %s %s", id, body)
			}
		case 3:
			if id == first.Load() || string(body) != `{"7":[2,8]}` {
				t.Errorf("final %s %s", id, body)
			}
		default:
			t.Error("extra report")
		}
		fmt.Fprint(w, `{"data":true}`)
	}))
	defer srv.Close()
	m, err := corestats.NewManager(context.Background(), &corestats.Config{})
	if err != nil {
		t.Fatal(err)
	}
	users := []api.UserInfo{{UID: 7, Email: "test"}}
	c := Controller{Tag: "local", apiClient: newV2board.New(&api.Config{APIHost: srv.URL}), stm: m, userList: &users, config: &Config{AutoSpeedLimitConfig: &AutoSpeedLimitConfig{}}}
	c.collectTraffic() // a lookup miss must not be cached
	prefix := "user>>>local|test|7>>>traffic>>>"
	up, _ := m.RegisterCounter(prefix + "uplink")
	up.Add(5)
	if _, _, err = c.flushTraffic(); err == nil || up.Value() != 5 || c.pending == nil {
		t.Fatal("unconfirmed sample was reset")
	}
	c.retire(c.Tag, users)
	c.userList = &[]api.UserInfo{}
	up.Add(2)
	down, _ := m.RegisterCounter(prefix + "downlink")
	down.Add(8)
	if _, _, err = c.flushTraffic(); err != nil || up.Value() != 0 || down.Value() != 0 || count.Load() != 3 {
		t.Fatalf("retired report: %v", err)
	}
	c.collectTraffic()
	c.collectTraffic()
	if m.GetCounter(prefix+"uplink") != nil || len(c.retired) != 0 || len(c.counters) != 0 {
		t.Fatal("leaked retired user")
	}
}

func TestPanelRetryWindow(t *testing.T) {
	c := Controller{config: &Config{UpdatePeriodic: 60}}
	w := retryWindow{failures: 2}
	c.finishReport(&w, fmt.Errorf("offline"))
	if w.ready() || !c.auditRetry.ready() || time.Until(w.next) < 239*time.Second {
		t.Fatal("retry windows")
	}
	c.finishReport(&w, nil)
	if !w.ready() || w.failures != 0 {
		t.Fatal("retry window not reset")
	}
}

func TestCompareUserList(t *testing.T) {
	old := []api.UserInfo{{UID: 1}, {UID: 2}, {UID: 3, UUID: "A"}, {UID: 4}}
	next := []api.UserInfo{{UID: 4}, {UID: 1, SpeedLimit: 10, DeviceLimit: 3}, {UID: 3, UUID: "B"}, {UID: 5}}
	del, add, update := compareUserList(&old, &next)
	if len(del) != 2 || len(add) != 2 || len(update) != 1 || update[0] != next[1] {
		t.Fatalf("unexpected diff %v %v %v", del, add, update)
	}
}

func TestCompareUserListSharedUID(t *testing.T) {
	old := []api.UserInfo{{UID: 7, Email: "one"}, {UID: 7, Email: "two"}, {UID: 8}}
	next := []api.UserInfo{{UID: 7, Email: "two", SpeedLimit: 1}, {UID: 7, Email: "one"}, {UID: 8}}
	del, add, update := compareUserList(&old, &next)
	if len(del) != 0 || len(add) != 0 || len(update) != 1 || update[0] != next[0] {
		t.Fatal("mixed identities under the same UID")
	}
}
func compareFixture() ([]api.UserInfo, []api.UserInfo) {
	a := make([]api.UserInfo, 10000)
	for i := range a {
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
		a[i] = api.UserInfo{UID: i + 1, Email: id + "@v2board.user", UUID: id, DeviceLimit: 3}
	}
	b := append([]api.UserInfo(nil), a...)
	for i := 0; i < len(b); i += 20 {
		b[i].SpeedLimit = 1250000
	}
	return a, b
}
func BenchmarkCompareUserList(b *testing.B) {
	old, next := compareFixture()
	b.ReportAllocs()
	for b.Loop() {
		del, add, updated := compareUserList(&old, &next)
		if len(del) != 0 || len(add) != 0 || len(updated) != 500 {
			b.Fatal("unexpected diff")
		}
	}
}
