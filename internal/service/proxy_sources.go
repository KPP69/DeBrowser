package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/store"
)

const proxyMaxSourceBytes = 32 << 20

func readBoundedSourceFile(path string, maxBytes int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("读取文件失败：%w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, fmt.Errorf("拒绝读取符号链接文件")
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("只能导入普通配置文件")
	}
	if info.Size() > maxBytes {
		return nil, fmt.Errorf("选择的文件过大（上限 %d MB）", maxBytes>>20)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("读取文件失败：%w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("读取文件失败：%w", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("只能导入普通配置文件")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("读取文件失败：%w", err)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("选择的文件为空")
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("选择的文件过大（上限 %d MB）", maxBytes>>20)
	}
	return data, nil
}

func (s *ProxyService) insertSourceLocked(ctx context.Context, src model.ProxySource, nodes []parsedNode) error {
	return s.store.WithTx(ctx, func(tx *store.Store) error {
		if err := tx.CreateProxySource(ctx, src); err != nil {
			return err
		}
		for _, n := range nodes {
			id, err := store.NewID()
			if err != nil {
				return err
			}
			cfgJSON, err := json.Marshal(n.cfg)
			if err != nil {
				return err
			}
			if err := tx.CreateProxyNode(ctx, model.ProxyNode{
				ID: id, SourceID: src.ID, Name: n.name, ConfigJSON: string(cfgJSON),
			}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *ProxyService) warnLog(msg string, args ...any) {
	if s.log != nil {
		s.log.Warn(msg, args...)
	}
}

func (s *ProxyService) pickAndParseSourceFile(parseErrPrefix string) ([]byte, []parsedNode, error) {
	if s.SourceFilePicker == nil {
		return nil, nil, fmt.Errorf("文件选择不可用")
	}
	path, err := s.SourceFilePicker()
	if err != nil {
		return nil, nil, fmt.Errorf("选择文件失败：%w", err)
	}
	if path == "" {
		return nil, nil, fmt.Errorf("未选择文件")
	}
	data, err := readBoundedSourceFile(path, proxyMaxSourceBytes)
	if err != nil {
		return nil, nil, err
	}
	nodes, err := parseProxyNodes(data)
	if err != nil {
		return nil, nil, fmt.Errorf("%s：%w", parseErrPrefix, err)
	}
	return data, nodes, nil
}

// AddSubscriptionSource fetches and parses a Clash/Mihomo YAML subscription
// before writing to SQLite, so failed fetches or parses leave no partial rows.
// Fetch errors are URL-redacted before returning to callers or logs.
func (s *ProxyService) AddSubscriptionSource(operationID, name, rawURL string) (SourceView, error) {
	op := beginOp(s.Auditor, operationID, "代理", "proxy.source_add_subscription", "proxy_source", "")
	view, err := s.addSubscriptionSource(name, rawURL)
	finishOp(op, err)
	return view, err
}

func (s *ProxyService) addSubscriptionSource(name, rawURL string) (SourceView, error) {
	name, rawURL = strings.TrimSpace(name), strings.TrimSpace(rawURL)
	if name == "" {
		return SourceView{}, fmt.Errorf("请填写配置名称")
	}
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return SourceView{}, fmt.Errorf("订阅地址无效，请填写完整的 http/https 地址")
	}
	dctx, dcancel := context.WithTimeout(context.Background(), 45*time.Second)
	data, err := s.fetchSubscription(dctx, rawURL)
	dcancel()
	if err != nil {
		return SourceView{}, fmt.Errorf("下载订阅失败：%w", err)
	}
	nodes, err := parseProxyNodes(data)
	if err != nil {
		return SourceView{}, fmt.Errorf("解析订阅失败：%w", err)
	}
	id, err := store.NewID()
	if err != nil {
		return SourceView{}, err
	}
	src := model.ProxySource{ID: id, Name: name, Kind: model.ProxySourceKindSubscription, SubscriptionURL: rawURL}
	ctx, cancel := proxyDBCtx()
	defer cancel()
	s.mu.Lock()
	if err := s.insertSourceLocked(ctx, src, nodes); err != nil {
		s.mu.Unlock()
		return SourceView{}, err
	}
	err = s.reloadLocked(ctx)
	s.mu.Unlock()
	s.notifyStateChange()
	if err != nil {
		return SourceView{}, err
	}
	return SourceView{ID: id, Name: name, Kind: src.Kind, NodeCount: len(nodes)}, nil
}

// AddFileSource imports a local Clash/Mihomo YAML file chosen via
// SourceFilePicker, storing a private copy and removing it if DB insert fails.
func (s *ProxyService) AddFileSource(operationID, name string) (SourceView, error) {
	op := beginOp(s.Auditor, operationID, "代理", "proxy.source_add_file", "proxy_source", "")
	view, err := s.addFileSource(name)
	finishOp(op, err)
	return view, err
}

func (s *ProxyService) addFileSource(name string) (SourceView, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return SourceView{}, fmt.Errorf("请填写配置名称")
	}
	data, nodes, err := s.pickAndParseSourceFile("解析配置文件失败")
	if err != nil {
		return SourceView{}, err
	}
	id, err := store.NewID()
	if err != nil {
		return SourceView{}, err
	}
	ctx, cancel := proxyDBCtx()
	defer cancel()
	changed := false
	defer func() {
		if changed {
			s.notifyStateChange()
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.sourcesDir(), 0o750); err != nil {
		return SourceView{}, err
	}
	fileName := id + ".yaml"
	filePath := filepath.Join(s.sourcesDir(), fileName)
	if err := writeFileAtomic(filePath, data, 0o600); err != nil {
		return SourceView{}, fmt.Errorf("保存配置文件副本失败：%w", err)
	}
	src := model.ProxySource{ID: id, Name: name, Kind: model.ProxySourceKindFile, FileName: fileName}
	if err := s.insertSourceLocked(ctx, src, nodes); err != nil {
		_ = os.Remove(filePath)
		return SourceView{}, err
	}
	changed = true
	if err := s.reloadLocked(ctx); err != nil {
		return SourceView{}, err
	}
	return SourceView{ID: id, Name: name, Kind: src.Kind, NodeCount: len(nodes)}, nil
}

// RefreshSource re-downloads a subscription source and reconciles its nodes.
// Failed fetches or parses preserve existing nodes and bindings untouched.
func (s *ProxyService) RefreshSource(operationID, id string) (SourceView, error) {
	op := beginOp(s.Auditor, operationID, "代理", "proxy.source_refresh", "proxy_source", id)
	view, err := s.refreshSource(id)
	finishOp(op, err)
	return view, err
}

// ReimportFileSource lets the user pick a replacement YAML file for a local
// file source; cancelling or picking an invalid file leaves existing nodes intact.
func (s *ProxyService) ReimportFileSource(operationID, id string) (SourceView, error) {
	op := beginOp(s.Auditor, operationID, "代理", "proxy.source_reimport", "proxy_source", id)
	view, err := s.reimportFileSource(id)
	finishOp(op, err)
	return view, err
}

func (s *ProxyService) commitReplacedNodes(src model.ProxySource, nodes []parsedNode, afterReplace func()) (SourceView, error) {
	ctx, cancel := proxyDBCtx()
	defer cancel()
	changed := false
	defer func() {
		if changed {
			s.notifyStateChange()
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.replaceNodesLocked(ctx, src.ID, nodes); err != nil {
		return SourceView{}, err
	}
	changed = true
	if afterReplace != nil {
		afterReplace()
	}
	if err := s.reloadLocked(ctx); err != nil {
		return SourceView{}, err
	}
	return SourceView{ID: src.ID, Name: src.Name, Kind: src.Kind, NodeCount: len(nodes)}, nil
}

func (s *ProxyService) reimportFileSource(id string) (SourceView, error) {
	readCtx, readCancel := proxyDBCtx()
	src, err := s.store.GetProxySource(readCtx, id)
	readCancel()
	if err != nil {
		return SourceView{}, fmt.Errorf("配置不存在")
	}
	if src.Kind != model.ProxySourceKindFile {
		return SourceView{}, fmt.Errorf("订阅请使用「更新」在线刷新")
	}
	data, nodes, err := s.pickAndParseSourceFile("解析配置文件失败（已保留原有节点）")
	if err != nil {
		return SourceView{}, err
	}
	// DB is the runtime source of truth; refreshing the stored file copy is
	// best-effort and logged rather than failing the already-committed update.
	return s.commitReplacedNodes(src, nodes, func() {
		if isSafeSourceFileName(src.FileName) {
			if err := os.MkdirAll(s.sourcesDir(), 0o750); err == nil {
				if err := writeFileAtomic(filepath.Join(s.sourcesDir(), src.FileName), data, 0o600); err != nil {
					s.warnLog("proxy: refresh source file copy", "source", id, "error", err)
				}
			}
		}
	})
}

func (s *ProxyService) refreshSource(id string) (SourceView, error) {
	readCtx, readCancel := proxyDBCtx()
	src, err := s.store.GetProxySource(readCtx, id)
	readCancel()
	if err != nil {
		return SourceView{}, fmt.Errorf("配置不存在")
	}
	if src.Kind != model.ProxySourceKindSubscription {
		return SourceView{}, fmt.Errorf("本地配置文件请使用「更新」重新选择文件")
	}
	if src.SubscriptionURL == "" {
		return SourceView{}, fmt.Errorf("订阅地址缺失，无法刷新")
	}
	dctx, dcancel := context.WithTimeout(context.Background(), 45*time.Second)
	data, err := s.fetchSubscription(dctx, src.SubscriptionURL)
	dcancel()
	if err != nil {
		return SourceView{}, fmt.Errorf("下载订阅失败（已保留原有节点）：%w", err)
	}
	nodes, err := parseProxyNodes(data)
	if err != nil {
		return SourceView{}, fmt.Errorf("解析订阅失败（已保留原有节点）：%w", err)
	}
	return s.commitReplacedNodes(src, nodes, nil)
}

// replaceNodesLocked reconciles one source's nodes in a single transaction
// under s.mu. Matching by name preserves existing node IDs (and thus instance
// bindings); removed nodes are deleted and their bindings cascade away.
func (s *ProxyService) replaceNodesLocked(ctx context.Context, sourceID string, nodes []parsedNode) error {
	return s.store.WithTx(ctx, func(tx *store.Store) error {
		existing, err := tx.ListProxyNodesOfSource(ctx, sourceID)
		if err != nil {
			return err
		}
		byName := make(map[string]model.ProxyNode, len(existing))
		for _, n := range existing {
			byName[n.Name] = n
		}
		kept := make(map[string]bool, len(nodes))
		for _, n := range nodes {
			cfgJSON, err := json.Marshal(n.cfg)
			if err != nil {
				return err
			}
			config := string(cfgJSON)
			if old, ok := byName[n.name]; ok {
				kept[old.ID] = true
				if old.ConfigJSON != config {
					if err := tx.UpdateProxyNodeConfig(ctx, old.ID, config); err != nil {
						return err
					}
				}
				continue
			}
			nid, err := store.NewID()
			if err != nil {
				return err
			}
			if err := tx.CreateProxyNode(ctx, model.ProxyNode{
				ID: nid, SourceID: sourceID, Name: n.name, ConfigJSON: config,
			}); err != nil {
				return err
			}
		}
		for _, old := range existing {
			if !kept[old.ID] {
				if err := tx.DeleteProxyNode(ctx, old.ID); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// DeleteSource deletes a proxy source, its nodes, and cascaded bindings.
// Post-commit file copy cleanup failures are logged; core reload failures are
// returned honestly so the UI knows a core restart is needed.
func (s *ProxyService) DeleteSource(operationID, id string) error {
	op := beginOp(s.Auditor, operationID, "代理", "proxy.source_delete", "proxy_source", id)
	err := s.deleteSource(id)
	finishOp(op, err)
	return err
}

func (s *ProxyService) deleteSource(id string) error {
	ctx, cancel := proxyDBCtx()
	defer cancel()
	src, err := s.store.GetProxySource(ctx, id)
	if err != nil {
		return fmt.Errorf("配置不存在")
	}
	deleted := false
	defer func() {
		if deleted {
			s.notifyStateChange()
		}
	}()
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.store.DeleteProxySource(ctx, id); err != nil {
		return err
	}
	deleted = true
	if src.Kind == model.ProxySourceKindFile && isSafeSourceFileName(src.FileName) {
		if err := os.Remove(filepath.Join(s.sourcesDir(), src.FileName)); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.warnLog("proxy: source file copy cleanup failed after deletion", "source", id, "error", err)
		}
	}
	if err := s.reloadLocked(ctx); err != nil {
		s.warnLog("proxy: core reload after source deletion failed", "source", id, "error", err)
		return err
	}
	return nil
}

// ListSources returns all imported proxy sources with their node counts.
func (s *ProxyService) ListSources() ([]SourceView, error) {
	ctx, cancel := proxyDBCtx()
	defer cancel()
	sources, err := s.store.ListProxySources(ctx)
	if err != nil {
		return nil, err
	}
	nodes, err := s.store.ListProxyNodes(ctx)
	if err != nil {
		return nil, err
	}
	counts := map[string]int{}
	for _, n := range nodes {
		counts[n.SourceID]++
	}
	out := make([]SourceView, 0, len(sources))
	for _, src := range sources {
		out = append(out, SourceView{
			ID: src.ID, Name: src.Name, Kind: src.Kind,
			NodeCount: counts[src.ID], CreatedAt: src.CreatedAt,
		})
	}
	return out, nil
}

var windowsReservedDeviceNames = map[string]struct{}{
	"CON": {}, "CONIN$": {}, "CONOUT$": {}, "PRN": {}, "AUX": {}, "NUL": {},
	"COM1": {}, "COM2": {}, "COM3": {}, "COM4": {}, "COM5": {}, "COM6": {}, "COM7": {}, "COM8": {}, "COM9": {},
	"COM¹": {}, "COM²": {}, "COM³": {},
	"LPT1": {}, "LPT2": {}, "LPT3": {}, "LPT4": {}, "LPT5": {}, "LPT6": {}, "LPT7": {}, "LPT8": {}, "LPT9": {},
	"LPT¹": {}, "LPT²": {}, "LPT³": {},
}

func isSafeSourceFileName(name string) bool {
	if name == "" || name == "." || name == ".." || filepath.Base(name) != name {
		return false
	}
	if strings.ContainsAny(name, `/\:`) || strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") {
		return false
	}
	for _, r := range name {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	stem := strings.ToUpper(name)
	if dot := strings.IndexByte(stem, '.'); dot >= 0 {
		stem = stem[:dot]
	}
	stem = strings.TrimRight(stem, " ")
	if _, reserved := windowsReservedDeviceNames[stem]; reserved {
		return false
	}
	return true
}
