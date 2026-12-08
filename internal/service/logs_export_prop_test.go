package service

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/KPP69/DeBrowser/internal/logging"
)

func TestStreamExportManifestSHA256MatchesEntries(t *testing.T) {
	f := newDiagFixture(t)
	seedOperationWithError(t, f, "op-stream-1")
	dest := filepath.Join(t.TempDir(), "stream.zip")
	f.svc.SavePathPicker = func(string) (string, error) { return dest, nil }

	if _, err := f.svc.ExportRecords("", "error", "", ""); err != nil {
		t.Fatalf("ExportRecords: %v", err)
	}
	files := openZip(t, dest)
	var manifest struct {
		Files []struct {
			Path   string `json:"path"`
			Size   int64  `json:"size"`
			SHA256 string `json:"sha256"`
		} `json:"files"`
	}
	if err := json.Unmarshal(files["manifest.json"], &manifest); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	if len(manifest.Files) == 0 {
		t.Fatal("manifest.Files is empty")
	}
	for _, mf := range manifest.Files {
		raw, ok := files[mf.Path]
		if !ok {
			t.Fatalf("manifest references missing entry %s", mf.Path)
		}
		if int64(len(raw)) != mf.Size {
			t.Fatalf("%s size = %d, manifest says %d", mf.Path, len(raw), mf.Size)
		}
		sum := sha256.Sum256(raw)
		if got := hex.EncodeToString(sum[:]); got != mf.SHA256 {
			t.Fatalf("%s sha256 = %s, manifest says %s", mf.Path, got, mf.SHA256)
		}
	}
}

func TestStreamExportAbortsOnSecretWithoutLeavingFiles(t *testing.T) {
	f := newDiagFixture(t)
	// Write a raw JSONL record containing a credential URL directly into
	// the runtime log file to exercise the export-time fail-closed guard.
	logEntries, err := os.ReadDir(f.layout.Logs)
	if err != nil {
		t.Fatal(err)
	}
	var runFile string
	for _, e := range logEntries {
		if strings.HasPrefix(e.Name(), "run-") && strings.HasSuffix(e.Name(), ".jsonl") {
			runFile = filepath.Join(f.layout.Logs, e.Name())
			break
		}
	}
	if runFile == "" {
		f.logs.RecordEvent(logging.Event{
			EventType: logging.EventTypeRuntime,
			Category:  logging.EventCategoryRuntime,
			Module:    "test",
			Action:    "seed",
		})
		logEntries, _ = os.ReadDir(f.layout.Logs)
		for _, e := range logEntries {
			if strings.HasPrefix(e.Name(), "run-") && strings.HasSuffix(e.Name(), ".jsonl") {
				runFile = filepath.Join(f.layout.Logs, e.Name())
				break
			}
		}
	}
	if runFile == "" {
		t.Fatal("could not locate run log file")
	}
	fh, err := os.OpenFile(runFile, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fh.WriteString(`{"timestamp":"2026-11-10T10:00:00Z","category":"runtime","event":"leak https://user:secretpass@example.com/sub"}` + "\n")
	_ = fh.Close()
	if err != nil {
		t.Fatal(err)
	}

	outDir := t.TempDir()
	dest := filepath.Join(outDir, "should-not-exist.zip")
	f.svc.SavePathPicker = func(string) (string, error) { return dest, nil }
	if _, err := f.svc.ExportRecords("", "runtime", "", ""); err == nil {
		t.Fatal("expected secret-scan abort error, got nil")
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("dest file should not exist after aborted export, stat err=%v", err)
	}
	leftovers, err := os.ReadDir(outDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(leftovers) != 0 {
		t.Fatalf("aborted export left temp files behind: %d entries", len(leftovers))
	}
}
