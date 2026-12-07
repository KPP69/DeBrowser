package store

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/KPP69/DeBrowser/internal/database"
	"github.com/KPP69/DeBrowser/internal/model"
	"pgregory.net/rapid"
)

func openPBTStore(t *testing.T, rt *rapid.T) (*Store, string, func()) {
	t.Helper()
	dir, err := os.MkdirTemp(t.TempDir(), "pbt-*")
	if err != nil {
		rt.Fatalf("MkdirTemp: %v", err)
	}
	db, err := database.OpenWithOptions(filepath.Join(dir, "pbt.db"), database.Options{})
	if err != nil {
		rt.Fatalf("open db: %v", err)
	}
	if err := db.Migrate(context.Background()); err != nil {
		db.Close()
		rt.Fatalf("migrate: %v", err)
	}
	return New(db), dir, func() { _ = db.Close() }
}

// INV-03: UpdateInstance never overwrites persisted status regardless of what
// status value the caller passes in model.Instance.
func TestPBT_UpdateInstancePreservesStatus(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		st, dir, cleanup := openPBTStore(t, rt)
		defer cleanup()
		ctx := context.Background()

		statuses := []model.InstanceStatus{model.StatusStopped, model.StatusRunning, model.StatusError}
		persisted := rapid.SampledFrom(statuses).Draw(rt, "persisted")
		stale := rapid.SampledFrom(statuses).Draw(rt, "stale")
		newName := "inst-" + rapid.StringMatching(`[a-z0-9]{4,12}`).Draw(rt, "name")
		newURL := "https://example.com/" + rapid.StringMatching(`[a-z0-9]{0,12}`).Draw(rt, "url")

		created, err := st.CreateInstance(ctx, model.Instance{
			ID:          "id-1",
			Name:        "initial",
			UserDataDir: filepath.Join(dir, "profile-1"),
			Status:      model.StatusStopped,
		})
		if err != nil {
			rt.Fatalf("CreateInstance: %v", err)
		}
		if err := st.SetInstanceStatus(ctx, created.ID, persisted); err != nil {
			rt.Fatalf("SetInstanceStatus: %v", err)
		}

		created.Name = newName
		created.StartURL = newURL
		created.Status = stale
		if _, err := st.UpdateInstance(ctx, created); err != nil {
			rt.Fatalf("UpdateInstance: %v", err)
		}

		got, err := st.GetInstance(ctx, created.ID)
		if err != nil {
			rt.Fatalf("GetInstance: %v", err)
		}
		if got.Status != persisted {
			rt.Fatalf("INV-03 violated: status changed from %q to %q (stale=%q)", persisted, got.Status, stale)
		}
		if got.Name != newName || got.StartURL != newURL {
			rt.Fatalf("metadata update lost: got (%q, %q) want (%q, %q)", got.Name, got.StartURL, newName, newURL)
		}
	})
}

// BUG-35: Nested Store.WithTx calls are always rejected and never deadlock.
func TestPBT_NestedWithTxRejected(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		st, _, cleanup := openPBTStore(t, rt)
		defer cleanup()
		ctx := context.Background()

		err := st.WithTx(ctx, func(tx *Store) error {
			return tx.WithTx(ctx, func(_ *Store) error {
				return nil
			})
		})
		if err == nil {
			rt.Fatalf("expected nested WithTx to return an error")
		}
	})
}

// BUG-19 / INV-21: Deleting a ProxySource cascades to all its ProxyNodes and
// InstanceProxyBindings, leaving zero orphan rows.
func TestPBT_ProxySourceCascadeDeletesAllDependents(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		st, dir, cleanup := openPBTStore(t, rt)
		defer cleanup()
		ctx := context.Background()

		nNodes := rapid.IntRange(1, 8).Draw(rt, "nNodes")
		srcID := "src-1"
		if err := st.CreateProxySource(ctx, model.ProxySource{
			ID:   srcID,
			Name: "test-source",
			Kind: model.ProxySourceKindFile,
		}); err != nil {
			rt.Fatalf("CreateProxySource: %v", err)
		}

		for i := 0; i < nNodes; i++ {
			nodeID := fmt.Sprintf("node-%d", i)
			if err := st.CreateProxyNode(ctx, model.ProxyNode{
				ID:         nodeID,
				SourceID:   srcID,
				Name:       fmt.Sprintf("n-%d", i),
				ConfigJSON: `{"type":"http","server":"127.0.0.1","port":8080}`,
			}); err != nil {
				rt.Fatalf("CreateProxyNode: %v", err)
			}
			instID := fmt.Sprintf("inst-%d", i)
			if _, err := st.CreateInstance(ctx, model.Instance{
				ID:          instID,
				Name:        fmt.Sprintf("inst-%d", i),
				UserDataDir: filepath.Join(dir, fmt.Sprintf("p-%d", i)),
				Status:      model.StatusStopped,
			}); err != nil {
				rt.Fatalf("CreateInstance: %v", err)
			}
			if err := st.UpsertProxyBinding(ctx, model.InstanceProxyBinding{
				InstanceID: instID,
				NodeID:     nodeID,
				ListenPort: 21001 + i,
			}); err != nil {
				rt.Fatalf("UpsertProxyBinding: %v", err)
			}
		}

		if err := st.DeleteProxySource(ctx, srcID); err != nil {
			rt.Fatalf("DeleteProxySource: %v", err)
		}
		nodes, err := st.ListProxyNodes(ctx)
		if err != nil {
			rt.Fatalf("ListProxyNodes: %v", err)
		}
		bindings, err := st.ListProxyBindings(ctx)
		if err != nil {
			rt.Fatalf("ListProxyBindings: %v", err)
		}
		if len(nodes) != 0 || len(bindings) != 0 {
			rt.Fatalf("cascade delete left orphans: nodes=%d bindings=%d", len(nodes), len(bindings))
		}
	})
}
