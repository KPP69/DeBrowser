package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/KPP69/DeBrowser/internal/lifecycle"
	"gopkg.in/yaml.v3"
)

const (
	proxyMaxNodes       = 2000
	nodeTestConcurrency = 8
	maxYAMLDepth        = 64
)

type parsedNode struct {
	name string
	cfg  map[string]any
}

// parseProxyNodes extracts nodes from a Clash/Mihomo YAML document.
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
	seen := make(map[string]struct{}, len(doc.Proxies))
	out := make([]parsedNode, 0, len(doc.Proxies))
	for _, raw := range doc.Proxies {
		name, _ := raw["name"].(string)
		typ, _ := raw["type"].(string)
		server, _ := raw["server"].(string)
		if strings.TrimSpace(name) == "" || strings.TrimSpace(typ) == "" || strings.TrimSpace(server) == "" {
			return nil, fmt.Errorf("配置中存在缺少名称、类型或服务器地址的节点，无法导入")
		}
		if _, dup := seen[name]; dup {
			return nil, fmt.Errorf("配置中存在同名节点「%s」，同一配置内的节点名称必须唯一", name)
		}
		norm, err := normalizeYAMLMap(raw)
		if err != nil {
			return nil, fmt.Errorf("节点「%s」包含无效配置：%w", name, err)
		}
		seen[name] = struct{}{}
		out = append(out, parsedNode{name: name, cfg: norm})
	}
	return out, nil
}

// normalizeYAMLMap validates/normalizes YAML values in place, allocating only
// when converting legacy map[any]any maps.
func normalizeYAMLMap(m map[string]any) (map[string]any, error) {
	return normalizeYAMLMapDepth(m, 0)
}

func normalizeYAMLMapDepth(m map[string]any, depth int) (map[string]any, error) {
	if depth > maxYAMLDepth {
		return nil, fmt.Errorf("YAML 嵌套深度超过上限（%d）", maxYAMLDepth)
	}
	for k, v := range m {
		nv, changed, err := normalizeYAMLValue(v, depth+1)
		if err != nil {
			return nil, err
		}
		if changed {
			m[k] = nv
		}
	}
	return m, nil
}

func normalizeYAMLValue(v any, depth int) (any, bool, error) {
	if depth > maxYAMLDepth {
		return nil, false, fmt.Errorf("YAML 嵌套深度超过上限（%d）", maxYAMLDepth)
	}
	switch x := v.(type) {
	case map[string]any:
		_, err := normalizeYAMLMapDepth(x, depth)
		return x, false, err
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			ks, ok := k.(string)
			if !ok {
				return nil, false, fmt.Errorf("嵌套映射键必须为字符串（遇到 %T）", k)
			}
			nv, _, err := normalizeYAMLValue(val, depth+1)
			if err != nil {
				return nil, false, err
			}
			out[ks] = nv
		}
		return out, true, nil
	case []any:
		for i, elem := range x {
			nv, changed, err := normalizeYAMLValue(elem, depth+1)
			if err != nil {
				return nil, false, err
			}
			if changed {
				x[i] = nv
			}
		}
		return x, false, nil
	case float64:
		if math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, false, fmt.Errorf("不支持非有限数值（NaN/Inf）")
		}
		return x, false, nil
	default:
		return v, false, nil
	}
}

// looksLikeURIList detects URI-list or Base64 subscription payloads so they can
// be rejected with a clear message instead of a generic YAML parse error.
func looksLikeURIList(data []byte) bool {
	trimmed := bytes.TrimSpace(data)
	if bytes.HasPrefix(trimmed, []byte("{")) || bytes.Contains(trimmed, []byte("proxies:")) || bytes.Contains(trimmed, []byte(`"proxies":`)) {
		return false
	}
	if bytes.Contains(trimmed, []byte("://")) {
		return true
	}
	return !bytes.ContainsAny(trimmed, "\n ") && len(trimmed) > 64
}

// ListNodes returns all imported proxy nodes across all sources without
// exposing raw node credentials or ConfigJSON.
func (s *ProxyService) ListNodes() ([]NodeView, error) {
	ctx, cancel := proxyDBCtx()
	defer cancel()
	sources, err := s.store.ListProxySources(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(sources))
	for _, src := range sources {
		names[src.ID] = src.Name
	}
	nodes, err := s.store.ListProxyNodes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]NodeView, 0, len(nodes))
	for _, n := range nodes {
		var cfg struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal([]byte(n.ConfigJSON), &cfg)
		out = append(out, NodeView{
			ID: n.ID, SourceName: names[n.SourceID],
			Name: n.Name, Type: cfg.Type,
		})
	}
	return out, nil
}

// TestNodes runs an on-demand connectivity delay test for the given node IDs
// through the running Mihomo core without mutating stored state.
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
	// Snapshot running state and delay hook under s.mu, then release before
	// running network probes so other proxy operations are not blocked.
	s.mu.Lock()
	if err := s.initCoreLocked(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	running, delay := s.coreRunningLocked(), s.delayNode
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
		}
	}
	runNodeDelayTests(nodeIDs, valid, delay, results)
	return results, nil
}

func runNodeDelayTests(nodeIDs []string, indexes []int, delay func(ctx context.Context, coreName string) (int, error), results []NodeTestResultView) {
	sem := make(chan struct{}, nodeTestConcurrency)
	var wg sync.WaitGroup
	for _, i := range indexes {
		wg.Add(1)
		idx := i
		lifecycle.SafeGo(nil, "proxy.nodeDelayTest", func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			tctx, cancel := context.WithTimeout(context.Background(), time.Duration(nodeTestTimeoutMs)*time.Millisecond+5*time.Second)
			defer cancel()
			if ms, err := delay(tctx, coreNodeName(nodeIDs[idx])); err == nil {
				results[idx].OK = true
				results[idx].DelayMs = ms
			}
		})
	}
	wg.Wait()
}
