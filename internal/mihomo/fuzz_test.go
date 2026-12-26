package mihomo

import (
	"math"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// FuzzGenerateConfig fuzzes Mihomo YAML config generation with arbitrary node
// names, secrets, extra string fields, and extreme numeric values.
// Invariants:
//  1. Generate never panics.
//  2. Output always unmarshals cleanly via gopkg.in/yaml.v3.
//  3. external-controller and every listener stay strictly on 127.0.0.1.
func FuzzGenerateConfig(f *testing.F) {
	f.Add("node-1", "secret-1", "extra-key", "extra-val", 19097, 20001, 443.0)
	f.Add("n\nlisten: 0.0.0.0", "s\"\\\t\r\n", "k:v", "v\x00\x1f\x7f\u2028\u2029", 9090, 20002, math.NaN())
	f.Add("中文节点 \"引号\"", "", "ws-opts", "http://[::1]:8080", 65535, 65534, math.Inf(1))
	f.Add("", "sec", "name", "override-attempt", 1, 1024, math.Inf(-1))
	f.Add("0", "0", "\x7f\x058"+strings.Repeat("\xff", 2000), "v", 19097, 20001, 443.0)

	f.Fuzz(func(t *testing.T, coreName, secret, extraKey, extraVal string, ctrlPort, listenPort int, numVal float64) {
		if ctrlPort < 1 || ctrlPort > 65535 {
			ctrlPort = 19097
		}
		if listenPort < 1 || listenPort > 65535 {
			listenPort = 20001
		}
		cfgMap := map[string]any{
			"type":   "ss",
			"server": "127.0.0.1",
			"port":   443,
			"num":    numVal,
		}
		if extraKey != "" {
			cfgMap[extraKey] = extraVal
		}
		out := Generate(
			[]NodeDef{{CoreName: coreName, Config: cfgMap}},
			[]BindingDef{{Port: listenPort, NodeCoreName: coreName}},
			ctrlPort,
			secret,
		)

		var parsed struct {
			ExternalController string              `yaml:"external-controller"`
			Secret             string              `yaml:"secret"`
			Proxies            []map[string]any    `yaml:"proxies"`
			SubRules           map[string][]string `yaml:"sub-rules"`
			Listeners          []struct {
				Listen string `yaml:"listen"`
				Port   int    `yaml:"port"`
				Rule   string `yaml:"rule"`
			} `yaml:"listeners"`
		}
		if err := yaml.Unmarshal([]byte(out), &parsed); err != nil {
			t.Fatalf("Generate produced invalid YAML: %v\n---YAML---\n%s", err, out)
		}
		if !strings.HasPrefix(parsed.ExternalController, "127.0.0.1:") {
			t.Fatalf("non-loopback external-controller %q", parsed.ExternalController)
		}
		if len(parsed.Listeners) != 1 || parsed.Listeners[0].Listen != "127.0.0.1" {
			t.Fatalf("unexpected listeners: %+v", parsed.Listeners)
		}
		if _, ok := parsed.SubRules[parsed.Listeners[0].Rule]; !ok {
			t.Fatalf("listener rule %q missing from sub-rules", parsed.Listeners[0].Rule)
		}
		if len(parsed.Proxies) != 1 {
			t.Fatalf("expected 1 proxy, got %d", len(parsed.Proxies))
		}
	})
}
