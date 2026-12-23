package service

import (
	"testing"

	"github.com/KPP69/DeBrowser/internal/model"
)

// TestFormal_InstanceEffectiveStatusOverlay_Exhaustive exhaustively verifies all
// 4 x 2 x 3 x 6 = 144 combinations of (transient, procs, unverifiedKind, persisted)
// to prove strict overlay precedence: transient > procs > unverified > persisted.
func TestFormal_InstanceEffectiveStatusOverlay_Exhaustive(t *testing.T) {
	transients := []model.InstanceStatus{"", model.StatusStarting, model.StatusStopping, model.StatusError}
	procsPresence := []bool{false, true}
	unverifiedKinds := []unverifiedKind{0, unverifiedStartup, unverifiedSession}
	persistedAll := []model.InstanceStatus{
		model.StatusStopped, model.StatusStarting, model.StatusRunning,
		model.StatusStopping, model.StatusError, model.StatusUnknown,
	}

	checked := 0
	for _, tr := range transients {
		for _, hasProc := range procsPresence {
			for _, uv := range unverifiedKinds {
				for _, persisted := range persistedAll {
					checked++
					svc := &InstanceService{
						procs:      map[string]*procWatch{},
						transient:  map[string]model.InstanceStatus{},
						unverified: map[string]unverifiedKind{},
					}
					if tr != "" {
						svc.transient["id1"] = tr
					}
					if hasProc {
						svc.procs["id1"] = &procWatch{}
					}
					if uv != 0 {
						svc.unverified["id1"] = uv
					}
					inst := model.Instance{ID: "id1", Status: persisted}
					want := persisted
					switch {
					case tr != "":
						want = tr
					case hasProc:
						want = model.StatusRunning
					case uv != 0:
						want = model.StatusUnknown
					}
					got := svc.effectiveStatus(inst)
					if got != want {
						t.Fatalf("effectiveStatus(tr=%q,proc=%v,uv=%d,db=%q)=%q want %q", tr, hasProc, uv, persisted, got, want)
					}
					list := []model.Instance{inst}
					svc.applyEffectiveStatuses(list)
					if list[0].Status != want {
						t.Fatalf("applyEffectiveStatuses(tr=%q,proc=%v,uv=%d,db=%q)=%q want %q", tr, hasProc, uv, persisted, list[0].Status, want)
					}
				}
			}
		}
	}
	if checked != 144 {
		t.Fatalf("expected 144 exhaustive states, checked %d", checked)
	}
}
