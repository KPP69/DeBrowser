package service

// Instance -> node bindings and listener port allocation.

import (
	"context"
	"errors"
	"fmt"

	"github.com/KPP69/DeBrowser/internal/lifecycle"
	"github.com/KPP69/DeBrowser/internal/mihomo"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/store"
)

const (
	proxyListenerBase = mihomo.ListenerPortBase
	proxyListenerSpan = mihomo.ListenerPortSpan
)

// ListBindings returns all instance-to-node bindings with resolved display names.
func (s *ProxyService) ListBindings() ([]BindingView, error) {
	ctx, cancel := proxyDBCtx()
	defer cancel()
	bindings, err := s.store.ListProxyBindings(ctx)
	if err != nil {
		return nil, err
	}
	nodes, err := s.store.ListProxyNodes(ctx)
	if err != nil {
		return nil, err
	}
	sources, err := s.store.ListProxySources(ctx)
	if err != nil {
		return nil, err
	}
	nodeByID := map[string]model.ProxyNode{}
	for _, n := range nodes {
		nodeByID[n.ID] = n
	}
	srcName := map[string]string{}
	for _, src := range sources {
		srcName[src.ID] = src.Name
	}
	out := make([]BindingView, 0, len(bindings))
	for _, b := range bindings {
		v := BindingView{InstanceID: b.InstanceID, NodeID: b.NodeID, ListenPort: b.ListenPort}
		if n, ok := nodeByID[b.NodeID]; ok {
			v.NodeName = n.Name
			v.SourceName = srcName[n.SourceID]
		}
		out = append(out, v)
	}
	return out, nil
}

// --- bindings ---

// pickFreePortCandidate probes loopback outside any SQLite write transaction
// so net.Listen syscalls never stall the DB writer lock.
func pickFreePortCandidate(ctx context.Context, st *store.Store, skip map[int]bool) (int, error) {
	used, err := st.UsedProxyPorts(ctx)
	if err != nil {
		return 0, err
	}
	for p := proxyListenerBase; p < proxyListenerBase+proxyListenerSpan; p++ {
		if used[p] || skip[p] {
			continue
		}
		if mihomo.ProbePort(p) {
			continue
		}
		return p, nil
	}
	return 0, fmt.Errorf("没有可用的代理监听端口")
}

// SetBinding binds an instance to a node (or moves it to a new
// node). An existing binding keeps its listener port; a new
// binding gets a fresh allocation. This is the single binding
// write both pages use.
func (s *ProxyService) SetBinding(operationID, instanceID, nodeID string) (BindingView, error) {
	op := beginOp(s.Auditor, operationID, "代理", "proxy.binding_set", "instance", instanceID)
	view, err := s.setBinding(instanceID, nodeID)
	finishOp(op, err)
	s.notifyStateChange()
	return view, err
}

