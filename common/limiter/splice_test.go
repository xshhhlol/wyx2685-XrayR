package limiter

import (
	"github.com/wyx2685/XrayR/api"
	"testing"
)

func TestSplicePolicy(t *testing.T) {
	for _, test := range []struct {
		enabled    bool
		node, user uint64
		want       bool
	}{
		{false, 0, 0, false}, {true, 8, 0, false}, {true, 0, 8, false}, {true, 0, 0, true},
	} {
		l := New()
		users := []api.UserInfo{{UID: 1, Email: "a", SpeedLimit: test.user}}
		if err := l.AddInboundWithSplice("n", test.node, &users, nil, test.enabled); err != nil {
			t.Fatal(err)
		}
		resume := l.Hold("n")
		if _, _, reject := l.GetUserBucket("n", "n|a|1", "127.0.0.1", true); !reject {
			t.Fatal("unpublished listener admitted user")
		}
		resume()
		bucket, ok, reject := l.GetUserBucket("n", "n|a|1", "127.0.0.1", true)
		if reject || !ok || bucket.AllowSplice() != test.want {
			t.Fatalf("unexpected eligibility for %+v", test)
		}
		users[0].SpeedLimit = 5
		if err := l.UpdateInboundLimiter("n", &users); err != nil {
			t.Fatal(err)
		}
		if bucket.AllowSplice() {
			t.Fatal("active session retained fast path after cap")
		}
	}
}
