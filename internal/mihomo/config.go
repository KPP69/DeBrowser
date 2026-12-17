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

// Generate renders the complete core configuration deterministically:
// nodes sorted by core name, listeners sorted by port.
func Generate(nodes []NodeDef, bindings []BindingDef, controllerPort int, secret string) string {
	var b strings.Builder
	b.Grow(256 + len(nodes)*256 + len(bindings)*128)
	b.WriteString("# DeBrowser 生成的 Mihomo 配置：请勿手动编辑，重新生成会覆盖。\n")
	b.WriteString("external-controller: 127.0.0.1:")
	b.WriteString(strconv.Itoa(controllerPort))
	b.WriteString("\nsecret: ")
	writeYAMLScalar(&b, secret)
	b.WriteString("\nlog-level: warning\n")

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
	} else {
		b.WriteString("listeners:\n")
		for _, bd := range sortedBindings {
			portStr := strconv.Itoa(bd.Port)
			b.WriteString("  - name: \"inst-")
			b.WriteString(portStr)
			b.WriteString("\"\n    type: mixed\n    listen: 127.0.0.1\n    port: ")
			b.WriteString(portStr)
			b.WriteString("\n    proxy: ")
			writeYAMLScalar(&b, bd.NodeCoreName)
			b.WriteByte('\n')
		}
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
