package mihomo

// Manager owns the ONE Mihomo core process DeBrowser runs: it
// installs the pinned official binary on first use (download +
// SHA-256 verification), starts it against the generated
// configuration, and stops it again. It manages only the
// process it started itself — an occupied controller port is
// reported, never adopted or killed.

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/KPP69/DeBrowser/internal/lifecycle"
	"github.com/KPP69/DeBrowser/internal/winfs"
)

// CoreVersion is the pinned official Mihomo release.
const CoreVersion = "v1.19.34"

const coreLogMaxBytes int64 = 10 << 20 // 10 MB × 2 files (core.log + core.log.1)

type releaseAsset struct {
	file      string
	sha256    string
	exeSHA256 string
}

var releaseAssets = map[string]releaseAsset{
	"windows/amd64": {
		file:      "mihomo-windows-amd64-" + CoreVersion + ".zip",
		sha256:    "f6b855de8722781caea62686f0301f89625fc558d48c1103ffdd98dad7f7f488",
		exeSHA256: "3252ed9449c0e904fd07452b18366b90da77e14a5696e567de11d7839d6cf4b6",
	},
	"linux/amd64": {
		file:      "mihomo-linux-amd64-" + CoreVersion + ".gz",
		sha256:    "223fab877e5795ce780ba39902e5f0b1113c1256ae244a7160f1165e017e9ccc",
		exeSHA256: "0a68807c7c93963bb66d07717fe0f3ac3945b422b525f8a1e19438d278d7ae11",
	},
}

