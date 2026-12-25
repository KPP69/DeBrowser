package store

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"testing"

	"github.com/KPP69/DeBrowser/internal/model"
)

func TestPR1B_WithTxFailsClosedAfterClose(t *testing.T) {
	s := newTestStore(t)
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	called := false
	err := s.WithTx(context.Background(), func(tx *Store) error {
		called = true
		return nil
	})
	if err == nil {
		t.Fatal("NEW-P1-3: WithTx succeeded on closed Store, want error")
	}
	if !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("NEW-P1-3: WithTx on closed Store err = %v, want sql.ErrConnDone", err)
	}
	if called {
		t.Fatal("NEW-P1-3: WithTx callback executed on closed Store")
	}
}

func TestPR1B_NextProfileSeqTxReentrant(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	var seq1, seq2 int
	if err := s.WithTx(ctx, func(tx *Store) error {
		var err error
		seq1, err = tx.NextProfileSeq(ctx)
		if err != nil {
			return err
		}
		seq2, err = tx.NextProfileSeq(ctx)
		return err
	}); err != nil {
		t.Fatalf("NEW-P1-3: tx.NextProfileSeq failed: %v", err)
	}
	if seq1 != 1 || seq2 != 2 {
		t.Fatalf("seq1=%d seq2=%d, want 1, 2", seq1, seq2)
	}

	// Rollback must also roll back counter advancement.
	_ = s.WithTx(ctx, func(tx *Store) error {
		if _, err := tx.NextProfileSeq(ctx); err != nil {
			t.Fatalf("NextProfileSeq in rollback tx: %v", err)
		}
		return errors.New("abort")
	})
	seq3, err := s.NextProfileSeq(ctx)
	if err != nil {
		t.Fatalf("NextProfileSeq after rollback: %v", err)
	}
	if seq3 != 3 {
		t.Fatalf("seq3=%d after rolled-back tx, want 3", seq3)
	}
}

