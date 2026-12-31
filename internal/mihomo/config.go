package mihomo

import (
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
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

const hexDigits = "0123456789abcdef"

// Generate renders the complete core configuration deterministically:
// nodes sorted by core name, listeners sorted by port.
func Generate(nodes []NodeDef, bindings []BindingDef, controllerPort int, secret string) string {
	var b strings.Builder
	b.Grow(256 + len(nodes)*384 + len(bindings)*128)
	b.WriteString("# DeBrowser 生成的 Mihomo 配置：请勿手动编辑，重新生成会覆盖。\n")
	b.WriteString("external-controller: 127.0.0.1:")
	b.WriteString(strconv.Itoa(controllerPort))
	b.WriteString("\nsecret: ")
	writeYAMLScalar(&b, secret)
	b.WriteString("\nlog-level: warning\nmode: rule\nipv6: false\nunified-delay: true\ntcp-concurrent: true\nfind-process-mode: off\ngeodata-mode: false\ngeo-auto-update: false\n")
	b.WriteString("sniffer:\n")
	b.WriteString("  enable: true\n")
	b.WriteString("  parse-pure-ip: true\n")
	b.WriteString("  override-destination: false\n")
	b.WriteString("  skip-dst-address:\n")
	b.WriteString("    - 127.0.0.0/8\n")
	b.WriteString("    - 10.0.0.0/8\n")
	b.WriteString("    - 172.16.0.0/12\n")
	b.WriteString("    - 192.168.0.0/16\n")
	b.WriteString("    - 169.254.0.0/16\n")
	b.WriteString("    - ::1/128\n")
	b.WriteString("    - fc00::/7\n")
	b.WriteString("    - fe80::/10\n")
	b.WriteString("  sniff:\n")
	b.WriteString("    HTTP:\n      ports: [80, 8080-8880]\n")
	b.WriteString("    TLS:\n      ports: [443, 8443]\n")
	b.WriteString("    QUIC:\n      ports: [443, 8443]\n")
	b.WriteString("dns:\n")
	b.WriteString("  enable: true\n")
	b.WriteString("  ipv6: false\n")
	b.WriteString("  default-nameserver:\n    - 223.5.5.5\n    - 119.29.29.29\n    - 1.1.1.1\n    - 8.8.8.8\n")
	b.WriteString("  proxy-server-nameserver:\n    - https://dns.alidns.com/dns-query\n    - https://doh.pub/dns-query\n    - https://cloudflare-dns.com/dns-query\n")
	b.WriteString("  direct-nameserver:\n    - https://dns.alidns.com/dns-query\n    - https://doh.pub/dns-query\n")
	b.WriteString("  nameserver:\n    - https://dns.alidns.com/dns-query\n    - https://doh.pub/dns-query\n    - https://cloudflare-dns.com/dns-query\n")

	sortedNodes := append([]NodeDef(nil), nodes...)
	slices.SortFunc(sortedNodes, func(a, b NodeDef) int { return cmp.Compare(a.CoreName, b.CoreName) })
	if len(sortedNodes) == 0 {
		b.WriteString("proxies: []\n")
	} else {
		b.WriteString("proxies:\n")
		var keys []string
		for _, n := range sortedNodes {
			b.WriteString("  - ")
			writeYAMLFlowMap(&b, n.Config, n.CoreName, true, &keys)
			b.WriteByte('\n')
		}
	}

	sortedBindings := append([]BindingDef(nil), bindings...)
	slices.SortFunc(sortedBindings, func(a, b BindingDef) int { return cmp.Compare(a.Port, b.Port) })
	if len(sortedBindings) == 0 {
		b.WriteString("listeners: []\n")
	} else {
		b.WriteString("listeners:\n")
		for _, bd := range sortedBindings {
			portStr := strconv.Itoa(bd.Port)
			b.WriteString("  - name: \"inst-")
			b.WriteString(portStr)
			b.WriteString("\"\n    type: mixed\n    listen: 127.0.0.1\n    port: ")
			b.WriteString(portStr)
			b.WriteByte('\n')
		}
	}

	b.WriteString("rule-providers:\n")
	b.WriteString("  cn_domain:\n    type: file\n    behavior: domain\n    format: mrs\n    path: ./rules/cn_domain.mrs\n")
	b.WriteString("  cn_ip:\n    type: file\n    behavior: ipcidr\n    format: mrs\n    path: ./rules/cn_ip.mrs\n")
	b.WriteString("rules:\n")
	b.WriteString("  - IP-CIDR,127.0.0.0/8,DIRECT,no-resolve\n")
	b.WriteString("  - IP-CIDR,10.0.0.0/8,DIRECT,no-resolve\n")
	b.WriteString("  - IP-CIDR,172.16.0.0/12,DIRECT,no-resolve\n")
	b.WriteString("  - IP-CIDR,192.168.0.0/16,DIRECT,no-resolve\n")
	b.WriteString("  - DOMAIN,metadata.google.internal,REJECT\n")
	b.WriteString("  - DOMAIN,metadata.goog,REJECT\n")
	b.WriteString("  - IP-CIDR,169.254.0.0/16,REJECT,no-resolve\n")
	b.WriteString("  - IP-CIDR,100.100.100.200/32,REJECT,no-resolve\n")
	b.WriteString("  - IP-CIDR6,::1/128,DIRECT,no-resolve\n")
	b.WriteString("  - IP-CIDR6,fd00:ec2::254/128,REJECT,no-resolve\n")
	b.WriteString("  - IP-CIDR6,fc00::/7,DIRECT,no-resolve\n")
	b.WriteString("  - IP-CIDR6,fe80::/10,REJECT,no-resolve\n")
	b.WriteString("  - RULE-SET,cn_domain,DIRECT\n")
	b.WriteString("  - RULE-SET,cn_ip,DIRECT,no-resolve\n")
	for _, bd := range sortedBindings {
		b.WriteString("  - ")
		writeYAMLScalar(&b, "IN-NAME,inst-"+strconv.Itoa(bd.Port)+","+bd.NodeCoreName)
		b.WriteByte('\n')
	}
	b.WriteString("  - MATCH,REJECT\n")
	return b.String()
}

func writeYAMLScalar(b *strings.Builder, s string) {
	b.WriteByte('"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c >= 0x20 && c < 0x7f && c != '"' && c != '\\' {
			i++
			continue
		}
		if i > start {
			b.WriteString(s[start:i])
		}
		if c < 0x80 {
			switch c {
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
				var esc [6]byte
				esc[0] = '\\'
				esc[1] = 'u'
				esc[2] = '0'
				esc[3] = '0'
				esc[4] = hexDigits[c>>4]
				esc[5] = hexDigits[c&0x0f]
				b.Write(esc[:])
			}
			i++
			start = i
			continue
		}
		r, w := utf8.DecodeRuneInString(s[i:])
		if (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029 {
			var esc [6]byte
			esc[0] = '\\'
			esc[1] = 'u'
			esc[2] = hexDigits[(r>>12)&0x0f]
			esc[3] = hexDigits[(r>>8)&0x0f]
			esc[4] = hexDigits[(r>>4)&0x0f]
			esc[5] = hexDigits[r&0x0f]
			b.Write(esc[:])
		} else if r == utf8.RuneError && w == 1 {
			b.WriteRune(utf8.RuneError)
		} else {
			b.WriteString(s[i : i+w])
		}
		i += w
		start = i
	}
	if start < len(s) {
		b.WriteString(s[start:])
	}
	b.WriteByte('"')
}

func writeYAMLFlowMap(b *strings.Builder, m map[string]any, coreName string, overrideName bool, keysBuf *[]string) {
	base := len(*keysBuf)
	hasName := false
	for k := range m {
		if overrideName && k == "name" {
			hasName = true
		}
		*keysBuf = append(*keysBuf, k)
	}
	if overrideName && !hasName {
		*keysBuf = append(*keysBuf, "name")
	}
	keys := (*keysBuf)[base:]
	slices.Sort(keys)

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
		if overrideName && k == "name" {
			writeYAMLScalar(b, coreName)
		} else {
			writeYAMLValue(b, m[k], keysBuf)
		}
	}
	b.WriteByte('}')
	*keysBuf = (*keysBuf)[:base]
}

func writeYAMLValue(b *strings.Builder, v any, keysBuf *[]string) {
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
	case map[string]any:
		writeYAMLFlowMap(b, t, "", false, keysBuf)
	case []any:
		b.WriteByte('[')
		for i, elem := range t {
			if i > 0 {
				b.WriteString(", ")
			}
			writeYAMLValue(b, elem, keysBuf)
		}
		b.WriteByte(']')
	case []string:
		b.WriteByte('[')
		for i, elem := range t {
			if i > 0 {
				b.WriteString(", ")
			}
			writeYAMLScalar(b, elem)
		}
		b.WriteByte(']')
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
