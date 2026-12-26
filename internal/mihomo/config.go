package mihomo

import (
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

// NodeDef is one node for the generated configuration.
type NodeDef struct {
	CoreName string
	Config   map[string]any
}

// BindingDef is one instance binding for the generated configuration.
type BindingDef struct {
	Port         int
	NodeCoreName string
}

var directLANSubRules = []string{
	"IP-CIDR,127.0.0.0/8,DIRECT,no-resolve",
	"IP-CIDR,10.0.0.0/8,DIRECT,no-resolve",
	"IP-CIDR,172.16.0.0/12,DIRECT,no-resolve",
	"IP-CIDR,192.168.0.0/16,DIRECT,no-resolve",
	"IP-CIDR6,::1/128,DIRECT,no-resolve",
	"IP-CIDR6,fc00::/7,DIRECT,no-resolve",
	"IP-CIDR6,fe80::/10,DIRECT,no-resolve",
	"RULE-SET,cn_domain,DIRECT",
	"RULE-SET,cn_ip,DIRECT,no-resolve",
}

// Generate renders the complete core configuration deterministically:
// optimal desktop-Clash-aligned defaults, offline CN-direct rule-providers,
// per-binding sub-rules, nodes sorted by core name, and listeners sorted by port.
func Generate(nodes []NodeDef, bindings []BindingDef, controllerPort int, secret string) string {
	var b strings.Builder
	b.Grow(512 + len(nodes)*256 + len(bindings)*512)
	b.WriteString("# DeBrowser 生成的 Mihomo 配置：请勿手动编辑，重新生成会覆盖。\n")
	b.WriteString("external-controller: 127.0.0.1:")
	b.WriteString(strconv.Itoa(controllerPort))
	b.WriteString("\nsecret: ")
	writeYAMLScalar(&b, secret)
	b.WriteString("\nlog-level: warning\n")
	b.WriteString("ipv6: false\n")
	b.WriteString("unified-delay: true\n")
	b.WriteString("tcp-concurrent: true\n")
	b.WriteString("find-process-mode: off\n")
	b.WriteString("sniffer:\n")
	b.WriteString("  enable: true\n")
	b.WriteString("  parse-pure-ip: true\n")
	b.WriteString("  override-destination: true\n")
	b.WriteString("  skip-dst-address:\n")
	b.WriteString("    - 127.0.0.0/8\n")
	b.WriteString("    - 10.0.0.0/8\n")
	b.WriteString("    - 172.16.0.0/12\n")
	b.WriteString("    - 192.168.0.0/16\n")
	b.WriteString("    - ::1/128\n")
	b.WriteString("    - fc00::/7\n")
	b.WriteString("    - fe80::/10\n")
	b.WriteString("  sniff:\n")
	b.WriteString("    HTTP:\n")
	b.WriteString("      ports:\n")
	b.WriteString("        - 80\n")
	b.WriteString("        - 8080-8880\n")
	b.WriteString("    TLS:\n")
	b.WriteString("      ports:\n")
	b.WriteString("        - 443\n")
	b.WriteString("        - 8443\n")
	b.WriteString("    QUIC:\n")
	b.WriteString("      ports:\n")
	b.WriteString("        - 443\n")
	b.WriteString("        - 8443\n")
	b.WriteString("dns:\n")
	b.WriteString("  enable: true\n")
	b.WriteString("  ipv6: false\n")
	b.WriteString("  default-nameserver:\n")
	b.WriteString("    - 223.5.5.5\n")
	b.WriteString("    - 119.29.29.29\n")
	b.WriteString("  proxy-server-nameserver:\n")
	b.WriteString("    - https://dns.alidns.com/dns-query\n")
	b.WriteString("    - https://doh.pub/dns-query\n")
	b.WriteString("  direct-nameserver:\n")
	b.WriteString("    - https://dns.alidns.com/dns-query\n")
	b.WriteString("    - https://doh.pub/dns-query\n")
	b.WriteString("  nameserver:\n")
	b.WriteString("    - https://dns.alidns.com/dns-query\n")
	b.WriteString("    - https://doh.pub/dns-query\n")

	sortedNodes := append([]NodeDef(nil), nodes...)
	sort.Slice(sortedNodes, func(i, j int) bool { return sortedNodes[i].CoreName < sortedNodes[j].CoreName })
	if len(sortedNodes) == 0 {
		b.WriteString("proxies: []\n")
	} else {
		b.WriteString("proxies:\n")
		var keys []string
		for _, n := range sortedNodes {
			b.WriteString("  - ")
			writeYAMLFlowMap(&b, n.Config, n.CoreName, &keys)
			b.WriteByte('\n')
		}
	}

	sortedBindings := append([]BindingDef(nil), bindings...)
	sort.Slice(sortedBindings, func(i, j int) bool { return sortedBindings[i].Port < sortedBindings[j].Port })
	if len(sortedBindings) == 0 {
		b.WriteString("listeners: []\n")
		return b.String()
	}

	b.WriteString("rule-providers:\n")
	b.WriteString("  cn_domain:\n    type: file\n    behavior: domain\n    format: mrs\n    path: ./rules/cn_domain.mrs\n")
	b.WriteString("  cn_ip:\n    type: file\n    behavior: ipcidr\n    format: mrs\n    path: ./rules/cn_ip.mrs\n")

	b.WriteString("sub-rules:\n")
	for _, bd := range sortedBindings {
		portStr := strconv.Itoa(bd.Port)
		b.WriteString("  \"r-")
		b.WriteString(portStr)
		b.WriteString("\":\n")
		for _, rule := range directLANSubRules {
			b.WriteString("    - ")
			writeYAMLScalar(&b, rule)
			b.WriteByte('\n')
		}
		b.WriteString("    - ")
		writeYAMLScalar(&b, "MATCH,"+bd.NodeCoreName)
		b.WriteByte('\n')
	}

	b.WriteString("listeners:\n")
	for _, bd := range sortedBindings {
		portStr := strconv.Itoa(bd.Port)
		b.WriteString("  - name: \"inst-")
		b.WriteString(portStr)
		b.WriteString("\"\n    type: mixed\n    listen: 127.0.0.1\n    port: ")
		b.WriteString(portStr)
		b.WriteString("\n    rule: \"r-")
		b.WriteString(portStr)
		b.WriteString("\"\n")
	}
	return b.String()
}

func writeYAMLScalar(b *strings.Builder, s string) {
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029 {
				fmt.Fprintf(b, `\u%04x`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
}

func writeYAMLFlowMap(b *strings.Builder, m map[string]any, coreName string, keysBuf *[]string) {
	keys := (*keysBuf)[:0]
	hasName := false
	for k := range m {
		if k == "name" {
			hasName = true
		}
		keys = append(keys, k)
	}
	if !hasName {
		keys = append(keys, "name")
	}
	sort.Strings(keys)
	*keysBuf = keys

	b.WriteByte('{')
	for i, k := range keys {
		if i > 0 {
			b.WriteString(", ")
		}
		// YAML 1.2 limits implicit flow-mapping keys to 1024 characters;
		// emit explicit key syntax (? "...") when the key could exceed that.
		if len(k) > 160 {
			b.WriteString("? ")
		}
		writeYAMLScalar(b, k)
		b.WriteString(": ")
		if k == "name" {
			writeYAMLScalar(b, coreName)
		} else {
			writeYAMLValue(b, m[k])
		}
	}
	b.WriteByte('}')
}

func writeYAMLValue(b *strings.Builder, v any) {
	switch t := v.(type) {
	case string:
		writeYAMLScalar(b, t)
	case bool:
		if t {
			b.WriteString("true")
		} else {
			b.WriteString("false")
		}
	case int:
		b.WriteString(strconv.Itoa(t))
	case int64:
		b.WriteString(strconv.FormatInt(t, 10))
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			b.WriteString("null")
		} else if t >= -9007199254740992 && t <= 9007199254740992 && t == float64(int64(t)) {
			b.WriteString(strconv.FormatInt(int64(t), 10))
		} else {
			b.WriteString(strconv.FormatFloat(t, 'g', -1, 64))
		}
	case nil:
		b.WriteString("null")
	default:
		if data, err := json.Marshal(v); err == nil {
			b.Write(data)
		} else {
			b.WriteString("null")
		}
	}
}
