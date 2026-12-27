package service

// Instance -> node bindings and listener port allocation.

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/KPP69/DeBrowser/internal/mihomo"
	"github.com/KPP69/DeBrowser/internal/model"
	"github.com/KPP69/DeBrowser/internal/store"
)

const (
	proxyListenerBase = 21001
	proxyListenerSpan = 1000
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

// allocateFreePort picks the lowest free listener port not held by another
// binding in SQLite and not occupied on loopback (<0.1ms per check via net.Listen).
func allocateFreePort(ctx context.Context, st *store.Store) (int, error) {
	used, err := st.UsedProxyPorts(ctx)
	if err != nil {
		return 0, err
	}
	for p := proxyListenerBase; p < proxyListenerBase+proxyListenerSpan; p++ {
		if used[p] {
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
	liveSwitch := berr == nil && existingBefore.ListenPort > 0
	if berr != nil && !errors.Is(berr, store.ErrNotFound) {
		return BindingView{}, fmt.Errorf("读取实例现有代理绑定失败，已中止设置：%w", berr)
	}

	var (
		port    int
		node    model.ProxyNode
		srcName string
	)
	run := func() error {
		if err := s.store.WithTx(ctx, func(tx *store.Store) error {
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
				p, err := allocateFreePort(ctx, tx)
				if err != nil {
					return err
				}
				port = p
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
		}); err != nil {
			return err
		}
		err := s.markDesiredAndReload(ctx)
		if err != nil && liveSwitch {
			var stErr *mihomo.HTTPStatusError
			if errors.As(err, &stErr) && stErr.StatusCode != http.StatusUnauthorized && stErr.StatusCode != http.StatusForbidden {
				// Explicit Mihomo rejection: roll back SQLite to previous node so
				// DB, disk, and running core stay consistent without forcing restart.
				_ = s.store.WithTx(ctx, func(tx *store.Store) error {
					cur, gerr := tx.GetProxyBinding(ctx, instanceID)
					if gerr != nil || cur.NodeID != nodeID || cur.ListenPort != port {
						return nil
					}
					return tx.UpsertProxyBinding(ctx, existingBefore)
				})
				s.mu.Lock()
				if s.state == coreRunning && s.desiredGen == s.appliedGen+1 {
					s.appliedGen = s.desiredGen
				}
				s.mu.Unlock()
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
		// Unbound or missing instance: only enforce AtRest when the instance exists.
		if _, err := s.store.GetInstance(ctx, instanceID); err == nil {
			return s.withInstanceAtRest(ctx, instanceID, "取消代理绑定", func(model.Instance) error {
				return run()
			})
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
	inst.ProxyPortFor = proxy.proxyPortForInstance
	inst.onInstanceDeleted = proxy.onInstanceDeleted
	proxy.withInstanceAtRest = inst.withInstanceAtRest
	proxy.withInstancesAtRest = inst.withInstancesAtRest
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
