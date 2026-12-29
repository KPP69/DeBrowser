package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/KPP69/DeBrowser/internal/capture"
	"github.com/KPP69/DeBrowser/internal/cdp"
	"github.com/KPP69/DeBrowser/internal/lifecycle"
)

const syncWorldName = "debrowser-sync"

var errTargetForgotten = errors.New("目标页在附加过程中已关闭")

// pageTracker attaches to page targets of one CDP connection (single-flight
// per target), installs the isolated-world observer on the master side, and
// tracks target readiness and visibility.
type pageTracker struct {
	client  *cdp.Client
	master  bool
	onEvent func(targetID string, ev PageEvent)
	onReady func(targetID string)

	mu         sync.Mutex
	sessions   map[string]string // targetID -> sessionID
	bySession  map[string]string // reverse index (sessionID -> targetID) for O(1) event lookup
	mainFrames map[string]string // targetID -> main frameID
	// isoCtx records live execution context IDs created for syncWorldName per
	// session. Runtime.addBinding is scoped to executionContextName=syncWorldName
	// AND executionContextDestroyed/Cleared evict stale IDs so cross-origin
	// renderer swaps cannot reuse an old ID to forge events.
	isoCtx     map[string]map[int]bool
	attaching  map[string]*attachCall
	ready      map[string]bool
	visible    map[string]bool
	focused    map[string]bool
	visibleGen uint64

	log *slog.Logger
}

type attachCall struct {
	done      chan struct{}
	err       error
	forgotten bool
}

func newPageTracker(client *cdp.Client, master bool, onEvent func(string, PageEvent), onReady func(string)) *pageTracker {
	t := &pageTracker{
		client:     client,
		master:     master,
		onEvent:    onEvent,
		onReady:    onReady,
		sessions:   map[string]string{},
		bySession:  map[string]string{},
		mainFrames: map[string]string{},
		isoCtx:     map[string]map[int]bool{},
		attaching:  map[string]*attachCall{},
		ready:      map[string]bool{},
		visible:    map[string]bool{},
		focused:    map[string]bool{},
	}
	if client != nil {
		client.On("Runtime.bindingCalled", t.onBindingCalled)
		client.On("Runtime.executionContextCreated", t.onContextCreated)
		client.On("Runtime.executionContextDestroyed", t.onContextDestroyed)
		client.On("Runtime.executionContextsCleared", t.onContextsCleared)
	}
	return t
}

func (t *pageTracker) Session(targetID string) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	s, ok := t.sessions[targetID]
	return s, ok
}

func (t *pageTracker) targetOfSessionLocked(sessionID string) string {
	if tid, ok := t.bySession[sessionID]; ok {
		return tid
	}
	for id, sid := range t.sessions {
		if sid == sessionID {
			return id
		}
	}
	return ""
}

func (t *pageTracker) TargetOfSession(sessionID string) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	tid := t.targetOfSessionLocked(sessionID)
	return tid, tid != ""
}

func (t *pageTracker) IsReady(targetID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ready[targetID]
}

func (t *pageTracker) VisibleTarget() string {
	id, count := t.visibleState()
	if count != 1 {
		return ""
	}
	return id
}

func (t *pageTracker) visibleState() (string, int) {
	id, count, _ := t.visibleStateGen()
	return id, count
}

func (t *pageTracker) visibleStateGen() (string, int, uint64) {
	return t.resolveActiveTargetGen("")
}

// resolveActiveTargetGen resolves the active visible target:
//   - If exactly 1 target is visible, returns it.
//   - If multiple targets are visible (e.g. window.open popup alongside main window),
//     prefers the unique focused visible target, or retains currentActive if it is
//     still visible and no target currently has focus (avoiding alt-tab pause churn).
func (t *pageTracker) resolveActiveTargetGen(currentActive string) (string, int, uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	found := ""
	count := 0
	focusedID := ""
	focusedCount := 0
	for id, v := range t.visible {
		if v {
			count++
			if found == "" {
				found = id
			}
			if t.focused[id] {
				focusedCount++
				if focusedID == "" {
					focusedID = id
				}
			}
		}
	}
	if count == 1 {
		return found, 1, t.visibleGen
	}
	if count > 1 {
		if focusedCount == 1 {
			return focusedID, 1, t.visibleGen
		}
		if focusedCount == 0 && currentActive != "" && t.visible[currentActive] {
			return currentActive, 1, t.visibleGen
		}
	}
	return "", count, t.visibleGen
}

func (t *pageTracker) mainFrameOf(targetID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.mainFrames[targetID]
}

func (t *pageTracker) setMainFrame(targetID, frameID string) {
	if targetID == "" || frameID == "" {
		return
	}
	t.mu.Lock()
	if _, ok := t.sessions[targetID]; ok {
		t.mainFrames[targetID] = frameID
	}
	t.mu.Unlock()
}

