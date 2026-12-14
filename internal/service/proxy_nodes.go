package service

// Proxy node parsing, listing and connectivity testing.

import (
	"context"
	"encoding/json"
	"fmt"
	"gopkg.in/yaml.v3"
	"math"
	"strings"
	"sync"
	"time"
)

const (
	proxyMaxNodes       = 2000
	nodeTestConcurrency = 8
)

type parsedNode struct {
	name string
	cfg  map[string]any
}

// parseProxyNodes extracts the node list from a Clash/Mihomo
// YAML document (a full configuration or a proxies-only file —
// both carry the nodes under the same top-level `proxies:`).
// URI-list / Base64 subscription formats are rejected with a
// specific message: the core cannot use them either.
func parseProxyNodes(data []byte) ([]parsedNode, error) {
	if looksLikeURIList(data) {
		return nil, fmt.Errorf("该内容是 URI/Base64 格式的订阅，DeBrowser 仅支持 Clash/Mihomo 的 YAML 配置格式")
	}
	var doc struct {
		Proxies []map[string]any `yaml:"proxies"`
	}
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("配置文件不是有效的 YAML：%w", err)
	}
	if len(doc.Proxies) == 0 {
		return nil, fmt.Errorf("配置中没有找到代理节点（proxies 列表为空或不存在）")
	}
	if len(doc.Proxies) > proxyMaxNodes {
		return nil, fmt.Errorf("配置中的节点数量超过上限（%d）", proxyMaxNodes)
	}
	seen := map[string]bool{}
	out := make([]parsedNode, 0, len(doc.Proxies))
	for _, raw := range doc.Proxies {
		name, _ := raw["name"].(string)
		typ, _ := raw["type"].(string)
		if strings.TrimSpace(name) == "" || strings.TrimSpace(typ) == "" {
			return nil, fmt.Errorf("配置中存在缺少名称或类型的节点，无法导入")
		}
		if seen[name] {
			return nil, fmt.Errorf("配置中存在同名节点「%s」，同一配置内的节点名称必须唯一", name)
		}
		norm, err := normalizeYAMLMap(raw)
		if err != nil {
			return nil, fmt.Errorf("节点「%s」包含无效配置：%w", name, err)
		}
		seen[name] = true
		out = append(out, parsedNode{name: name, cfg: norm})
	}
	return out, nil
}

func normalizeYAMLMap(m map[string]any) (map[string]any, error) {
	out := make(map[string]any, len(m))
	for k, v := range m {
		nv, err := normalizeYAMLValue(v)
		if err != nil {
			return nil, err
		}
		out[k] = nv
	}
	return out, nil
}

func normalizeYAMLValue(v any) (any, error) {
	switch x := v.(type) {
	case map[string]any:
		return normalizeYAMLMap(x)
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			ks, ok := k.(string)
			if !ok {
				return nil, fmt.Errorf("嵌套映射键必须为字符串（遇到 %T）", k)
			}
			nv, err := normalizeYAMLValue(val)
			if err != nil {
				return nil, err
			}
			out[ks] = nv
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, elem := range x {
			nv, err := normalizeYAMLValue(elem)
			if err != nil {
				return nil, err
			}
			out[i] = nv
		}
		return out, nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, fmt.Errorf("不支持非有限数值（NaN/Inf）")
		}
		return x, nil
	default:
		return v, nil
	}
}

func looksLikeURIList(data []byte) bool {
	text := strings.TrimSpace(string(data))
	if strings.HasPrefix(text, "{") || strings.Contains(text, "proxies:") || strings.Contains(text, `"proxies":`) {
		return false
	}
	if strings.Contains(text, "://") {
		return true
	}
	// Base64 blobs decode to URI lists; a YAML document never
	// consists of one long unbroken token.
	if !strings.ContainsAny(text, "\n ") && len(text) > 64 {
		return true
	}
	return false
}

// ListNodes returns every imported node across all sources.
func (s *ProxyService) ListNodes() ([]NodeView, error) {
	ctx, cancel := proxyDBCtx()
	defer cancel()
	sources, err := s.store.ListProxySources(ctx)
	if err != nil {
		return nil, err
	}
	names := map[string]string{}
	for _, src := range sources {
		names[src.ID] = src.Name
	}
	nodes, err := s.store.ListProxyNodes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]NodeView, 0, len(nodes))
	for _, n := range nodes {
		var cfg map[string]any
		_ = json.Unmarshal([]byte(n.ConfigJSON), &cfg)
		typ, _ := cfg["type"].(string)
		out = append(out, NodeView{
			ID: n.ID, SourceID: n.SourceID, SourceName: names[n.SourceID],
			Name: n.Name, Type: typ,
		})
	}
	return out, nil
}

// ListBindings returns every instance binding with display
// names resolved. This is the single binding read both pages
// use.
// TestNodes runs a one-off connectivity test for the given
// nodes through the running core, using the core's native
// per-proxy delay measurement against one fixed target. It
// only answers when the user clicks 测速 — nothing runs in
// the background — and it changes no data: results go back
// to the caller for display only.
func (s *ProxyService) TestNodes(operationID string, nodeIDs []string) ([]NodeTestResultView, error) {
	op := beginOp(s.Auditor, operationID, "代理", "proxy.node_test", "proxy_node", "")
	results, err := s.testNodes(nodeIDs)
	finishOp(op, err)
	return results, err
}

func (s *ProxyService) testNodes(nodeIDs []string) ([]NodeTestResultView, error) {
	results := make([]NodeTestResultView, len(nodeIDs))
	for i, id := range nodeIDs {
		results[i].NodeID = id
	}
	if len(nodeIDs) == 0 {
		return results, nil
	}
	// Snapshot what the tests need, then release the lock:
	// a full run can take seconds and must not stall other
	// proxy operations behind it.
	s.mu.Lock()
	if err := s.initCoreLocked(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	running := s.coreRunningLocked()
	delay := s.delayNode
	s.mu.Unlock()
	if !running {
		return nil, fmt.Errorf("代理核心未启动，无法测速。请先启动代理核心")
	}
	ctx, cancel := proxyDBCtx()
	defer cancel()
	allNodes, err := s.store.ListProxyNodes(ctx)
	if err != nil {
		return nil, err
	}
	existing := make(map[string]bool, len(allNodes))
	for _, n := range allNodes {
		existing[n.ID] = true
	}
	valid := make([]int, 0, len(nodeIDs))
	for i, id := range nodeIDs {
		if existing[id] {
			valid = append(valid, i)
		} // unknown node: result stays not-OK
	}
	runNodeDelayTests(nodeIDs, valid, delay, results)
	return results, nil
}

// runNodeDelayTests measures the delay of the nodes at the
// given result indexes with bounded parallelism and fills
// their results in place.
func runNodeDelayTests(nodeIDs []string, indexes []int, delay func(ctx context.Context, coreName string) (int, error), results []NodeTestResultView) {
	sem := make(chan struct{}, nodeTestConcurrency)
	var wg sync.WaitGroup
	for _, i := range indexes {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			tctx, cancel := context.WithTimeout(context.Background(), time.Duration(nodeTestTimeoutMs)*time.Millisecond+5*time.Second)
			defer cancel()
			ms, err := delay(tctx, coreNodeName(nodeIDs[i]))
			if err == nil {
				results[i].OK = true
				results[i].DelayMs = ms
			}
		}(i)
	}
	wg.Wait()
}
