package mihomo

import (
	"context"
	"math"
	"net"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestProp_ClientTransportErrorsNeverLeakURLOrSecret(t *testing.T) {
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

func TestProp_GenerateAlwaysProducesValidYAML(t *testing.T) {
	trickyStrings := []string{
		"",
		"plain",
		"quotes \" and \\ backslash",
		"ctrl\x00\x07\x08\x1f\x7f\u0085\u009fend",
		"unicode-lines\u2028and\u2029sep",
		"newline\nand\rcarriage\ttab",
	}
	nodes := make([]NodeDef, 0, len(trickyStrings))
	for i, s := range trickyStrings {
		nodes = append(nodes, NodeDef{
			CoreName: "n-" + string(rune('a'+i)),
			Config: map[string]any{
				"type":     "ss",
				"server":   "1.2.3.4",
				"port":     443,
				"note":     s,
				"nanVal":   math.NaN(),
				"posInf":   math.Inf(1),
				"negInf":   math.Inf(-1),
				"hugeFlt":  1e20,
				"exactInt": float64(8388),
			},
		})
	}
	out := Generate(nodes, []BindingDef{{Port: 21001, NodeCoreName: "n-a"}}, 19097, "sec\"ret\x7f\u2028")
	var parsed map[string]any
	if err := yaml.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("Generate emitted invalid YAML: %v\n%s", err, out)
	}
	for _, forbidden := range []rune{'\x7f', '\u0085', '\u2028', '\u2029'} {
		if strings.ContainsRune(out, forbidden) {
			t.Fatalf("Generate emitted unescaped rune %U in YAML output", forbidden)
		}
	}
}
