package mihomo

import (
	"fmt"
	"math"
	"math/rand"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// TestProp_GenerateAlwaysProducesValidYAML verifies across 10 random seeds
// (150 randomized node/binding/secret configurations with control characters,
// quotes, Unicode line separators, and extreme floats) that Generate always
// emits valid YAML with no unescaped control/line-separator runes and only
// loopback (127.0.0.1) bindings.
func TestProp_GenerateAlwaysProducesValidYAML(t *testing.T) {
	alphabet := []rune{
		'a', 'Z', '0', ' ', '"', '\'', '\\', ':', '{', '}', '[', ']', '#',
		'\n', '\r', '\t', '\x00', '\x07', '\x1f', '\x7f', '\u0085', '\u2028', '\u2029', '中',
	}
	randStr := func(rng *rand.Rand, maxLen int) string {
		n := rng.Intn(maxLen + 1)
		var b strings.Builder
		for i := 0; i < n; i++ {
			b.WriteRune(alphabet[rng.Intn(len(alphabet))])
		}
		return b.String()
	}

	for seed := int64(1); seed <= 10; seed++ {
		rng := rand.New(rand.NewSource(seed * 31337))
		for step := 0; step < 15; step++ {
			numNodes := 1 + rng.Intn(6)
			nodes := make([]NodeDef, 0, numNodes)
			for i := 0; i < numNodes; i++ {
				name := fmt.Sprintf("n-%d-%d-%d", seed, step, i)
				cfg := map[string]any{
					"type":   "ss",
					"server": fmt.Sprintf("10.0.%d.%d", rng.Intn(255), rng.Intn(255)),
					"port":   1000 + rng.Intn(60000),
					"note":   randStr(rng, 24),
				}
				switch rng.Intn(5) {
				case 0:
					cfg["flt"] = math.NaN()
				case 1:
					cfg["flt"] = math.Inf(1)
				case 2:
					cfg["flt"] = math.Inf(-1)
				case 3:
					cfg["flt"] = 1e20
				default:
					cfg["flt"] = float64(rng.Intn(100000))
				}
				nodes = append(nodes, NodeDef{CoreName: name, Config: cfg})
			}

			numBindings := rng.Intn(numNodes + 1)
			bindings := make([]BindingDef, 0, numBindings)
			for i := 0; i < numBindings; i++ {
				bindings = append(bindings, BindingDef{
					Port:         21001 + i,
					NodeCoreName: nodes[i].CoreName,
				})
			}

			secret := randStr(rng, 16)
			out := Generate(nodes, bindings, 19097+rng.Intn(100), secret)

			var parsed map[string]any
			if err := yaml.Unmarshal([]byte(out), &parsed); err != nil {
				t.Fatalf("seed=%d step=%d Generate emitted invalid YAML: %v\n%s", seed, step, err, out)
			}
			for _, forbidden := range []rune{'\x7f', '\u0085', '\u2028', '\u2029'} {
				if strings.ContainsRune(out, forbidden) {
					t.Fatalf("seed=%d step=%d emitted unescaped rune %U", seed, step, forbidden)
				}
			}
			if ctrl, ok := parsed["external-controller"].(string); !ok || !strings.HasPrefix(ctrl, "127.0.0.1:") {
				t.Fatalf("seed=%d step=%d non-loopback external-controller: %v", seed, step, parsed["external-controller"])
			}
		}
	}
}
