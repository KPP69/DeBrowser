package service

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func createSymlinkOrSkip(t *testing.T, target, link string) bool {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Logf("skip symlink %s -> %s on Windows (privilege restricted): %v", link, target, err)
			return false
		}
		t.Fatalf("os.Symlink(%q, %q): %v", target, link, err)
	}
	return true
}

func mustLstatPerm(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("os.Lstat(%q): %v", path, err)
	}
	return info.Mode().Perm()
}

// TestRemoveAllWritable_ReadOnlySubdirAndExternalSymlink reproduces two P0 bugs
// in the legacy removeAllWritable implementation:
//  1. Calling os.Chmod(p, 0o600) on a read-only subdirectory strips its +x bit,
//     preventing traversal and causing os.RemoveAll to fail.
//  2. Calling os.Chmod(p, 0o600) on a symlink follows the link and mutates the
//     external target file's permissions outside the managed directory.
func TestRemoveAllWritable_ReadOnlySubdirAndExternalSymlink(t *testing.T) {
	base := t.TempDir()

	// External read-only file outside the managed directory.
	extDir := filepath.Join(base, "external")
	if err := os.MkdirAll(extDir, 0o700); err != nil {
		t.Fatal(err)
	}
	extFile := filepath.Join(extDir, "secret.txt")
	extContent := []byte("do-not-touch-external-content")
	if err := os.WriteFile(extFile, extContent, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(extFile, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(extFile, 0o600) })
	extBeforePerm := mustLstatPerm(t, extFile)

	// Managed directory containing a read-only subdirectory with a read-only file
	// plus a symlink pointing to the external read-only file.
	managed := filepath.Join(base, "managed")
	roSubdir := filepath.Join(managed, "ro-sub")
	if err := os.MkdirAll(roSubdir, 0o700); err != nil {
		t.Fatal(err)
	}
	roFile := filepath.Join(roSubdir, "locked.dat")
	if err := os.WriteFile(roFile, []byte("locked"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roFile, 0o400); err != nil {
		t.Fatal(err)
	}
	hasExtSymlink := createSymlinkOrSkip(t, extFile, filepath.Join(roSubdir, "ext-link"))
	// Make roSubdir read-only (0o500) so initial os.RemoveAll fails and triggers chmod fallback.
	if err := os.Chmod(roSubdir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(managed, 0o700)
		_ = os.Chmod(roSubdir, 0o700)
	})

	rmErr := removeAllWritable(managed)

	// Check external target permissions & content first so both defects are reported clearly.
	if hasExtSymlink {
		extInfo, statErr := os.Lstat(extFile)
		if statErr != nil {
			t.Fatalf("external target disappeared: %v", statErr)
		}
		if gotPerm := extInfo.Mode().Perm(); gotPerm != extBeforePerm {
			t.Errorf("external symlink target permission mutated: got %#o, want %#o", gotPerm, extBeforePerm)
		}
		gotContent, readErr := os.ReadFile(extFile)
		if readErr != nil || !bytes.Equal(gotContent, extContent) {
			t.Errorf("external symlink target content changed: err=%v got=%q", readErr, gotContent)
		}
	} else {
		t.Log("skipped external symlink assertion: host lacks symlink creation privilege")
	}
	if rmErr != nil {
		t.Errorf("removeAllWritable failed on read-only subdir: %v", rmErr)
	}
	if _, err := os.Lstat(managed); !os.IsNotExist(err) {
		t.Errorf("managed directory still exists after removeAllWritable: err=%v", err)
	}
}

func TestRemoveAllWritable_DoesNotChmodExternalSymlinkTarget(t *testing.T) {
	base := t.TempDir()
	extFile := filepath.Join(base, "external-ro.txt")
	extContent := []byte("external-secret")
	if err := os.WriteFile(extFile, extContent, 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(extFile, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(extFile, 0o600) })
	extBeforePerm := mustLstatPerm(t, extFile)

	// Put the symlink inside a read-only parent so os.RemoveAll(link) fails and
	// triggers the chmod fallback directly on the symlink path.
	parent := filepath.Join(base, "ro-parent")
	if err := os.MkdirAll(parent, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(parent, "link-to-ext")
	if !createSymlinkOrSkip(t, extFile, link) {
		return
	}
	if err := os.Chmod(parent, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(parent, 0o700) })

	_ = removeAllWritable(link)

	info, err := os.Lstat(extFile)
	if err != nil {
		t.Fatalf("external target missing: %v", err)
	}
	if got := info.Mode().Perm(); got != extBeforePerm {
		t.Fatalf("removeAllWritable followed symlink and mutated external target perm: got %#o, want %#o", got, extBeforePerm)
	}
}

