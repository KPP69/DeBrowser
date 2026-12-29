package mihomo

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRotatingLogWriterRotateFailureCooldown(t *testing.T) {
	dir := t.TempDir()
	logPath := filepath.Join(dir, "core.log")
	// Block rotation by creating a non-empty directory at core.log.1 so
	// os.Remove and RenameWithRetry fail deterministically.
	backupDir := logPath + ".1"
	if err := os.MkdirAll(backupDir, 0o755); err != nil {
		t.Fatalf("mkdir backup blocker: %v", err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, "keep"), []byte("x"), 0o600); err != nil {
		t.Fatalf("write blocker file: %v", err)
	}

	w := newRotatingLogWriter(logPath, 16, nil)
	defer func() { _ = w.Close() }()

	if _, err := w.Write([]byte("0123456789abcdef")); err != nil {
		t.Fatalf("initial write: %v", err)
	}
	// Trigger rotation attempt that fails and sets cooldown.
	if _, err := w.Write([]byte("trigger-rotate")); err != nil {
		t.Fatalf("write during failed rotate: %v", err)
	}
	if !w.rotateFailUntil.After(time.Now()) {
		t.Fatalf("expected rotateFailUntil to be in the future after failed rotate, got %v", w.rotateFailUntil)
	}
	savedCooldown := w.rotateFailUntil
	// Subsequent oversized write within cooldown must NOT retry rename.
	if _, err := w.Write([]byte("within-cooldown-write")); err != nil {
		t.Fatalf("write within cooldown: %v", err)
	}
	if !w.rotateFailUntil.Equal(savedCooldown) {
		t.Fatalf("rotateFailUntil changed during cooldown: got %v, want %v", w.rotateFailUntil, savedCooldown)
	}
}

func TestManagerStartNilClientRejected(t *testing.T) {
	m := NewManager(t.TempDir())
	err := m.Start(context.Background(), 19097, nil)
	if err == nil || !strings.Contains(err.Error(), "控制客户端") {
		t.Fatalf("Start with nil client = %v, want explicit control client error", err)
	}
}

func TestCloseInboundConnectionsSetOversizedBodyError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		// Write slightly more than maxConnectionsBodyBytes (8 MiB).
		chunk := strings.Repeat("a", 64*1024)
		for written := 0; written <= maxConnectionsBodyBytes; written += len(chunk) {
			_, _ = w.Write([]byte(chunk))
		}
	}))
	defer srv.Close()

	port := srv.Listener.Addr().(*net.TCPAddr).Port
	c := NewClient(port, "secret")
	err := c.closeInboundConnectionsSet(context.Background(), []string{"in-1"}, nil)
	if err == nil {
		t.Fatal("expected oversized response error, got nil")
	}
	if !strings.Contains(err.Error(), "8 MB") {
		t.Fatalf("expected > 8 MB error, got: %v", err)
	}
}
