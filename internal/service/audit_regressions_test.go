package service

import (
	"testing"
)

func TestIsBlockedProxyServerCloudMetadataAndUnspecifiedAllPorts(t *testing.T) {
	blocked := []struct {
		host string
		port int
	}{
		{"metadata.google.internal", 80},
		{"metadata.google.internal", 8080},
		{"metadata.goog", 443},
		{"0.0.0.0", 80},
		{"0.0.0.0", 1080},
		{"::", 443},
		{"::", 7890},
		{"169.254.169.254", 80},
		{"169.254.169.254", 8080},
	}
	for _, tc := range blocked {
		if err := isBlockedProxyServer(tc.host, tc.port); err == nil {
			t.Errorf("expected isBlockedProxyServer(%q, %d) to return error", tc.host, tc.port)
		}
	}
	if err := isBlockedProxyServer("example.com", 443); err != nil {
		t.Errorf("expected public host example.com:443 to be allowed, got %v", err)
	}
}

func TestIsExplicitLoopbackHost(t *testing.T) {
	yes := []string{"127.0.0.1", "127.0.0.2", "::1", "localhost", "sub.localhost", "LOCALHOST"}
	for _, h := range yes {
		if !isExplicitLoopbackHost(h) {
			t.Errorf("expected isExplicitLoopbackHost(%q) == true", h)
		}
	}
	no := []string{"example.com", "8.8.8.8", "169.254.169.254", "0.0.0.0", ""}
	for _, h := range no {
		if isExplicitLoopbackHost(h) {
			t.Errorf("expected isExplicitLoopbackHost(%q) == false", h)
		}
	}
}

func TestSyncPageResolveActiveTargetGenFocusAndAltTab(t *testing.T) {
	pt := newPageTracker(nil, true, nil, nil)
	pt.mu.Lock()
	pt.visible["t1"] = true
	pt.visible["t2"] = true
	pt.focused["t1"] = true
	pt.focused["t2"] = false
	pt.mu.Unlock()

	// Two visible tabs, t1 focused -> t1 wins with resolved visible count 1 so sync stays unpaused.
	if got, visCount, _ := pt.resolveActiveTargetGen("t2"); got != "t1" || visCount != 1 {
		t.Fatalf("expected focused tab t1 (visCount=1), got %q (visCount=%d)", got, visCount)
	}

	// Alt-tab: neither tab is focused, both still visible -> keep currentActive ("t1") without churn.
	pt.mu.Lock()
	pt.focused["t1"] = false
	pt.mu.Unlock()
	if got, _, _ := pt.resolveActiveTargetGen("t1"); got != "t1" {
		t.Fatalf("expected alt-tab to retain currentActive t1, got %q", got)
	}
}

func TestNormalizePopupURL(t *testing.T) {
	if got := normalizePopupURL("https://example.com/a?x=1#frag"); got != "https://example.com/a?x=1" {
		t.Fatalf("unexpected normalized URL: %q", got)
	}
	if got := normalizePopupURL("about:blank"); got != "" {
		t.Fatalf("expected about:blank to normalize empty, got %q", got)
	}
}
