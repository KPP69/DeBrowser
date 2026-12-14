package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/KPP69/DeBrowser/internal/mihomo"
)

// TestProp_ProxyNodes_NormalizeAnyMap generates 10 seeds × 15 randomized nested
// map[any]any proxy node structures (150 valid + 150 invalid non-string-key
// structures) and verifies JSON-safe normalization and non-string key rejection.
func TestProp_ProxyNodes_NormalizeAnyMap(t *testing.T) {
	protocols := []string{"vmess", "ss", "trojan", "vless", "socks5"}
	for seed := uint64(1); seed <= 10; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*65537+3))
		for sample := range 15 {
			depth := 1 + rng.IntN(3)
			leaf := map[any]any{
				"Host":  fmt.Sprintf("h-%d-%d.example.com", seed, sample),
				"Token": fmt.Sprintf("v-%d", rng.IntN(10000)),
			}
			cur := leaf
			for d := range depth {
				cur = map[any]any{
					fmt.Sprintf("lvl-%d", d): cur,
					"path":                   fmt.Sprintf("/ws/%d/%d", seed, d),
				}
			}
			raw := map[string]any{
				"name":    fmt.Sprintf("n-%d-%d", seed, sample),
				"type":    protocols[rng.IntN(len(protocols))],
				"server":  "127.0.0.1",
				"port":    1000 + rng.IntN(60000),
				"ws-opts": cur,
			}
			norm, err := normalizeYAMLMap(raw)
			if err != nil {
				t.Fatalf("seed=%d sample=%d normalizeYAMLMap failed: %v", seed, sample, err)
			}
			if _, err := json.Marshal(norm); err != nil {
				t.Fatalf("seed=%d sample=%d json.Marshal failed: %v", seed, sample, err)
			}
			cfg := mihomo.Generate([]mihomo.NodeDef{{CoreName: fmt.Sprintf("n-%d-%d", seed, sample), Config: norm}}, nil, 19097, "secret")
			if strings.Contains(cfg, "ws-opts: null") {
				t.Fatalf("seed=%d sample=%d ws-opts degraded to null:\n%s", seed, sample, cfg)
			}

			// Negative property: non-string key at randomized nesting must be rejected.
			bad := map[string]any{
				"name": "bad",
				"type": "vmess",
				"nested": map[any]any{
					rng.IntN(9999) + 1: "non-string-key",
				},
			}
			if _, err := normalizeYAMLMap(bad); err == nil {
				t.Fatalf("seed=%d sample=%d expected non-string nested map key to be rejected", seed, sample)
			}
		}
	}
}

// TestProp_Proxy_ParseNodes_FlowYAMLAndFiniteNumbers generates 10 seeds × 15
// randomized flow/block YAML node sets (150 valid + 150 non-finite float cases)
// and verifies valid compact YAML parses to JSON-safe nodes while .nan/.inf/-.inf
// are always rejected.
func TestProp_Proxy_ParseNodes_FlowYAMLAndFiniteNumbers(t *testing.T) {
	badFloats := []string{".nan", ".inf", "-.inf"}
	for seed := uint64(1); seed <= 10; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*4099+11))
		for sample := range 15 {
			nodeCount := 1 + rng.IntN(5)
			entries := make([]map[string]any, nodeCount)
			for i := range nodeCount {
				entries[i] = map[string]any{
					"name":     fmt.Sprintf("node-%d-%d-%d", seed, sample, i),
					"type":     "ss",
					"server":   fmt.Sprintf("10.0.%d.%d", rng.IntN(255), 1+rng.IntN(254)),
					"port":     1024 + rng.IntN(60000),
					"cipher":   "aes-128-gcm",
					"password": fmt.Sprintf("pw-%d", rng.IntN(100000)),
				}
			}
			compact, err := json.Marshal(map[string]any{"proxies": entries})
			if err != nil {
				t.Fatal(err)
			}
			nodes, err := parseProxyNodes(compact)
			if err != nil || len(nodes) != nodeCount {
				t.Fatalf("seed=%d sample=%d parseProxyNodes(flow) got nodes=%d want %d err=%v", seed, sample, len(nodes), nodeCount, err)
			}
			for _, n := range nodes {
				if _, err := json.Marshal(n.cfg); err != nil {
					t.Fatalf("seed=%d sample=%d json.Marshal(parsed node): %v", seed, sample, err)
				}
			}

			badVal := badFloats[rng.IntN(len(badFloats))]
			badYAML := fmt.Sprintf("proxies:\n  - name: bad-%d-%d\n    type: ss\n    server: 1.2.3.4\n    port: 443\n    extra: %s\n", seed, sample, badVal)
			if _, err := parseProxyNodes([]byte(badYAML)); err == nil {
				t.Fatalf("seed=%d sample=%d parseProxyNodes accepted non-finite YAML value %s", seed, sample, badVal)
			}
		}
	}
}

// TestProp_Proxy_FetchSubscription_NeverLeaksToken tests 10 seeds × 15
// randomized malformed subscription URLs containing secret tokens and hostnames
// (150 samples) and verifies error strings never leak either the token or host.
func TestProp_Proxy_FetchSubscription_NeverLeaksToken(t *testing.T) {
	badControls := []string{"\n", "\r", "\x00", "\x7f", " \n"}
	for seed := uint64(1); seed <= 10; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*8191+19))
		for sample := range 15 {
			host := fmt.Sprintf("sub-%d-%d.secret-provider.test", seed, sample)
			token := fmt.Sprintf("TOK_%d_%d_%x", seed, sample, rng.Uint32())
			ctrl := badControls[rng.IntN(len(badControls))]
			secretURL := fmt.Sprintf("https://%s/api/v1?token=%s%s", host, token, ctrl)

			_, err := fetchSubscriptionHTTP(context.Background(), secretURL)
			if err == nil {
				t.Fatalf("seed=%d sample=%d expected error for malformed URL", seed, sample)
			}
			if strings.Contains(err.Error(), token) || strings.Contains(err.Error(), host) {
				t.Fatalf("seed=%d sample=%d fetchSubscriptionHTTP leaked subscription URL/token: %v", seed, sample, err)
			}
		}
	}
}
