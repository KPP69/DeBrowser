package mihomo

import (
	"strings"
	"testing"
)

func TestGenerateNodesAndMainShape(t *testing.T) {
	nodes := []NodeDef{
		{CoreName: "n-bbb", Config: map[string]any{"name": "节点B", "type": "socks5", "server": "127.0.0.1", "port": float64(18102)}},
		{CoreName: "n-aaa", Config: map[string]any{"name": "节点A", "type": "socks5", "server": "127.0.0.1", "port": float64(18101)}},
	}
	bindings := []BindingDef{
		{Port: 21002, NodeCoreName: "n-bbb"},
		{Port: 21001, NodeCoreName: "n-aaa"},
	}

	nodesOut := GenerateNodes(nodes)
	for _, want := range []string{"proxies:", `"name": "n-aaa"`, `"name": "n-bbb"`} {
		if !strings.Contains(nodesOut, want) {
			t.Errorf("nodes.yaml missing %q:\n%s", want, nodesOut)
		}
	}
	if strings.Index(nodesOut, "n-aaa") > strings.Index(nodesOut, "n-bbb") {
		t.Errorf("nodes not sorted:\n%s", nodesOut)
	}

	mainOut := GenerateMain(bindings, true, 19097, "s3cret")
	for _, want := range []string{
		"external-controller: 127.0.0.1:19097",
		`secret: "s3cret"`,
		"proxy-providers:",
		"all-nodes:",
		"path: ./nodes.yaml",
		"proxy-groups:",
		`name: "sel-21001"`,
		`name: "sel-21002"`,
		"type: select",
		"- all-nodes",
		"port: 21001",
		"port: 21002",
		`proxy: "sel-21001"`,
		`proxy: "sel-21002"`,
		"listen: 127.0.0.1",
	} {
		if !strings.Contains(mainOut, want) {
			t.Errorf("config.yaml missing %q:\n%s", want, mainOut)
		}
	}
	if strings.Index(mainOut, "port: 21001") > strings.Index(mainOut, "port: 21002") {
		t.Errorf("listeners not sorted:\n%s", mainOut)
	}
	for _, banned := range []string{"rules:", "rule-providers", "sub-rules", "dns:"} {
		if strings.Contains(mainOut, banned) {
			t.Errorf("generated config must not contain %q:\n%s", banned, mainOut)
		}
	}
}

func TestGenerateEmpty(t *testing.T) {
	if out := GenerateNodes(nil); !strings.Contains(out, "proxies: []") {
		t.Fatalf("empty nodes.yaml invalid:\n%s", out)
	}
	mainOut := GenerateMain(nil, false, 19097, "x")
	if !strings.Contains(mainOut, "listeners: []") {
		t.Fatalf("empty config.yaml invalid:\n%s", mainOut)
	}
}
