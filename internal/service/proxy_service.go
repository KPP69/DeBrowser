package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/mihomo"
	"github.com/KPP69/DeBrowser/internal/paths"
	"github.com/KPP69/DeBrowser/internal/store"
)

const (
	proxyControllerPort = 19097
	nodeTestURL         = "http://www.gstatic.com/generate_204"
	nodeTestTimeoutMs   = 5000
	proxyDBTimeout      = 10 * time.Second
)

type coreState uint8

const (
	coreStopped coreState = iota
	coreStarting
	coreRunning
)

func proxyDBCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), proxyDBTimeout)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmpFile, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := tmpFile.Chmod(perm); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ProxyService manages the Mihomo proxy core, imported sources/nodes,
// and per-instance proxy bindings.
type ProxyService struct {
	store            *store.Store
	layout           paths.Layout
	log              *slog.Logger
	Auditor          *logging.System
	SourceFilePicker func() (string, error)
	OnStateChange    func()

	cancelMu    sync.Mutex
	startCancel context.CancelFunc
	startDone   chan struct{}
	testCancel  context.CancelFunc
	testGen     uint64

	reloadMu    sync.Mutex
	mu          sync.Mutex
	state       coreState
	stateGen    uint64
	configGen   uint64
	configDirty bool
	manager     *mihomo.Manager
	secret      string
	startCoreFn func(ctx context.Context) error
	reloadFn    func(ctx context.Context) error

	fetchSubscription func(ctx context.Context, rawURL string) ([]byte, error)
	delayNode         func(ctx context.Context, coreName string) (int, error)
}

// NewProxyService creates a ProxyService backed by db and the portable layout.
func NewProxyService(db *database.DB, layout paths.Layout, log *slog.Logger) *ProxyService {
	s := &ProxyService{
		store:             store.New(db),
		layout:            layout,
		log:               log,
		fetchSubscription: fetchSubscriptionHTTP,
	}
	s.delayNode = func(ctx context.Context, coreName string) (int, error) {
		return s.client().Delay(ctx, coreName, nodeTestURL, nodeTestTimeoutMs)
	}
	return s
}

