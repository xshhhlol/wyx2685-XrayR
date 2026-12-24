package newV2board

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/wyx2685/XrayR/api"
)

func TestPanelReports(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := requests.Add(1)
		if r.Method != "POST" || r.Header.Get("X-Report-ID") == "" {
			t.Error("missing batch header or wrong method")
		}
		if n <= 4 {
			b, _ := io.ReadAll(r.Body)
			if !strings.HasSuffix(r.URL.Path, "/push") || string(b) != `{"7":[10,14]}` {
				t.Errorf("bad traffic: %s", b)
			}
			switch n {
			case 1:
				w.WriteHeader(503)
				return
			case 2:
				fmt.Fprint(w, `{"data":false}`)
				return
			case 3:
				fmt.Fprint(w, "maintenance")
				return
			}
		} else {
			var events []rejection
			if !strings.HasSuffix(r.URL.Path, "/visit") || json.NewDecoder(r.Body).Decode(&events) != nil || len(events) != map[int32]int{5: 2000, 6: 1}[n] {
				t.Errorf("invalid visit %d", n)
				return
			}
			for _, e := range events {
				if e.UID != 7 || e.Route != 41 || e.Status != "rejected" || e.Source != "::1" || e.Dest != "audit.test" || e.Hit != "audit" || e.Time != 123 {
					t.Errorf("bad event: %+v", e)
					break
				}
			}
		}
		fmt.Fprint(w, `{"data":true}`)
	}))
	defer srv.Close()
	c := New(&api.Config{APIHost: srv.URL, NodeType: "Vless"})
	for i := range 4 {
		err := c.ReportTrafficBatch("abc", []api.UserTraffic{{UID: 7, Upload: 1, Download: 4}, {UID: 7, Upload: 9, Download: 10}})
		if (err == nil) != (i == 3) || requests.Load() != int32(i+1) {
			t.Fatalf("unexpected acknowledgement %d, %v", i, err)
		}
	}
	rows := make([]api.DetectResult, 2001)
	for i := range rows {
		rows[i] = api.DetectResult{UID: 7, RuleID: 41, Destination: "audit.test", Source: "::1", Hit: "audit", Time: 123}
	}
	if err := c.ReportVisitBatch("big", rows); err == nil {
		t.Fatal("oversized batch accepted")
	}
	if err := c.ReportIllegal(&rows); err != nil || requests.Load() != 6 {
		t.Fatalf("split: %v", err)
	}
}

func TestPanelSnapshotValidation(t *testing.T) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "alivelist") {
			fmt.Fprint(w, `{"alive":{}}`)
			return
		}
		if r.Header.Get("If-None-Match") != "" {
			t.Error("stale ETag")
		}
		w.Header().Set("ETag", "tag")
		fmt.Fprint(w, []string{`{}`, `{"users":null}`, `{"users":[null]}`, `{"users":[]}`, `{"users":[{"id":7,"uuid":"valid","speed_limit":1}]}`}[n.Add(1)-1])
	}))
	defer srv.Close()
	c := New(&api.Config{APIHost: srv.URL, NodeType: "Vless"})
	for range 3 {
		if _, err := c.GetUserList(); err == nil {
			t.Fatal("treated invalid list as deletion")
		}
	}
	if users, err := c.GetUserList(); err != nil || len(*users) != 0 {
		t.Fatal("explicit deletion failed")
	}
	c.InvalidateSnapshot()
	if users, err := c.GetUserList(); err != nil || len(*users) != 1 || (*users)[0].SpeedLimit != 125000 {
		t.Fatal("refresh failed")
	}
}
