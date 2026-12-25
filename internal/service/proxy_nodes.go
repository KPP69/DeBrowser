package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KPP69/DeBrowser/internal/lifecycle"
	"gopkg.in/yaml.v3"
)

const (
	proxyMaxNodes        = 2000
	nodeTestConcurrency  = 8
	nodeTestBatchTimeout = 60 * time.Second
	maxYAMLDepth         = 64
	maxYAMLASTNodes      = 100_000
)

type parsedNode struct {
	name string
	cfg  map[string]any
}

// dangerousProxyFields are hard-rejected anywhere on a proxy node definition:
// they allow local file exfiltration (certificate/private-key/ca), routing
// bypasses (dialer-proxy/interface-name/routing-mark), or TLS verification disable.
var dangerousProxyFields = map[string]bool{
	"certificate":      true,
	"private-key":      true,
	"ca":               true,
	"ca-str":           true,
	"dialer-proxy":     true,
	"interface-name":   true,
	"routing-mark":     true,
	"underlying-proxy": true,
}

// commonAllowedProxyFields are safe fields allowed across supported proxy protocols.
var commonAllowedProxyFields = map[string]bool{
	"name":               true,
	"type":               true,
	"server":             true,
	"port":               true,
	"udp":                true,
	"tls":                true,
	"sni":                true,
	"servername":         true,
	"alpn":               true,
	"network":            true,
	"ws-opts":            true,
	"grpc-opts":          true,
	"h2-opts":            true,
	"http-opts":          true,
	"client-fingerprint": true,
	"fingerprint":        true,
	"skip-cert-verify":   true, // only false allowed; true is rejected explicitly
}

// protocolAllowedFields enumerates the strict per-protocol field allowlist.
// Protocols absent from this map (e.g. direct, reject, ssh, wireguard) are rejected.
var protocolAllowedFields = map[string]map[string]bool{
	"ss": {
		"cipher": true, "password": true, "plugin": true, "plugin-opts": true, "udp-over-tcp": true,
	},
	"ssr": {
		"cipher": true, "password": true, "protocol": true, "protocol-param": true, "obfs": true, "obfs-param": true,
	},
	"vmess": {
		"uuid": true, "alterId": true, "alterid": true, "cipher": true,
		"packet-encoding": true, "global-padding": true, "authenticated-length": true, "xudp": true,
	},
	"vless": {
		"uuid": true, "flow": true, "packet-encoding": true, "xudp": true, "reality-opts": true, "encryption": true,
	},
	"trojan": {
		"password": true, "reality-opts": true, "ss-opts": true,
	},
	"hysteria2": {
		"password": true, "ports": true, "up": true, "down": true, "obfs": true, "obfs-password": true,
	},
	"tuic": {
		"uuid": true, "password": true, "token": true, "congestion-controller": true,
		"udp-relay-mode": true, "reduce-rtt": true, "disable-sni": true, "request-timeout": true, "max-open-streams": true,
	},
	"socks5": {
		"username": true, "password": true,
	},
	"http": {
		"username": true, "password": true, "headers": true,
	},
	"anytls": {
		"password": true, "idle-session-check-interval": true, "idle-session-timeout": true, "min-idle-session": true,
	},
}

