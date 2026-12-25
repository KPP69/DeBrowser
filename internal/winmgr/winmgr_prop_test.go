package winmgr

import (
	"math/rand/v2"
	"testing"
)

func rectsOverlap(a, b Rect) bool {
	if a.X+a.Width <= b.X || b.X+b.Width <= a.X {
		return false
	}
	if a.Y+a.Height <= b.Y || b.Y+b.Height <= a.Y {
		return false
	}
	return true
}

// TestProp_ArrangeRects_GridGeometryInvariants generates 10 seeds × 25
// randomized multi-monitor work areas (including negative secondary-monitor
// offsets and high-DPI dimensions) and window counts n in [1..25] (250 samples),
// verifying:
//  1. Exact count: len(rects) == n.
//  2. Positive dimensions: Width > 0 && Height > 0 for every tile.
//  3. Strict bounds: every tile stays inside work.
//  4. Zero overlap: no two tiles intersect.
//  5. PlanWindowMirror / PlanArrange coordinate-space invariants hold.
func TestProp_ArrangeRects_GridGeometryInvariants(t *testing.T) {
	for seed := uint64(1); seed <= 10; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*9973+17))
		for sample := range 25 {
			work := Rect{
				X:      int32(-3840 + rng.IntN(7681)), // negative left/top monitors supported
				Y:      int32(-2160 + rng.IntN(4321)),
				Width:  int32(800 + rng.IntN(4321)), // 800..5120
				Height: int32(600 + rng.IntN(1561)), // 600..2160
			}
			n := 1 + rng.IntN(25)
			rects := ArrangeRects(work, n)
			if len(rects) != n {
				t.Fatalf("seed=%d sample=%d len(ArrangeRects)=%d, want %d", seed, sample, len(rects), n)
			}
			for i, r := range rects {
				if r.Width <= 0 || r.Height <= 0 {
					t.Fatalf("seed=%d sample=%d rect[%d] non-positive size: %+v (work=%+v n=%d)", seed, sample, i, r, work, n)
				}
				if r.X < work.X || r.Y < work.Y || r.X+r.Width > work.X+work.Width || r.Y+r.Height > work.Y+work.Height {
					t.Fatalf("seed=%d sample=%d rect[%d]=%+v escaped work=%+v (n=%d)", seed, sample, i, r, work, n)
				}
				for j := i + 1; j < len(rects); j++ {
					if rectsOverlap(r, rects[j]) {
						t.Fatalf("seed=%d sample=%d rect[%d]=%+v overlaps rect[%d]=%+v (work=%+v n=%d)",
							seed, sample, i, r, j, rects[j], work, n)
					}
				}
			}

			// Verify PlanWindowMirror never mirrors a minimized master, mirrors size only
			// at follower's origin when both normal, and mirrors state only on maximize.
			target := rects[0]
			followerScr := Rect{X: target.X + 123, Y: target.Y + 45, Width: target.Width + 10, Height: target.Height + 10}
			followerPl := Placement{ShowCmd: ShowNormal, NormalRect: followerScr}
			masterMin := Placement{ShowCmd: ShowMinimized, NormalRect: target}
			if scr, plc := PlanWindowMirror(masterMin, target, followerPl, followerScr); scr != nil || plc != nil {
				t.Fatalf("seed=%d sample=%d minimized master must be no-op, got scr=%v plc=%v", seed, sample, scr, plc)
			}
			masterNorm := Placement{ShowCmd: ShowNormal, NormalRect: work}
			wantResized := Rect{X: followerScr.X, Y: followerScr.Y, Width: target.Width, Height: target.Height}
			if scr, plc := PlanWindowMirror(masterNorm, target, followerPl, followerScr); scr == nil || *scr != wantResized || plc != nil {
				t.Fatalf("seed=%d sample=%d normal->normal mirror mismatch: scr=%v plc=%v want=%v", seed, sample, scr, plc, wantResized)
			}
			masterMax := Placement{ShowCmd: testShowMaximized, NormalRect: work}
			if scr, plc := PlanWindowMirror(masterMax, target, followerPl, followerScr); scr != nil || plc == nil || plc.ShowCmd != testShowMaximized || plc.NormalRect != followerPl.NormalRect {
				t.Fatalf("seed=%d sample=%d maximize mirror clobbered follower NormalRect: scr=%v plc=%+v", seed, sample, scr, plc)
			}

			// Verify PlanArrange restores maximized/minimized windows before applying screen rect.
			curMax := Placement{ShowCmd: testShowMaximized, NormalRect: work}
			restore, scr := PlanArrange(curMax, work, target)
			if restore == nil || restore.ShowCmd != ShowNormal || scr == nil || *scr != target {
				t.Fatalf("seed=%d sample=%d PlanArrange(maximized) = (%+v, %+v), want restore(Normal)+target", seed, sample, restore, scr)
			}
		}
	}
}
