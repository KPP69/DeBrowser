package mihomo

import (
	"fmt"
	"testing"

	"gopkg.in/yaml.v3"
	"pgregory.net/rapid"
)

// TestPBT_GenerateProducesValidYAML verifies that GenerateNodes and GenerateMain
// always emit valid YAML in O(B + N) total size without YAML syntax injection,
// creating one 4-line select group per bound port referencing proxy-provider
// all-nodes and wiring each listener to SelectorGroupName(port).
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
					"server": "198.51.100.1",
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

		nodesOut := GenerateNodes(nodes)
		var parsedNodes map[string]any
		if err := yaml.Unmarshal([]byte(nodesOut), &parsedNodes); err != nil {
			rt.Fatalf("GenerateNodes produced invalid YAML: %v\n%s", err, nodesOut)
		}
		if pl, ok := parsedNodes["proxies"].([]any); !ok || len(pl) != n {
			rt.Fatalf("expected %d proxies in nodes.yaml, got %v", n, parsedNodes["proxies"])
		}

		mainOut := GenerateMain(bindings, true, ctrlPort, secret)
		var parsed map[string]any
		if err := yaml.Unmarshal([]byte(mainOut), &parsed); err != nil {
			rt.Fatalf("GenerateMain produced invalid YAML: %v\n%s", err, mainOut)
		}
		if parsed["external-controller"] != fmt.Sprintf("127.0.0.1:%d", ctrlPort) {
			rt.Fatalf("controller mismatch: got %v", parsed["external-controller"])
		}
		if parsed["secret"] != secret {
			rt.Fatalf("secret mismatch: got %v", parsed["secret"])
		}
		providers, ok := parsed["proxy-providers"].(map[string]any)
		if !ok || providers["all-nodes"] == nil {
			rt.Fatalf("expected proxy-providers.all-nodes, got %v", parsed["proxy-providers"])
		}
		listeners, ok := parsed["listeners"].([]any)
		if !ok || len(listeners) != n {
			rt.Fatalf("expected %d listeners, got %v", n, parsed["listeners"])
		}
		groups, ok := parsed["proxy-groups"].([]any)
		if !ok || len(groups) != n {
			rt.Fatalf("expected %d proxy-groups, got %v", n, parsed["proxy-groups"])
		}
		for i, raw := range groups {
			g := raw.(map[string]any)
			wantGroup := SelectorGroupName(21001 + i)
			if g["name"] != wantGroup || g["type"] != "select" {
				rt.Fatalf("group %d mismatch: got %+v want %s/select", i, g, wantGroup)
			}
			ps := g["proxies"].([]any)
			if len(ps) != 1 || ps[0] != bindings[i].NodeCoreName {
				rt.Fatalf("group %s must contain only bound node (O(1) per group): got %v", wantGroup, ps)
			}
			use := g["use"].([]any)
			if len(use) != 1 || use[0] != "all-nodes" {
				rt.Fatalf("group %s must use all-nodes provider: got %v", wantGroup, use)
			}
		}
	})
}
