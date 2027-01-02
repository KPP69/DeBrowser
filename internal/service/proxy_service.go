package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/mihomo"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/paths"
	"github.com/KPP69/DeBrowser/internal/store"
	"github.com/KPP69/DeBrowser/internal/winfs"
)

const (
	proxyControllerPort = mihomo.ControllerPort
	nodeTestURL         = "http://www.gstatic.com/generate_204"
	nodeTestTimeoutMs   = 5000
	proxyDBTimeout      = 10 * time.Second
)

type coreState uint8

const (
	coreStopped coreState = iota
	coreStarting
	coreRunning
	coreStopping
)

func proxyDBCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), proxyDBTimeout)
}

func generateEphemeralSecret() (string, error) {
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", fmt.Errorf("生成代理核心控制密钥失败：%w", err)
	}
	return hex.EncodeToString(buf[:]), nil
}

// Lock hierarchy for ProxyService's two-phase (coreEpoch, desiredGen, appliedGen)
// state machine:
//   - Level 2: InstanceService.fileLock (via withInstanceAtRest / withInstancesAtRest)
//   - Level 7: ProxyService.reloadMu (single-flight config generation & HTTP reload)
//   - Level 8: ProxyService.mu (in-memory state ONLY; never held across HTTP/process/instance I/O)
//   - Level 10: SQLite

// ProxyService manages the Mihomo proxy core, imported sources/nodes,
// and per-instance proxy bindings.
type ProxyService struct {
	store            *store.Store
	ownsStore        bool
	layout           paths.Layout
	log              *slog.Logger
	Auditor          *logging.System
	SourceFilePicker func() (string, error)
	onStateChange    atomic.Pointer[func()]

	withInstanceAtRest  func(ctx context.Context, id, action string, fn func(model.Instance) error) error
	withInstancesAtRest func(ctx context.Context, ids []string, action string, fn func([]model.Instance) error) error

	shutdownCtx    context.Context
	shutdownCancel context.CancelFunc
	bgWG           sync.WaitGroup

	reloadMu sync.Mutex // Level 7: serializes config.yaml writes & HTTP reloads

	mu           sync.Mutex // Level 8: short in-memory state lock only
	shuttingDown bool
	coreInited   bool
	state        coreState
	coreEpoch    uint64
	desiredGen   uint64
	appliedGen   uint64
	manager      coreManager
	secret       string
	httpClient   *mihomo.Client
	startCancel  context.CancelFunc
	startDone    chan struct{}
	stopDone     chan struct{}
	lastStopErr  error
	dirtyPorts   map[int]uint64
	dirtySeq     uint64

	startCoreFn       func(ctx context.Context) error
	probeCoreFn       func() bool
	reloadFn          func(ctx context.Context) error
	fetchSubscription func(ctx context.Context, rawURL string) ([]byte, error)
	delayNode         func(ctx context.Context, coreName string) (int, error)
}

// NewProxyService creates a ProxyService owning its own *store.Store (tests / standalone).
func NewProxyService(db *database.DB, layout paths.Layout, log *slog.Logger) *ProxyService {
	s := NewProxyServiceWithStore(store.New(db), layout, log)
	s.ownsStore = true
	return s
}

// NewProxyServiceWithStore creates a ProxyService backed by a shared *store.Store.
func NewProxyServiceWithStore(st *store.Store, layout paths.Layout, log *slog.Logger) *ProxyService {
	ctx, cancel := context.WithCancel(context.Background())
	s := &ProxyService{
		store:             st,
		layout:            layout,
		log:               log,
		shutdownCtx:       ctx,
		shutdownCancel:    cancel,
		fetchSubscription: fetchSubscriptionHTTP,
	}
	s.delayNode = func(ctx context.Context, coreName string) (int, error) {
		cl := s.currentClient()
		if cl == nil {
			return 0, fmt.Errorf("代理核心控制客户端未就绪")
		}
		return cl.Delay(ctx, coreName, nodeTestURL, nodeTestTimeoutMs)
	}
	return s
}

func (s *ProxyService) currentClient() *mihomo.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.httpClient
}

