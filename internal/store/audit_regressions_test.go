package store

import (
	"context"
	"database/sql"
	"errors"
	"testing"
)

func TestCachedQuerierQueryRowAfterCloseSurfacesConnDone(t *testing.T) {
	st := newTestStore(t)
	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}
	var count int
	err := st.q.QueryRowContext(context.Background(), "SELECT 1").Scan(&count)
	if err == nil {
		t.Fatal("expected error scanning QueryRowContext on closed cachedQuerier, got nil")
	}
	if errors.Is(err, context.Canceled) {
		t.Fatalf("QueryRowContext on closed cachedQuerier returned context.Canceled; want sql.ErrConnDone (got %v)", err)
	}
	if !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("QueryRowContext on closed cachedQuerier err = %v, want sql.ErrConnDone", err)
	}
}

func TestCachedQuerierQueryRowAfterCloseCanceledCtxAndBusyConn(t *testing.T) {
	st := newTestStore(t)
	// Hold the single SQLite connection in a transaction while closing the Store.
	tx, err := st.db.SQL().BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatalf("BeginTx: %v", err)
	}
	defer func() { _ = tx.Rollback() }()

	if err := st.Close(); err != nil {
		t.Fatalf("store.Close: %v", err)
	}

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	var count int
	if err := st.q.QueryRowContext(canceledCtx, "SELECT 1").Scan(&count); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("QueryRowContext(canceledCtx) on closed store err = %v, want sql.ErrConnDone", err)
	}
	if err := st.q.QueryRowContext(context.Background(), "SELECT 1").Scan(&count); !errors.Is(err, sql.ErrConnDone) {
		t.Fatalf("QueryRowContext(bgCtx) on closed store while single conn busy err = %v, want sql.ErrConnDone", err)
	}
}
