package mihomo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestGenerateShape(t *testing.T) {
	out := Generate(
		[]NodeDef{
			{CoreName: "n-bbb", Config: map[string]any{"name": "节点B", "type": "socks5", "server": "127.0.0.1", "port": float64(18102)}},
			{CoreName: "n-aaa", Config: map[string]any{"name": "节点A", "type": "socks5", "server": "127.0.0.1", "port": float64(18101)}},
		},
		[]BindingDef{
			{Port: 21002, NodeCoreName: "n-bbb"},
			{Port: 21001, NodeCoreName: "n-aaa"},
		},
		19097, "s3cret",
	)
	for _, want := range []string{
		"external-controller: 127.0.0.1:19097",
		`secret: "s3cret"`,
		"ipv6: false",
		"unified-delay: true",
		"tcp-concurrent: true",
		"find-process-mode: off",
		"sniffer:",
		"parse-pure-ip: true",
		"override-destination: true",
		"skip-dst-address:",
		"192.168.0.0/16",
		"dns:",
		"proxy-server-nameserver:",
		"direct-nameserver:",
		"https://dns.alidns.com/dns-query",
		`"name": "n-aaa"`,
		`"name": "n-bbb"`,
		"rule-providers:",
		"path: ./rules/cn_domain.mrs",
		"path: ./rules/cn_ip.mrs",
		"sub-rules:",
		`"r-21001":`,
		`"r-21002":`,
		`"RULE-SET,cn_domain,DIRECT"`,
		`"RULE-SET,cn_ip,DIRECT,no-resolve"`,
		`"MATCH,n-aaa"`,
		`"MATCH,n-bbb"`,
		"port: 21001",
		"port: 21002",
		`rule: "r-21001"`,
		`rule: "r-21002"`,
		"listen: 127.0.0.1",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("generated config missing %q:\n%s", want, out)
		}
	}
	// Deterministic: nodes sorted by core name, listeners by port.
	if strings.Index(out, `"name": "n-aaa"`) > strings.Index(out, `"name": "n-bbb"`) {
		t.Errorf("nodes not sorted:\n%s", out)
	}
	if strings.Index(out, "port: 21001") > strings.Index(out, "port: 21002") {
		t.Errorf("listeners not sorted:\n%s", out)
	}
	// Never emit fragile global IN-NAME / MATCH,REJECT / fake-ip / DNS listener / TUN / mixed-port / proxy-groups.
	for _, banned := range []string{"IN-NAME", "MATCH,REJECT", "proxy-groups", "fake-ip", "listen: 0.0.0.0", "mixed-port:", "tun:", "allow-lan:", "1.1.1.1/dns-query", "8.8.8.8/dns-query"} {
		if strings.Contains(out, banned) {
			t.Errorf("generated config must not contain %q:\n%s", banned, out)
		}
	}
	var parsed map[string]any
	if err := yaml.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("generated config is not valid YAML: %v\n%s", err, out)
	}
}

func TestGenerateEmpty(t *testing.T) {
	out := Generate(nil, nil, 19097, "x")
	for _, want := range []string{
		"ipv6: false",
		"unified-delay: true",
		"tcp-concurrent: true",
		"find-process-mode: off",
		"sniffer:",
		"dns:",
		"proxies: []",
		"listeners: []",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("empty state missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "sub-rules:") {
		t.Fatalf("empty state should not emit sub-rules:\n%s", out)
	}
}

func TestEnsureRules(t *testing.T) {
	dir := t.TempDir()
	if err := EnsureRules(dir); err != nil {
		t.Fatalf("EnsureRules first call: %v", err)
	}
	for _, name := range []string{"cn_domain.mrs", "cn_ip.mrs"} {
		fi, err := os.Stat(filepath.Join(dir, "rules", name))
		if err != nil {
			t.Fatalf("missing %s: %v", name, err)
		}
		if fi.Size() < 1000 {
			t.Fatalf("unexpected small size for %s: %d", name, fi.Size())
		}
	}
	// Idempotent second call.
	if err := EnsureRules(dir); err != nil {
		t.Fatalf("EnsureRules second call: %v", err)
	}
}
