package service

// Real-core integration test for the proxy module:
// the actual Mihomo binary serves two instances through two
// different nodes via per-instance sub-rules, routes LAN/direct
// traffic directly, keeps unbound instances direct, hot-reloads
// live node switches on the same port, and enforces the launch gate.
// Runs when DEBROWSER_TEST_MIHOMO is set (either a binary path or
// "auto" to download the pinned official release via EnsureBinary).

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/KPP69/DeBrowser/internal/mihomo"
)

// startEchoServer replies with a fixed marker to any HTTP request.
func startEchoServer(t *testing.T, marker string) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 4096)
				_ = c.SetReadDeadline(time.Now().Add(3 * time.Second))
				_, _ = c.Read(buf)
				fmt.Fprintf(c, "HTTP/1.1 200 OK\r\nContent-Length: %d\r\n\r\n%s", len(marker), marker)
			}(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

// startSocksNode is a minimal SOCKS5 server that forwards every
// connection to the given fixed target (the echo server) — it
// stands in for one real proxy node.
func startSocksNode(t *testing.T, targetPort int) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				buf := make([]byte, 512)
				_ = c.SetReadDeadline(time.Now().Add(5 * time.Second))
				// Greeting: VER, NMETHODS, METHODS...
				if _, err := io.ReadFull(c, buf[:2]); err != nil {
					return
				}
				nMethods := int(buf[1])
				if nMethods > 0 {
					if _, err := io.ReadFull(c, buf[:nMethods]); err != nil {
						return
					}
				}
				_, _ = c.Write([]byte{0x05, 0x00})
				// Request header: VER, CMD, RSV, ATYP
				if _, err := io.ReadFull(c, buf[:4]); err != nil {
					return
				}
				switch buf[3] {
				case 0x01: // IPv4 + port
					if _, err := io.ReadFull(c, buf[:6]); err != nil {
						return
					}
				case 0x03: // Domain len + domain + port
					if _, err := io.ReadFull(c, buf[:1]); err != nil {
						return
					}
					dlen := int(buf[0])
					if _, err := io.ReadFull(c, buf[:dlen+2]); err != nil {
						return
					}
				case 0x04: // IPv6 + port
					if _, err := io.ReadFull(c, buf[:18]); err != nil {
						return
					}
				default:
					return
				}
				up, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", targetPort), 3*time.Second)
				if err != nil {
					_, _ = c.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
					return
				}
				defer up.Close()
				_, _ = c.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
				_ = c.SetReadDeadline(time.Time{})
				go func() { _, _ = io.Copy(up, c) }()
				_, _ = io.Copy(c, up)
			}(conn)
		}
	}()
	t.Cleanup(func() { _ = ln.Close() })
	return ln.Addr().(*net.TCPAddr).Port
}

func probeViaIPv4(t *testing.T, viaPort, targetPort int) string {
	t.Helper()
	req := []byte{0x05, 0x01, 0x00, 0x01, 127, 0, 0, 1, byte(targetPort >> 8), byte(targetPort)}
	return probeViaRaw(t, viaPort, req)
}

func probeViaDomain(t *testing.T, viaPort int, domain string, targetPort int) string {
	t.Helper()
	req := make([]byte, 0, 7+len(domain))
	req = append(req, 0x05, 0x01, 0x00, 0x03, byte(len(domain)))
	req = append(req, []byte(domain)...)
	req = append(req, byte(targetPort>>8), byte(targetPort))
	return probeViaRaw(t, viaPort, req)
}

