package service

import (
	"fmt"
	"testing"

	"pgregory.net/rapid"
)

// TestPBT_ProxyNodeSanitization verifies that parseProxyNodes strictly enforces
// the protocol whitelist (blocking direct/reject/ssh) and strips local-path /
// dialer-chaining keys from every imported node.
func TestPBT_ProxyNodeSanitization(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		bannedType := rapid.SampledFrom([]string{"direct", "reject", "reject-drop", "pass", "compatible", "ssh"}).Draw(rt, "bannedType")
		badYAML := fmt.Sprintf("proxies:\n  - {name: BadNode, type: %s, server: 198.51.100.1, port: 443}\n", bannedType)
		if _, err := parseProxyNodes([]byte(badYAML)); err == nil {
			rt.Fatalf("parseProxyNodes accepted banned protocol type %q", bannedType)
		}

		goodType := rapid.SampledFrom([]string{"ss", "vmess", "vless", "trojan", "socks5", "http", "hysteria2"}).Draw(rt, "goodType")
		dangerKey := rapid.SampledFrom([]string{"ca", "ca-str", "client-cert", "client-cert-key", "private-key", "dialer-proxy", "interface-name", "routing-mark"}).Draw(rt, "dangerKey")
		goodYAML := fmt.Sprintf("proxies:\n  - {name: SafeNode, type: %s, server: 198.51.100.1, port: 443, %s: /etc/passwd}\n", goodType, dangerKey)
		nodes, err := parseProxyNodes([]byte(goodYAML))
		if err != nil {
			rt.Fatalf("parseProxyNodes rejected valid type %q: %v", goodType, err)
		}
		if len(nodes) != 1 {
			rt.Fatalf("expected 1 node, got %d", len(nodes))
		}
		if _, exists := nodes[0].cfg[dangerKey]; exists {
			rt.Fatalf("dangerous key %q was not stripped from node config: %+v", dangerKey, nodes[0].cfg)
		}
	})
}

// TestPBT_SubscriptionSSRFBlocksPrivateAndLoopback verifies validateSubscriptionHost
// rejects loopback, private, and link-local addresses.
func TestPBT_SubscriptionSSRFBlocksPrivateAndLoopback(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		host := rapid.SampledFrom([]string{
			"127.0.0.1", "localhost", "10.0.0.1", "172.16.0.1", "192.168.1.1",
			"169.254.169.254", "[::1]", "0.0.0.0", "internal.local",
		}).Draw(rt, "host")
		u := "http://" + host + "/sub.yaml"
		if err := validateSubscriptionHost(u); err == nil {
			rt.Fatalf("validateSubscriptionHost allowed private/loopback URL %q", u)
		}
	})
}
