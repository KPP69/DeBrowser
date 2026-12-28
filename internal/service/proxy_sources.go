package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/store"
	"github.com/KPP69/DeBrowser/internal/winfs"
)

const proxyMaxSourceBytes = 32 << 20

// readBoundedSourceFile opens and reads path fail-closed via winfs.OpenRegularNoReparse
// so symlinks, Windows junctions, ancestor reparse points, non-regular files,
// and oversized files are rejected without Lstat->Open TOCTOU.
func readBoundedSourceFile(path string, maxBytes int64) ([]byte, error) {
	data, err := winfs.OpenRegularNoReparse(path, maxBytes)
	if err != nil {
		switch {
		case errors.Is(err, winfs.ErrReparsePoint):
			return nil, fmt.Errorf("拒绝读取符号链接文件")
		case errors.Is(err, winfs.ErrNotRegularFile):
			return nil, fmt.Errorf("只能导入普通配置文件")
		case errors.Is(err, winfs.ErrFileTooLarge):
			return nil, fmt.Errorf("选择的文件过大（上限 %d MB）", maxBytes>>20)
		default:
			return nil, fmt.Errorf("读取文件失败：%w", err)
		}
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("选择的文件为空")
	}
	return data, nil
}

func (s *ProxyService) insertSourceTx(ctx context.Context, src model.ProxySource, nodes []parsedNode) error {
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
	dctx, dcancel := context.WithTimeout(s.shutdownCtx, 45*time.Second)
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
	if err := s.insertSourceTx(ctx, src, nodes); err != nil {
		return SourceView{}, err
	}
	err = s.markDesiredAndReload(ctx)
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
	if err := os.MkdirAll(s.sourcesDir(), 0o750); err != nil {
		return SourceView{}, err
	}
	fileName := id + ".yaml"
	filePath := filepath.Join(s.sourcesDir(), fileName)
	if err := winfs.WritePrivateFileAtomic(filePath, data); err != nil {
		return SourceView{}, fmt.Errorf("保存配置文件副本失败：%w", err)
	}
	src := model.ProxySource{ID: id, Name: name, Kind: model.ProxySourceKindFile, FileName: fileName}
	if err := s.insertSourceTx(ctx, src, nodes); err != nil {
		_ = os.Remove(filePath)
		return SourceView{}, err
	}
	changed = true
	if err := s.markDesiredAndReload(ctx); err != nil {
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

// boundInstancesForSource returns instance IDs currently bound to any node
// belonging to sourceID.
func boundInstancesForSource(ctx context.Context, st *store.Store, sourceID string) ([]string, error) {
	nodes, err := st.ListProxyNodesOfSource(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, nil
	}
	nodeSet := make(map[string]struct{}, len(nodes))
	for _, n := range nodes {
		nodeSet[n.ID] = struct{}{}
	}
	bindings, err := st.ListProxyBindings(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, b := range bindings {
		if _, ok := nodeSet[b.NodeID]; ok {
			ids = append(ids, b.InstanceID)
		}
	}
	return ids, nil
}

// removedBoundInstancesForSource returns instance IDs currently bound to nodes
// of sourceID whose names are absent from newNames (and will therefore be
// deleted by replaceNodesTx, setting instance_proxy_bindings.node_id to NULL).
func removedBoundInstancesForSource(ctx context.Context, st *store.Store, sourceID string, newNames map[string]struct{}) ([]string, error) {
	nodes, err := st.ListProxyNodesOfSource(ctx, sourceID)
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, nil
	}
	removedNodeIDs := make(map[string]struct{})
	for _, n := range nodes {
		if _, keep := newNames[n.Name]; !keep {
			removedNodeIDs[n.ID] = struct{}{}
		}
	}
	if len(removedNodeIDs) == 0 {
		return nil, nil
	}
	bindings, err := st.ListProxyBindings(ctx)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, b := range bindings {
		if _, gone := removedNodeIDs[b.NodeID]; gone {
			ids = append(ids, b.InstanceID)
		}
	}
	return ids, nil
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

	newNames := make(map[string]struct{}, len(nodes))
	for _, n := range nodes {
		newNames[n.name] = struct{}{}
	}
	// Only instances whose bound node is actually removed need to be at rest;
	// kept nodes preserve their ID and ListenPort and hot-reload live.
	removedBound, err := removedBoundInstancesForSource(ctx, s.store, src.ID, newNames)
	if err != nil {
		return SourceView{}, err
	}
	lockedSet := make(map[string]struct{}, len(removedBound))
	for _, id := range removedBound {
		lockedSet[id] = struct{}{}
	}

	run := func() error {
		updatedPorts, err := s.replaceNodesTx(ctx, src.ID, nodes, newNames, lockedSet)
		if err != nil {
			return err
		}
		changed = true
		if afterReplace != nil {
			afterReplace()
		}
		res, rerr := s.markDesiredAndReloadDetailed(ctx)
		if rerr != nil {
			if isMihomoConfigRejection(rerr) {
				if res.restoreErr != nil {
					return fmt.Errorf("核心拒绝新配置（修改已保存，重启代理核心后生效；且恢复原配置失败：%w）：%w", res.restoreErr, rerr)
				}
				return fmt.Errorf("核心拒绝新配置（修改已保存，重启代理核心后生效）：%w", rerr)
			}
			return rerr
		}
		if len(updatedPorts) > 0 {
			s.closeInboundConnectionsAfterReload(res.epoch, updatedPorts)
		}
		return nil
	}

	if s.withInstancesAtRest != nil && len(removedBound) > 0 {
		if err := s.withInstancesAtRest(ctx, removedBound, "更新代理配置", func([]model.Instance) error {
			return run()
		}); err != nil {
			return SourceView{}, err
		}
	} else if err := run(); err != nil {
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
				if err := winfs.WritePrivateFileAtomic(filepath.Join(s.sourcesDir(), src.FileName), data); err != nil {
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
	dctx, dcancel := context.WithTimeout(s.shutdownCtx, 45*time.Second)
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

// replaceNodesTx reconciles one source's nodes in a single transaction,
// re-verifying the source still exists (preventing RefreshSource vs DeleteSource
// race) and rejecting concurrent newly-bound unlocked instances.
func (s *ProxyService) replaceNodesTx(ctx context.Context, sourceID string, nodes []parsedNode, newNames map[string]struct{}, lockedSet map[string]struct{}) ([]int, error) {
	var updatedPorts []int
	err := s.store.WithTx(ctx, func(tx *store.Store) error {
		if _, err := tx.GetProxySource(ctx, sourceID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				return fmt.Errorf("配置不存在")
			}
			return err
		}
		if s.withInstancesAtRest != nil {
			nowRemoved, err := removedBoundInstancesForSource(ctx, tx, sourceID, newNames)
			if err != nil {
				return err
			}
			for _, id := range nowRemoved {
				if _, ok := lockedSet[id]; !ok {
					return fmt.Errorf("更新期间有新实例绑定到将被删除的节点，请重试")
				}
			}
		}
		existing, err := tx.ListProxyNodesOfSource(ctx, sourceID)
		if err != nil {
			return err
		}
		byName := make(map[string]model.ProxyNode, len(existing))
		for _, n := range existing {
			byName[n.Name] = n
		}
		kept := make(map[string]bool, len(nodes))
		updatedNodeIDs := map[string]struct{}{}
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
					updatedNodeIDs[old.ID] = struct{}{}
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
		if len(updatedNodeIDs) > 0 {
			bindings, berr := tx.ListProxyBindings(ctx)
			if berr != nil {
				return berr
			}
			for _, b := range bindings {
				if _, hit := updatedNodeIDs[b.NodeID]; hit && b.ListenPort > 0 {
					updatedPorts = append(updatedPorts, b.ListenPort)
				}
			}
		}
		return nil
	})
	return updatedPorts, err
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
	affected, err := boundInstancesForSource(ctx, s.store, id)
	if err != nil {
		return err
	}
	lockedSet := make(map[string]struct{}, len(affected))
	for _, instID := range affected {
		lockedSet[instID] = struct{}{}
	}

	deleted := false
	defer func() {
		if deleted {
			s.notifyStateChange()
		}
	}()

	run := func() error {
		if err := s.store.WithTx(ctx, func(tx *store.Store) error {
			if _, err := tx.GetProxySource(ctx, id); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return fmt.Errorf("配置不存在")
				}
				return err
			}
			if s.withInstancesAtRest != nil {
				nowBound, err := boundInstancesForSource(ctx, tx, id)
				if err != nil {
					return err
				}
				for _, instID := range nowBound {
					if _, ok := lockedSet[instID]; !ok {
						return fmt.Errorf("删除期间有新实例绑定到此配置，请重试")
					}
				}
			}
			return tx.DeleteProxySource(ctx, id)
		}); err != nil {
			return err
		}
		deleted = true
		if src.Kind == model.ProxySourceKindFile && isSafeSourceFileName(src.FileName) {
			if err := os.Remove(filepath.Join(s.sourcesDir(), src.FileName)); err != nil && !errors.Is(err, os.ErrNotExist) {
				s.warnLog("proxy: source file copy cleanup failed after deletion", "source", id, "error", err)
			}
		}
		if err := s.markDesiredAndReload(ctx); err != nil {
			s.warnLog("proxy: core reload after source deletion failed", "source", id, "error", err)
			return err
		}
		return nil
	}

	if s.withInstancesAtRest != nil && len(affected) > 0 {
		return s.withInstancesAtRest(ctx, affected, "删除代理配置", func([]model.Instance) error {
			return run()
		})
	}
	return run()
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
