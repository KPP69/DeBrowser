package mihomo

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		"mode: rule",
		"ipv6: false",
		"unified-delay: true",
		"tcp-concurrent: true",
		"find-process-mode: off",
		"geodata-mode: false",
		"sniffer:",
		"override-destination: false",
		"dns:",
		"1.1.1.1",
		"8.8.8.8",
		"https://dns.alidns.com/dns-query",
		"https://doh.pub/dns-query",
		"https://cloudflare-dns.com/dns-query",
		"geo-auto-update: false",
		`"name": "n-aaa"`, // core-side names replace display names
		`"name": "n-bbb"`,
		"port: 21001",
		"port: 21002",
		"listen: 127.0.0.1",
		"rule-providers:",
		"path: ./rules/cn_domain.mrs",
		"path: ./rules/cn_ip.mrs",
		"rules:",
		"IP-CIDR,127.0.0.0/8,DIRECT,no-resolve",
		"IP-CIDR,10.0.0.0/8,DIRECT,no-resolve",
		"IP-CIDR,172.16.0.0/12,DIRECT,no-resolve",
		"IP-CIDR,192.168.0.0/16,DIRECT,no-resolve",
		"DOMAIN,metadata.google.internal,REJECT",
		"DOMAIN,metadata.goog,REJECT",
		"IP-CIDR,169.254.0.0/16,REJECT,no-resolve",
		"IP-CIDR,100.100.100.200/32,REJECT,no-resolve",
		"IP-CIDR6,::1/128,DIRECT,no-resolve",
		"IP-CIDR6,fd00:ec2::254/128,REJECT,no-resolve",
		"IP-CIDR6,fc00::/7,DIRECT,no-resolve",
		"IP-CIDR6,fe80::/10,REJECT,no-resolve",
		"RULE-SET,cn_domain,DIRECT",
		"RULE-SET,cn_ip,DIRECT,no-resolve",
		`"IN-NAME,inst-21001,n-aaa"`,
		`"IN-NAME,inst-21002,n-bbb"`,
		"MATCH,REJECT",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("generated config missing %q:\n%s", want, out)
		}
	}
	// Deterministic: nodes sorted by core name, listeners by port.
	if strings.Index(out, "n-aaa") > strings.Index(out, "n-bbb") {
		t.Errorf("nodes not sorted:\n%s", out)
	}
	if strings.Index(out, "port: 21001") > strings.Index(out, "port: 21002") {
		t.Errorf("listeners not sorted:\n%s", out)
	}
	// Listeners must NOT hard-bind proxy: (which would bypass CN-Direct rules).
	// Proxy groups, sub-rules, fake-ip, 1053 listener, tun, and mixed-port 7890 stay out.
	for _, banned := range []string{`proxy: "n-aaa"`, `proxy: "n-bbb"`, "proxy-groups", "sub-rules", "fake-ip", "1053", "tun:", "mixed-port: 7890"} {
		if strings.Contains(out, banned) {
			t.Errorf("generated config must not contain %q:\n%s", banned, out)
		}
	}
}

func TestGenerateEmpty(t *testing.T) {
	out := Generate(nil, nil, 19097, "x")
	if !strings.Contains(out, "proxies: []") || !strings.Contains(out, "listeners: []") || !strings.Contains(out, "MATCH,REJECT") {
		t.Fatalf("empty state must still render a valid config:\n%s", out)
	}
}

func TestEnsureRuleFiles(t *testing.T) {
	dir := t.TempDir()
	if err := EnsureRuleFiles(dir); err != nil {
		t.Fatalf("EnsureRuleFiles: %v", err)
	}
	for _, name := range []string{"cn_domain.mrs", "cn_ip.mrs"} {
		fi, err := os.Stat(filepath.Join(dir, "rules", name))
		if err != nil || fi.Size() == 0 {
			t.Fatalf("rule file %s missing or empty: err=%v", name, err)
		}
	}
	// Corrupt one file and ensure EnsureRuleFiles self-heals it.
	badPath := filepath.Join(dir, "rules", "cn_ip.mrs")
	if err := os.WriteFile(badPath, []byte("corrupted"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := EnsureRuleFiles(dir); err != nil {
		t.Fatalf("EnsureRuleFiles self-heal: %v", err)
	}
	sum, err := sha256FileHex(badPath)
	if err != nil || sum != sha256Hex(embeddedCNIPMRS) {
		t.Fatalf("EnsureRuleFiles did not restore cn_ip.mrs: sum=%s err=%v", sum, err)
	}
}
