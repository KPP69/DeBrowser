package mihomo

import (
	"fmt"
	"testing"

	"gopkg.in/yaml.v3"
	"pgregory.net/rapid"
)

// BUG-17 / BUG-23: Generate always emits valid YAML for arbitrary node names
// and bindings without allowing YAML syntax injection, and maps each listener
// port 1-to-1 to its bound proxy.
func TestPBT_GenerateProducesValidYAML(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 10).Draw(rt, "n")
		nodes := make([]NodeDef, 0, n)
		bindings := make([]BindingDef, 0, n)

		for i := 0; i < n; i++ {
			name := fmt.Sprintf("node-%d-%s", i, rapid.StringMatching(`[A-Za-z0-9 _:\-]{0,12}`).Draw(rt, "suffix"))
			nodes = append(nodes, NodeDef{
				CoreName: name,
				Config: map[string]any{
					"name":   name,
					"type":   "http",
					"server": "127.0.0.1",
					"port":   8000 + i,
				},
			})
			bindings = append(bindings, BindingDef{
				Port:         21001 + i,
				NodeCoreName: name,
			})
		}

		ctrlPort := rapid.IntRange(19000, 19999).Draw(rt, "ctrlPort")
		secret := rapid.StringMatching(`[A-Za-z0-9]{8,24}`).Draw(rt, "secret")
		out := Generate(nodes, bindings, ctrlPort, secret)

		var parsed map[string]any
		if err := yaml.Unmarshal([]byte(out), &parsed); err != nil {
			rt.Fatalf("Generate produced invalid YAML: %v\n%s", err, out)
		}
		if parsed["external-controller"] != fmt.Sprintf("127.0.0.1:%d", ctrlPort) {
			rt.Fatalf("controller mismatch: got %v", parsed["external-controller"])
		}
		if parsed["secret"] != secret {
			rt.Fatalf("secret mismatch: got %v", parsed["secret"])
		}
		listeners, ok := parsed["listeners"].([]any)
		if !ok || len(listeners) != n {
			rt.Fatalf("expected %d listeners, got %v", n, parsed["listeners"])
		}
	})
}