func releaseURL() (string, releaseAsset, bool) {
	a, ok := releaseAssets[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok {
		return "", releaseAsset{}, false
	}
	return "https://github.com/MetaCubeX/mihomo/releases/download/" + CoreVersion + "/" + a.file, a, true
}

func binaryName() string {
	if runtime.GOOS == "windows" {
		return "mihomo.exe"
	}
	return "mihomo"
}

// BinaryPath is where the core executable lives inside the
// core's working directory.
func BinaryPath(workdir string) string {
	return filepath.Join(workdir, binaryName())
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func sha256FileHex(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// EnsureBinary makes sure the pinned core binary is present in
// workdir: an existing file is verified against the pinned
// executable hash (a foreign file is refused, never used); a
// missing one is downloaded from the official release and
// verified twice (artifact hash, then executable hash) before
// it lands.
var ensureBinaryFn = EnsureBinary

// readinessPollInterval is the delay between control-API readiness probes;
// overridden in tests for deterministic cancellation/exit timing checks.
var readinessPollInterval = 250 * time.Millisecond

// stopWaitTimeout bounds how long Stop waits for the child to exit after Kill.
var stopWaitTimeout = 5 * time.Second

var downloadRequestTimeout = 5 * time.Minute

func EnsureBinary(ctx context.Context, workdir string) error {
	_, asset, ok := releaseURL()
	if !ok {
		return fmt.Errorf("当前平台没有可用的 Mihomo 核心发行包（%s/%s）", runtime.GOOS, runtime.GOARCH)
	}
	bin := BinaryPath(workdir)
	if sum, err := sha256FileHex(bin); err == nil {
		if sum == asset.exeSHA256 {
			return nil
		}
		return fmt.Errorf("核心目录中的可执行文件与官方版本不一致，已拒绝使用：%s", bin)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("读取核心可执行文件失败：%w", err)
	}
	url, _, _ := releaseURL()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	resp, err := DoWithSystemProxy(ctx, req, downloadRequestTimeout)
	if err != nil {
		return fmt.Errorf("下载 Mihomo 核心失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("下载 Mihomo 核心失败：官方服务器返回 %d", resp.StatusCode)
	}
	artifact, err := io.ReadAll(io.LimitReader(resp.Body, 256<<20))
	if err != nil {
		return fmt.Errorf("下载 Mihomo 核心失败：%w", err)
	}
	if sha256Hex(artifact) != asset.sha256 {
		return fmt.Errorf("下载的 Mihomo 核心校验失败（与官方发布不一致），已放弃安装")
	}
	exe, err := extractExecutable(artifact, asset.file)
	if err != nil {
		return err
	}
	if sha256Hex(exe) != asset.exeSHA256 {
		return fmt.Errorf("下载的 Mihomo 可执行文件校验失败（与官方发布不一致），已放弃安装")
	}
	if err := os.MkdirAll(workdir, 0o750); err != nil {
		return err
	}
	f, err := os.CreateTemp(workdir, binaryName()+".tmp-*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() {
		_ = os.Remove(tmp)
	}
	if err := f.Chmod(0o750); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if _, err := f.Write(exe); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		cleanup()
		return err
	}
	if err := winfs.RenameWithRetry(tmp, bin); err != nil {
		cleanup()
		return err
	}
	return nil
}

func extractExecutable(artifact []byte, file string) ([]byte, error) {
	if strings.HasSuffix(file, ".zip") {
		zr, err := zip.NewReader(bytes.NewReader(artifact), int64(len(artifact)))
		if err != nil {
			return nil, fmt.Errorf("解压 Mihomo 核心失败：%w", err)
		}
		for _, f := range zr.File {
			if strings.HasSuffix(f.Name, ".exe") {
				rc, err := f.Open()
				if err != nil {
					return nil, err
				}
				defer rc.Close()
				return io.ReadAll(io.LimitReader(rc, 256<<20))
			}
		}
		return nil, fmt.Errorf("Mihomo 发行包中没有可执行文件")
	}
	gz, err := gzip.NewReader(bytes.NewReader(artifact))
	if err != nil {
		return nil, fmt.Errorf("解压 Mihomo 核心失败：%w", err)
	}
	defer gz.Close()
	return io.ReadAll(io.LimitReader(gz, 256<<20))
}

// rotatingLogWriter bounds core.log live while the core runs, rotating
// core.log -> core.log.1 whenever writing would exceed maxBytes (2 files max).
type rotatingLogWriter struct {
	mu              *sync.Mutex
	path            string
	maxBytes        int64
	file            *os.File
	size            int64
	rotateFailUntil time.Time
}

func newRotatingLogWriter(path string, maxBytes int64, mu *sync.Mutex) *rotatingLogWriter {
	if maxBytes <= 0 {
		maxBytes = coreLogMaxBytes
	}
	if mu == nil {
		mu = &sync.Mutex{}
	}
	return &rotatingLogWriter{mu: mu, path: path, maxBytes: maxBytes}
}

func (w *rotatingLogWriter) openLocked() error {
	if w.file != nil {
		return nil
	}
	f, err := os.OpenFile(w.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_ = os.Chmod(w.path, 0o600)
	var sz int64
	if fi, err := f.Stat(); err == nil {
		sz = fi.Size()
	}
	w.file = f
	w.size = sz
	return nil
}

func (w *rotatingLogWriter) rotateLocked() error {
	if w.file != nil {
		_ = w.file.Close()
		w.file = nil
		w.size = 0
	}
	backup := w.path + ".1"
	_ = os.Remove(backup)
	if err := winfs.RenameWithRetry(w.path, backup); err != nil {
		w.rotateFailUntil = time.Now().Add(30 * time.Second)
	} else {
		w.rotateFailUntil = time.Time{}
	}
	return w.openLocked()
}

func (w *rotatingLogWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.openLocked(); err != nil {
		return 0, err
	}
	if w.size > 0 && w.size+int64(len(p)) > w.maxBytes && time.Now().After(w.rotateFailUntil) {
		if err := w.rotateLocked(); err != nil {
			return 0, err
		}
	}
	n, err := w.file.Write(p)
	w.size += int64(n)
	return n, err
}

func (w *rotatingLogWriter) Close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.file == nil {
		return nil
	}
	err := w.file.Close()
	w.file = nil
	w.size = 0
	return err
}

// Manager serializes Start/Stop as whole operations: the core
// is either the one child this manager started, or nothing.
type Manager struct {
	workdir  string
	logMu    sync.Mutex
	opMu     sync.Mutex
	mu       sync.Mutex
	child    childProcess
	done     chan struct{}
	err      error
	stopping bool
	logFile  *os.File      // pipe read-end closed once child exits (nil when stopped)
	logDone  chan struct{} // closed once pumpCoreLog finishes draining & closes core.log
}

func NewManager(workdir string) *Manager {
	return &Manager{workdir: workdir}
}

// Running reports whether the managed child is alive.
func (m *Manager) Running() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.child == nil {
		return false
	}
	select {
	case <-m.done:
		return false
	default:
		return true
	}
}

// WaitErr returns the managed child's exit error once it has
// exited (nil while running or after a clean exit).
func (m *Manager) WaitErr() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.child == nil {
		return nil
	}
	select {
	case <-m.done:
		return m.err
	default:
		return nil
	}
}

// Start installs the binary if needed and starts the core
// against workdir/config.yaml, waiting until its control API
// answers or the child exits. client must carry the same
// secret the configuration was generated with.
func (m *Manager) Start(ctx context.Context, controllerPort int, client *Client) error {
	if client == nil {
		return fmt.Errorf("代理核心控制客户端不能为空")
	}
	m.opMu.Lock()
	defer m.opMu.Unlock()
	if m.Running() {
		m.mu.Lock()
		stopping := m.stopping
		m.mu.Unlock()
		if stopping {
			return fmt.Errorf("上次停止 Mihomo 核心尚未确认退出，无法启动新实例")
		}
		if client != nil {
			pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
			err := client.Version(pctx)
			cancel()
			if err == nil {
				return nil
			}
			return fmt.Errorf("Mihomo 核心进程在运行但控制接口无响应，请先停止后重试")
		}
		return nil
	}
	m.clearExited()
	if err := ensureBinaryFn(ctx, m.workdir); err != nil {
		return err
	}
	if err := EnsureRuleFiles(m.workdir); err != nil {
		return err
	}
	cfg := filepath.Join(m.workdir, "config.yaml")
	if _, err := os.Stat(cfg); err != nil {
		return fmt.Errorf("核心配置文件不存在：%w", err)
	}
	if ProbePort(controllerPort) {
		return fmt.Errorf("核心控制端口 %d 已被其他程序占用（可能是已在运行的 Clash 或 Mihomo），DeBrowser 不会接管它；请先关闭占用程序后重试", controllerPort)
	}
	if startCoreChild == nil {
		return fmt.Errorf("当前平台不支持启动 Mihomo 核心（%s/%s）", runtime.GOOS, runtime.GOARCH)
	}
	// Pipe child stdout/stderr through a live bounded rotating writer
	// (10 MB × 2 files) so a long-lived core cannot fill the disk.
	pr, pw, err := os.Pipe()
	if err != nil {
		return fmt.Errorf("创建核心日志管道失败：%w", err)
	}
	child, err := startCoreChild(BinaryPath(m.workdir), []string{"-d", m.workdir, "-f", cfg}, m.workdir, pw)
	_ = pw.Close() // child holds its duplicated handle (or failed to start)
	if err != nil {
		_ = pr.Close()
		return fmt.Errorf("启动 Mihomo 核心失败：%w", err)
	}
	rotLog := newRotatingLogWriter(filepath.Join(m.workdir, "core.log"), coreLogMaxBytes, &m.logMu)
	done := make(chan struct{})
	logDone := make(chan struct{})
	m.mu.Lock()
	m.child = child
	m.done = done
	m.err = nil
	m.stopping = false
	m.logFile = pr
	m.logDone = logDone
	m.mu.Unlock()
	lifecycle.SafeGo(nil, "mihomo.pumpCoreLog", func() {
		defer close(logDone)
		_, _ = io.Copy(rotLog, pr)
		_ = pr.Close()
		_ = rotLog.Close()
	})
	lifecycle.SafeGo(nil, "mihomo.waitChild", func() {
		err := child.Wait()
		m.mu.Lock()
		m.err = err
		m.mu.Unlock()
		close(done)
	})
	// Readiness: poll the control API until it answers, the
	// child exits, or the caller's context ends.
	deadline := time.Now().Add(15 * time.Second)
	for {
		select {
		case <-done:
			return fmt.Errorf("Mihomo 核心启动后立即退出（%v），详情见核心日志 core.log", m.WaitErr())
		case <-ctx.Done():
			_ = m.stopLocked()
			return ctx.Err()
		default:
		}
		pctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		err := client.Version(pctx)
		cancel()
		if err == nil {
			return nil
		}
		if time.Now().After(deadline) {
			_ = m.stopLocked()
			return fmt.Errorf("Mihomo 核心在 15 秒内没有就绪，详情见核心日志 core.log")
		}
		timer := time.NewTimer(readinessPollInterval)
		select {
		case <-done:
			timer.Stop()
			return fmt.Errorf("Mihomo 核心启动后立即退出（%v），详情见核心日志 core.log", m.WaitErr())
		case <-ctx.Done():
			timer.Stop()
			_ = m.stopLocked()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Stop terminates the managed core. It reports honestly: a
// child that cannot be confirmed exited keeps its handle, marks
// stopping=true so Start refuses to treat it as healthy, and returns an error.
func (m *Manager) Stop() error {
	m.opMu.Lock()
	defer m.opMu.Unlock()
	return m.stopLocked()
}

func waitLogDrain(logDone chan struct{}) {
	if logDone == nil {
		return
	}
	select {
	case <-logDone:
	case <-time.After(2 * time.Second):
	}
}

func (m *Manager) stopLocked() error {
	m.mu.Lock()
	child, done, logDone := m.child, m.done, m.logDone
	if child != nil {
		m.stopping = true
	}
	m.mu.Unlock()
	if child == nil {
		return nil
	}
	select {
	case <-done:
		waitLogDrain(logDone)
		m.clearExited()
		return nil
	default:
	}
	if err := child.Kill(); err != nil {
		select {
		case <-done:
			waitLogDrain(logDone)
			m.clearExited()
			return nil
		default:
			return fmt.Errorf("结束 Mihomo 核心失败：%w", err)
		}
	}
	select {
	case <-done:
		waitLogDrain(logDone)
		m.clearExited()
		return nil
	case <-time.After(stopWaitTimeout):
		return fmt.Errorf("Mihomo 核心在 %v 内没有退出", stopWaitTimeout)
	}
}

func (m *Manager) clearExited() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.child != nil {
		select {
		case <-m.done:
			m.child = nil
			m.done = nil
			m.err = nil
			m.stopping = false
			m.logFile = nil
			m.logDone = nil
		default:
		}
	}
}

// ProbePort reports whether 127.0.0.1:port is currently occupied.
// Uses a local TCP bind + immediate close (<0.1ms) instead of a 400ms
// DialTimeout so port allocation and controller checks are 4000x faster.
func ProbePort(port int) bool {
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return true
	}
	_ = ln.Close()
	return false
}

// ProbeListener reports whether a SOCKS5 handshake is answered
// on 127.0.0.1:port (a live core listener). It proves a working
// proxy entry exists at the port, nothing more.
func ProbeListener(port int) bool {
	conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 500*time.Millisecond)
	if err != nil {
		return false
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(500 * time.Millisecond))
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return false
	}
	buf := make([]byte, 2)
	if _, err := io.ReadFull(conn, buf); err != nil {
		return false
	}
	return buf[0] == 0x05 && buf[1] == 0x00
}