// TestProp_RemoveAllWritable_RandomTreesAndExternalSymlinks generates 20
// randomized directory trees containing nested read-only directories
// (0500/0400/0000), read-only files (0400/0444/0000), and symlinks pointing to
// external read-only files and directories (plus dangling links). It asserts
// that removeAllWritable completely removes the managed tree while leaving
// every external target's permissions and contents 100% untouched.
func TestProp_RemoveAllWritable_RandomTreesAndExternalSymlinks(t *testing.T) {
	dirModes := []os.FileMode{0o500, 0o400, 0o000, 0o700}
	fileModes := []os.FileMode{0o400, 0o444, 0o000, 0o600}
	createdLinks := 0

	for seed := uint64(1); seed <= 20; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*2654435761+7))
		base := t.TempDir()

		// Create external targets outside managed root.
		extRoot := filepath.Join(base, "external")
		extSub := filepath.Join(extRoot, "ext-ro-dir")
		if err := os.MkdirAll(extSub, 0o700); err != nil {
			t.Fatal(err)
		}

		type extTarget struct {
			path    string
			perm    os.FileMode
			content []byte
			isDir   bool
		}
		var targets []extTarget

		extSubFile := filepath.Join(extSub, "inside-ext.txt")
		extSubBytes := []byte(fmt.Sprintf("ext-sub-seed-%d", seed))
		if err := os.WriteFile(extSubFile, extSubBytes, 0o400); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(extSubFile, 0o400); err != nil {
			t.Fatal(err)
		}
		for i := range 3 {
			p := filepath.Join(extRoot, fmt.Sprintf("ext-file-%d.txt", i))
			b := []byte(fmt.Sprintf("seed-%d-ext-file-%d-payload-%d", seed, i, rng.Uint64()))
			perm := os.FileMode(0o444)
			if i%2 == 1 {
				perm = 0o400
			}
			if err := os.WriteFile(p, b, perm); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(p, perm); err != nil {
				t.Fatal(err)
			}
			targets = append(targets, extTarget{path: p, perm: mustLstatPerm(t, p), content: b})
		}
		extSubFileBeforePerm := mustLstatPerm(t, extSubFile)
		if err := os.Chmod(extSub, 0o500); err != nil {
			t.Fatal(err)
		}
		targets = append(targets,
			extTarget{path: extSub, perm: mustLstatPerm(t, extSub), isDir: true},
			extTarget{path: extSubFile, perm: extSubFileBeforePerm, content: extSubBytes},
		)
		t.Cleanup(func() {
			_ = os.Chmod(extSub, 0o700)
			for _, tg := range targets {
				if tg.isDir {
					_ = os.Chmod(tg.path, 0o700)
				} else {
					_ = os.Chmod(tg.path, 0o600)
				}
			}
		})

		// Build randomized nested managed directory tree.
		managed := filepath.Join(base, "managed")
		if err := os.MkdirAll(managed, 0o700); err != nil {
			t.Fatal(err)
		}
		dirs := []string{managed}
		dirCount := 3 + rng.IntN(6)
		for i := range dirCount {
			parent := dirs[rng.IntN(len(dirs))]
			d := filepath.Join(parent, fmt.Sprintf("d-%d", i))
			if err := os.MkdirAll(d, 0o700); err != nil {
				t.Fatal(err)
			}
			dirs = append(dirs, d)
		}

		// Populate files and symlinks at random directories.
		fileCount := 4 + rng.IntN(8)
		for i := range fileCount {
			d := dirs[rng.IntN(len(dirs))]
			f := filepath.Join(d, fmt.Sprintf("f-%d.dat", i))
			mode := fileModes[rng.IntN(len(fileModes))]
			if err := os.WriteFile(f, []byte("managed"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(f, mode); err != nil {
				t.Fatal(err)
			}
		}
		// Symlinks to external files, external dir, and a dangling target.
		for i, tg := range targets {
			if tg.path == extSubFile {
				continue
			}
			d := dirs[rng.IntN(len(dirs))]
			link := filepath.Join(d, fmt.Sprintf("link-%d", i))
			if createSymlinkOrSkip(t, tg.path, link) {
				createdLinks++
			}
		}
		danglingDir := dirs[rng.IntN(len(dirs))]
		if createSymlinkOrSkip(t, filepath.Join(extRoot, "nonexistent-target"), filepath.Join(danglingDir, "dangling")) {
			createdLinks++
		}

		// Lock directories bottom-up (reverse creation order) so parents remain
		// accessible while locking children.
		for i := len(dirs) - 1; i >= 1; i-- {
			mode := dirModes[rng.IntN(len(dirModes))]
			if err := os.Chmod(dirs[i], mode); err != nil {
				t.Fatal(err)
			}
		}
		if seed%2 == 0 {
			// Also lock the root directory itself on half the seeds.
			if err := os.Chmod(managed, 0o500); err != nil {
				t.Fatal(err)
			}
		}

		if err := removeAllWritable(managed); err != nil {
			t.Fatalf("seed=%d removeAllWritable failed: %v", seed, err)
		}
		if _, err := os.Lstat(managed); !os.IsNotExist(err) {
			t.Fatalf("seed=%d managed dir still exists after removeAllWritable: err=%v", seed, err)
		}

		// Verify all external targets are 100% untouched (permissions and content).
		for _, tg := range targets {
			info, err := os.Lstat(tg.path)
			if err != nil {
				t.Fatalf("seed=%d external target %s missing: %v", seed, tg.path, err)
			}
			if got := info.Mode().Perm(); got != tg.perm {
				t.Fatalf("seed=%d external target %s perm mutated: got %#o, want %#o", seed, tg.path, got, tg.perm)
			}
			if !tg.isDir {
				gotBytes, err := os.ReadFile(tg.path)
				if err != nil || !bytes.Equal(gotBytes, tg.content) {
					t.Fatalf("seed=%d external target %s content mutated: err=%v", seed, tg.path, err)
				}
			}
		}
	}
	if createdLinks == 0 {
		t.Skip("host lacks symlink creation privilege")
	}
}