// cancelAndWaitStart cancels any in-flight StartCore via cancelMu (without
// holding s.mu) and waits for it to exit so StopCore and ServiceShutdown never
// race with a startup running mgr.Start outside s.mu.
func (s *ProxyService) cancelAndWaitStart() {
	s.cancelMu.Lock()
	cancel, done := s.startCancel, s.startDone
	s.cancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// ServiceShutdown cancels any pending core start and stops the managed Mihomo
// core when DeBrowser exits. User-launched browsers are never touched.
func (s *ProxyService) cancelNodeTests() {
	s.cancelMu.Lock()
	cancel := s.testCancel
	s.testCancel = nil
	s.cancelMu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (s *ProxyService) ServiceShutdown() error {
	s.cancelNodeTests()
	s.cancelAndWaitStart()
	s.mu.Lock()
	s.state = coreStopped
	s.stateGen++
	s.configDirty = false
	mgr := s.manager
	s.mu.Unlock()
	if mgr == nil {
		return nil
	}
	return mgr.Stop()
}

// --- views ---

// CoreStatusView reports the Mihomo core's lifecycle state to the UI.
type CoreStatusView struct {
	Running  bool   `json:"running"`
	Starting bool   `json:"starting"`
	Version  string `json:"version"`
	Message  string `json:"message"`
}

// SourceView is the UI-safe summary of an imported proxy source (subscription
// URLs are never exposed).
type SourceView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	NodeCount int    `json:"nodeCount"`
	CreatedAt string `json:"createdAt"`
}

// NodeView is the UI-safe summary of a proxy node (raw ConfigJSON is never exposed).
type NodeView struct {
	ID         string `json:"id"`
	SourceName string `json:"sourceName"`
	Name       string `json:"name"`
	Type       string `json:"type"`
}

// BindingView describes one instance's proxy node binding and loopback port.
type BindingView struct {
	InstanceID string `json:"instanceId"`
	NodeID     string `json:"nodeId"`
	NodeName   string `json:"nodeName"`
	SourceName string `json:"sourceName"`
	ListenPort int    `json:"listenPort"`
}

// NodeTestResultView reports a single node's on-demand connectivity test result.
type NodeTestResultView struct {
	NodeID  string `json:"nodeId"`
	OK      bool   `json:"ok"`
	DelayMs int    `json:"delayMs"`
}

// --- core lifecycle ---

func (s *ProxyService) initCoreLocked() error {
	if err := os.MkdirAll(s.layout.Mihomo, 0o750); err != nil {
		return fmt.Errorf("创建代理核心目录失败：%w", err)
	}
	if s.secret == "" {
		secretPath := filepath.Join(s.layout.Mihomo, "controller-secret.txt")
		if data, err := os.ReadFile(secretPath); err == nil && len(strings.TrimSpace(string(data))) >= 16 {
			s.secret = strings.TrimSpace(string(data))
		} else {
			buf := make([]byte, 24)
			if _, err := rand.Read(buf); err != nil {
				return err
			}
			s.secret = hex.EncodeToString(buf)
			if err := os.WriteFile(secretPath, []byte(s.secret), 0o600); err != nil {
				return fmt.Errorf("保存核心控制密钥失败：%w", err)
			}
		}
	}
	if s.manager == nil {
		s.manager = mihomo.NewManager(s.layout.Mihomo)
	}
	return nil
}

func (s *ProxyService) client() *mihomo.Client {
	return mihomo.NewClient(proxyControllerPort, s.secret)
}

func probeCoreVersion(mgr *mihomo.Manager, cl *mihomo.Client) bool {
	if mgr == nil || !mgr.Running() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return cl.Version(ctx) == nil
}

// GetCoreStatus returns the current Mihomo core status, probing the control API
// when a managed process is running.
func (s *ProxyService) GetCoreStatus() CoreStatusView {
	s.mu.Lock()
	if s.state == coreStarting {
		s.mu.Unlock()
		return CoreStatusView{Starting: true, Version: mihomo.CoreVersion, Message: "代理核心正在启动中"}
	}
	if err := s.initCoreLocked(); err != nil {
		s.mu.Unlock()
		return CoreStatusView{Message: err.Error()}
	}
	mgr := s.manager
	cl := s.client()
	procRunning := mgr != nil && mgr.Running()
	dirty := s.configDirty
	gen := s.stateGen
	s.mu.Unlock()

	apiOK := false
	if procRunning {
		probeCtx, probeCancel := context.WithTimeout(context.Background(), 3*time.Second)
		apiOK = cl.Version(probeCtx) == nil
		probeCancel()
	}

	s.mu.Lock()
	if s.state == coreStarting {
		s.mu.Unlock()
		return CoreStatusView{Starting: true, Version: mihomo.CoreVersion, Message: "代理核心正在启动中"}
	}
	if s.stateGen != gen {
		curState := s.state
		curDirty := s.configDirty
		s.mu.Unlock()
		msg := ""
		if curState == coreRunning && curDirty {
			msg = "代理配置尚未同步到运行中的核心，请重试或重启核心"
		}
		return CoreStatusView{Running: curState == coreRunning, Version: mihomo.CoreVersion, Message: msg}
	}
	if apiOK {
		s.state = coreRunning
		dirty = s.configDirty
		s.mu.Unlock()
		msg := ""
		if dirty {
			msg = "代理配置尚未同步到运行中的核心，请重试或重启核心"
		}
		return CoreStatusView{Running: true, Version: mihomo.CoreVersion, Message: msg}
	}
	s.state = coreStopped
	s.stateGen++
	s.configDirty = false
	s.mu.Unlock()
	if mgr != nil && mgr.Running() {
		msg := "代理核心进程在运行但没有响应"
		if werr := mgr.WaitErr(); werr != nil {
			msg = fmt.Sprintf("代理核心已退出：%v", werr)
		}
		return CoreStatusView{Version: mihomo.CoreVersion, Message: msg}
	}
	return CoreStatusView{Version: mihomo.CoreVersion}
}

// StartCore regenerates config.yaml and starts the managed Mihomo core.
// s.mu is released while mgr.Start blocks so StopCore can cancel startup and
// concurrent edits remain unblocked; any config edit during startup triggers a
// post-start reload (with partial-success warning if reload fails).
func (s *ProxyService) StartCore(operationID string) (CoreStatusView, error) {
	op := beginOp(s.Auditor, operationID, "代理", "proxy.core_start", "proxy_core", "")
	s.mu.Lock()
	if s.state == coreStarting {
		s.mu.Unlock()
		err := fmt.Errorf("代理核心正在启动中，请稍候")
		finishOp(op, err)
		return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
	}
	if err := s.initCoreLocked(); err != nil {
		s.mu.Unlock()
		finishOp(op, err)
		return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
	}
	probeMgr, probeCl := s.manager, s.client()
	gen := s.stateGen
	s.mu.Unlock()
	alreadyRunning := probeCoreVersion(probeMgr, probeCl)
	s.mu.Lock()
	if s.state == coreStarting {
		s.mu.Unlock()
		err := fmt.Errorf("代理核心正在启动中，请稍候")
		finishOp(op, err)
		return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
	}
	if s.state == coreRunning || (alreadyRunning && s.stateGen == gen) {
		s.state = coreRunning
		s.stateGen++
		s.mu.Unlock()
		finishOp(op, nil)
		return CoreStatusView{Running: true, Version: mihomo.CoreVersion}, nil
	}
	dbCtx, dbCancel := proxyDBCtx()
	regenErr := s.regenerateLocked(dbCtx)
	dbCancel()
	if regenErr != nil {
		s.mu.Unlock()
		finishOp(op, regenErr)
		return CoreStatusView{Version: mihomo.CoreVersion, Message: regenErr.Error()}, regenErr
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute+30*time.Second)
	done := make(chan struct{})
	s.state = coreStarting
	s.stateGen++
	gen, startFn, mgr, cl := s.configGen, s.startCoreFn, s.manager, s.client()
	s.cancelMu.Lock()
	s.startCancel, s.startDone = cancel, done
	s.cancelMu.Unlock()
	s.mu.Unlock()

	var err error
	if startFn != nil {
		err = startFn(ctx)
	} else {
		err = mgr.Start(ctx, proxyControllerPort, cl)
	}

	s.mu.Lock()
	s.cancelMu.Lock()
	s.startCancel, s.startDone = nil, nil
	s.cancelMu.Unlock()
	needPostReload := false
	if err == nil && ctx.Err() == nil {
		s.state = coreRunning
		s.stateGen++
		s.configDirty = false
		needPostReload = s.configGen != gen
	} else {
		if err == nil {
			if mgr != nil {
				_ = mgr.Stop()
			}
			err = ctx.Err()
		}
		switch {
		case errors.Is(err, context.Canceled):
			err = fmt.Errorf("代理核心启动已取消")
		case errors.Is(err, context.DeadlineExceeded):
			err = fmt.Errorf("代理核心启动超时")
		}
		s.state = coreStopped
		s.stateGen++
	}
	cancel()
	s.mu.Unlock()
	close(done)

	var postReloadMsg string
	if needPostReload {
		rctx, rcancel := proxyDBCtx()
		rerr := s.reloadConfig(rctx)
		rcancel()
		if rerr != nil {
			postReloadMsg = rerr.Error()
			s.warnLog("proxy: post-start config reload failed", "error", rerr)
		}
	}

	finishOp(op, err)
	s.notifyStateChange()
	if err != nil {
		return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
	}
	return CoreStatusView{Running: true, Version: mihomo.CoreVersion, Message: postReloadMsg}, nil
}

func (s *ProxyService) notifyStateChange() {
	if s.OnStateChange != nil {
		s.OnStateChange()
	}
}

// StopCore cancels any in-flight startup and stops the managed Mihomo core.
func (s *ProxyService) StopCore(operationID string) (CoreStatusView, error) {
	op := beginOp(s.Auditor, operationID, "代理", "proxy.core_stop", "proxy_core", "")
	defer s.notifyStateChange()
	s.cancelNodeTests()
	s.cancelAndWaitStart()
	s.mu.Lock()
	s.state = coreStopped
	s.stateGen++
	s.configDirty = false
	mgr := s.manager
	s.mu.Unlock()
	var err error
	if mgr != nil {
		err = mgr.Stop()
	}
	finishOp(op, err)
	if err != nil {
		return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
	}
	return CoreStatusView{Version: mihomo.CoreVersion}, nil
}

// --- configuration generation ---

func coreNodeName(nodeID string) string    { return "n-" + nodeID }
func (s *ProxyService) configPath() string { return filepath.Join(s.layout.Mihomo, "config.yaml") }
func (s *ProxyService) sourcesDir() string { return filepath.Join(s.layout.Mihomo, "sources") }

// regenerateLocked rewrites config.yaml from SQLite and bumps configGen.
// Callers must hold s.mu.
func (s *ProxyService) regenerateLocked(ctx context.Context) error {
	if err := s.initCoreLocked(); err != nil {
		return err
	}
	nodes, err := s.store.ListProxyNodes(ctx)
	if err != nil {
		return err
	}
	bindings, err := s.store.ListProxyBindings(ctx)
	if err != nil {
		return err
	}
	defs := make([]mihomo.NodeDef, 0, len(nodes))
	for _, n := range nodes {
		var cfg map[string]any
		if err := json.Unmarshal([]byte(n.ConfigJSON), &cfg); err != nil {
			return fmt.Errorf("节点「%s」的配置数据损坏：%w", n.Name, err)
		}
		defs = append(defs, mihomo.NodeDef{CoreName: coreNodeName(n.ID), Config: cfg})
	}
	bdefs := make([]mihomo.BindingDef, 0, len(bindings))
	for _, b := range bindings {
		bdefs = append(bdefs, mihomo.BindingDef{Port: b.ListenPort, NodeCoreName: coreNodeName(b.NodeID)})
	}
	content := mihomo.Generate(defs, bdefs, proxyControllerPort, s.secret)
	if err := os.MkdirAll(s.layout.Mihomo, 0o750); err != nil {
		return err
	}
	if err := mihomo.EnsureRules(s.layout.Mihomo); err != nil {
		return err
	}
	if err := writeFileAtomic(s.configPath(), []byte(content), 0o640); err != nil {
		return err
	}
	s.configGen++
	return nil
}

// reloadConfig regenerates config.yaml and reloads the running core if up.
// Serialized via s.reloadMu (always acquired before s.mu) so concurrent edits
// never apply an older config over a newer one, while keeping s.mu unlocked
// during network I/O.
func (s *ProxyService) reloadConfig(_ context.Context) error {
	s.reloadMu.Lock()
	defer s.reloadMu.Unlock()

	dbCtx, dbCancel := proxyDBCtx()
	defer dbCancel()

	s.mu.Lock()
	if err := s.regenerateLocked(dbCtx); err != nil {
		if s.state == coreRunning || (s.manager != nil && s.manager.Running()) {
			s.configDirty = true
		}
		s.mu.Unlock()
		return fmt.Errorf("核心重载配置失败（修改已保存，重启代理核心后生效）：%w", err)
	}
	gen := s.configGen
	stateGen := s.stateGen
	reloadFn := s.reloadFn
	state := s.state
	mgr := s.manager
	cl := s.client()
	cfgPath := s.configPath()
	s.mu.Unlock()

	procRunning := mgr != nil && mgr.Running()
	coreAlive := false
	if reloadFn != nil {
		coreAlive = state == coreRunning
		if !coreAlive && procRunning {
			pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
			coreAlive = cl.Version(pctx) == nil
			pcancel()
		}
	} else if procRunning {
		pctx, pcancel := context.WithTimeout(context.Background(), 3*time.Second)
		coreAlive = cl.Version(pctx) == nil
		pcancel()
	}
	if !coreAlive {
		return nil
	}

	rctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var rerr error
	if reloadFn != nil {
		rerr = reloadFn(rctx)
	} else if err := cl.ReloadConfig(rctx, cfgPath); err != nil {
		rerr = fmt.Errorf("核心重载配置失败（修改已保存，重启代理核心后生效）：%w", err)
	}

	s.mu.Lock()
	if rerr != nil {
		if s.stateGen == stateGen && (s.state == coreRunning || (s.manager != nil && s.manager.Running())) {
			s.configDirty = true
		}
	} else if s.configGen == gen {
		s.configDirty = false
	}
	s.mu.Unlock()
	return rerr
}