func (t *pageTracker) Forget(targetID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	if call, ok := t.attaching[targetID]; ok {
		call.forgotten = true
	}
	sid := t.sessions[targetID]
	if sid != "" {
		delete(t.isoCtx, sid)
		delete(t.bySession, sid)
	}
	delete(t.sessions, targetID)
	delete(t.mainFrames, targetID)
	delete(t.ready, targetID)
	if _, had := t.visible[targetID]; had {
		delete(t.visible, targetID)
		delete(t.focused, targetID)
		t.visibleGen++
	} else {
		delete(t.focused, targetID)
	}
	return sid
}

func (t *pageTracker) forgetIfSession(targetID, sid string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sessions[targetID] != sid {
		return
	}
	delete(t.isoCtx, sid)
	delete(t.bySession, sid)
	delete(t.sessions, targetID)
	delete(t.mainFrames, targetID)
	delete(t.ready, targetID)
	if _, had := t.visible[targetID]; had {
		delete(t.visible, targetID)
		delete(t.focused, targetID)
		t.visibleGen++
	} else {
		delete(t.focused, targetID)
	}
}

// Attach attaches to targetID at most once concurrently (single-flight).
// Returning nil guarantees the target is fully attached and ready.
func (t *pageTracker) Attach(ctx context.Context, targetID string) error {
	t.mu.Lock()
	if _, ok := t.sessions[targetID]; ok && t.ready[targetID] {
		t.mu.Unlock()
		return nil
	}
	if call, ok := t.attaching[targetID]; ok {
		t.mu.Unlock()
		select {
		case <-call.done:
			return call.err
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	call := &attachCall{done: make(chan struct{})}
	t.attaching[targetID] = call
	t.mu.Unlock()

	err := t.attach(ctx, targetID, call)

	t.mu.Lock()
	if t.attaching[targetID] == call {
		delete(t.attaching, targetID)
	}
	call.err = err
	close(call.done)
	t.mu.Unlock()
	return err
}

func (t *pageTracker) attach(ctx context.Context, targetID string, call *attachCall) (err error) {
	raw, err := t.client.Call(ctx, "", "Target.attachToTarget", map[string]any{
		"targetId": targetID, "flatten": true,
	})
	if err != nil {
		return err
	}
	var attached struct {
		SessionID string `json:"sessionId"`
	}
	if err := json.Unmarshal(raw, &attached); err != nil || attached.SessionID == "" {
		return fmt.Errorf("附加到页面失败")
	}
	sid := attached.SessionID
	t.mu.Lock()
	if call.forgotten {
		t.mu.Unlock()
		dctx, dcancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _ = t.client.Call(dctx, "", "Target.detachFromTarget", map[string]any{"sessionId": sid})
		dcancel()
		return errTargetForgotten
	}
	t.sessions[targetID] = sid
	t.bySession[sid] = targetID
	t.mu.Unlock()
	// Roll back half-attached targets with an independent context so detach
	// still runs even if ctx was canceled mid-attach.
	defer func() {
		if err != nil {
			dctx, dcancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = t.client.Call(dctx, "", "Target.detachFromTarget", map[string]any{"sessionId": sid})
			dcancel()
			t.forgetIfSession(targetID, sid)
		}
	}()

	if _, err = t.client.Call(ctx, sid, "Page.enable", nil); err != nil {
		return err
	}
	if _, err = t.client.Call(ctx, sid, "Runtime.enable", nil); err != nil {
		return err
	}
	if t.master {
		if _, err = t.client.Call(ctx, sid, "Runtime.addBinding", map[string]any{
			"name":                 capture.BindingName,
			"executionContextName": syncWorldName,
		}); err != nil {
			return err
		}
		if _, err = t.client.Call(ctx, sid, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
			"source": capture.Script, "worldName": syncWorldName,
		}); err != nil {
			return err
		}
	}
	raw, err = t.client.Call(ctx, sid, "Page.getFrameTree", nil)
	if err != nil {
		return err
	}
	var tree struct {
		FrameTree struct {
			Frame struct {
				ID string `json:"id"`
			} `json:"frame"`
		} `json:"frameTree"`
	}
	if err = json.Unmarshal(raw, &tree); err != nil || tree.FrameTree.Frame.ID == "" {
		return fmt.Errorf("读取页面框架失败")
	}
	t.mu.Lock()
	if call.forgotten || t.sessions[targetID] != sid {
		t.mu.Unlock()
		return errTargetForgotten
	}
	t.mainFrames[targetID] = tree.FrameTree.Frame.ID
	t.mu.Unlock()
	if t.master {
		if err = t.installInExistingWorld(ctx, targetID, sid, call); err != nil {
			return fmt.Errorf("在主实例页面安装观察脚本失败：%w", err)
		}
	}
	t.mu.Lock()
	if call.forgotten || t.sessions[targetID] != sid {
		t.mu.Unlock()
		return errTargetForgotten
	}
	t.ready[targetID] = true
	t.mu.Unlock()
	if t.onReady != nil {
		onReady := t.onReady
		lifecycle.SafeGo(nil, "sync.pageOnReady", func() { onReady(targetID) })
	}
	return nil
}

func (t *pageTracker) installInExistingWorld(ctx context.Context, targetID, sid string, call *attachCall) error {
	frameID := t.mainFrameOf(targetID)
	if frameID == "" {
		return fmt.Errorf("页面主框架未知")
	}
	raw, err := t.client.Call(ctx, sid, "Page.createIsolatedWorld", map[string]any{
		"frameId": frameID, "worldName": syncWorldName, "grantUniversalAccess": false,
	})
	if err != nil {
		return err
	}
	var world struct {
		ExecutionContextID int `json:"executionContextId"`
	}
	if err := json.Unmarshal(raw, &world); err != nil || world.ExecutionContextID == 0 {
		return fmt.Errorf("创建页面隔离执行环境失败")
	}
	t.mu.Lock()
	if call.forgotten || t.sessions[targetID] != sid {
		t.mu.Unlock()
		return errTargetForgotten
	}
	if t.isoCtx[sid] == nil {
		t.isoCtx[sid] = map[int]bool{}
	}
	t.isoCtx[sid][world.ExecutionContextID] = true
	t.mu.Unlock()
	_, err = t.client.Call(ctx, sid, "Runtime.evaluate", map[string]any{
		"expression": capture.Script, "contextId": world.ExecutionContextID,
	})
	return err
}

func (t *pageTracker) onContextCreated(ev cdp.Event) {
	if !t.master || ev.SessionID == "" {
		return
	}
	var p struct {
		Context struct {
			ID   int    `json:"id"`
			Name string `json:"name"`
		} `json:"context"`
	}
	if err := json.Unmarshal(ev.Params, &p); err != nil || p.Context.Name != syncWorldName || p.Context.ID == 0 {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.targetOfSessionLocked(ev.SessionID) == "" {
		return
	}
	if t.isoCtx[ev.SessionID] == nil {
		t.isoCtx[ev.SessionID] = map[int]bool{}
	}
	t.isoCtx[ev.SessionID][p.Context.ID] = true
}

func (t *pageTracker) onContextDestroyed(ev cdp.Event) {
	if !t.master || ev.SessionID == "" {
		return
	}
	var p struct {
		ExecutionContextID int `json:"executionContextId"`
	}
	if err := json.Unmarshal(ev.Params, &p); err != nil || p.ExecutionContextID == 0 {
		return
	}
	t.mu.Lock()
	if ctxs := t.isoCtx[ev.SessionID]; ctxs != nil {
		delete(ctxs, p.ExecutionContextID)
		if len(ctxs) == 0 {
			delete(t.isoCtx, ev.SessionID)
		}
	}
	t.mu.Unlock()
}

func (t *pageTracker) onContextsCleared(ev cdp.Event) {
	if !t.master || ev.SessionID == "" {
		return
	}
	t.mu.Lock()
	delete(t.isoCtx, ev.SessionID)
	t.mu.Unlock()
}

func (t *pageTracker) onBindingCalled(ev cdp.Event) {
	var p struct {
		Name               string `json:"name"`
		Payload            string `json:"payload"`
		ExecutionContextID int    `json:"executionContextId"`
	}
	if err := json.Unmarshal(ev.Params, &p); err != nil || p.Name != capture.BindingName {
		return
	}
	var pageEv PageEvent
	if err := json.Unmarshal([]byte(p.Payload), &pageEv); err != nil {
		return
	}
	t.mu.Lock()
	targetID := t.targetOfSessionLocked(ev.SessionID)
	if targetID == "" {
		t.mu.Unlock()
		return
	}
	if !t.isoCtx[ev.SessionID][p.ExecutionContextID] {
		t.mu.Unlock()
		if t.log != nil {
			t.log.Warn("同步上报来自未知执行环境，已丢弃", "session", shortSessionID(ev.SessionID))
		}
		return
	}
	if pageEv.Kind == "visibility" {
		t.visible[targetID] = pageEv.Visible
		t.focused[targetID] = pageEv.Visible && pageEv.Focused
		t.visibleGen++
	}
	t.mu.Unlock()
	pageEv.Source = targetID
	if t.onEvent != nil {
		t.onEvent(targetID, pageEv)
	}
}

func shortSessionID(sid string) string {
	if len(sid) > 8 {
		return sid[:8]
	}
	return sid
}