func probeViaRaw(t *testing.T, viaPort int, connectReq []byte) string {
	t.Helper()
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", viaPort), 3*time.Second)
	if err != nil {
		t.Fatalf("probe via %d: dial: %v", viaPort, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		t.Fatalf("probe via %d: greeting: %v", viaPort, err)
	}
	buf := make([]byte, 512)
	if _, err := io.ReadFull(conn, buf[:2]); err != nil {
		t.Fatalf("probe via %d: greeting reply: %v", viaPort, err)
	}
	if _, err := conn.Write(connectReq); err != nil {
		t.Fatalf("probe via %d: connect: %v", viaPort, err)
	}
	if _, err := io.ReadFull(conn, buf[:10]); err != nil {
		t.Fatalf("probe via %d: connect reply: %v", viaPort, err)
	}
	if buf[1] != 0x00 {
		t.Fatalf("probe via %d: connect refused with code %d", viaPort, buf[1])
	}
	if _, err := conn.Write([]byte("GET / HTTP/1.0\r\nHost: example.com\r\n\r\n")); err != nil {
		t.Fatalf("probe via %d: write request: %v", viaPort, err)
	}
	body, _ := io.ReadAll(conn)
	return string(body)
}

func TestProxyCoreEndToEnd(t *testing.T) {
	bin := os.Getenv("DEBROWSER_TEST_MIHOMO")
	if bin == "" {
		t.Skip("DEBROWSER_TEST_MIHOMO not set")
	}
	echoDirect := startEchoServer(t, "DIRECT-ECHO")
	echoA := startEchoServer(t, "VIA-A")
	echoB := startEchoServer(t, "VIA-B")
	nodeA := startSocksNode(t, echoA)
	nodeB := startSocksNode(t, echoB)

	f := testProxyFixture(t)
	f.svc.mu.Lock()
	_ = f.svc.initCoreLocked()
	f.svc.mu.Unlock()

	if bin == "auto" {
		ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
		defer cancel()
		if err := mihomo.EnsureBinary(ctx, f.svc.layout.Mihomo); err != nil {
			t.Fatalf("EnsureBinary(auto): %v", err)
		}
	} else {
		dst := mihomo.BinaryPath(f.svc.layout.Mihomo)
		raw, err := os.ReadFile(bin)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, raw, 0o750); err != nil {
			t.Fatal(err)
		}
	}

	yamlBody := fmt.Sprintf("proxies:\n  - {name: NodeA, type: socks5, server: 127.0.0.1, port: %d}\n  - {name: NodeB, type: socks5, server: 127.0.0.1, port: %d}\n", nodeA, nodeB)
	f.pickFile(t, yamlBody)
	if _, err := f.svc.AddFileSource("op", "测试配置"); err != nil {
		t.Fatal(err)
	}
	instA := f.makeInstance(t, "甲")
	instB := f.makeInstance(t, "乙")
	instFree := f.makeInstance(t, "丙")
	nA := f.nodeByName(t, "NodeA")
	nB := f.nodeByName(t, "NodeB")
	bvA, err := f.svc.SetBinding("op", instA.ID, nA.ID)
	if err != nil {
		t.Fatal(err)
	}
	bvB, err := f.svc.SetBinding("op", instB.ID, nB.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Core stopped: the gate refuses bound instances, allows the unbound one direct.
	if _, err := f.svc.proxyPortForInstance(instA.ID); err == nil {
		t.Fatal("bound instance must be refused while the core is stopped")
	}
	if port, err := f.svc.proxyPortForInstance(instFree.ID); err != nil || port != 0 {
		t.Fatalf("unbound instance = (%d, %v), want direct", port, err)
	}

	status, err := f.svc.StartCore("op")
	if err != nil {
		t.Fatalf("start core: %v", err)
	}
	if !status.Running {
		t.Fatalf("status = %+v, want running", status)
	}
	t.Cleanup(func() { _, _ = f.svc.StopCore("op") })

	// Foreign domain routes through each instance's bound node only.
	if got := probeViaDomain(t, bvA.ListenPort, "example.com", 80); !strings.Contains(got, "VIA-A") {
		t.Fatalf("instance A foreign traffic = %q, want VIA-A", got)
	}
	if got := probeViaDomain(t, bvB.ListenPort, "example.com", 80); !strings.Contains(got, "VIA-B") {
		t.Fatalf("instance B foreign traffic = %q, want VIA-B", got)
	}
	// Private/loopback IP matches DIRECT sub-rule instead of going through NodeA.
	if got := probeViaIPv4(t, bvA.ListenPort, echoDirect); !strings.Contains(got, "DIRECT-ECHO") {
		t.Fatalf("instance A loopback direct traffic = %q, want DIRECT-ECHO", got)
	}
	// The gate hands out exactly the bound ports.
	if port, err := f.svc.proxyPortForInstance(instA.ID); err != nil || port != bvA.ListenPort {
		t.Fatalf("gate for A = (%d, %v), want %d", port, err, bvA.ListenPort)
	}

	// Live rebind: moving A to NodeB while the core runs preserves its port and hot-reloads.
	bvA2, err := f.svc.SetBinding("op", instA.ID, nB.ID)
	if err != nil {
		t.Fatal(err)
	}
	if bvA2.ListenPort != bvA.ListenPort {
		t.Fatalf("live rebind changed listen port: %d -> %d", bvA.ListenPort, bvA2.ListenPort)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := probeViaDomain(t, bvA.ListenPort, "example.com", 80); strings.Contains(got, "VIA-B") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("rebinding A to NodeB did not take effect on the running core")
		}
		time.Sleep(200 * time.Millisecond)
	}

	// Stop: status is honest and the gate refuses again.
	status, err = f.svc.StopCore("op")
	if err != nil {
		t.Fatal(err)
	}
	if status.Running {
		t.Fatalf("status after stop = %+v", status)
	}
	if _, err := f.svc.proxyPortForInstance(instA.ID); err == nil {
		t.Fatal("bound instance must be refused after the core stops")
	}
}
