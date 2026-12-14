package mihomo

import (
	"context"
	"net"
	"strings"
	"testing"
)

func TestClientTransportErrorsNeverLeakURLOrSecret(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	const secret = "top-secret-bearer-token"
	cl := NewClient(port, secret)

	calls := []struct {
		name string
		fn   func() error
	}{
		{"Version", func() error { return cl.Version(context.Background()) }},
		{"ReloadConfig", func() error { return cl.ReloadConfig(context.Background(), `C:\tmp\config.yaml`) }},
		{"Delay", func() error {
			_, err := cl.Delay(context.Background(), "n-1", "http://secret-target.example/probe?token=xyz", 500)
			return err
		}},
	}
	for _, tc := range calls {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.fn()
			if err == nil {
				t.Fatal("expected error on closed port")
			}
			msg := err.Error()
			for _, forbidden := range []string{"http://", "https://", "secret-target.example", "token=xyz", secret} {
				if strings.Contains(msg, forbidden) {
					t.Fatalf("%s error leaked %q: %v", tc.name, forbidden, err)
				}
			}
		})
	}
}