// parseProxyNodes safely parses a Clash/Mihomo YAML document via yaml.Node AST
// FIRST (rejecting YAML aliases/anchors, excessive depth, and node-count bombs
// before decoding), then enforces strict protocol & per-protocol field allowlists.
func parseProxyNodes(data []byte) ([]parsedNode, error) {
	if looksLikeURIList(data) {
		return nil, fmt.Errorf("该内容是 URI/Base64 格式的订阅，DeBrowser 仅支持 Clash/Mihomo 的 YAML 配置格式")
	}
	var root yaml.Node
	if err := yaml.Unmarshal(data, &root); err != nil {
		return nil, fmt.Errorf("配置文件不是有效的 YAML：%w", err)
	}
	budget := maxYAMLASTNodes
	if err := validateYAMLAST(&root, 0, &budget); err != nil {
		return nil, err
	}
	proxiesNode := findProxiesSeq(&root)
	if proxiesNode == nil || len(proxiesNode.Content) == 0 {
		return nil, fmt.Errorf("配置中没有找到代理节点（proxies 列表为空或不存在）")
	}
	if len(proxiesNode.Content) > proxyMaxNodes {
		return nil, fmt.Errorf("配置中的节点数量超过上限（%d）", proxyMaxNodes)
	}

	seen := make(map[string]struct{}, len(proxiesNode.Content))
	out := make([]parsedNode, 0, len(proxiesNode.Content))
	for _, item := range proxiesNode.Content {
		if item.Kind != yaml.MappingNode {
			return nil, fmt.Errorf("配置中存在非对象格式的节点条目，无法导入")
		}
		var raw map[string]any
		if err := item.Decode(&raw); err != nil {
			return nil, fmt.Errorf("解析节点失败：%w", err)
		}
		node, err := validateAndFilterProxyNode(raw)
		if err != nil {
			return nil, err
		}
		if _, dup := seen[node.name]; dup {
			return nil, fmt.Errorf("配置中存在同名节点「%s」，同一配置内的节点名称必须唯一", node.name)
		}
		seen[node.name] = struct{}{}
		out = append(out, node)
	}
	return out, nil
}

