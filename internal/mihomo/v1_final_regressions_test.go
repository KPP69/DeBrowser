package mihomo

import (
	"strings"
	"testing"
)

func TestSplitOverrideHostPortStripsTrailingDot(t *testing.T) {
	cases := []struct {
		raw      string
		wantHost string
		wantPort string
	}{
		{"metadata.google.internal.", "metadata.google.internal", ""},
		{"LOCALHOST.:8080", "localhost", "8080"},
		{"[::1]:443", "::1", "443"},
		{"example.com...", "example.com", ""},
		{"  127.0.0.1.:7890 ", "127.0.0.1", "7890"},
	}
	for _, tc := range cases {
		h, p := splitOverrideHostPort(tc.raw)
		if h != tc.wantHost || p != tc.wantPort {
			t.Errorf("splitOverrideHostPort(%q) = (%q, %q), want (%q, %q)", tc.raw, h, p, tc.wantHost, tc.wantPort)
		}
	}
}

func TestGenerateConfigBlocksAllIMDSAndLinkLocal(t *testing.T) {
	out := Generate(nil, nil, 19090, "secret")
	for _, want := range []string{
		"DOMAIN,metadata.google.internal,REJECT",
		"DOMAIN,metadata.goog,REJECT",
		"IP-CIDR,169.254.0.0/16,REJECT,no-resolve",
		"IP-CIDR,100.100.100.200/32,REJECT,no-resolve",
		"IP-CIDR6,fd00:ec2::254/128,REJECT,no-resolve",
		"IP-CIDR6,fe80::/10,REJECT,no-resolve",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("generated config missing %q", want)
		}
	}
	if strings.Contains(out, "IP-CIDR6,fe80::/10,DIRECT,no-resolve") {
		t.Errorf("fe80::/10 must be REJECT, not DIRECT")
	}
	idxAWS6 := strings.Index(out, "IP-CIDR6,fd00:ec2::254/128,REJECT,no-resolve")
	idxULA := strings.Index(out, "IP-CIDR6,fc00::/7,DIRECT,no-resolve")
	if idxAWS6 < 0 || idxULA < 0 || idxAWS6 > idxULA {
		t.Errorf("fd00:ec2::254/128 must precede fc00::/7 DIRECT (aws6=%d, ula=%d)", idxAWS6, idxULA)
	}
}
