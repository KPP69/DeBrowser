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
