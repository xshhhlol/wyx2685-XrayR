package newV2board

import (
	"encoding/json"
	"github.com/wyx2685/XrayR/api"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestPanelRealityTarget(t *testing.T) {
	for _, tt := range []struct {
		name, dest string
		port, xver any
		target     string
		ver        uint64
	}{
		{"legacy", "example.test", "443", "1", "example.test:443", 1},
		{"numbers", "example.test", 443, 2, "example.test:443", 2},
		{"IPv6", "2001:db8::1", 8443, "0", "[2001:db8::1]:8443", 0},
		{"brackets", "[::1]", "443", nil, "[::1]:443", 0},
		{"explicit", "example.test:8443", "443", 0, "example.test:8443", 0},
		{"both", "[::1]:8443", "443", 1, "[::1]:8443", 1},
		{"fallback", "", nil, "", "sni.test:443", 0},
		{"zero", "example.test", 0, 1, "", 0},
		{"range", "example.test", "65536", 0, "", 0},
		{"syntax", "invalid:port:bad", 443, 0, "", 0},
		{"port", "example.test:bad", 443, 1, "", 0},
		{"xver", "example.test", "443", 3, "", 0},
		{"fraction", "", 44.5, 0, "", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("ETag", "test")
				json.NewEncoder(w).Encode(map[string]any{
					"server_port": "9443", "network": "tcp", "networkSettings": []any{}, "tls": "2", "flow": "xtls-rprx-vision",
					"tls_settings": map[string]any{"server_port": tt.port, "dest": tt.dest, "xver": tt.xver, "server_name": "sni.test", "short_id": "01020304", "private_key": "unchanged"},
				})
			}))
			defer server.Close()
			c := New(&api.Config{APIHost: server.URL, NodeType: "Vless", EnableVless: true})
			n, err := c.GetNodeInfo()
			if tt.target == "" {
				if err == nil || c.eTags["node"] != "" {
					t.Fatal("accepted/cached invalid target")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			r := n.REALITYConfig
			if !n.EnableREALITY || n.Port != 9443 || n.VlessFlow != "xtls-rprx-vision" || r.Dest != tt.target || r.ProxyProtocolVer != tt.ver || r.PrivateKey != "unchanged" || r.ShortIds[0] != "01020304" || r.ServerNames[0] != "sni.test" {
				t.Fatalf("got target %q, version %d", r.Dest, r.ProxyProtocolVer)
			}
		})
	}
}

func TestPanelLocalRealityAndTLS(t *testing.T) {
	for _, tls := range []int{0, 1, 2} {
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(map[string]any{"server_port": 443, "network": "tcp", "tls": tls, "tls_settings": []any{}})
		}))
		c := New(&api.Config{APIHost: s.URL, NodeType: "Vless", EnableVless: true})
		c.LocalREALITYTarget = tls == 2
		n, err := c.GetNodeInfo()
		s.Close()
		if err != nil || n.EnableTLS != (tls != 0) || n.EnableREALITY != (tls == 2) {
			t.Fatalf("tls=%d err=%v", tls, err)
		}
	}
}
