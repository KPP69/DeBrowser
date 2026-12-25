package mihomo

import (
	"fmt"
	"net"
	"testing"
)

func BenchmarkProbePortFree(b *testing.B) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		b.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if ProbePort(port) {
			b.Fatalf("expected free port %d to report unoccupied", port)
		}
	}
}

func BenchmarkMihomoGenerateConfig(b *testing.B) {
	nodes := make([]NodeDef, 200)
	for i := range nodes {
		nodes[i] = NodeDef{
			CoreName: fmt.Sprintf("node-%03d", i),
			Config: map[string]any{
				"name":       fmt.Sprintf("节点 %03d \"quoted\"\nline", i),
				"type":       "vless",
				"server":     fmt.Sprintf("proxy-%03d.example.com", i),
				"port":       443 + (i % 10),
				"uuid":       fmt.Sprintf("00000000-0000-4000-8000-%012d", i),
				"tls":        true,
				"udp":        true,
				"servername": fmt.Sprintf("sni-%03d.example.com", i),
				"ws-opts": map[string]any{
					"path": fmt.Sprintf("/ws/%03d", i),
					"headers": map[string]any{
						"Host": fmt.Sprintf("cdn-%03d.example.com", i),
					},
				},
			},
		}
	}
	bindings := make([]BindingDef, 50)
	for i := range bindings {
		bindings[i] = BindingDef{
			Port:         18000 + i,
			NodeCoreName: nodes[i*4].CoreName,
		}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		out := Generate(nodes, bindings, 19090, "bench-secret-token")
		if len(out) == 0 {
			b.Fatal("empty config")
		}
	}
}
