package newV2board

import (
	"encoding/json"
	"errors"
	"net"
	"net/netip"
	"strconv"
	"strings"

	"github.com/bitly/go-simplejson"
)

// PHP panels use both JSON numbers and decimal strings. Normalize the scalar
// fields before decoding, retaining the distinction between missing and zero.
func decodeNode(doc *simplejson.Json, s *serverConfig) error {
	// Some older panels serialize unused settings as [] and flags as bool.
	if v, ok := doc.Get("tls").Interface().(bool); ok {
		if v {
			doc.Set("tls", 1)
		} else {
			doc.Set("tls", 0)
		}
	}
	for _, key := range []string{"networkSettings", "tls_settings", "obfs_settings"} {
		if v, ok := doc.Get(key).Interface().([]any); ok && len(v) == 0 {
			doc.Del(key)
		}
	}
	for _, key := range []string{"server_port", "tls"} {
		if v, ok := doc.Get(key).Interface().(string); ok {
			n, err := strconv.ParseUint(strings.TrimSpace(v), 10, 16)
			if err != nil {
				return errors.New("invalid " + key)
			}
			doc.Set(key, int(n))
		}
	}
	settings := doc.Get("tls_settings")
	for _, key := range []string{"server_port", "xver"} {
		if v, ok := settings.Get(key).Interface().(json.Number); ok {
			settings.Set(key, v.String())
		}
	}
	// Only DNS rules use action_value here. Other actions may encode objects.
	for _, raw := range doc.Get("routes").MustArray() {
		if route, ok := raw.(map[string]any); ok && route["action"] != "dns" {
			delete(route, "action_value")
		}
	}
	b, err := doc.Encode()
	if err != nil || json.Unmarshal(b, s) != nil {
		return errors.New("invalid node configuration")
	}
	if s.ServerPort < 1 || s.ServerPort > 65535 {
		return errors.New("server_port outside 1..65535")
	}
	return nil
}

func realityTarget(dest, sni, port, version string) (string, uint64, error) {
	host := strings.TrimSpace(dest)
	if host == "" {
		host = strings.TrimSpace(sni)
	}
	port = strings.TrimSpace(port)
	if port == "" {
		port = "443"
	}
	if h, p, err := net.SplitHostPort(host); err == nil {
		host, port = h, p
	} else if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
		if ip, err := netip.ParseAddr(host); err != nil || !ip.Is6() {
			return "", 0, errors.New("invalid REALITY IPv6 address")
		}
	}
	if host == "" || strings.ContainsAny(host, " \t\r\n/\\[]?#@\"") {
		return "", 0, errors.New("invalid REALITY host")
	}
	if strings.Contains(host, ":") {
		if _, err := netip.ParseAddr(host); err != nil {
			return "", 0, errors.New("invalid REALITY host or port")
		}
	}
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil || p == 0 {
		return "", 0, errors.New("invalid REALITY port")
	}
	version = strings.TrimSpace(version)
	if version == "" {
		version = "0"
	}
	x, err := strconv.ParseUint(version, 10, 8)
	if err != nil || x > 2 {
		return "", 0, errors.New("invalid REALITY xver")
	}
	return net.JoinHostPort(host, strconv.FormatUint(p, 10)), x, nil
}
