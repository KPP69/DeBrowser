package service

// Real-core integration test for the redesigned proxy module:
// the actual Mihomo binary serves two instances through two
// different nodes via per-instance listeners, an unbound
// instance stays direct, and the launch gate tracks the core's
// real state. Runs only when DEBROWSER_TEST_MIHOMO points at a
// Mihomo binary (CI runs it on windows-latest).

import (
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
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
				n, err := c.Read(buf)
				if err != nil || n < 2 {
					return
				}
				_, _ = c.Write([]byte{0x05, 0x00})
				n, err = c.Read(buf)
				if err != nil || n < 4 {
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

// probeVia connects to RFC 5737 TEST-NET-2 (198.51.100.1:80) through
// the SOCKS5 listener at viaPort and returns the response body. Using
// a non-LAN/non-CN destination ensures Mihomo routes the connection
// through the instance's IN-NAME proxy rule (never DIRECT), where
// startSocksNode forwards to its own echo server.
func tryProbeVia(viaPort int) (string, error) {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", viaPort), 3*time.Second)
	if err != nil {
		return "", fmt.Errorf("probe via %d: dial: %w", viaPort, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return "", fmt.Errorf("probe via %d: greeting: %w", viaPort, err)
	}
	buf := make([]byte, 512)
	if _, err := io.ReadFull(conn, buf[:2]); err != nil {
		return "", fmt.Errorf("probe via %d: greeting reply: %w", viaPort, err)
	}
	// CONNECT 198.51.100.1:80 (TEST-NET-2, routed strictly via IN-NAME rule)
	req := []byte{0x05, 0x01, 0x00, 0x01, 198, 51, 100, 1, 0, 80}
	if _, err := conn.Write(req); err != nil {
		return "", fmt.Errorf("probe via %d: connect: %w", viaPort, err)
	}
	if _, err := io.ReadFull(conn, buf[:10]); err != nil {
		return "", fmt.Errorf("probe via %d: connect reply: %w", viaPort, err)
	}
	if buf[1] != 0x00 {
		return "", fmt.Errorf("probe via %d: connect refused with code %d", viaPort, buf[1])
	}
	if _, err := conn.Write([]byte("GET / HTTP/1.0\r\n\r\n")); err != nil {
		return "", fmt.Errorf("probe via %d: write request: %w", viaPort, err)
	}
	body, err := io.ReadAll(conn)
	if err != nil {
		return "", fmt.Errorf("probe via %d: read response: %w", viaPort, err)
	}
	return string(body), nil
}

func probeVia(t *testing.T, viaPort int) string {
	t.Helper()
	body, err := tryProbeVia(viaPort)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestProxyCoreEndToEnd(t *testing.T) {
	bin := os.Getenv("DEBROWSER_TEST_MIHOMO")
	if bin == "" {
		t.Skip("DEBROWSER_TEST_MIHOMO not set")
	}
	echoA := startEchoServer(t, "VIA-A")
	echoB := startEchoServer(t, "VIA-B")
	nodeA := startSocksNode(t, echoA)
	nodeB := startSocksNode(t, echoB)

	f := testProxyFixture(t)
	// Install the real binary where the manager looks for it.
	f.svc.mu.Lock()
	_ = f.svc.initCoreLocked()
	f.svc.mu.Unlock()
	dst := filepath.Join(f.svc.layout.Mihomo, "mihomo")
	if filepath.Base(bin) != "mihomo" {
		dst = filepath.Join(f.svc.layout.Mihomo, filepath.Base(bin))
	}
	raw, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	// The manager verifies the pinned hash; copy the provided
	// pinned Mihomo binary as-is.
	if err := os.WriteFile(dst, raw, 0o750); err != nil {
		t.Fatal(err)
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

	// Core stopped: the gate refuses bound instances, allows
	// the unbound one direct.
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

	// Each bound instance's port routes through ITS node only (never DIRECT or the other node).
	if got := probeVia(t, bvA.ListenPort); !strings.Contains(got, "VIA-A") || strings.Contains(got, "VIA-B") {
		t.Fatalf("instance A via its port = %q, want VIA-A only", got)
	}
	if got := probeVia(t, bvB.ListenPort); !strings.Contains(got, "VIA-B") || strings.Contains(got, "VIA-A") {
		t.Fatalf("instance B via its port = %q, want VIA-B only", got)
	}
	// The gate now hands out exactly the bound ports.
	if port, err := f.svc.proxyPortForInstance(instA.ID); err != nil || port != bvA.ListenPort {
		t.Fatalf("gate for A = (%d, %v), want %d", port, err, bvA.ListenPort)
	}

	// Moving A to NodeB while the core runs takes effect via
	// reload: A's port now exits through B.
	if _, err := f.svc.SetBinding("op", instA.ID, nB.ID); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	var lastGot string
	var lastErr error
	for {
		got, perr := tryProbeVia(bvA.ListenPort)
		lastGot, lastErr = got, perr
		if perr == nil && strings.Contains(got, "VIA-B") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("rebinding A to NodeB did not take effect on the running core (lastGot=%q, lastErr=%v)", lastGot, lastErr)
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