// validateYAMLAST walks the raw yaml.Node tree before decoding to block
// billion-laughs alias expansion, excessive nesting depth, AST node floods,
// non-string mapping keys, and non-finite float literals (.nan/.inf).
func validateYAMLAST(n *yaml.Node, depth int, budget *int) error {
	if n == nil {
		return nil
	}
	*budget--
	if *budget < 0 {
		return fmt.Errorf("配置文件过于复杂（YAML 节点数超过上限）")
	}
	if n.Kind == yaml.AliasNode {
		return fmt.Errorf("配置文件包含不支持的 YAML 别名引用，已拒绝导入")
	}
	if n.Kind == yaml.MappingNode || n.Kind == yaml.SequenceNode {
		if depth > maxYAMLDepth {
			return fmt.Errorf("YAML 嵌套深度超过上限（%d）", maxYAMLDepth)
		}
	}
	switch n.Kind {
	case yaml.DocumentNode:
		for _, child := range n.Content {
			if err := validateYAMLAST(child, depth, budget); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			v := n.Content[i+1]
			if k.Kind == yaml.AliasNode {
				return fmt.Errorf("配置文件包含不支持的 YAML 别名引用，已拒绝导入")
			}
			if k.Kind != yaml.ScalarNode || (k.Tag != "!!str" && k.Tag != "") {
				return fmt.Errorf("嵌套映射键必须为字符串")
			}
			if err := validateYAMLAST(v, depth+1, budget); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for _, child := range n.Content {
			if err := validateYAMLAST(child, depth+1, budget); err != nil {
				return err
			}
		}
	case yaml.ScalarNode:
		if n.Tag == "!!float" {
			f, err := strconv.ParseFloat(strings.TrimPrefix(n.Value, "+"), 64)
			if err == nil && (math.IsNaN(f) || math.IsInf(f, 0)) {
				return fmt.Errorf("不支持非有限数值（NaN/Inf）")
			}
			lower := strings.ToLower(strings.TrimSpace(n.Value))
			if lower == ".nan" || lower == ".inf" || lower == "+.inf" || lower == "-.inf" {
				return fmt.Errorf("不支持非有限数值（NaN/Inf）")
			}
		}
	}
	return nil
}

func findProxiesSeq(root *yaml.Node) *yaml.Node {
	doc := root
	if doc.Kind == yaml.DocumentNode && len(doc.Content) > 0 {
		doc = doc.Content[0]
	}
	if doc.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(doc.Content); i += 2 {
		if doc.Content[i].Kind == yaml.ScalarNode && doc.Content[i].Value == "proxies" {
			if doc.Content[i+1].Kind == yaml.SequenceNode {
				return doc.Content[i+1]
			}
			return nil
		}
	}
	return nil
}

func extractPort(v any) (int, bool) {
	switch p := v.(type) {
	case int:
		return p, p >= 1 && p <= 65535
	case int64:
		return int(p), p >= 1 && p <= 65535
	case uint64:
		return int(p), p >= 1 && p <= 65535
	case float64:
		if math.IsNaN(p) || math.IsInf(p, 0) || math.Trunc(p) != p {
			return 0, false
		}
		ip := int(p)
		return ip, ip >= 1 && ip <= 65535
	case string:
		ip, err := strconv.Atoi(strings.TrimSpace(p))
		return ip, err == nil && ip >= 1 && ip <= 65535
	default:
		return 0, false
	}
}

func isBlockedProxyServer(server string, port int) error {
	host := strings.TrimSpace(server)
	if host == "" || strings.ContainsAny(host, " \t\r\n/\\@") {
		return fmt.Errorf("服务器地址格式无效")
	}
	host = strings.TrimPrefix(strings.TrimSuffix(host, "]"), "[")
	lower := strings.ToLower(host)
	// Reject targeting Mihomo's own control API port on localhost/loopback/unspecified hosts.
	if port == proxyControllerPort && lower == "localhost" {
		return fmt.Errorf("拒绝将代理节点指向本地控制端口 %d", proxyControllerPort)
	}
	if ip := net.ParseIP(host); ip != nil {
		if addr, ok := netip.AddrFromSlice(ip); ok {
			addr = addr.Unmap()
			// Block cloud IMDS and link-local addresses unconditionally.
			if addr.IsLinkLocalUnicast() || addr.IsLinkLocalMulticast() ||
				addr == netip.MustParseAddr("100.100.100.200") ||
				addr == netip.MustParseAddr("fd00:ec2::254") {
				return fmt.Errorf("拒绝将代理节点指向链路本地或云元数据地址")
			}
			if port == proxyControllerPort && (addr.IsLoopback() || addr.IsUnspecified()) {
				return fmt.Errorf("拒绝将代理节点指向本地控制端口 %d", proxyControllerPort)
			}
		}
	}
	return nil
}

func validateAndFilterProxyNode(raw map[string]any) (parsedNode, error) {
	name, _ := raw["name"].(string)
	typ, _ := raw["type"].(string)
	server, _ := raw["server"].(string)
	if strings.TrimSpace(name) == "" || strings.TrimSpace(typ) == "" || strings.TrimSpace(server) == "" {
		return parsedNode{}, fmt.Errorf("配置中存在缺少名称、类型或服务器地址的节点，无法导入")
	}
	protoKey := strings.ToLower(strings.TrimSpace(typ))
	protoAllow, ok := protocolAllowedFields[protoKey]
	if !ok {
		return parsedNode{}, fmt.Errorf("节点「%s」使用了不支持或受限的代理协议「%s」", name, typ)
	}
	port, portOK := extractPort(raw["port"])
	if !portOK {
		return parsedNode{}, fmt.Errorf("节点「%s」缺少有效端口号（1-65535）", name)
	}
	if err := isBlockedProxyServer(server, port); err != nil {
		return parsedNode{}, fmt.Errorf("节点「%s」%w", name, err)
	}

	norm, err := normalizeYAMLMap(raw)
	if err != nil {
		return parsedNode{}, fmt.Errorf("节点「%s」包含无效配置：%w", name, err)
	}

	filtered := make(map[string]any, len(norm))
	for k, v := range norm {
		lk := strings.ToLower(strings.TrimSpace(k))
		if dangerousProxyFields[lk] {
			return parsedNode{}, fmt.Errorf("节点「%s」包含不安全配置项「%s」，已拒绝导入", name, k)
		}
		if lk == "skip-cert-verify" {
			if b, isBool := v.(bool); isBool && b {
				return parsedNode{}, fmt.Errorf("节点「%s」启用了不安全的 skip-cert-verify，已拒绝导入", name)
			}
			continue
		}
		if commonAllowedProxyFields[k] || commonAllowedProxyFields[lk] || protoAllow[k] || protoAllow[lk] {
			filtered[k] = v
		}
	}
	filtered["name"] = name
	filtered["type"] = protoKey
	filtered["server"] = strings.TrimSpace(server)
	filtered["port"] = port
	return parsedNode{name: name, cfg: filtered}, nil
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
	if len(nodeIDs) > proxyMaxNodes {
		return nil, fmt.Errorf("单次测速节点数量超过上限（%d）", proxyMaxNodes)
	}
	results := make([]NodeTestResultView, len(nodeIDs))
	for i, id := range nodeIDs {
		results[i].NodeID = id
	}
	if len(nodeIDs) == 0 {
		return results, nil
	}

	s.mu.Lock()
	if err := s.initCoreLocked(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	state, mgr, cl, delay, hasStartHook := s.state, s.manager, s.httpClient, s.delayNode, s.startCoreFn != nil
	s.mu.Unlock()

	if state != coreRunning || !s.probeCoreHealthy(mgr, cl, hasStartHook) {
		return nil, fmt.Errorf("代理核心未启动，无法测速。请先启动代理核心")
	}

	ctx, cancel := proxyDBCtx()
	allNodes, err := s.store.ListProxyNodes(ctx)
	cancel()
	if err != nil {
		return nil, err
	}
	existing := make(map[string]bool, len(allNodes))
	for _, n := range allNodes {
		existing[n.ID] = true
	}

	// Deduplicate valid node IDs upfront so each node is tested at most once.
	positions := make(map[string][]int, len(nodeIDs))
	unique := make([]string, 0, len(nodeIDs))
	for i, id := range nodeIDs {
		if !existing[id] {
			continue
		}
		if _, seen := positions[id]; !seen {
			unique = append(unique, id)
		}
		positions[id] = append(positions[id], i)
	}
	if len(unique) == 0 {
		return results, nil
	}

	batchCtx, batchCancel := context.WithTimeout(s.shutdownCtx, nodeTestBatchTimeout)
	defer batchCancel()

	s.bgWG.Add(1)
	defer s.bgWG.Done()
	runNodeDelayWorkerPool(batchCtx, unique, positions, delay, results)
	return results, nil
}

func runNodeDelayTests(nodeIDs []string, indexes []int, delay func(ctx context.Context, coreName string) (int, error), results []NodeTestResultView) {
	positions := make(map[string][]int, len(indexes))
	unique := make([]string, 0, len(indexes))
	for _, idx := range indexes {
		id := nodeIDs[idx]
		if _, seen := positions[id]; !seen {
			unique = append(unique, id)
		}
		positions[id] = append(positions[id], idx)
	}
	if len(unique) == 0 {
		return
	}
	runNodeDelayWorkerPool(context.Background(), unique, positions, delay, results)
}

// runNodeDelayWorkerPool bounds goroutines to min(nodeTestConcurrency, len(unique))
// fixed workers pulling from a channel (<= 8 goroutines regardless of input size),
// respecting batchCtx cancellation and shutdown.
func runNodeDelayWorkerPool(
	batchCtx context.Context,
	unique []string,
	positions map[string][]int,
	delay func(ctx context.Context, coreName string) (int, error),
	results []NodeTestResultView,
) {
	workers := min(nodeTestConcurrency, len(unique))
	jobs := make(chan string, len(unique))
	for _, id := range unique {
		jobs <- id
	}
	close(jobs)

	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		lifecycle.SafeGo(nil, "proxy.nodeDelayWorker", func() {
			defer wg.Done()
			for id := range jobs {
				if batchCtx.Err() != nil {
					return
				}
				tctx, cancel := context.WithTimeout(batchCtx, time.Duration(nodeTestTimeoutMs)*time.Millisecond+5*time.Second)
				ms, err := delay(tctx, coreNodeName(id))
				cancel()
				if err == nil {
					for _, idx := range positions[id] {
						results[idx].OK = true
						results[idx].DelayMs = ms
					}
				}
			}
		})
	}
	wg.Wait()
}
