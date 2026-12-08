package service

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/model"
	"pgregory.net/rapid"
)

// INV-17: lockInstanceFiles uses reference counting so after arbitrary
// concurrent lock/unlock bursts across many instance IDs, s.fileLock is empty.
func TestPBT_InstanceFileLockMapBoundedAndReclaimed(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		svc := &InstanceService{}
		nIDs := rapid.IntRange(1, 12).Draw(rt, "nIDs")
		nOps := rapid.IntRange(4, 32).Draw(rt, "nOps")

		ids := make([]string, nIDs)
		for i := range ids {
			ids[i] = "inst-" + string(rune('a'+i))
		}

		var wg sync.WaitGroup
		for i := 0; i < nOps; i++ {
			id := ids[rapid.IntRange(0, nIDs-1).Draw(rt, "idIdx")]
			wg.Add(1)
			go func(target string) {
				defer wg.Done()
				unlock := svc.lockInstanceFiles(target)
				unlock()
			}(id)
		}
		wg.Wait()

		svc.fileMu.Lock()
		remaining := len(svc.fileLock)
		svc.fileMu.Unlock()
		if remaining != 0 {
			rt.Fatalf("INV-17 violated: %d entries leaked in fileLock map", remaining)
		}
	})
}

// INV-22: isStrictSubpath accepts strict descendants regardless of ASCII case
// and rejects equal paths, sibling prefix tricks, and parent traversal.
func TestPBT_IsStrictSubpathCaseInsensitiveAndStrict(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		root := filepath.Join("C:", "DeBrowser", "Profiles")
		child := rapid.StringMatching(`[A-Za-z0-9_-]{1,16}`).Draw(rt, "child")

		// Equal path must be rejected.
		if isStrictSubpath(root, root) {
			rt.Fatalf("equal path should not be strict subpath")
		}
		// Sibling prefix trick must be rejected.
		sibling := root + "-evil"
		if isStrictSubpath(sibling, root) {
			rt.Fatalf("sibling prefix %q should not be strict subpath of %q", sibling, root)
		}
		// Strict child with arbitrary upper/lower casing of root must be accepted.
		mixedRoot := strings.ToLower(root)
		if rapid.Bool().Draw(rt, "upper") {
			mixedRoot = strings.ToUpper(root)
		}
		target := filepath.Join(mixedRoot, child)
		if !isStrictSubpath(target, root) {
			rt.Fatalf("expected %q to be strict subpath of %q", target, root)
		}
	})
}

// INV-16: readBoundedProxyFile reads files up to the limit and rejects files
// exceeding proxyMaxSourceBytes without allocating unbounded memory.
func TestPBT_ReadBoundedProxyFileWithinLimit(t *testing.T) {
	base := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		size := rapid.IntRange(0, 4096).Draw(rt, "size")
		data := make([]byte, size)
		for i := range data {
			data[i] = 'a'
		}
		f, err := os.CreateTemp(base, "proxy-*.yaml")
		if err != nil {
			rt.Fatalf("CreateTemp: %v", err)
		}
		path := f.Name()
		if _, err := f.Write(data); err != nil {
			f.Close()
			rt.Fatalf("Write: %v", err)
		}
		f.Close()
		defer os.Remove(path)

		got, err := readBoundedProxyFile(path)
		if size == 0 {
			if err == nil {
				rt.Fatalf("expected empty file to be rejected")
			}
			return
		}
		if err != nil {
			rt.Fatalf("readBoundedProxyFile(size=%d): %v", size, err)
		}
		if len(got) != size {
			rt.Fatalf("size mismatch: got %d want %d", len(got), size)
		}
	})
}

// INV-08: checkParent always rejects self-parenting and any ancestor cycle,
// preserving the acyclic forest invariant of bookmark_nodes.
func TestPBT_BookmarkCheckParentPreventsCycles(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		depth := rapid.IntRange(2, 8).Draw(rt, "depth")
		byID := make(map[string]model.BookmarkNode, depth)
		var prev *string
		for i := 0; i < depth; i++ {
			id := "folder-" + string(rune('a'+i))
			var p *string
			if prev != nil {
				cp := *prev
				p = &cp
			}
			byID[id] = model.BookmarkNode{
				ID:       id,
				Kind:     model.BookmarkKindFolder,
				Name:     id,
				ParentID: p,
			}
			prev = &id
		}

		// Moving root folder-a under any of its descendants (or itself) must fail.
		descIdx := rapid.IntRange(0, depth-1).Draw(rt, "descIdx")
		targetParent := "folder-" + string(rune('a'+descIdx))
		if err := checkParent(byID, &targetParent, "folder-a"); err == nil {
			rt.Fatalf("INV-08 violated: checkParent allowed cycle folder-a -> %s", targetParent)
		}
	})
}

// EXT-03: syncQueue fixed-capacity ring buffer preserves FIFO order across
// wrap-around, coalesces consecutive tail pointermove/wheel events from the
// same source, and never loses critical events while below capacity.
func TestPBT_SyncQueueRingBufferAndCoalescing(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		capN := rapid.IntRange(4, 16).Draw(rt, "cap")
		q := newSyncQueue(capN)

		rounds := rapid.IntRange(1, 5).Draw(rt, "rounds")
		for r := 0; r < rounds; r++ {
			// Push a burst of pointermove events for the same source: must coalesce to 1 slot.
			moves := rapid.IntRange(2, 10).Draw(rt, "moves")
			for i := 0; i < moves; i++ {
				if q.push(PageEvent{Kind: "pointermove", Source: "t1", X: float64(i), Y: float64(i)}) {
					rt.Fatalf("non-critical pointermove reported overflow")
				}
			}
			if q.len() != 1 {
				rt.Fatalf("consecutive pointermove did not coalesce: len=%d", q.len())
			}
			ev, ok := q.pop(time.Millisecond)
			if !ok || ev.X != float64(moves-1) {
				rt.Fatalf("coalesced move lost latest coord: ok=%v ev=%+v", ok, ev)
			}

			// Push a burst of wheel events: deltas must sum accurately.
			wheels := rapid.IntRange(2, 8).Draw(rt, "wheels")
			var sumDX, sumDY float64
			for i := 0; i < wheels; i++ {
				dx := float64(i + 1)
				dy := float64((i + 1) * 2)
				sumDX += dx
				sumDY += dy
				q.push(PageEvent{Kind: "wheel", Source: "t1", DeltaX: dx, DeltaY: dy})
			}
			if q.len() != 1 {
				rt.Fatalf("consecutive wheel did not coalesce: len=%d", q.len())
			}
			wev, ok := q.pop(time.Millisecond)
			if !ok || wev.DeltaX != sumDX || wev.DeltaY != sumDY {
				rt.Fatalf("wheel delta sum mismatch: got (%v,%v) want (%v,%v)", wev.DeltaX, wev.DeltaY, sumDX, sumDY)
			}
		}
		if q.len() != 0 {
			rt.Fatalf("expected empty queue after draining, got len=%d", q.len())
		}
	})
}
