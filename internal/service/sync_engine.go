package service

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/KPP69/DeBrowser/internal/cdp"
	"github.com/KPP69/DeBrowser/internal/lifecycle"
)

// wireMaster installs the master connection's session-level
// handlers: target lifecycle, navigation, dialogs and
// connection loss. Page input events arrive through the
// tracker callback (onMasterEvent).
func (s *SyncService) wireMaster(sess *syncSession) {
	client := sess.masterClient

	client.On("Target.targetCreated", func(ev cdp.Event) {
		var p struct {
			TargetInfo struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
				URL      string `json:"url"`
				OpenerID string `json:"openerId"`
			} `json:"targetInfo"`
		}
		if err := json.Unmarshal(ev.Params, &p); err != nil || p.TargetInfo.Type != "page" {
			return
		}
		tid := p.TargetInfo.TargetID
		// Record first: the URL at creation time is often
		// still empty for a new tab. offerTarget below only
		// creates follower tabs once the URL is known.
		sess.noteTargetURL(tid, p.TargetInfo.URL)
		openerID := p.TargetInfo.OpenerID
		waitPopupGrace := openerID != ""
		if openerID != "" {
			sess.registerMasterPopup(tid, openerID, p.TargetInfo.URL)
		} else if sess.recentModClick() {
			waitPopupGrace = true
			sess.registerMasterPopup(tid, "", p.TargetInfo.URL)
		}
		var graceDeadline time.Time
		if waitPopupGrace {
			// Register grace synchronously before spawning Attach so
			// Target.targetInfoChanged cannot bypass popup pairing while Attach is in flight.
			graceDeadline = time.Now().Add(popupPairingWindow)
			sess.setPopupGrace(tid, graceDeadline)
		}
		lifecycle.SafeGo(nil, "sync.attachMasterTarget", func() {
			if waitPopupGrace {
				defer sess.clearPopupGrace(tid)
			}
			ctx, cancel := context.WithTimeout(sess.ctx, 10*time.Second)
			defer cancel()
			if err := sess.masterTrack.Attach(ctx, tid); err != nil {
				return
			}
			if !sess.hasTargetURL(tid) {
				// Target was destroyed while Attach was in flight.
				if sid := sess.masterTrack.Forget(tid); sid != "" {
					dctx, dcancel := context.WithTimeout(context.Background(), 3*time.Second)
					_, _ = client.Call(dctx, "", "Target.detachFromTarget", map[string]any{"sessionId": sid})
					dcancel()
				}
				return
			}
			if !sess.live() {
				return
			}
			if waitPopupGrace {
				// Wait for the remaining popup pairing window so followers can open and
				// pair their own popup/tab from the mirrored click before offerTarget.
				if rem := time.Until(graceDeadline); rem > 0 {
					timer := time.NewTimer(rem)
					select {
					case <-sess.ctx.Done():
						timer.Stop()
						return
					case <-timer.C:
					}
				}
				sess.clearPopupGrace(tid)
				if !sess.hasTargetURL(tid) || !sess.live() {
					return
				}
			}
			// A user-created tab becomes a follower tab
			// exactly once: offerTarget is URL-gated and skips
			// already-paired followers.
			sess.offerTarget(tid)
		})
	})

	// A target's URL typically becomes final only AFTER
	// creation (a new tab starts empty, then resolves to its
	// real URL). That update is what releases the pending
	// follower creation — no timers, no guessing.
	client.On("Target.targetInfoChanged", func(ev cdp.Event) {
		var p struct {
			TargetInfo struct {
				TargetID string `json:"targetId"`
				Type     string `json:"type"`
				URL      string `json:"url"`
			} `json:"targetInfo"`
		}
		if err := json.Unmarshal(ev.Params, &p); err != nil || p.TargetInfo.Type != "page" {
			return
		}
		tid := p.TargetInfo.TargetID
		if !sess.hasTargetURL(tid) {
			// Target was never tracked or already destroyed; never resurrect it.
			return
		}
		wasKnown := sess.targetURL(tid) != ""
		sess.noteTargetURL(tid, p.TargetInfo.URL)
		sess.updateMasterPopupURL(tid, p.TargetInfo.URL)
		if !wasKnown && sess.live() && !sess.inPopupGrace(tid) {
			sess.offerTarget(tid)
		}
	})

	client.On("Target.targetDestroyed", func(ev cdp.Event) {
		var p struct {
			TargetID string `json:"targetId"`
		}
		if err := json.Unmarshal(ev.Params, &p); err != nil {
			return
		}
		sess.forgetTargetURL(p.TargetID)
		sess.clearPopupGrace(p.TargetID)
		sess.forgetMasterPopup(p.TargetID)
		sess.navMu.Lock()
		delete(sess.navHist, p.TargetID)
		sess.navMu.Unlock()
		sid := sess.masterTrack.Forget(p.TargetID)
		sess.dropDialogTarget("master", p.TargetID)
		if sid != "" {
			sess.dropDialogTarget("master", sid)
		}
		sess.forEachFollower(func(w *followerWorker) {
			w.enqueue(PageEvent{Kind: "targetclosed", Source: p.TargetID})
		})
		sess.mu.Lock()
		if sess.activeTarget == p.TargetID {
			sess.activeTarget = ""
		}
		sess.mu.Unlock()
		sess.refreshActive()
	})

	client.On("Page.frameStartedNavigating", func(ev cdp.Event) {
		s.onMasterNavigation(sess, ev)
	})
	client.On("Page.frameNavigated", func(ev cdp.Event) {
		s.onMasterFrameNavigated(sess, ev)
	})
	client.On("Page.navigatedWithinDocument", func(ev cdp.Event) {
		s.onMasterNavigatedWithinDocument(sess, ev)
	})

	// A JavaScript dialog on the master pauses dispatch until
	// it closes (or its tab closes), so no mirrored action can
	// land behind it and a destroyed tab never freezes sync.
	client.On("Page.javascriptDialogOpening", func(ev cdp.Event) {
		tid, ok := sess.masterTrack.TargetOfSession(ev.SessionID)
		if !ok {
			return
		}
		sess.openDialog("master", tid)
	})
	client.On("Page.javascriptDialogClosed", func(ev cdp.Event) {
		if tid, ok := sess.masterTrack.TargetOfSession(ev.SessionID); ok {
			sess.closeDialog("master", tid)
		}
		if ev.SessionID != "" {
			sess.closeDialog("master", ev.SessionID)
		}
	})

	lifecycle.SafeGo(nil, "sync.masterDisconnectWatch", func() {
		<-client.Done()
		// Wait until the connection's dispatcher has
		// delivered every event it received before the
		// disconnect — including a final targetDestroyed
		// for the last tab — so those closures are queued
		// on the followers BEFORE teardown closes any
		// worker. Each worker then drains its queued
		// closures on close, so a destruction that raced
		// the disconnect is still mirrored. If the master
		// process itself is confirmed gone,
		// teardownMasterGone additionally closes every
		// mapped counterpart whose destruction event
		// never arrived at all.
		<-client.EventsDrained()
		sess.mu.Lock()
		down := !sess.tornDown
		sess.mu.Unlock()
		if down {
			s.teardownMasterGone(sess, "主实例的调试连接已断开")
		}
	})
}

