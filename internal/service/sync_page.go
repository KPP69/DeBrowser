package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/KPP69/DeBrowser/internal/capture"
	"github.com/KPP69/DeBrowser/internal/cdp"
)

// syncWorldName is the isolated world the observer script runs in.
// Each session generates a random binding name scoped strictly to
// syncWorldName via Runtime.addBinding({name, executionContextName}),
// so the page's main world cannot see, probe, or forge events.
const syncWorldName = "debrowser-sync"

const maxBindingPayloadBytes = 16 << 10 // 16 KB

func randomBindingName() string {
	buf := make([]byte, 12)
	if _, err := rand.Read(buf); err != nil {
		return capture.BindingName
	}
	return "__db_" + hex.EncodeToString(buf)
}

type pageTracker struct {
	client      *cdp.Client
	master      bool
	bindingName string
	onEvent     func(targetID string, ev PageEvent)
	onReady     func(targetID string)

	mu           sync.Mutex
	sessions     map[string]string // targetID -> sessionID
	mainFrames   map[string]string // targetID -> main frameID
	isoCtx       map[string]map[int]bool
	attaching    map[string]*attachCall
	ready        map[string]bool
	visible      map[string]bool
	lastDropWarn time.Time

	log *slog.Logger
}

type attachCall struct {
	done chan struct{}
	err  error
}

