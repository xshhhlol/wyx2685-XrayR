package rule

import (
	"regexp"
	"sync"
	"testing"

	"github.com/wyx2685/XrayR/api"
	"github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/common/protocol"
	"github.com/xtls/xray-core/common/session"
)

func TestAuditQueue(t *testing.T) {
	var q Queue
	manager := New()
	manager.Attach("test", &q)
	manager.UpdateRule("test", []api.DetectRule{{ID: 41, Pattern: regexp.MustCompile(`blocked\.example`)}})
	in := &session.Inbound{Tag: "test", Source: net.TCPDestination(net.ParseAddress("192.0.2.3"), 1234), User: &protocol.MemoryUser{Email: "test|user|7"}}
	dest := net.TCPDestination(net.DomainAddress("blocked.example"), 443)
	if !manager.DetectInbound(in, dest) || !manager.DetectInbound(in, dest) {
		t.Fatal("missed block")
	}
	id, events, _ := q.Batch(2000)
	if id == "" || len(events) != 2 || events[0].UID != 7 || events[0].RuleID != 41 || events[0].Destination != "blocked.example" || events[0].Source != "192.0.2.3" || events[0].Time == 0 {
		t.Fatalf("events: %+v", events)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for range 100 {
				manager.DetectInbound(in, dest)
			}
		})
	}
	for range 100 {
		if events[0].Hit != "blocked.example" {
			t.Fatal("changed batch")
		}
	}
	wg.Wait()
	q.Confirm("wrong")
	if again, b, _ := q.Batch(2000); again != id || len(b) != 2 {
		t.Fatal("retry included new rows")
	}
	q.Confirm(id)
	if next, b, _ := q.Batch(2000); next == id || len(b) != 400 {
		t.Fatal("pending rows lost")
	}
	manager.UpdateRule("test", nil)
	if manager.DetectInbound(in, dest) {
		t.Fatal("stale block after rule removal")
	}
}

func TestAuditQueueBound(t *testing.T) {
	var q Queue
	for i := range queueLimit + 1 {
		q.add(api.DetectResult{UID: i + 1})
	}
	id, rows, dropped := q.Batch(2000)
	if len(rows) != 2000 || rows[0].UID != 1 || dropped != 1 {
		t.Fatal("oldest unconfirmed events lost")
	}
	q.Confirm(id)
	if _, rows, dropped = q.Batch(2000); rows[0].UID != 2001 || dropped != 0 {
		t.Fatal("wrong queue prefix")
	}
}