// onMasterNavigation translates a confirmed main-frame
// navigation of the master's ACTIVE target into follower
// operations. The URL itself never leaves session memory.
func (s *SyncService) onMasterNavigation(sess *syncSession, ev cdp.Event) {
	var p struct {
		FrameID        string `json:"frameId"`
		LoaderID       string `json:"loaderId"`
		URL            string `json:"url"`
		NavigationType string `json:"navigationType"`
	}
	if err := json.Unmarshal(ev.Params, &p); err != nil {
		return
	}
	sess.mu.Lock()
	active := sess.activeTarget
	sess.mu.Unlock()
	if active == "" || ev.SessionID == "" {
		return
	}
	if sid, ok := sess.masterTrack.Session(active); !ok || sid != ev.SessionID {
		return // not the active target's session
	}
	// Only the main frame drives navigation sync.
	if frameID := sess.masterTrack.mainFrameOf(active); frameID == "" || frameID != p.FrameID {
		return
	}
	sess.dispatchMu.RLock()
	defer sess.dispatchMu.RUnlock()
	live, epoch := sess.liveEpoch()
	if !live {
		return
	}
	// Only mirror explicit reloads here; all other navigations (form POST,
	// link clicks, OAuth redirects, SPA history moves, address-bar typed URLs)
	// are handled safely by mirrored input or Page.frameNavigated /
	// Page.navigatedWithinDocument so we never abort in-flight POSTs or
	// clobber per-account params. Return BEFORE claimNavLoader so frameNavigated
	// can still claim loaderId for typed/bookmark navigations.
	switch p.NavigationType {
	case "reload", "reloadBypassingCache", "Reload", "ReloadBypassingCache":
	default:
		return
	}
	if !sess.claimNavLoader(p.LoaderID) {
		return
	}

	ev2 := PageEvent{Kind: "reload", Source: active, Epoch: epoch}
	sess.forEachFollower(func(w *followerWorker) {
		w.enqueue(ev2)
	})
}

