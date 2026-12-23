package mihomo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"testing"
)

func TestClientIgnoresEnvProxy(t *testing.T) {
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"version":"test"}`))
	}))
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}

	// Point HTTP_PROXY at an unreachable address; Client must bypass it.
	t.Setenv("HTTP_PROXY", "http://127.0.0.1:1")
	t.Setenv("NO_PROXY", "")

	c := NewClient(port, "test-secret")
	if err := c.Version(context.Background()); err != nil {
		t.Fatalf("Ping failed with HTTP_PROXY set: %v", err)
	}
	if gotAuth != "Bearer test-secret" {
		t.Fatalf("Authorization header = %q, want Bearer test-secret", gotAuth)
	}
}