// stopCoreInternal bumps coreEpoch under s.mu, transitions to coreStopping so
// no concurrent startCore can race with mgr.Stop(), cancels any in-flight
// StartCore, closes idle client connections, and stops the managed core
// OUTSIDE s.mu.
func (s *ProxyService) stopCoreInternal() error {
	waited := false
	for {
		s.mu.Lock()
		if s.state == coreStopping && s.stopDone != nil {
			sd := s.stopDone
			s.mu.Unlock()
			<-sd
			waited = true
			continue
		}
		if waited && s.state == coreStopped {
			err := s.lastStopErr
			s.mu.Unlock()
			return err
		}
		s.coreEpoch++
		myEpoch := s.coreEpoch
		s.state = coreStopping
		sd := make(chan struct{})
		s.stopDone = sd
		s.lastStopErr = nil
		s.dirtyPorts = nil
		cancel, done := s.startCancel, s.startDone
		s.startCancel, s.startDone = nil, nil
		mgr := s.manager
		cl := s.httpClient
		s.httpClient = nil
		s.secret = ""
		s.mu.Unlock()

		if cancel != nil {
			cancel()
		}
		if done != nil {
			<-done
		}
		if cl != nil {
			cl.CloseIdleConnections()
		}
		var stopErr error
		if mgr != nil {
			stopErr = mgr.Stop()
		}
		s.mu.Lock()
		if s.coreEpoch == myEpoch && s.state == coreStopping {
			s.state = coreStopped
			s.stopDone = nil
			s.lastStopErr = stopErr
		}
		s.mu.Unlock()
		close(sd)
		return stopErr
	}
}

// stopCoreIfEpoch stops the managed core only when coreEpoch still matches
// expectedEpoch, preserving epoch isolation for post-start reload rollbacks.
func (s *ProxyService) stopCoreIfEpoch(expectedEpoch uint64, mgr coreManager) {
	var rbCl *mihomo.Client
	var rbStopDone chan struct{}
	var rbEpoch uint64
	shouldStop := false
	s.mu.Lock()
	if s.coreEpoch == expectedEpoch {
		s.coreEpoch++
		rbEpoch = s.coreEpoch
		s.state = coreStopping
		rbStopDone = make(chan struct{})
		s.stopDone = rbStopDone
		s.lastStopErr = nil
		s.dirtyPorts = nil
		s.secret = ""
		rbCl = s.httpClient
		s.httpClient = nil
		shouldStop = true
	}
	s.mu.Unlock()
	if rbCl != nil {
		rbCl.CloseIdleConnections()
	}
	if !shouldStop {
		return
	}
	var stopErr error
	if mgr != nil {
		stopErr = mgr.Stop()
	}
	s.mu.Lock()
	if s.coreEpoch == rbEpoch && s.state == coreStopping {
		s.state = coreStopped
		s.stopDone = nil
		s.lastStopErr = stopErr
	}
	s.mu.Unlock()
	close(rbStopDone)
}

// CancelProxyShutdown marks the proxy service as shutting down and cancels its
// shutdownCtx so any in-flight ensureCoreReady/StartCore aborts immediately
// before StopAllInstancesForShutdown waits on startWG.
func CancelProxyShutdown(s *ProxyService) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.shuttingDown = true
	cancel := s.startCancel
	s.mu.Unlock()
	if s.shutdownCancel != nil {
		s.shutdownCancel()
	}
	if cancel != nil {
		cancel()
	}
}

// ensureCoreReady starts the managed Mihomo core on demand if stopped, or
// shares an in-flight StartCore via startDone so concurrent callers never race.
func (s *ProxyService) ensureCoreReady() error {
	for range 6 {
		s.mu.Lock()
		if s.shuttingDown {
			s.mu.Unlock()
			return fmt.Errorf("应用正在关闭，无法启动代理核心")
		}
		state := s.state
		done := s.startDone
		stopDone := s.stopDone
		desired, applied := s.desiredGen, s.appliedGen
		mgr, cl, hasStartHook := s.manager, s.httpClient, s.startCoreFn != nil
		s.mu.Unlock()

		if state == coreRunning && applied == desired && s.probeCoreHealthy(mgr, cl, hasStartHook) {
			return nil
		}
		if state == coreStarting && done != nil {
			select {
			case <-done:
				continue
			case <-s.shutdownCtx.Done():
				return fmt.Errorf("应用正在关闭，无法启动代理核心")
			}
		}
		if state == coreStopping && stopDone != nil {
			select {
			case <-stopDone:
				continue
			case <-s.shutdownCtx.Done():
				return fmt.Errorf("应用正在关闭，无法启动代理核心")
			}
		}
		_, err := s.startCore("", false)
		if err == nil {
			return nil
		}
		if errors.Is(err, errCoreAlreadyStarting) || errors.Is(err, errCoreStopping) {
			continue
		}
		// Another caller may have raced into coreStarting between unlock and startCore.
		s.mu.Lock()
		racedStarting := s.state == coreStarting && s.startDone != nil && !s.shuttingDown
		s.mu.Unlock()
		if racedStarting {
			continue
		}
		return err
	}
	s.mu.Lock()
	state, desired, applied := s.state, s.desiredGen, s.appliedGen
	mgr, cl, hasStartHook := s.manager, s.httpClient, s.startCoreFn != nil
	s.mu.Unlock()
	if state == coreRunning && applied == desired && s.probeCoreHealthy(mgr, cl, hasStartHook) {
		return nil
	}
	return fmt.Errorf("代理核心未能就绪，请重试")
}

