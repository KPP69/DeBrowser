package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"sync"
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

// TestProp_Proxy_StartCoreAndInstanceDeleteInterleaving_NoGhostListener exercises
// randomized interleavings of StartCore, instance binding, and instance deletion
// (before StartCore, during the coreStarting window, after coreRunning, and with
// a canceled delete context) to verify Mihomo never retains a ghost listener.
func TestProp_Proxy_StartCoreAndInstanceDeleteInterleaving_NoGhostListener(t *testing.T) {
	for seed := uint64(1); seed <= 10; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*131071+29))
		fx := testProxyFixture(t)
		fx.addSubscriptionOK(t)
		node := fx.nodeByName(t, "NodeA")
		ctx := context.Background()

		instCount := 2 + rng.IntN(4) // 2..5 instances
		type instRec struct {
			id   string
			port int
		}
		insts := make([]instRec, instCount)
		for i := range instCount {
			inst := fx.makeInstance(t, fmt.Sprintf("inst-%d-%d", seed, i))
			b, err := fx.svc.SetBinding("op-bind", inst.ID, node.ID)
			if err != nil {
				t.Fatalf("seed=%d SetBinding %s: %v", seed, inst.ID, err)
			}
			insts[i] = instRec{id: inst.ID, port: b.ListenPort}
		}

		// Partition instances into: delete-before-start, delete-during-start, delete-after-start, keep.
		// Guarantee at least one instance is deleted during StartCore.
		var beforeDel, duringDel, afterDel, kept []instRec
		duringIdx := rng.IntN(instCount)
		for i, rec := range insts {
			if i == duringIdx {
				duringDel = append(duringDel, rec)
				continue
			}
			switch rng.IntN(4) {
			case 0:
				beforeDel = append(beforeDel, rec)
			case 1:
				duringDel = append(duringDel, rec)
			case 2:
				afterDel = append(afterDel, rec)
			default:
				kept = append(kept, rec)
			}
		}

		for _, rec := range beforeDel {
			if err := fx.store.DeleteInstance(ctx, rec.id); err != nil {
				t.Fatalf("seed=%d pre-start DeleteInstance %s: %v", seed, rec.id, err)
			}
			fx.svc.onInstanceDeleted(ctx, rec.id)
		}

		var cfgMu sync.Mutex
		var activeConfig string
		startEntered := make(chan struct{})
		releaseStart := make(chan struct{})

		fx.svc.startCoreFn = func(context.Context) error {
			data, readErr := os.ReadFile(fx.svc.configPath())
			if readErr != nil {
				return readErr
			}
			cfgMu.Lock()
			activeConfig = string(data)
			cfgMu.Unlock()
			close(startEntered)
			<-releaseStart
			return nil
		}
		fx.svc.reloadFn = func(context.Context) error {
			data, readErr := os.ReadFile(fx.svc.configPath())
			if readErr != nil {
				return readErr
			}
			cfgMu.Lock()
			activeConfig = string(data)
			cfgMu.Unlock()
			return nil
		}

		startDone := make(chan error, 1)
		go func() {
			_, startErr := fx.svc.StartCore("op-start")
			startDone <- startErr
		}()

		<-startEntered

		// Delete instances concurrently during the coreStarting window.
		// On odd seeds, inject a canceled ctx on the first deletion to verify
		// configGen still advances and StartCore heals on post-start reload.
		var delWG sync.WaitGroup
		for idx, rec := range duringDel {
			delWG.Add(1)
			go func(idx int, rec instRec) {
				defer delWG.Done()
				if err := fx.store.DeleteInstance(ctx, rec.id); err != nil {
					t.Errorf("seed=%d during-start DeleteInstance %s: %v", seed, rec.id, err)
					return
				}
				delCtx := ctx
				if seed%2 == 1 && idx == 0 {
					canceled, cancel := context.WithCancel(ctx)
					cancel()
					delCtx = canceled
				}
				fx.svc.onInstanceDeleted(delCtx, rec.id)
			}(idx, rec)
		}
		delWG.Wait()
		close(releaseStart)

		if err := <-startDone; err != nil {
			t.Fatalf("seed=%d StartCore: %v", seed, err)
		}

		for _, rec := range afterDel {
			if err := fx.store.DeleteInstance(ctx, rec.id); err != nil {
				t.Fatalf("seed=%d post-start DeleteInstance %s: %v", seed, rec.id, err)
			}
			fx.svc.onInstanceDeleted(ctx, rec.id)
		}

		cfgMu.Lock()
		finalLoaded := activeConfig
		cfgMu.Unlock()
		diskBytes, err := os.ReadFile(fx.svc.configPath())
		if err != nil {
			t.Fatalf("seed=%d read config.yaml: %v", seed, err)
		}
		finalDisk := string(diskBytes)

		deleted := append(append(beforeDel, duringDel...), afterDel...)
		for _, rec := range deleted {
			needle := fmt.Sprintf("port: %d", rec.port)
			if strings.Contains(finalLoaded, needle) {
				t.Fatalf("seed=%d ghost listener %q still active in loaded core config:\n%s", seed, needle, finalLoaded)
			}
			if strings.Contains(finalDisk, needle) {
				t.Fatalf("seed=%d ghost listener %q still present in disk config.yaml:\n%s", seed, needle, finalDisk)
			}
		}
		for _, rec := range kept {
			needle := fmt.Sprintf("port: %d", rec.port)
			if !strings.Contains(finalLoaded, needle) {
				t.Fatalf("seed=%d surviving listener %q missing from loaded core config:\n%s", seed, needle, finalLoaded)
			}
			if !strings.Contains(finalDisk, needle) {
				t.Fatalf("seed=%d surviving listener %q missing from disk config.yaml:\n%s", seed, needle, finalDisk)
			}
		}
	}
}
