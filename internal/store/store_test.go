package store

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/model"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	db, err := database.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("database.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Migrate(context.Background()); err != nil {
		t.Fatalf("Migrate: %v", err)
	}
	return New(db)
}

func TestInstanceCRUDAndConstraints(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	in, err := s.CreateInstance(ctx, model.Instance{
		Name: "工作", UserDataDir: "profiles/work",
		KernelName: "Chromium", KernelVersion: "130",
	})
	if err != nil {
		t.Fatalf("CreateInstance: %v", err)
	}
	if in.Status != model.StatusStopped {
		t.Errorf("default status = %q, want stopped", in.Status)
	}

	// Unique name and unique user_data_dir are enforced.
	if _, err := s.CreateInstance(ctx, model.Instance{Name: "工作", UserDataDir: "profiles/other"}); err == nil {
		t.Error("duplicate instance name accepted, want UNIQUE error")
	}
	if _, err := s.CreateInstance(ctx, model.Instance{Name: "other", UserDataDir: "profiles/work"}); err == nil {
		t.Error("duplicate user_data_dir accepted, want UNIQUE error")
	}
	// Invalid status rejected by CHECK.
	bad := in
	bad.ID = ""
	bad.Name = "bad"
	bad.UserDataDir = "profiles/bad"
	bad.Status = "flying"
	if _, err := s.CreateInstance(ctx, bad); err == nil {
		t.Error("invalid status accepted, want CHECK error")
	}

	if err := s.SetInstanceStatus(ctx, in.ID, model.StatusRunning); err != nil {
		t.Fatalf("SetInstanceStatus: %v", err)
	}
	got, err := s.GetInstance(ctx, in.ID)
	if err != nil || got.Status != model.StatusRunning {
		t.Errorf("status after set = %q (err %v), want running", got.Status, err)
	}

	if err := s.DeleteInstance(ctx, in.ID); err != nil {
		t.Fatalf("DeleteInstance: %v", err)
	}
	if _, err := s.GetInstance(ctx, in.ID); err == nil {
		t.Error("instance still readable after delete")
	}
}

func TestStoreTxAtomicAcrossRepositories(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	// Commit: instance + bookmark node appear together.
	var instID string
	err := s.WithTx(ctx, func(tx *Store) error {
		in, err := tx.CreateInstance(ctx, model.Instance{Name: "tx-inst", UserDataDir: "profiles/tx"})
		if err != nil {
			return err
		}
		instID = in.ID
		_, err = tx.CreateBookmarkNode(ctx, model.BookmarkNode{
			Kind: "bookmark", Name: "tx-bm", URL: "https://tx.example",
		})
		return err
	})
	if err != nil {
		t.Fatalf("WithTx commit: %v", err)
	}
	instances, _ := s.ListInstances(ctx)
	if len(instances) != 1 {
		t.Fatalf("instances after commit = %d, want 1", len(instances))
	}
	nodes, _ := s.ListBookmarkNodes(ctx)
	if len(nodes) != 1 {
		t.Fatalf("bookmark nodes after commit = %d, want 1", len(nodes))
	}

	// Rollback: an error after partial writes leaves nothing behind.
	err = s.WithTx(ctx, func(tx *Store) error {
		if _, err := tx.CreateInstance(ctx, model.Instance{Name: "tx-rollback", UserDataDir: "profiles/txr"}); err != nil {
			return err
		}
		return fmt.Errorf("simulated failure")
	})
	if err == nil {
		t.Fatal("WithTx with failing fn succeeded, want error")
	}
	instances, _ = s.ListInstances(ctx)
	if len(instances) != 1 {
		t.Errorf("instances after rollback = %d, want still 1", len(instances))
	}
	if _, err := s.GetInstance(ctx, instID); err != nil {
		t.Errorf("committed instance lost after rollback: %v", err)
	}

	// Nested transactions are rejected, not silently flattened.
	err = s.WithTx(ctx, func(tx *Store) error {
		return tx.WithTx(ctx, func(inner *Store) error { return nil })
	})
	if err == nil {
		t.Error("nested WithTx accepted, want error")
	}
}

func TestConcurrentAccess(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	const workers = 8
	const perWorker = 10
	var wg sync.WaitGroup
	errs := make(chan error, workers*perWorker)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < perWorker; i++ {
				name := fmt.Sprintf("inst-%d-%d", w, i)
				if _, err := s.CreateInstance(ctx, model.Instance{
					Name: name, UserDataDir: "profiles/" + name,
				}); err != nil {
					errs <- err
					return
				}
				if _, err := s.ListInstances(ctx); err != nil {
					errs <- err
					return
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent access error: %v", err)
	}
	instances, err := s.ListInstances(ctx)
	if err != nil {
		t.Fatalf("ListInstances: %v", err)
	}
	if len(instances) != workers*perWorker {
		t.Errorf("instances = %d, want %d", len(instances), workers*perWorker)
	}
}

func TestStore_CloseReleasesCachedStatements(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()

	for range 20 {
		if _, err := s.CountInstances(ctx); err != nil {
			t.Fatalf("CountInstances: %v", err)
		}
	}
	cq, ok := s.q.(*cachedQuerier)
	if !ok {
		t.Fatalf("expected *cachedQuerier, got %T", s.q)
	}
	cq.mu.RLock()
	before := len(cq.stmts)
	cq.mu.RUnlock()
	if before != 1 {
		t.Fatalf("expected 1 cached statement for repeated CountInstances, got %d", before)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("Store.Close: %v", err)
	}
	cq.mu.RLock()
	after := len(cq.stmts)
	cq.mu.RUnlock()
	if after != 0 {
		t.Fatalf("expected 0 cached statements after Close, got %d", after)
	}
}

func TestStore_CloseConcurrentWithQueriesDoesNotLeak(t *testing.T) {
	st := newTestStore(t)
	cq := st.q.(*cachedQuerier)

	ctx := context.Background()
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 100; i++ {
			_, _ = st.CountInstances(ctx)
		}
	}()
	if err := st.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	<-done

	// Subsequent query after Close must not re-populate the statement cache.
	_, _ = st.CountInstances(ctx)
	cq.mu.RLock()
	closed := cq.closed
	remaining := len(cq.stmts)
	cq.mu.RUnlock()
	if !closed {
		t.Fatal("expected cachedQuerier.closed to be true after Close")
	}
	if remaining != 0 {
		t.Fatalf("expected 0 cached statements after Close, got %d", remaining)
	}
}

func TestStore_ClosedFailsClosedWhileDBStillOpen(t *testing.T) {
	s := newTestStore(t)
	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	ctx := context.Background()
	if _, err := s.ListBookmarkNodes(ctx); err == nil {
		t.Fatal("expected ListBookmarkNodes on closed store to fail, got nil")
	}
	if err := s.DeleteBookmarkNode(ctx, "nonexistent"); err == nil {
		t.Fatal("expected DeleteBookmarkNode on closed store to fail, got nil")
	}
	if _, err := s.GetInstance(ctx, "nonexistent"); err == nil {
		t.Fatal("expected GetInstance on closed store to fail, got nil")
	}
}