// closeInboundConnectionsAfterReload disconnects stale tunnels on the given
// listener ports strictly outside s.mu and s.reloadMu, guarded by coreEpoch.
func (s *ProxyService) closeInboundConnectionsAfterReload(epoch uint64, ports []int) {
	if epoch == 0 || len(ports) == 0 {
		return
	}
	s.mu.Lock()
	ok := s.state == coreRunning && s.coreEpoch == epoch && s.reloadFn == nil && s.httpClient != nil && !s.shuttingDown
	cl := s.httpClient
	s.mu.Unlock()
	if !ok {
		return
	}
	seen := make(map[int]struct{}, len(ports))
	uniquePorts := make([]int, 0, len(ports))
	for _, p := range ports {
		if p <= 0 {
			continue
		}
		if _, dup := seen[p]; dup {
			continue
		}
		seen[p] = struct{}{}
		uniquePorts = append(uniquePorts, p)
	}
	if len(uniquePorts) == 0 {
		return
	}
	cctx, cancel := context.WithTimeout(s.shutdownCtx, 5*time.Second)
	defer cancel()
	if err := cl.CloseInboundConnectionsBatch(cctx, uniquePorts); err != nil {
		s.warnLog("proxy: close inbound connections after reload failed", "ports", uniquePorts, "error", err)
	}
}