func TestPR1B_UpsertProxyBindingZeroPortOnExistingRow(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	inst, err := s.CreateInstance(ctx, model.Instance{Name: "p1", UserDataDir: "profiles/p1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.CreateProxySource(ctx, model.ProxySource{ID: "src-1", Name: "S1", Kind: "file"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateProxyNode(ctx, model.ProxyNode{ID: "n1", SourceID: "src-1", Name: "N1", ConfigJSON: "{}"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateProxyNode(ctx, model.ProxyNode{ID: "n2", SourceID: "src-1", Name: "N2", ConfigJSON: "{}"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertProxyBinding(ctx, model.InstanceProxyBinding{
		InstanceID: inst.ID, NodeID: "n1", ListenPort: 21001,
	}); err != nil {
		t.Fatal(err)
	}
	// D2-P2-2: updating existing binding with ListenPort == 0 must preserve port 21001.
	if err := s.UpsertProxyBinding(ctx, model.InstanceProxyBinding{
		InstanceID: inst.ID, NodeID: "n2", ListenPort: 0,
	}); err != nil {
		t.Fatalf("D2-P2-2: UpsertProxyBinding with ListenPort=0 on existing row failed: %v", err)
	}
	got, err := s.GetProxyBinding(ctx, inst.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.NodeID != "n2" || got.ListenPort != 21001 {
		t.Fatalf("binding = %+v, want NodeID=n2 ListenPort=21001", got)
	}
	// Brand-new binding with ListenPort == 0 must still be rejected.
	inst2, err := s.CreateInstance(ctx, model.Instance{Name: "p2", UserDataDir: "profiles/p2"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertProxyBinding(ctx, model.InstanceProxyBinding{
		InstanceID: inst2.ID, NodeID: "n1", ListenPort: 0,
	}); err == nil {
		t.Fatal("new binding with ListenPort=0 succeeded, want CHECK error")
	}
}

func TestPR1B_CreateProxySourceAndNodeRejectEmptyPK(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	if err := s.CreateProxySource(ctx, model.ProxySource{ID: "", Name: "S", Kind: "file"}); err == nil {
		t.Fatal("D2-P2-6: CreateProxySource accepted empty ID")
	}
	if err := s.CreateProxySource(ctx, model.ProxySource{ID: "   ", Name: "S", Kind: "file"}); err == nil {
		t.Fatal("D2-P2-6: CreateProxySource accepted whitespace ID")
	}
	if err := s.CreateProxySource(ctx, model.ProxySource{ID: "src-ok", Name: "S", Kind: "file"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateProxyNode(ctx, model.ProxyNode{ID: "", SourceID: "src-ok", Name: "N", ConfigJSON: "{}"}); err == nil {
		t.Fatal("D2-P2-6: CreateProxyNode accepted empty ID")
	}
	if err := s.CreateProxyNode(ctx, model.ProxyNode{ID: "  ", SourceID: "src-ok", Name: "N", ConfigJSON: "{}"}); err == nil {
		t.Fatal("D2-P2-6: CreateProxyNode accepted whitespace ID")
	}
}

func TestPR1B_DeleteProxyNodeReturnsErrNotFound(t *testing.T) {
	s := newTestStore(t)
	if err := s.DeleteProxyNode(context.Background(), "nonexistent-node"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("D2-P2-7: DeleteProxyNode(nonexistent) err = %v, want ErrNotFound", err)
	}
}

func TestPR1B_UpdateInstanceMetadataNeverWritesStatus(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	eb, err := s.CreateExternalBrowser(ctx, model.ExternalBrowser{
		ID: "eb-meta", Name: "Chrome", ExecutablePath: `C:\Chrome\chrome.exe`,
	})
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.CreateInstance(ctx, model.Instance{
		Name: "orig", KernelID: eb.ID, UserDataDir: "profiles/orig",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Transition status to running in DB.
	if err := s.SetInstanceStatus(ctx, in.ID, model.StatusRunning); err != nil {
		t.Fatal(err)
	}
	// Call UpdateInstanceMetadata carrying a stale StatusStopped value.
	in.Name = "renamed"
	in.StartURL = "https://example.com"
	in.SortOrder = 42
	in.Status = model.StatusStopped
	updated, err := s.UpdateInstanceMetadata(ctx, in)
	if err != nil {
		t.Fatalf("UpdateInstanceMetadata: %v", err)
	}
	if updated.Name != "renamed" || updated.StartURL != "https://example.com" || updated.SortOrder != 42 {
		t.Fatalf("metadata fields not updated: %+v", updated)
	}
	if updated.Status != model.StatusRunning {
		t.Fatalf("NEW-D3-P1-1: UpdateInstanceMetadata clobbered status to %q, want %q", updated.Status, model.StatusRunning)
	}
}

func TestPR1B_EnsureExternalBrowserByPathIdempotent(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// Concurrent + case-variant calls must all return the exact same row without UNIQUE error.
	paths := []string{
		`C:\Browsers\Edge\msedge.exe`,
		`c:\browsers\edge\MSEDGE.EXE`,
		`C:\BROWSERS\edge\msedge.exe`,
		`c:\Browsers\Edge\MsEdge.exe`,
	}
	var wg sync.WaitGroup
	ids := make([]string, 8)
	errs := make([]error, 8)
	for i := range 8 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			got, err := s.EnsureExternalBrowserByPath(ctx, model.ExternalBrowser{
				Name:           "Edge",
				ExecutablePath: paths[idx%len(paths)],
			})
			ids[idx] = got.ID
			errs[idx] = err
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("D2-P1-3: worker %d EnsureExternalBrowserByPath error = %v", i, err)
		}
		if ids[i] == "" || ids[i] != ids[0] {
			t.Fatalf("D2-P1-3: worker %d got ID %q, want consistent ID %q", i, ids[i], ids[0])
		}
	}
	all, err := s.ListExternalBrowsers(ctx)
	if err != nil || len(all) != 1 {
		t.Fatalf("expected 1 external_browser row, got %d (err=%v)", len(all), err)
	}
}

func TestPR1B_NullStringRoundTripKernelIDAndProxyNodeID(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// Empty KernelID stores NULL and scans back as "".
	inst, err := s.CreateInstance(ctx, model.Instance{
		Name: "null-rt", KernelID: "", UserDataDir: "profiles/null-rt",
	})
	if err != nil {
		t.Fatalf("CreateInstance empty KernelID: %v", err)
	}
	if inst.KernelID != "" {
		t.Fatalf("expected empty KernelID, got %q", inst.KernelID)
	}
	var rawKernel sql.NullString
	if err := s.db.SQL().QueryRowContext(ctx, `SELECT kernel_id FROM browser_instances WHERE id = ?`, inst.ID).Scan(&rawKernel); err != nil {
		t.Fatal(err)
	}
	if rawKernel.Valid {
		t.Fatalf("expected NULL kernel_id in SQLite, got %q", rawKernel.String)
	}

	// ProxyBinding with deleted node sets node_id = NULL and scans back as "".
	if err := s.CreateProxySource(ctx, model.ProxySource{ID: "src-rt", Name: "S", Kind: "file"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CreateProxyNode(ctx, model.ProxyNode{ID: "node-rt", SourceID: "src-rt", Name: "N", ConfigJSON: "{}"}); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertProxyBinding(ctx, model.InstanceProxyBinding{
		InstanceID: inst.ID, NodeID: "node-rt", ListenPort: 21055,
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteProxyNode(ctx, "node-rt"); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetProxyBinding(ctx, inst.ID)
	if err != nil {
		t.Fatalf("D4-P2-5: GetProxyBinding after DeleteProxyNode failed: %v", err)
	}
	if got.NodeID != "" || got.ListenPort != 21055 {
		t.Fatalf("binding after node delete = %+v, want NodeID=\"\" ListenPort=21055", got)
	}
}
