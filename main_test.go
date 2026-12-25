package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/KPP69/DeBrowser/internal/config"
	"github.com/KPP69/DeBrowser/internal/paths"
	"github.com/KPP69/DeBrowser/internal/singleinstance"
)

func TestSecondaryLaunchDoesNotEnsureLayoutBeforeLock(t *testing.T) {
	root := filepath.Join(t.TempDir(), "portable")
	layout, err := paths.Resolve(root)
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}

	lock, err := singleinstance.Acquire(layout.InstanceLock)
	if err != nil {
		t.Fatalf("primary Acquire: %v", err)
	}
	defer func() { _ = lock.Release() }()

	t.Setenv(config.EnvAppRoot, root)
	if err := run(); err != nil {
		t.Fatalf("secondary run() returned error: %v", err)
	}

	// Activation signal must have been published.
	pending, err := singleinstance.ConsumeActivation(layout.ActivationFile)
	if err != nil || !pending {
		t.Fatalf("ConsumeActivation = (%v, %v), want (true, nil)", pending, err)
	}

	// Secondary launch must NOT have run Layout.Ensure() or created any sibling dirs.
	for _, dir := range []string{layout.Logs, layout.Profiles, layout.Mihomo, layout.Config, layout.Backups, layout.WebView2} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("secondary launch unexpectedly created %s (stat err=%v)", dir, err)
		}
	}
}