func (sess *syncSession) claimNavLoader(loaderID string) bool {
	sess.navMu.Lock()
	defer sess.navMu.Unlock()
	now := time.Now()
	if sess.navSeen == nil {
		sess.navSeen = map[string]time.Time{}
	}
	for k, at := range sess.navSeen {
		if now.Sub(at) > 15*time.Second {
			delete(sess.navSeen, k)
		}
	}
	if loaderID != "" {
		if _, dup := sess.navSeen[loaderID]; dup {
			return false
		}
		sess.navSeen[loaderID] = now
	}
	return true
}

// onMasterFrameNavigated handles stable CDP Page.frameNavigated events for
// address-bar/bookmark navigations and back/forward history moves.
func (s *SyncService) onMasterFrameNavigated(sess *syncSession, ev cdp.Event) {
	var p struct {
		Type  string `json:"type"`
		Frame struct {
			ID       string `json:"id"`
			ParentID string `json:"parentId"`
			LoaderID string `json:"loaderId"`
			URL      string `json:"url"`
		} `json:"frame"`
	}
	if err := json.Unmarshal(ev.Params, &p); err != nil || p.Frame.ParentID != "" {
		return
	}
	// Ignore non-primary navigation types (e.g. prerender) so they cannot hijack mainFrames.
	if p.Type != "" && p.Type != "Navigation" && p.Type != "BackForwardCacheRestore" {
		return
	}
	sess.mu.Lock()
	active := sess.activeTarget
	client := sess.masterClient
	sess.mu.Unlock()
	if active == "" || ev.SessionID == "" || client == nil {
		return
	}
	if sid, ok := sess.masterTrack.Session(active); !ok || sid != ev.SessionID {
		return
	}
	// Update mainFrames on top-level cross-origin/COOP/BFcache frame ID swaps.
	if p.Frame.ID != "" {
		sess.masterTrack.setMainFrame(active, p.Frame.ID)
	}
	loaderID := p.Frame.LoaderID
	if p.Type == "BackForwardCacheRestore" {
		// BFCache restores reuse the original loaderId, which may still sit in navSeen.
		loaderID = ""
	}
	s.syncMasterNavigationHistory(sess, client, active, ev.SessionID, loaderID, true)
}

func (s *SyncService) onMasterNavigatedWithinDocument(sess *syncSession, ev cdp.Event) {
	var p struct {
		FrameID string `json:"frameId"`
		URL     string `json:"url"`
	}
	if err := json.Unmarshal(ev.Params, &p); err != nil {
		return
	}
	sess.mu.Lock()
	active := sess.activeTarget
	client := sess.masterClient
	sess.mu.Unlock()
	if active == "" || ev.SessionID == "" || client == nil {
		return
	}
	if sid, ok := sess.masterTrack.Session(active); !ok || sid != ev.SessionID {
		return
	}
	if frameID := sess.masterTrack.mainFrameOf(active); frameID == "" || frameID != p.FrameID {
		return
	}
	s.syncMasterNavigationHistory(sess, client, active, ev.SessionID, "", false)
}