// shutdown cancels background tests and any pending core start, drains bgWG,
// and stops the managed Mihomo core when DeBrowser exits.
func (s *ProxyService) shutdown() error {
	s.mu.Lock()
	s.shuttingDown = true
	s.mu.Unlock()
	if s.shutdownCancel != nil {
		s.shutdownCancel()
	}
	s.bgWG.Wait()
	firstErr := s.stopCoreInternal()
	if s.ownsStore && s.store != nil {
		if err := s.store.Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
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

// initCoreLocked ensures the mihomo directory and manager exist, and removes
// any legacy static controller-secret.txt file (secrets are ephemeral per session).
func (s *ProxyService) initCoreLocked() error {
	if s.coreInited && s.manager != nil {
		return nil
	}
	if err := os.MkdirAll(s.layout.Mihomo, 0o750); err != nil {
		return fmt.Errorf("创建代理核心目录失败：%w", err)
	}
	// Remove legacy on-disk static secret file if present from older releases.
	_ = os.Remove(filepath.Join(s.layout.Mihomo, "controller-secret.txt"))
	if s.manager == nil {
		s.manager = mihomo.NewManager(s.layout.Mihomo)
	}
	s.coreInited = true
	return nil
}

// rotateSecretLocked generates a fresh ephemeral 256-bit secret and pooled
// *mihomo.Client for a new core session, returning any prior client to close
// outside s.mu.
func (s *ProxyService) rotateSecretLocked() (string, *mihomo.Client, *mihomo.Client, error) {
	sec, err := generateEphemeralSecret()
	if err != nil {
		return "", nil, nil, err
	}
	old := s.httpClient
	cl := mihomo.NewClient(proxyControllerPort, sec)
	s.secret = sec
	s.httpClient = cl
	return sec, cl, old, nil
}

// probeCoreHealthy checks whether the managed core is alive and responsive
// OUTSIDE s.mu.
type coreManager interface {
	Running() bool
	WaitErr() error
	Start(ctx context.Context, controllerPort int, client *mihomo.Client) error
	Stop() error
}

func (s *ProxyService) probeCoreHealthy(mgr coreManager, cl *mihomo.Client, hasStartHook bool) bool {
	s.mu.Lock()
	probeFn := s.probeCoreFn
	s.mu.Unlock()
	if probeFn != nil {
		return probeFn()
	}
	if hasStartHook {
		return true
	}
	if mgr == nil || !mgr.Running() || cl == nil {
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
	if s.state == coreStopping {
		s.mu.Unlock()
		return CoreStatusView{Version: mihomo.CoreVersion, Message: "代理核心正在停止中"}
	}
	if err := s.initCoreLocked(); err != nil {
		s.mu.Unlock()
		return CoreStatusView{Message: err.Error()}
	}
	state, epoch, desired, applied := s.state, s.coreEpoch, s.desiredGen, s.appliedGen
	mgr, cl, hasStartHook := s.manager, s.httpClient, s.startCoreFn != nil
	s.mu.Unlock()

	if state == coreRunning {
		if s.probeCoreHealthy(mgr, cl, hasStartHook) {
			msg := ""
			if applied != desired {
				msg = "代理配置待重载，请重启代理核心"
			}
			return CoreStatusView{Running: true, Version: mihomo.CoreVersion, Message: msg}
		}
		// Observed unhealthy process; only transition to stopped if the child
		// process has actually exited so startCore never rotates the controller
		// secret against a live/wedged process.
		s.mu.Lock()
		if s.coreEpoch == epoch && s.state == coreRunning && (mgr == nil || !mgr.Running()) {
			s.state = coreStopped
			s.dirtyPorts = nil
		}
		s.mu.Unlock()
	}

	if mgr != nil && mgr.Running() {
		msg := "代理核心进程在运行但没有响应"
		if werr := mgr.WaitErr(); werr != nil {
			msg = fmt.Sprintf("代理核心已退出：%v", werr)
		}
		return CoreStatusView{Version: mihomo.CoreVersion, Message: msg}
	}
	return CoreStatusView{Version: mihomo.CoreVersion}
}

var (
	errCoreAlreadyStarting = errors.New("代理核心正在启动中，请稍候")
	errCoreStopping        = errors.New("代理核心正在停止中，请稍候")
)

// StartCore regenerates config.yaml and starts the managed Mihomo core.
// s.mu is released while mgr.Start blocks so StopCore can cancel startup and
// concurrent edits remain unblocked; any config edit during startup triggers a
// post-start reload (rolling back by stopping the core if reload fails).
func (s *ProxyService) StartCore(operationID string) (CoreStatusView, error) {
	return s.startCore(operationID, true)
}

func (s *ProxyService) startCore(operationID string, audit bool) (CoreStatusView, error) {
	var op *logging.Operation
	if audit {
		op = beginOp(s.Auditor, operationID, "代理", "proxy.core_start", "proxy_core", "")
	}

	s.mu.Lock()
	if s.shuttingDown {
		s.mu.Unlock()
		err := fmt.Errorf("应用正在关闭，无法启动代理核心")
		finishOp(op, err)
		return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
	}
	if s.state == coreStarting {
		s.mu.Unlock()
		err := errCoreAlreadyStarting
		if audit {
			finishOp(op, err)
		}
		return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
	}
	if s.state == coreStopping {
		s.mu.Unlock()
		err := errCoreStopping
		if audit {
			finishOp(op, err)
		}
		return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
	}
	if err := s.initCoreLocked(); err != nil {
		s.mu.Unlock()
		finishOp(op, err)
		return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
	}
	if s.state == coreRunning {
		mgr, cl, hasHook := s.manager, s.httpClient, s.startCoreFn != nil
		epoch := s.coreEpoch
		s.mu.Unlock()
		if s.probeCoreHealthy(mgr, cl, hasHook) {
			s.mu.Lock()
			needRec := s.state == coreRunning && s.coreEpoch == epoch && s.appliedGen != s.desiredGen
			s.mu.Unlock()
			if needRec {
				rctx, rcancel := proxyDBCtx()
				rerr := s.reconcileReload(rctx, epoch)
				rcancel()
				if rerr != nil {
					finishOp(op, rerr)
					return CoreStatusView{Running: true, Version: mihomo.CoreVersion, Message: rerr.Error()}, rerr
				}
			}
			finishOp(op, nil)
			return CoreStatusView{Running: true, Version: mihomo.CoreVersion}, nil
		}
		s.mu.Lock()
		if s.coreEpoch == epoch && s.state == coreRunning {
			s.state = coreStopped
			s.dirtyPorts = nil
		}
		if s.shuttingDown {
			s.mu.Unlock()
			err := fmt.Errorf("应用正在关闭，无法启动代理核心")
			finishOp(op, err)
			return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
		}
		if s.state == coreStarting {
			s.mu.Unlock()
			err := errCoreAlreadyStarting
			if audit {
				finishOp(op, err)
			}
			return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
		}
		if s.state == coreStopping {
			s.mu.Unlock()
			err := errCoreStopping
			if audit {
				finishOp(op, err)
			}
			return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
		}
		if s.state == coreRunning {
			curEpoch := s.coreEpoch
			needRec := s.appliedGen != s.desiredGen
			s.mu.Unlock()
			if needRec {
				rctx, rcancel := proxyDBCtx()
				rerr := s.reconcileReload(rctx, curEpoch)
				rcancel()
				if rerr != nil {
					finishOp(op, rerr)
					return CoreStatusView{Running: true, Version: mihomo.CoreVersion, Message: rerr.Error()}, rerr
				}
			}
			finishOp(op, nil)
			return CoreStatusView{Running: true, Version: mihomo.CoreVersion}, nil
		}
	}
	// Unconditional invariant: never rotate the controller secret while a
	// live/wedged child process is still running (even if s.state was already
	// coreStopped from a prior unhealthy probe or failed StopCore).
	if s.manager != nil && s.manager.Running() {
		mgr := s.manager
		s.coreEpoch++
		stopEpoch := s.coreEpoch
		s.state = coreStopping
		sd := make(chan struct{})
		s.stopDone = sd
		s.lastStopErr = nil
		s.dirtyPorts = nil
		s.secret = ""
		staleCl := s.httpClient
		s.httpClient = nil
		s.mu.Unlock()

		if staleCl != nil {
			staleCl.CloseIdleConnections()
		}
		stopErr := mgr.Stop()

		s.mu.Lock()
		if s.coreEpoch == stopEpoch && s.state == coreStopping {
			s.state = coreStopped
			s.stopDone = nil
			s.lastStopErr = stopErr
		}
		s.mu.Unlock()
		close(sd)

		if stopErr != nil {
			finishOp(op, stopErr)
			return CoreStatusView{Version: mihomo.CoreVersion, Message: stopErr.Error()}, stopErr
		}
		s.mu.Lock()
		if s.shuttingDown {
			s.mu.Unlock()
			err := fmt.Errorf("应用正在关闭，无法启动代理核心")
			finishOp(op, err)
			return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
		}
		if s.state == coreStarting {
			s.mu.Unlock()
			err := errCoreAlreadyStarting
			if audit {
				finishOp(op, err)
			}
			return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
		}
		if s.state == coreStopping {
			s.mu.Unlock()
			err := errCoreStopping
			if audit {
				finishOp(op, err)
			}
			return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
		}
		if s.state == coreRunning {
			curEpoch := s.coreEpoch
			needRec := s.appliedGen != s.desiredGen
			s.mu.Unlock()
			if needRec {
				rctx, rcancel := proxyDBCtx()
				rerr := s.reconcileReload(rctx, curEpoch)
				rcancel()
				if rerr != nil {
					finishOp(op, rerr)
					return CoreStatusView{Running: true, Version: mihomo.CoreVersion, Message: rerr.Error()}, rerr
				}
			}
			finishOp(op, nil)
			return CoreStatusView{Running: true, Version: mihomo.CoreVersion}, nil
		}
	}
	secret, cl, oldCl, err := s.rotateSecretLocked()
	if err != nil {
		s.mu.Unlock()
		finishOp(op, err)
		return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
	}
	s.coreEpoch++
	myEpoch := s.coreEpoch
	s.state = coreStarting
	s.lastStopErr = nil
	s.dirtyPorts = nil
	ctx, cancel := context.WithTimeout(s.shutdownCtx, 90*time.Second)
	done := make(chan struct{})
	s.startCancel = cancel
	s.startDone = done
	startFn, mgr := s.startCoreFn, s.manager
	s.mu.Unlock()

	if oldCl != nil {
		oldCl.CloseIdleConnections()
	}

	// Write initial config.yaml under reloadMu (outside s.mu) and snapshot
	// desiredGen right BEFORE querying DB so any concurrent mutation that
	// commits during/after the read advances desiredGen > snapGen.
	s.reloadMu.Lock()
	s.mu.Lock()
	snapGen := s.desiredGen
	s.mu.Unlock()
	dbCtx, dbCancel := proxyDBCtx()
	regenErr := s.writeConfigFile(dbCtx, secret)
	dbCancel()
	s.reloadMu.Unlock()

	if regenErr != nil {
		var staleCl *mihomo.Client
		s.mu.Lock()
		if s.coreEpoch == myEpoch {
			s.state = coreStopped
			s.startCancel, s.startDone = nil, nil
			s.secret = ""
			staleCl = s.httpClient
			s.httpClient = nil
		}
		s.mu.Unlock()
		if staleCl != nil {
			staleCl.CloseIdleConnections()
		}
		cancel()
		close(done)
		finishOp(op, regenErr)
		return CoreStatusView{Version: mihomo.CoreVersion, Message: regenErr.Error()}, regenErr
	}

	if startFn != nil {
		err = startFn(ctx)
	} else {
		err = mgr.Start(ctx, proxyControllerPort, cl)
	}

	var staleCl *mihomo.Client
	stopOrphan := false
	finalizeSelfStop := false
	s.mu.Lock()
	epochMatched := s.coreEpoch == myEpoch && ctx.Err() == nil
	needReload := false
	if err == nil && epochMatched {
		s.startCancel, s.startDone = nil, nil
		s.state = coreRunning
		s.appliedGen = snapGen
		needReload = s.desiredGen != s.appliedGen
	} else if err == nil && !epochMatched {
		if s.coreEpoch == myEpoch {
			// Keep coreStarting while stopping the orphaned child so no concurrent
			// startCore can launch a second core and get killed by this mgr.Stop().
			stopOrphan = true
			finalizeSelfStop = true
		}
		// When s.coreEpoch != myEpoch, stopCoreInternal owns mgr.Stop() while
		// holding coreStopping and waits on done before stopping.
	} else if s.coreEpoch == myEpoch {
		s.startCancel, s.startDone = nil, nil
		s.state = coreStopped
		s.secret = ""
		staleCl = s.httpClient
		s.httpClient = nil
	}
	s.mu.Unlock()

	if err == nil && !epochMatched {
		if stopOrphan && mgr != nil {
			_ = mgr.Stop()
		}
		if finalizeSelfStop {
			s.mu.Lock()
			if s.coreEpoch == myEpoch {
				s.startCancel, s.startDone = nil, nil
				s.state = coreStopped
				s.secret = ""
				staleCl = s.httpClient
				s.httpClient = nil
			}
			s.mu.Unlock()
		}
		err = context.Canceled
	}
	if staleCl != nil {
		staleCl.CloseIdleConnections()
	}

	// D4-P1-7: if mutations arrived during startup, reconcileReload must succeed;
	// if post-start reload fails, roll back by stopping the core and returning error!
	if err == nil && needReload {
		rctx, rcancel := proxyDBCtx()
		rerr := s.reconcileReload(rctx, myEpoch)
		rcancel()
		if rerr != nil {
			s.warnLog("proxy: post-start config reload failed; rolling back core start", "error", rerr)
			s.stopCoreIfEpoch(myEpoch, mgr)
			err = rerr
		}
	}

	if err != nil {
		switch {
		case errors.Is(err, context.Canceled):
			err = fmt.Errorf("代理核心启动已取消")
		case errors.Is(err, context.DeadlineExceeded):
			err = fmt.Errorf("代理核心启动超时")
		}
	}

	cancel()
	close(done)

	finishOp(op, err)
	s.notifyStateChange()
	if err != nil {
		return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
	}
	return CoreStatusView{Running: true, Version: mihomo.CoreVersion}, nil
}

// SetProxyOnStateChange registers a race-free state change callback without
// exporting internal setter methods into Wails bindings.
func SetProxyOnStateChange(s *ProxyService, fn func()) {
	if s == nil {
		return
	}
	if fn == nil {
		s.onStateChange.Store(nil)
		return
	}
	s.onStateChange.Store(&fn)
}

func (s *ProxyService) notifyStateChange() {
	if fn := s.onStateChange.Load(); fn != nil && *fn != nil {
		(*fn)()
	}
}

func (s *ProxyService) markDirtyPorts(ports ...int) {
	if len(ports) == 0 {
		return
	}
	s.mu.Lock()
	if s.dirtyPorts == nil {
		s.dirtyPorts = make(map[int]uint64, len(ports))
	}
	for _, p := range ports {
		if p > 0 {
			s.dirtySeq++
			s.dirtyPorts[p] = s.dirtySeq
		}
	}
	s.mu.Unlock()
}

// markDirtyPortForSwitch marks port dirty for a live binding switch and reports
// whether it was already dirty beforehand, returning the monotonic token that
// unmarkDirtyPortIfMatch requires to safely clear it on converged rollback.
func (s *ProxyService) markDirtyPortForSwitch(port int) (uint64, bool) {
	if port <= 0 {
		return 0, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.dirtyPorts[port]; ok && existing > 0 {
		return existing, true
	}
	if s.dirtyPorts == nil {
		s.dirtyPorts = make(map[int]uint64, 1)
	}
	s.dirtySeq++
	s.dirtyPorts[port] = s.dirtySeq
	return s.dirtySeq, false
}

func (s *ProxyService) unmarkDirtyPortIfMatch(port int, gen uint64) {
	if port <= 0 || gen == 0 {
		return
	}
	s.mu.Lock()
	if s.dirtyPorts[port] == gen {
		delete(s.dirtyPorts, port)
	}
	s.mu.Unlock()
}

func (s *ProxyService) unmarkDirtyPorts(ports ...int) {
	if len(ports) == 0 {
		return
	}
	s.mu.Lock()
	for _, p := range ports {
		delete(s.dirtyPorts, p)
	}
	s.mu.Unlock()
}

func (s *ProxyService) drainDirtyPortsForEpoch(epoch uint64) []int {
	if epoch == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state != coreRunning || s.coreEpoch != epoch || s.appliedGen != s.desiredGen || len(s.dirtyPorts) == 0 {
		return nil
	}
	ports := make([]int, 0, len(s.dirtyPorts))
	for p := range s.dirtyPorts {
		ports = append(ports, p)
	}
	s.dirtyPorts = nil
	return ports
}

// StopCore cancels any in-flight startup and stops the managed Mihomo core.
func (s *ProxyService) StopCore(operationID string) (CoreStatusView, error) {
	op := beginOp(s.Auditor, operationID, "代理", "proxy.core_stop", "proxy_core", "")
	defer s.notifyStateChange()
	err := s.stopCoreInternal()
	finishOp(op, err)
	if err != nil {
		return CoreStatusView{Version: mihomo.CoreVersion, Message: err.Error()}, err
	}
	return CoreStatusView{Version: mihomo.CoreVersion}, nil
}

// --- configuration generation & single-flight reload ---

func coreNodeName(nodeID string) string    { return "n-" + nodeID }
func (s *ProxyService) configPath() string { return filepath.Join(s.layout.Mihomo, "config.yaml") }
func (s *ProxyService) sourcesDir() string { return filepath.Join(s.layout.Mihomo, "sources") }

// writeConfigFile renders config.yaml from SQLite and writes it atomically with
// user-only NTFS DACL permissions. Callers should hold s.reloadMu (never s.mu).
func (s *ProxyService) writeConfigFile(ctx context.Context, secret string) error {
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
		if b.NodeID == "" {
			continue
		}
		bdefs = append(bdefs, mihomo.BindingDef{Port: b.ListenPort, NodeCoreName: coreNodeName(b.NodeID)})
	}
	content := mihomo.Generate(defs, bdefs, proxyControllerPort, secret)
	if err := os.MkdirAll(s.layout.Mihomo, 0o750); err != nil {
		return err
	}
	if err := mihomo.EnsureRuleFiles(s.layout.Mihomo); err != nil {
		return err
	}
	return winfs.WritePrivateFileAtomic(s.configPath(), []byte(content))
}

type reloadResult struct {
	epoch        uint64
	targetGen    uint64
	prevApplied  uint64
	prevRestored bool
	restoreErr   error
}

func isMihomoConfigRejection(err error) bool {
	var stErr *mihomo.HTTPStatusError
	return errors.As(err, &stErr) &&
		(stErr.StatusCode == http.StatusBadRequest || stErr.StatusCode == http.StatusUnprocessableEntity)
}

// markDesiredAndReload increments desiredGen under s.mu and reconciles
// config.yaml + running Mihomo core outside s.mu via single-flight reloadMu.
func (s *ProxyService) markDesiredAndReload(ctx context.Context) error {
	s.mu.Lock()
	s.desiredGen++
	s.mu.Unlock()
	return s.reconcileReload(ctx, 0)
}

func (s *ProxyService) markDesiredAndReloadDetailed(ctx context.Context) (reloadResult, error) {
	s.mu.Lock()
	s.desiredGen++
	s.mu.Unlock()
	return s.reconcileReloadDetailed(ctx, 0)
}

func formatConfigRejectionErr(res reloadResult, err error) error {
	if res.restoreErr != nil {
		return fmt.Errorf("核心拒绝新配置（修改已保存，重启代理核心后生效；且恢复原配置失败：%w）：%w", res.restoreErr, err)
	}
	return fmt.Errorf("核心拒绝新配置（修改已保存，重启代理核心后生效）：%w", err)
}

// reconcileReload converges appliedGen -> desiredGen strictly outside s.mu
// under single-flight s.reloadMu. If ReloadConfig fails, appliedGen stays
// strictly behind desiredGen so proxyPortForInstance fails closed.
func (s *ProxyService) reconcileReload(ctx context.Context, expectedEpoch uint64) error {
	res, err := s.reconcileReloadDetailed(ctx, expectedEpoch)
	if err != nil && isMihomoConfigRejection(err) {
		return formatConfigRejectionErr(res, err)
	}
	return err
}

func (s *ProxyService) reconcileReloadDetailed(ctx context.Context, expectedEpoch uint64) (reloadResult, error) {
	s.reloadMu.Lock()
	res, err := s.reconcileReloadLocked(ctx, expectedEpoch)
	s.reloadMu.Unlock()
	// Drain and close dirty inbound connections strictly outside BOTH s.mu and
	// s.reloadMu once appliedGen == desiredGen has converged.
	if err == nil && res.epoch != 0 {
		if ports := s.drainDirtyPortsForEpoch(res.epoch); len(ports) > 0 {
			s.closeInboundConnectionsAfterReload(res.epoch, ports)
		}
	}
	return res, err
}

func (s *ProxyService) reconcileReloadLocked(ctx context.Context, expectedEpoch uint64) (reloadResult, error) {

	for range 4 {
		s.mu.Lock()
		if err := s.initCoreLocked(); err != nil {
			s.mu.Unlock()
			return reloadResult{}, err
		}
		shuttingDown := s.shuttingDown
		state := s.state
		epoch := s.coreEpoch
		targetGen := s.desiredGen
		applied := s.appliedGen
		secret := s.secret
		cl := s.httpClient
		mgr := s.manager
		reloadFn := s.reloadFn
		hasStartHook := s.startCoreFn != nil
		s.mu.Unlock()

		if shuttingDown || (expectedEpoch != 0 && epoch != expectedEpoch) {
			return reloadResult{}, context.Canceled
		}
		if state == coreStarting {
			// StartCore checks desiredGen != appliedGen right after mgr.Start finishes.
			return reloadResult{}, nil
		}
		if state == coreStopped || state == coreStopping {
			// Keep on-disk config.yaml fresh for stopped-state inspection/next start.
			return reloadResult{}, s.writeConfigFile(ctx, secret)
		}
		if applied == targetGen {
			return reloadResult{epoch: epoch, targetGen: targetGen, prevApplied: applied}, nil
		}

		prevConfig, prevErr := os.ReadFile(s.configPath())
		hasPrev := prevErr == nil
		if err := s.writeConfigFile(ctx, secret); err != nil {
			return reloadResult{epoch: epoch, targetGen: targetGen, prevApplied: applied}, err
		}
		restorePrev := func() error {
			if !hasPrev {
				return fmt.Errorf("未读取到原配置文件，无法恢复：%w", prevErr)
			}
			if err := winfs.WritePrivateFileAtomic(s.configPath(), prevConfig); err != nil {
				return fmt.Errorf("恢复原配置文件失败：%w", err)
			}
			return nil
		}

		rctx, cancel := context.WithTimeout(s.shutdownCtx, 15*time.Second)
		var rerr error
		if reloadFn != nil {
			rerr = reloadFn(rctx)
		} else if !s.probeCoreHealthy(mgr, cl, hasStartHook) {
			cancel()
			s.mu.Lock()
			if s.coreEpoch == epoch && s.state == coreRunning && (mgr == nil || !mgr.Running()) {
				s.state = coreStopped
				s.dirtyPorts = nil
			}
			s.mu.Unlock()
			return reloadResult{epoch: epoch, targetGen: targetGen, prevApplied: applied}, fmt.Errorf("代理核心进程已退出或无响应（修改已保存，请重新启动代理核心）")
		} else {
			rerr = cl.ReloadConfig(rctx, s.configPath())
		}
		cancel()
		if rerr != nil {
			res := reloadResult{epoch: epoch, targetGen: targetGen, prevApplied: applied}
			if isMihomoConfigRejection(rerr) {
				// Mihomo explicitly rejected the new config and kept its prior
				// in-memory config: restore previous config.yaml to match.
				if restoreErr := restorePrev(); restoreErr != nil {
					s.warnLog("proxy: failed to restore previous config.yaml after reload rejection", "error", restoreErr)
					res.restoreErr = restoreErr
				} else {
					res.prevRestored = true
				}
				return res, rerr
			}
			if reloadFn == nil {
				rerr = fmt.Errorf("核心重载配置失败（修改已保存，重启代理核心后生效）：%w", rerr)
			}
			return res, rerr
		}

		s.mu.Lock()
		if s.coreEpoch == epoch {
			s.appliedGen = targetGen
		}
		converged := s.coreEpoch != epoch || s.appliedGen == s.desiredGen
		s.mu.Unlock()
		if converged {
			return reloadResult{epoch: epoch, targetGen: targetGen, prevApplied: applied}, nil
		}
	}
	return reloadResult{}, fmt.Errorf("代理配置变更过于频繁，未能完成热重载，请重启代理核心以应用最新配置")
}