func (s *ProxyService) setBinding(instanceID, nodeID string) (BindingView, error) {
	ctx, cancel := proxyDBCtx()
	defer cancel()

	// Switching nodes on an already-bound instance keeps the same ListenPort so
	// Mihomo can hot-reload live without stopping a running browser. Creating a
	// brand-new binding still requires the instance to be at rest because
	// Chromium only reads --proxy-server at launch.
	existingBefore, berr := s.store.GetProxyBinding(ctx, instanceID)
	liveSwitch := berr == nil && existingBefore.ListenPort > 0 && existingBefore.NodeID != ""
	if berr != nil && !errors.Is(berr, store.ErrNotFound) {
		return BindingView{}, fmt.Errorf("读取实例现有代理绑定失败，已中止设置：%w", berr)
	}

	var (
		port    int
		node    model.ProxyNode
		srcName string
	)
	errPortTaken := errors.New("candidate port taken")
	run := func() error {
		skipPorts := map[int]bool{}
		var txErr error
		for range 8 {
			candidatePort := 0
			if !liveSwitch {
				p, perr := pickFreePortCandidate(ctx, s.store, skipPorts)
				if perr != nil {
					return perr
				}
				candidatePort = p
			}
			txErr = s.store.WithTx(ctx, func(tx *store.Store) error {
				if _, err := tx.GetInstance(ctx, instanceID); err != nil {
					return fmt.Errorf("实例不存在")
				}
				n, err := tx.GetProxyNode(ctx, nodeID)
				if err != nil {
					return fmt.Errorf("代理节点不存在")
				}
				node = n
				if cur, err := tx.GetProxyBinding(ctx, instanceID); err == nil {
					if liveSwitch && cur.ListenPort != existingBefore.ListenPort {
						return fmt.Errorf("实例代理绑定已变更，请重试")
					}
					port = cur.ListenPort
				} else if errors.Is(err, store.ErrNotFound) {
					if liveSwitch {
						return fmt.Errorf("实例代理绑定已变更，请重试")
					}
					used, uerr := tx.UsedProxyPorts(ctx)
					if uerr != nil {
						return uerr
					}
					if candidatePort <= 0 || used[candidatePort] {
						return errPortTaken
					}
					port = candidatePort
				} else {
					return fmt.Errorf("读取实例现有代理绑定失败，已中止设置：%w", err)
				}
				if err := tx.UpsertProxyBinding(ctx, model.InstanceProxyBinding{
					InstanceID: instanceID, NodeID: nodeID, ListenPort: port,
				}); err != nil {
					return err
				}
				if src, err := tx.GetProxySource(ctx, node.SourceID); err == nil {
					srcName = src.Name
				}
				return nil
			})
			if errors.Is(txErr, errPortTaken) {
				skipPorts[candidatePort] = true
				continue
			}
			break
		}
		if txErr != nil {
			if errors.Is(txErr, errPortTaken) {
				return fmt.Errorf("分配代理端口发生并发冲突，请重试")
			}
			return txErr
		}
		var dirtyGen uint64
		var wasDirtyBefore bool
		if liveSwitch && port > 0 {
			dirtyGen, wasDirtyBefore = s.markDirtyPortForSwitch(port)
		}
		res, err := s.markDesiredAndReloadDetailed(ctx)
		if err != nil && isMihomoConfigRejection(err) {
			if !liveSwitch {
				return formatConfigRejectionErr(res, err)
			}
			// Explicit Mihomo rejection on live switch: roll back SQLite to previous node
			// so DB, disk, and running core stay consistent without forcing restart.
			rolledBack := false
			rbCtx, rbCancel := proxyDBCtx()
			defer rbCancel()
			rbErr := s.store.WithTx(rbCtx, func(tx *store.Store) error {
				cur, gerr := tx.GetProxyBinding(rbCtx, instanceID)
				if gerr != nil {
					if errors.Is(gerr, store.ErrNotFound) {
						return nil
					}
					return gerr
				}
				if cur.NodeID != nodeID || cur.ListenPort != port {
					return nil
				}
				if uerr := tx.UpsertProxyBinding(rbCtx, existingBefore); uerr != nil {
					return uerr
				}
				rolledBack = true
				return nil
			})
			converged := false
			if rbErr == nil && rolledBack && res.prevRestored && res.epoch != 0 && res.targetGen != 0 && res.prevApplied == res.targetGen-1 {
				s.mu.Lock()
				if s.state == coreRunning && s.coreEpoch == res.epoch && s.desiredGen == res.targetGen && s.appliedGen == res.prevApplied {
					s.appliedGen = res.targetGen
					converged = true
				}
				s.mu.Unlock()
			}
			if converged && !wasDirtyBefore && port > 0 {
				// Rollback cleanly converged to the previous node and no prior/concurrent
				// dirty edit exists for this port: do not tear down its live tunnels.
				s.unmarkDirtyPortIfMatch(port, dirtyGen)
			}
			switch {
			case converged:
				return fmt.Errorf("代理核心拒绝新配置，已自动回滚至原节点：%w", err)
			case rbErr == nil && !rolledBack:
				return fmt.Errorf("代理核心拒绝新配置（检测到并发修改，未覆盖最新绑定）：%w", err)
			case rbErr != nil:
				return fmt.Errorf("代理核心拒绝新配置，但回滚本地记录失败（请重启代理核心以同步配置；%w）：%w", rbErr, err)
			case res.restoreErr != nil:
				return fmt.Errorf("代理核心拒绝新配置，但恢复原配置文件失败（请重启代理核心以同步配置；%w）：%w", res.restoreErr, err)
			default:
				return fmt.Errorf("代理核心拒绝新配置，但未能完整回滚（请重启代理核心以同步配置）：%w", err)
			}
		}
		return err
	}

	// Acquire InstanceService fileLock + verify AtRest BEFORE ProxyService locks
	// (strict Level 2 -> Level 7 reloadMu -> Level 8 s.mu DAG).
	if s.withInstanceAtRest != nil && !liveSwitch {
		if err := s.withInstanceAtRest(ctx, instanceID, "修改代理绑定", func(model.Instance) error {
			return run()
		}); err != nil {
			return BindingView{}, err
		}
	} else if err := run(); err != nil {
		return BindingView{}, err
	}

	return BindingView{
		InstanceID: instanceID, NodeID: nodeID, NodeName: node.Name,
		SourceName: srcName, ListenPort: port,
	}, nil
}

// ClearBinding removes an instance's binding (the instance
// connects directly afterwards). Clearing an unbound instance
// is a no-op.
func (s *ProxyService) ClearBinding(operationID, instanceID string) error {
	op := beginOp(s.Auditor, operationID, "代理", "proxy.binding_clear", "instance", instanceID)
	err := s.clearBinding(instanceID)
	finishOp(op, err)
	s.notifyStateChange()
	return err
}

