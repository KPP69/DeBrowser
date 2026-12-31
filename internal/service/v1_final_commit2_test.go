package service

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/winmgr"
)

func TestOfferTargetRespectsPopupGraceAndOffersAfterClear(t *testing.T) {
	w := newFollowerWorker("f1", nil, nil)
	sess := &syncSession{
		phase:        syncRunning,
		epoch:        1,
		systemPauses: map[string]bool{},
		dialogs:      map[string]struct{}{},
		followers:    map[string]*followerWorker{"f1": w},
		targetURLs:   map[string]string{"popup-1": "https://example.com/popup"},
	}

	// During popup grace window, offerTarget must NOT enqueue targetcreated.
	sess.setPopupGrace("popup-1", time.Now().Add(3*time.Second))
	sess.offerTarget("popup-1")
	if ev, ok := popQueueForTest(w.queue, 25*time.Millisecond); ok {
		t.Fatalf("expected 0 enqueued events during popupGrace, got %+v", ev)
	}

	// Once popup grace is cleared (or expires), fallback offerTarget must enqueue once.
	sess.clearPopupGrace("popup-1")
	sess.offerTarget("popup-1")
	ev, ok := popQueueForTest(w.queue, 50*time.Millisecond)
	if !ok || ev.Kind != "targetcreated" || ev.Source != "popup-1" {
		t.Fatalf("expected targetcreated after popupGrace cleared, got ok=%v ev=%+v", ok, ev)
	}
}

func TestSelectMultipleEmptySlicePreservedInJSON(t *testing.T) {
	// Empty multi-select ("selectedIndices": []) must decode as non-nil pointer to empty slice,
	// distinct from single-select where selectedIndices is omitted (nil).
	var multiEmpty PageEvent
	if err := json.Unmarshal([]byte(`{"kind":"selectchange","selectedIndex":-1,"selectedIndices":[]}`), &multiEmpty); err != nil {
		t.Fatalf("unmarshal multiEmpty: %v", err)
	}
	if multiEmpty.SelectedIndices == nil {
		t.Fatalf("expected non-nil SelectedIndices for empty multi-select")
	}
	if len(*multiEmpty.SelectedIndices) != 0 {
		t.Fatalf("expected 0 selected indices, got %v", *multiEmpty.SelectedIndices)
	}

	var single PageEvent
	if err := json.Unmarshal([]byte(`{"kind":"selectchange","selectedIndex":2}`), &single); err != nil {
		t.Fatalf("unmarshal single: %v", err)
	}
	if single.SelectedIndices != nil {
		t.Fatalf("expected nil SelectedIndices for single-select, got %v", *single.SelectedIndices)
	}
}

func TestPickMainWindowFiltersZhCNEdgeDevTools(t *testing.T) {
	hwnd, err := winmgr.PickMainWindow([]winmgr.WindowInfo{
		{HWND: 101, Area: 800 * 600, Title: "开发人员工具 - https://example.com", ClassName: "Chrome_WidgetWin_1"},
		{HWND: 102, Area: 1200 * 800, Title: "Example Domain - Microsoft Edge", ClassName: "Chrome_WidgetWin_1"},
	})
	if err != nil {
		t.Fatalf("PickMainWindow: %v", err)
	}
	if hwnd != 102 {
		t.Fatalf("expected main window 102, got %d", hwnd)
	}
}

func TestFollowerMirrorPendingPerFollower(t *testing.T) {
	pl1 := winmgr.Placement{ShowCmd: winmgr.ShowNormal}
	scr1 := winmgr.Rect{X: 0, Y: 0, Width: 800, Height: 600}
	pl2 := winmgr.Placement{ShowCmd: winmgr.ShowNormal}
	scr2 := winmgr.Rect{X: 0, Y: 0, Width: 1024, Height: 768}

	// Newly resolved follower (nil baseline) is pending.
	ref := followerWinRef{hwnd: 1, pid: 10, createdAt: 100}
	if !followerMirrorPending(ref, pl1, scr1) {
		t.Fatalf("expected nil baseline to be pending")
	}

	// Once stamped with (pl1, scr1), same geometry is not pending.
	ref.lastMasterPl = &pl1
	ref.lastMasterScr = &scr1
	if followerMirrorPending(ref, pl1, scr1) {
		t.Fatalf("expected matching baseline not to be pending")
	}

	// When master resizes to (pl2, scr2), follower becomes pending again.
	if !followerMirrorPending(ref, pl2, scr2) {
		t.Fatalf("expected changed master geometry to be pending")
	}
}
