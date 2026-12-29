package mihomo

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func TestGenerateConfigRejectsCloudMetadataKeepsCNDirect(t *testing.T) {
	nodes := []NodeDef{
		{
			CoreName: "n1",
			Config: map[string]any{
				"name":     "HK-1",
				"type":     "ss",
				"server":   "example.com",
				"port":     443,
				"cipher":   "aes-128-gcm",
				"password": "pw",
			},
		},
	}
	bindings := []BindingDef{
		{Port: 21001, NodeCoreName: "n1"},
	}
	cfg := Generate(nodes, bindings, 19097, "secret")

	if !strings.Contains(cfg, "IP-CIDR,169.254.0.0/16,REJECT,no-resolve") {
		t.Fatalf("expected 169.254.0.0/16 to be REJECT, got:\n%s", cfg)
	}
	if strings.Contains(cfg, "IP-CIDR,169.254.0.0/16,DIRECT") {
		t.Fatalf("169.254.0.0/16 must not be DIRECT, got:\n%s", cfg)
	}
	for _, want := range []string{
		"IP-CIDR,127.0.0.0/8,DIRECT,no-resolve",
		"IP-CIDR,192.168.0.0/16,DIRECT,no-resolve",
		"RULE-SET,cn_domain,DIRECT",
		"RULE-SET,cn_ip,DIRECT",
	} {
		if !strings.Contains(cfg, want) {
			t.Fatalf("expected v1 CN-direct/LAN rule %q to be preserved", want)
		}
	}
}

func TestCloseInboundConnectionsBatchSingleListCall(t *testing.T) {
	var listCalls atomic.Int32
	var mu sync.Mutex
	var deleted []string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/connections":
			listCalls.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"connections": []map[string]any{
					{"id": "c1", "metadata": map[string]any{"inboundPort": "21001"}},
					{"id": "c2", "metadata": map[string]any{"inboundPort": "21002"}},
					{"id": "c3", "metadata": map[string]any{"inboundPort": "21003"}},
				},
			})
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/connections/"):
			mu.Lock()
			deleted = append(deleted, strings.TrimPrefix(r.URL.Path, "/connections/"))
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	cl := &Client{base: srv.URL, secret: "s", http: srv.Client()}
	if err := cl.CloseInboundConnectionsBatch(context.Background(), []int{21001, 21003}); err != nil {
		t.Fatalf("CloseInboundConnectionsBatch failed: %v", err)
	}
	if got := listCalls.Load(); got != 1 {
		t.Fatalf("expected exactly 1 GET /connections call, got %d", got)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(deleted) != 2 || deleted[0] != "c1" || deleted[1] != "c3" {
		t.Fatalf("unexpected deleted IDs: %v", deleted)
	}
}

func TestMatchesProxyOverrideURLDefaultPorts(t *testing.T) {
	uHTTPS, _ := url.Parse("https://internal.corp/path")
	uHTTP, _ := url.Parse("http://internal.corp/path")
	if !matchesProxyOverrideURL("internal.corp:443", uHTTPS) {
		t.Fatalf("expected https URL without explicit port to match :443 override")
	}
	if matchesProxyOverrideURL("internal.corp:80", uHTTPS) {
		t.Fatalf("expected https URL without explicit port not to match :80 override")
	}
	if !matchesProxyOverrideURL("internal.corp:80", uHTTP) {
		t.Fatalf("expected http URL without explicit port to match :80 override")
	}
}
