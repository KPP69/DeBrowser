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
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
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

	mu          sync.Mutex
	state       coreState
	configGen   uint64
	manager     *mihomo.Manager
	secret      string
	startCoreFn func(ctx context.Context) error
	reloadFn    func(ctx context.Context) error

	fetchSubscription func(ctx context.Context, rawURL string) ([]byte, error)
	delayNode         func(ctx context.Context, coreName string) (int, error)
}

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

func (s *ProxyService) ServiceShutdown() error {
	s.cancelAndWaitStart()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = coreStopped
	if s.manager == nil {
		return nil
	}
	return s.manager.Stop()
}

// --- views ---

type CoreStatusView struct {
	Running  bool   `json:"running"`
	Starting bool   `json:"starting"`
	Version  string `json:"version"`
	Message  string `json:"message"`
}

type SourceView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	NodeCount int    `json:"nodeCount"`
	CreatedAt string `json:"createdAt"`
}

type NodeView struct {
	ID         string `json:"id"`
	SourceID   string `json:"sourceId"`
	SourceName string `json:"sourceName"`
	Name       string `json:"name"`
	Type       string `json:"type"`
}

type BindingView struct {
	InstanceID string `json:"instanceId"`
	NodeID     string `json:"nodeId"`
	NodeName   string `json:"nodeName"`
	SourceName string `json:"sourceName"`
	ListenPort int    `json:"listenPort"`
}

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

func (s *ProxyService) coreRunningLocked() bool {
	if s.manager == nil || !s.manager.Running() {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return s.client().Version(ctx) == nil
}

func (s *ProxyService) GetCoreStatus() CoreStatusView {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state == coreStarting {
		return CoreStatusView{Starting: true, Version: mihomo.CoreVersion, Message: "代理核心正在启动中"}
	}
	if err := s.initCoreLocked(); err != nil {
		return CoreStatusView{Message: err.Error()}
	}
	if s.coreRunningLocked() {
		s.state = coreRunning
		return CoreStatusView{Running: true, Version: mihomo.CoreVersion}
	}
	s.state = coreStopped
	if s.manager.Running() {
		msg := "代理核心进程在运行但没有响应"
		if werr := s.manager.WaitErr(); werr != nil {
			msg = fmt.Sprintf("代理核心已退出：%v", werr)
		}
		return CoreStatusView{Version: mihomo.CoreVersion, Message: msg}
	}
	return CoreStatusView{Version: mihomo.CoreVersion}
}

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
	if s.coreRunningLocked() {
		s.state = coreRunning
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
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	done := make(chan struct{})
	s.state = coreStarting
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
	var postReloadMsg string
	if err == nil && ctx.Err() == nil {
		s.state = coreRunning
		if s.configGen != gen {
			rctx, rcancel := proxyDBCtx()
			rerr := s.reloadLocked(rctx)
			rcancel()
			if rerr != nil {
				postReloadMsg = rerr.Error()
				s.warnLog("proxy: post-start config reload failed", "error", rerr)
			}
		}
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
	}
	cancel()
	s.mu.Unlock()
	close(done)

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

func (s *ProxyService) StopCore(operationID string) (CoreStatusView, error) {
	op := beginOp(s.Auditor, operationID, "代理", "proxy.core_stop", "proxy_core", "")
	defer s.notifyStateChange()
	s.cancelAndWaitStart()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = coreStopped
	var err error
	if s.manager != nil {
		err = s.manager.Stop()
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
	if err := writeFileAtomic(s.configPath(), []byte(content), 0o640); err != nil {
		return err
	}
	s.configGen++
	return nil
}

func (s *ProxyService) reloadLocked(ctx context.Context) error {
	if err := s.regenerateLocked(ctx); err != nil {
		return err
	}
	if s.reloadFn != nil {
		if s.state != coreRunning && !s.coreRunningLocked() {
			return nil
		}
		rctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		return s.reloadFn(rctx)
	}
	if !s.coreRunningLocked() {
		return nil
	}
	rctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if err := s.client().ReloadConfig(rctx, s.configPath()); err != nil {
		return fmt.Errorf("核心重载配置失败（修改已保存，重启代理核心后生效）：%w", err)
	}
	return nil
}