func (s *SyncService) syncMasterNavigationHistory(sess *syncSession, client *cdp.Client, active, sessionID, loaderID string, allowTypedNavigate bool) {
	lifecycle.SafeGo(nil, "sync.masterFrameNavigated", func() {
		sess.navFetchMu.Lock()
		defer sess.navFetchMu.Unlock()

		hctx, cancel := context.WithTimeout(sess.ctx, 1500*time.Millisecond)
		defer cancel()
		raw, err := client.Call(hctx, sessionID, "Page.getNavigationHistory", nil)
		if err != nil {
			return
		}
		var hist struct {
			CurrentIndex int `json:"currentIndex"`
			Entries      []struct {
				ID             int    `json:"id"`
				URL            string `json:"url"`
				TransitionType string `json:"transitionType"`
			} `json:"entries"`
		}
		if err := json.Unmarshal(raw, &hist); err != nil ||
			hist.CurrentIndex < 0 || hist.CurrentIndex >= len(hist.Entries) {
			return
		}
		cur := hist.Entries[hist.CurrentIndex]
		newEntries := make(map[int]int, len(hist.Entries))
		for i, e := range hist.Entries {
			newEntries[e.ID] = i
		}

		sess.mu.Lock()
		stillActive := sess.activeTarget == active
		sess.mu.Unlock()
		if !stillActive || !sess.hasTargetURL(active) {
			return
		}

		sess.navMu.Lock()
		if sess.navHist == nil {
			sess.navHist = map[string]masterNavState{}
		}
		prev, hadPrev := sess.navHist[active]
		if hadPrev && prev.curID == cur.ID && prev.index == hist.CurrentIndex {
			sess.navMu.Unlock()
			return
		}
		sess.navHist[active] = masterNavState{index: hist.CurrentIndex, curID: cur.ID, entries: newEntries}
		sess.navMu.Unlock()

		var historyDelta int
		if hadPrev {
			if _, wasInPrior := prev.entries[cur.ID]; wasInPrior && hist.CurrentIndex != prev.index {
				historyDelta = hist.CurrentIndex - prev.index
			}
		}

		sess.dispatchMu.RLock()
		defer sess.dispatchMu.RUnlock()
		live, epoch := sess.liveEpoch()
		if !live {
			return
		}
		var ev2 PageEvent
		if historyDelta != 0 {
			ev2 = PageEvent{Kind: "historydelta", Source: active, Delta: historyDelta, Epoch: epoch}
		} else if allowTypedNavigate {
			if loaderID != "" && !sess.claimNavLoader(loaderID) {
				return
			}
			switch cur.TransitionType {
			case "typed", "auto_bookmark", "generated", "keyword":
				ev2 = PageEvent{Kind: "navigate", Source: active, Text: cur.URL, Epoch: epoch}
			default:
				return
			}
		} else {
			return
		}
		sess.forEachFollower(func(w *followerWorker) {
			w.enqueue(ev2)
		})
	})
}

// onMasterEvent is the tracker's page-event callback.
func (s *SyncService) onMasterEvent(sess *syncSession, targetID string, ev PageEvent) {
	if ev.Kind == "visibility" {
		sess.refreshActive()
		return
	}
	if (ev.Kind == "pointerdown" || ev.Kind == "pointerup") && (ev.Button == 1 || ev.Ctrl || ev.Meta || ev.Shift) {
		sess.noteModClick()
	}
	sess.mu.Lock()
	active := sess.activeTarget
	sess.mu.Unlock()
	if targetID != active {
		return // only the confirmed active page is a source
	}
	if ev.Kind == "blur" {
		sess.forEachFollower(func(w *followerWorker) {
			w.enqueue(PageEvent{Kind: "release", Source: targetID})
		})
		return
	}
	sess.dispatch(ev)
}

// watchdog re-verifies participant identities: the master
// failing ends the session; a follower failing is isolated.
func (s *SyncService) watchdog(sess *syncSession) {
	// A panic in the watchdog must not crash the application; end
	// the session and record the failure instead.
	defer func() {
		if r := recover(); r != nil {
			if s.Auditor != nil {
				s.Auditor.RecordError("同步", "watchdog 崩溃", fmt.Errorf("%v", r),
					"internal_error", "internal", "同步内部错误，已停止")
			}
			s.teardown(sess, "同步内部错误，已停止")
		}
	}()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-sess.ctx.Done():
			return
		case <-tick.C:
			if !s.instances.verifySyncIdentity(sess.master) {
				s.teardownMasterGone(sess, "主实例已退出或身份无法确认")
				return
			}
			totalFollowers := 0
			healthyFollowers := 0
			sess.forEachFollower(func(w *followerWorker) {
				totalFollowers++
				if w.isFailed() {
					return
				}
				if !s.instances.verifySyncIdentity(w.identity) {
					w.markFailed("实例已退出或身份无法确认")
					return
				}
				healthyFollowers++
			})
			if totalFollowers > 0 && healthyFollowers == 0 {
				s.teardown(sess, "所有跟随实例均已断开或失效")
				return
			}

			// Window sizes can change while sync runs (user resize,
			// arrangement, DPI change). Re-read both viewports so the
			// coordinate scaling stays correct; scheduleViewportRefresh is
			// single-flight and runs off this goroutine.
			if sess.activeTargetID() != "" {
				sess.scheduleViewportRefresh()
			}
		}
	}
}

// activeTargetID returns the master target that currently drives
// input, or "" when none is active.
func (sess *syncSession) activeTargetID() string {
	sess.mu.Lock()
	defer sess.mu.Unlock()
	return sess.activeTarget
}