func newPageTracker(client *cdp.Client, master bool, onEvent func(string, PageEvent), onReady func(string)) *pageTracker {
	t := &pageTracker{
		client:      client,
		master:      master,
		bindingName: randomBindingName(),
		onEvent:     onEvent,
		onReady:     onReady,
		sessions:    map[string]string{},
		mainFrames:  map[string]string{},
		isoCtx:      map[string]map[int]bool{},
		attaching:   map[string]*attachCall{},
		ready:       map[string]bool{},
		visible:     map[string]bool{},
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

func (t *pageTracker) IsReady(targetID string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.ready[targetID]
}

func (t *pageTracker) WaitReady(ctx context.Context, targetID string) error {
	for {
		if t.IsReady(targetID) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

func (t *pageTracker) VisibleTarget() string {
	id, count := t.visibleState()
	if count != 1 {
		return ""
	}
	return id
}

func (t *pageTracker) visibleState() (string, int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	found := ""
	count := 0
	for id, v := range t.visible {
		if !v {
			continue
		}
		count++
		if found == "" {
			found = id
		}
	}
	if count != 1 {
		return "", count
	}
	return found, count
}

func (t *pageTracker) mainFrameOf(targetID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.mainFrames[targetID]
}

func (t *pageTracker) Forget(targetID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if sid, ok := t.sessions[targetID]; ok {
		delete(t.isoCtx, sid)
	}
	delete(t.sessions, targetID)
	delete(t.mainFrames, targetID)
	delete(t.ready, targetID)
	delete(t.visible, targetID)
}

func (t *pageTracker) Attach(ctx context.Context, targetID string) error {
	t.mu.Lock()
	if _, ok := t.sessions[targetID]; ok {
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

	err := t.attach(ctx, targetID)

	t.mu.Lock()
	delete(t.attaching, targetID)
	call.err = err
	close(call.done)
	if err != nil {
		delete(t.sessions, targetID)
		delete(t.mainFrames, targetID)
		delete(t.ready, targetID)
	}
	t.mu.Unlock()
	return err
}

func (t *pageTracker) attach(ctx context.Context, targetID string) (err error) {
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
	t.sessions[targetID] = sid
	t.mu.Unlock()
	defer func() {
		if err != nil {
			dctx, dcancel := context.WithTimeout(context.Background(), 3*time.Second)
			_, _ = t.client.Call(dctx, "", "Target.detachFromTarget", map[string]any{"sessionId": sid})
			dcancel()
			t.mu.Lock()
			delete(t.sessions, targetID)
			delete(t.mainFrames, targetID)
			delete(t.isoCtx, sid)
			delete(t.ready, targetID)
			t.mu.Unlock()
		}
	}()

	if _, err := t.client.Call(ctx, sid, "Page.enable", nil); err != nil {
		return err
	}
	if _, err := t.client.Call(ctx, sid, "Runtime.enable", nil); err != nil {
		return err
	}
	if t.master {
		// Scoped strictly to syncWorldName so the page's main world
		// never sees the binding identifier.
		if _, err := t.client.Call(ctx, sid, "Runtime.addBinding", map[string]any{
			"name":                 t.bindingName,
			"executionContextName": syncWorldName,
		}); err != nil {
			return err
		}
		if _, err := t.client.Call(ctx, sid, "Page.addScriptToEvaluateOnNewDocument", map[string]any{
			"source":    capture.ScriptFor(t.bindingName),
			"worldName": syncWorldName,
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
	if err := json.Unmarshal(raw, &tree); err != nil || tree.FrameTree.Frame.ID == "" {
		return fmt.Errorf("读取页面框架失败")
	}
	t.mu.Lock()
	t.mainFrames[targetID] = tree.FrameTree.Frame.ID
	t.ready[targetID] = true
	t.mu.Unlock()
	if t.master {
		if err := t.installInExistingWorld(ctx, targetID, sid); err != nil {
			return fmt.Errorf("在主实例页面安装观察脚本失败：%w", err)
		}
	}
	if t.onReady != nil {
		go t.onReady(targetID)
	}
	return nil
}

func (t *pageTracker) installInExistingWorld(ctx context.Context, targetID, sid string) error {
	t.mu.Lock()
	frameID := t.mainFrames[targetID]
	t.mu.Unlock()
	if frameID == "" {
		return fmt.Errorf("页面主框架未知")
	}
	raw, err := t.client.Call(ctx, sid, "Page.createIsolatedWorld", map[string]any{
		"frameId": frameID, "worldName": syncWorldName, "grantUniveralAccess": false,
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
	if t.isoCtx[sid] == nil {
		t.isoCtx[sid] = map[int]bool{}
	}
	t.isoCtx[sid][world.ExecutionContextID] = true
	t.mu.Unlock()
	if _, err := t.client.Call(ctx, sid, "Runtime.evaluate", map[string]any{
		"expression": capture.ScriptFor(t.bindingName),
		"contextId":  world.ExecutionContextID,
	}); err != nil {
		return err
	}
	return nil
}

func (t *pageTracker) onContextCreated(ev cdp.Event) {
	if !t.master {
		return
	}
	var p struct {
		Context struct {
			ID      int    `json:"id"`
			Name    string `json:"name"`
			AuxData struct {
				FrameID   string `json:"frameId"`
				IsDefault bool   `json:"isDefault"`
				Type      string `json:"type"`
			} `json:"auxData"`
		} `json:"context"`
	}
	if err := json.Unmarshal(ev.Params, &p); err != nil {
		return
	}
	if p.Context.Name != syncWorldName || p.Context.ID == 0 || ev.SessionID == "" {
		return
	}
	if p.Context.AuxData.IsDefault {
		return
	}
	if p.Context.AuxData.Type != "" && p.Context.AuxData.Type != "isolated" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	targetID := ""
	for id, sid := range t.sessions {
		if sid == ev.SessionID {
			targetID = id
			break
		}
	}
	if targetID == "" {
		return
	}
	// If main frame is known, reject sub-frame contexts when frameId is supplied and mismatched.
	if mainFrame := t.mainFrames[targetID]; mainFrame != "" && p.Context.AuxData.FrameID != "" && p.Context.AuxData.FrameID != mainFrame {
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
	if m := t.isoCtx[ev.SessionID]; m != nil {
		delete(m, p.ExecutionContextID)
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
	if err := json.Unmarshal(ev.Params, &p); err != nil || p.Name != t.bindingName {
		return
	}
	// Check payload size and execution context BEFORE unmarshaling payload JSON.
	if len(p.Payload) > maxBindingPayloadBytes {
		return
	}
	t.mu.Lock()
	targetID := ""
	for id, sid := range t.sessions {
		if sid == ev.SessionID {
			targetID = id
			break
		}
	}
	if targetID == "" {
		t.mu.Unlock()
		return
	}
	if !t.isoCtx[ev.SessionID][p.ExecutionContextID] {
		now := time.Now()
		shouldWarn := t.log != nil && now.Sub(t.lastDropWarn) >= 5*time.Second
		if shouldWarn {
			t.lastDropWarn = now
		}
		t.mu.Unlock()
		if shouldWarn {
			t.log.Warn("同步上报来自未知执行环境，已丢弃",
				"session", shortSessionID(ev.SessionID))
		}
		return
	}
	t.mu.Unlock()

	var pageEv PageEvent
	if err := json.Unmarshal([]byte(p.Payload), &pageEv); err != nil {
		return
	}
	if pageEv.Kind == "visibility" {
		t.mu.Lock()
		t.visible[targetID] = pageEv.Visible
		t.mu.Unlock()
	}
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
