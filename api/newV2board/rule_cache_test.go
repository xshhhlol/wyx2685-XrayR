package newV2board

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync/atomic"
	"testing"

	"github.com/wyx2685/XrayR/api"
)

func TestPanelRuleCache(t *testing.T) {
	var request atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := request.Add(1)
		var pattern, tag string
		switch n {
		case 1, 6:
			pattern, tag = "[", "invalid"
		case 2:
			if r.Header.Get("If-None-Match") != "" {
				t.Error("cached an invalid first response")
			}
			pattern, tag = "first|second", "good"
		case 3:
			if r.Header.Get("If-None-Match") != "good" {
				t.Error("missing accepted ETag")
			}
			w.WriteHeader(http.StatusNotModified)
			return
		case 4:
			pattern, tag = "[", "invalid"
		case 5:
			pattern, tag = "replacement", "new"
		}
		w.Header().Set("ETag", tag)
		fmt.Fprintf(w, `{"server_port":443,"network":"tcp","routes":[{"action":"dns"},{"id":41,"action":"block","match":[%q,"third"]}]}`, pattern)
	}))
	defer server.Close()
	c := New(&api.Config{APIHost: server.URL, NodeType: "V2ray"})
	c.LocalRuleList = []api.DetectRule{{ID: -1, Pattern: regexp.MustCompile("local")}}
	if _, err := c.GetNodeInfo(); err == nil {
		t.Fatal("accepted bad initial rule")
	}
	if _, err := c.GetNodeInfo(); err != nil {
		t.Fatal(err)
	}
	rules, err := c.GetNodeRule()
	if err != nil || len(*rules) != 2 || (*rules)[0].ID != -1 || (*rules)[1].ID != 41 ||
		!(*rules)[1].Pattern.MatchString("second") || !(*rules)[1].Pattern.MatchString("third") {
		t.Fatalf("unexpected rules: %v %v", rules, err)
	}
	if _, err = c.GetNodeInfo(); err == nil || err.Error() != api.NodeNotModified {
		t.Fatal("expected 304")
	}
	if same, _ := c.GetNodeRule(); same != rules {
		t.Error("304 replaced the rules")
	}
	if _, err = c.GetNodeInfo(); err != nil {
		t.Fatal(err)
	}
	if kept, _ := c.GetNodeRule(); kept != rules {
		t.Fatal("bad rule replaced working rules")
	}
	if _, err = c.GetNodeInfo(); err != nil {
		t.Fatal(err)
	}
	if next, _ := c.GetNodeRule(); !(*next)[1].Pattern.MatchString("replacement") ||
		(*next)[1].Pattern.MatchString("second") || !(*rules)[1].Pattern.MatchString("second") {
		t.Fatal("failed to replace rules without modifying the previous snapshot")
	}
	disabled := New(&api.Config{APIHost: server.URL, NodeType: "V2ray"})
	disabled.DisableGetRule = true
	if _, err = disabled.GetNodeInfo(); err != nil {
		t.Fatal(err)
	}
}
