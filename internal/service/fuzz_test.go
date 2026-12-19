package service

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"

	"github.com/KPP69/DeBrowser/internal/mihomo"
	"gopkg.in/yaml.v3"
)

// FuzzParseProxyNodes fuzzes proxy subscription / local YAML parsing with
// arbitrary byte sequences.
// Invariants:
//  1. parseProxyNodes never panics.
//  2. Every returned node has non-empty Name, Type, and Server, and its config
//     is JSON-marshalable (no map[any]any, NaN, Inf).
//  3. Feeding parsed nodes into mihomo.Generate produces valid YAML with
//     loopback-only controller/listener bindings and no allow-lan: true.
func FuzzParseProxyNodes(f *testing.F) {
	f.Add([]byte("proxies:\n  - name: n1\n    type: ss\n    server: 1.2.3.4\n    port: 443\n"))
	f.Add([]byte(`{"proxies":[{"name":"flow","type":"vmess","server":"1.1.1.1","port":443,"ws-opts":{"path":"/ws"}}]}`))
	f.Add([]byte("proxies:\n  - name: bad\n    type: ss\n    server: 1.1.1.1\n    port: 443\n    x: .nan\n"))
	f.Add([]byte("not: valid: [yaml"))
	f.Add([]byte(""))

	f.Fuzz(func(t *testing.T, data []byte) {
		nodes, err := parseProxyNodes(data)
		if err != nil {
			return
		}
		defs := make([]mihomo.NodeDef, 0, len(nodes))
		bindings := make([]mihomo.BindingDef, 0, len(nodes))
		for i, n := range nodes {
			name, _ := n.cfg["name"].(string)
			typ, _ := n.cfg["type"].(string)
			server, _ := n.cfg["server"].(string)
			if strings.TrimSpace(name) == "" || strings.TrimSpace(typ) == "" || strings.TrimSpace(server) == "" {
				t.Fatalf("node %d missing required fields: name=%q type=%q server=%q", i, name, typ, server)
			}
			if _, err := json.Marshal(n.cfg); err != nil {
				t.Fatalf("node %d config is not JSON-marshalable: %v", i, err)
			}
			coreName := coreNodeName("fuzz-" + string(rune('a'+(i%26))))
			defs = append(defs, mihomo.NodeDef{CoreName: coreName, Config: n.cfg})
			if i < 4 {
				bindings = append(bindings, mihomo.BindingDef{Port: 20000 + i, NodeCoreName: coreName})
			}
		}
		out := mihomo.Generate(defs, bindings, 19097, "fuzz-secret")
		var parsed struct {
			ExternalController string `yaml:"external-controller"`
			AllowLAN           bool   `yaml:"allow-lan"`
			Listeners          []struct {
				Listen string `yaml:"listen"`
			} `yaml:"listeners"`
		}
		if err := yaml.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("mihomo.Generate produced invalid YAML: %v\n%s", err, out)
		}
		if parsed.AllowLAN {
			t.Fatalf("mihomo.Generate enabled allow-lan: true\n%s", out)
		}
		if !strings.HasPrefix(parsed.ExternalController, "127.0.0.1:") {
			t.Fatalf("external-controller not loopback-only: %q", parsed.ExternalController)
		}
		for i, l := range parsed.Listeners {
			if l.Listen != "127.0.0.1" {
				t.Fatalf("listener %d listen address not loopback-only: %q", i, l.Listen)
			}
		}
	})
}

// FuzzSafeStartURL fuzzes start URL sanitization against arbitrary URL and
// CLI flag injection payloads.
// Invariants:
//  1. safeStartURL never panics.
//  2. Any non-empty return value has no leading '-', parses cleanly as http or
//     https with a non-empty host, and contains no ASCII control characters.
func FuzzSafeStartURL(f *testing.F) {
	f.Add("")
	f.Add("https://example.com/path?q=1")
	f.Add("  http://127.0.0.1:8080  ")
	f.Add("--load-extension=/evil")
	f.Add("-incognito")
	f.Add("javascript:alert(1)")
	f.Add("file:///C:/Windows/System32")
	f.Add("https://example.com/\r\n--evil")
	f.Add("http://0#\n0")
	f.Add("https://example.com/#\x7f")

	f.Fuzz(func(t *testing.T, raw string) {
		got := safeStartURL(raw)
		if got == "" {
			return
		}
		if strings.HasPrefix(got, "-") {
			t.Fatalf("safeStartURL(%q) returned CLI flag %q", raw, got)
		}
		for i := 0; i < len(got); i++ {
			if got[i] < 0x20 || got[i] == 0x7f {
				t.Fatalf("safeStartURL(%q) retained control byte 0x%02x in %q", raw, got[i], got)
			}
		}
		u, err := url.Parse(got)
		if err != nil {
			t.Fatalf("safeStartURL(%q) returned unparseable URL %q: %v", raw, got, err)
		}
		scheme := strings.ToLower(u.Scheme)
		if (scheme != "http" && scheme != "https") || u.Host == "" {
			t.Fatalf("safeStartURL(%q) returned non-http(s) or hostless URL %q", raw, got)
		}
	})
}