func (s *ProxyService) clearBinding(instanceID string) error {
	ctx, cancel := proxyDBCtx()
	defer cancel()

	run := func() error {
		if err := s.store.DeleteProxyBinding(ctx, instanceID); err != nil {
			return err
		}
		return s.markDesiredAndReload(ctx)
	}

	if s.withInstanceAtRest != nil {
		// Unbound or missing instance: only skip AtRest when the instance is confirmed absent.
		if _, err := s.store.GetInstance(ctx, instanceID); err == nil {
			return s.withInstanceAtRest(ctx, instanceID, "取消代理绑定", func(model.Instance) error {
				return run()
			})
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
	}
	return run()
}

// WireProxy connects InstanceService's launch-time proxy lookup, deletion hook,
// and authoritative AtRest guards to ProxyService without exporting internal
// methods into Wails bindings.
func WireProxy(inst *InstanceService, proxy *ProxyService) {
	if inst == nil || proxy == nil {
		return
	}
	inst.EnsureProxyFor = proxy.ensureCoreForInstance
	inst.ProxyPortFor = proxy.proxyPortForInstance
	inst.onInstanceDeleted = proxy.onInstanceDeleted
	proxy.withInstanceAtRest = inst.withInstanceAtRest
	proxy.withInstancesAtRest = inst.withInstancesAtRest
}

// StartRecoveredCore starts the managed Mihomo core in the background when
// startup recovery detected running instances with proxy bindings. Call this
// AFTER app.New registers OnStateChange callbacks.
func StartRecoveredCore(inst *InstanceService, proxy *ProxyService) {
	if inst == nil || proxy == nil {
		return
	}
	proxy.ensureCoreForRecoveredInstances(inst.runningInstanceIDs())
}

// ensureCoreForRecoveredInstances auto-starts Mihomo in the background when
// startup recovery detects live browser instances that already have proxy
// bindings, so recovered browsers do not sit blackholed after an app restart.
func (s *ProxyService) ensureCoreForRecoveredInstances(runningIDs []string) {
	if len(runningIDs) == 0 || s.store == nil {
		return
	}
	ctx, cancel := proxyDBCtx()
	needCore := false
	for _, id := range runningIDs {
		b, err := s.store.GetProxyBinding(ctx, id)
		if err == nil && b.NodeID != "" {
			needCore = true
			break
		}
	}
	cancel()
	if !needCore {
		return
	}
	s.mu.Lock()
	if s.shuttingDown || s.state != coreStopped {
		s.mu.Unlock()
		return
	}
	s.bgWG.Add(1)
	s.mu.Unlock()
	lifecycle.SafeGo(s.log, "proxy.recover-core", func() {
		defer s.bgWG.Done()
		if err := s.ensureCoreReady(); err != nil {
			s.warnLog("proxy: auto-start core for recovered instances failed", "error", err)
		}
	})
}

// ensureCoreForInstance starts Mihomo on demand before InstanceService acquires
// fileLock so a bound instance never fails on cold launch and never holds
// fileLock during a 90s core startup.
func (s *ProxyService) ensureCoreForInstance(instanceID string) error {
	ctx, cancel := proxyDBCtx()
	b, err := s.store.GetProxyBinding(ctx, instanceID)
	cancel()
	if errors.Is(err, store.ErrNotFound) || err != nil || b.NodeID == "" {
		return nil
	}
	return s.ensureCoreReady()
}

func (s *ProxyService) onInstanceDeleted(ctx context.Context, instanceID string) {
	defer s.notifyStateChange()
	// Always bump desiredGen before attempting reload so even a canceled ctx
	// during coreStarting forces StartCore to reload after startup.
	if err := s.markDesiredAndReload(ctx); err != nil {
		s.warnLog("proxy: reload after instance delete failed", "instance", instanceID, "error", err)
	}
}

// proxyPortForInstance is the instance launch hook wired via
// WireProxy: it returns the loopback port the starting instance
// must use as its proxy, 0 for a direct connection, or an
// error refusing the launch when the instance is bound but
// the core cannot serve the binding right now. A bound
// instance never silently falls back to direct.
func (s *ProxyService) proxyPortForInstance(instanceID string) (int, error) {
	ctx, cancel := proxyDBCtx()
	defer cancel()
	b, err := s.store.GetProxyBinding(ctx, instanceID)
	if errors.Is(err, store.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("读取实例代理绑定失败：%w", err)
	}
	instName := instanceID
	if inst, err := s.store.GetInstance(ctx, instanceID); err == nil {
		instName = inst.Name
	}
	if b.NodeID == "" {
		return 0, fmt.Errorf("实例「%s」绑定的代理节点已失效，请重新选择代理节点或取消该实例的代理绑定", instName)
	}

	s.mu.Lock()
	state := s.state
	desired, applied := s.desiredGen, s.appliedGen
	mgr, cl, hasStartHook := s.manager, s.httpClient, s.startCoreFn != nil
	s.mu.Unlock()

	if state != coreRunning || !s.probeCoreHealthy(mgr, cl, hasStartHook) {
		return 0, fmt.Errorf("实例「%s」已绑定代理节点，但代理核心未启动；请先在代理配置页面启动核心，或取消该实例的代理绑定", instName)
	}
	if applied != desired {
		return 0, fmt.Errorf("实例「%s」的代理配置尚未成功重载到代理核心，请重启代理核心后重试", instName)
	}
	if !mihomo.ProbeListener(b.ListenPort) {
		return 0, fmt.Errorf("实例「%s」的代理监听端口 %d 未就绪，请重启代理核心后重试", instName, b.ListenPort)
	}
	return b.ListenPort, nil
}
