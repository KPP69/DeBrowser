// Package cdp is the minimal Chrome DevTools Protocol client
// DeBrowser's multi-instance synchronization needs:
// one managed WebSocket connection per browser instance,
// command/response correlation with timeouts, session support
// and event delivery. It implements nothing else.
//
// Safety rules enforced here:
//   - Discovery and dialing only ever talk to loopback
//     addresses, and the discovered WebSocket endpoint must
//     belong to the exact port the instance was assigned.
//   - No call waits forever: every command carries the caller's
//     context.
//   - Events are dispatched in strict receive order by ONE
//     dispatcher goroutine per connection, from a bounded
//     queue. If the queue overflows, the connection is closed
//     rather than silently dropping a critical event: callers
//     observe Done and apply their failure policy. Command
//     responses are handled on the read loop itself, so a slow
//     event handler can never stall command replies.
//   - Raw protocol payloads are never logged by this package.
package cdp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KPP69/DeBrowser/internal/lifecycle"
	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

// Discover queries http://127.0.0.1:<port>/json/version and
// returns the browser WebSocket URL after verifying that it is
// a loopback address on exactly the expected port. Redirects
// are refused: a debugging endpoint never legitimately
// redirects, and following one could leave loopback.
func Discover(ctx context.Context, port int) (string, error) {
	if port <= 0 || port > 65535 {
		return "", fmt.Errorf("调试端口无效")
	}
	tr := &http.Transport{Proxy: nil}
	defer tr.CloseIdleConnections()
	hc := &http.Client{
		Timeout:   5 * time.Second,
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		fmt.Sprintf("http://127.0.0.1:%d/json/version", port), nil)
	if err != nil {
		return "", err
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("连接浏览器调试端口失败：%w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("浏览器调试端口返回异常状态：%s", resp.Status)
	}
	var version struct {
		WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&version); err != nil {
		return "", fmt.Errorf("浏览器调试端口响应无法解析：%w", err)
	}
	if err := ValidateLoopbackWSURL(version.WebSocketDebuggerURL, port); err != nil {
		return "", err
	}
	return version.WebSocketDebuggerURL, nil
}

// ValidateLoopbackWSURL reports whether raw is a ws/wss URL on
// a loopback host; when wantPort > 0 the URL must carry exactly
// that port.
func ValidateLoopbackWSURL(raw string, wantPort int) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "ws" && u.Scheme != "wss") {
		return fmt.Errorf("浏览器调试地址无效")
	}
	host := u.Hostname()
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("浏览器调试地址不是本机回环地址")
	}
	if wantPort > 0 && u.Port() != fmt.Sprintf("%d", wantPort) {
		return fmt.Errorf("浏览器调试地址端口与实例分配不一致")
	}
	return nil
}

// Event is one protocol event. Params is the raw params object;
// handlers decode only the fields they need.
type Event struct {
	Method    string
	SessionID string
	Params    json.RawMessage
}

// EventHandler consumes one event. It runs on the client's dedicated
// event-dispatch goroutine (never on the WebSocket read loop).
type EventHandler func(Event)

type wireMessage struct {
	ID        int64           `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Params    json.RawMessage `json:"params,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type pendingCall struct {
	ch chan wireMessage
}

// Client is one browser's CDP connection.
type Client struct {
	conn *websocket.Conn

	connCtx    context.Context
	connCancel context.CancelFunc

	nextID  atomic.Int64
	mu      sync.Mutex
	pending map[int64]*pendingCall
	closed  bool

	handlersMu sync.RWMutex
	handlers   map[string][]EventHandler

	events           chan Event
	droppedTelemetry atomic.Int64
	done             chan struct{}
	doneOnce         sync.Once
	readDone         chan struct{}
	drained          chan struct{}
}

// DroppedTelemetry reports how many lossy pointermove/wheel telemetry events
// were dropped due to queue backpressure on this connection.
func (c *Client) DroppedTelemetry() int64 {
	return c.droppedTelemetry.Load()
}

// eventQueueSize bounds one connection's pending event queue.
// At 60+ events per second of pointer traffic this is many
// seconds of headroom; overflow of control-plane or discrete
// events closes the connection instead of silently dropping
// critical events. Lossy high-rate pointermove/wheel telemetry
// is capped at telemetryQueueLimit so it can never starve or
// kill the control plane.
const (
	eventQueueSize      = 1024
	telemetryQueueLimit = eventQueueSize / 2
)

// Keepalive ping cadence, pong timeout, and connection-scoped
// write timeout for detecting hung or half-open browser sockets.
// Package variables so tests can shorten them deterministically.
var (
	pingInterval     = 15 * time.Second
	pingTimeout      = 5 * time.Second
	callWriteTimeout = 5 * time.Second
)

// Dial connects to a previously discovered WebSocket URL. The
// URL is re-validated here so no caller can dial a remote
// endpoint by mistake.
func Dial(ctx context.Context, wsURL string) (*Client, error) {
	if err := ValidateLoopbackWSURL(wsURL, 0); err != nil {
		return nil, err
	}
	tr := &http.Transport{Proxy: nil}
	defer tr.CloseIdleConnections()
	hc := &http.Client{
		Transport: tr,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{HTTPClient: hc})
	if err != nil {
		return nil, fmt.Errorf("连接浏览器调试通道失败：%w", err)
	}
	conn.SetReadLimit(64 << 20)
	connCtx, connCancel := context.WithCancel(context.Background())
	c := &Client{
		conn:       conn,
		connCtx:    connCtx,
		connCancel: connCancel,
		pending:    map[int64]*pendingCall{},
		handlers:   map[string][]EventHandler{},
		events:     make(chan Event, eventQueueSize),
		done:       make(chan struct{}),
		readDone:   make(chan struct{}),
		drained:    make(chan struct{}),
	}
	interval, timeout := pingInterval, pingTimeout
	lifecycle.SafeGo(nil, "cdp.readLoop", c.readLoop)
	lifecycle.SafeGo(nil, "cdp.keepaliveLoop", func() { c.keepaliveLoop(interval, timeout) })
	lifecycle.SafeGo(nil, "cdp.dispatchLoop", c.dispatchLoop)
	return c, nil
}

// Done is closed when the connection ends for any reason.
func (c *Client) Done() <-chan struct{} { return c.done }

// EventsDrained is closed when the event dispatcher has
// delivered every event it received and exited. A waiter
// that reacts to Done can wait for this first to know that
// no already-received event is still in flight — e.g. a
// final Target.targetDestroyed that raced the disconnect.
func (c *Client) EventsDrained() <-chan struct{} { return c.drained }

// On registers a handler for one event method. Handlers run
// sequentially on the connection's single dispatcher
// goroutine, in receive order; a handler must therefore be
// quick or hand its work off — while it runs, later events
// wait, but command responses do not (they are read on the
// separate read loop).
func (c *Client) On(method string, h EventHandler) {
	c.handlersMu.Lock()
	defer c.handlersMu.Unlock()
	c.handlers[method] = append(c.handlers[method], h)
}

func (c *Client) readLoop() {
	// A malformed frame or handler bug must close this connection,
	// not crash the application. Close readDone before shutdown so
	// dispatchLoop knows no further events can be queued once done
	// is observed.
	defer func() {
		if r := recover(); r != nil {
			slog.Default().Warn("cdp readLoop panicked",
				"panic", logging.ScrubErrorText(fmt.Sprint(r)),
				"stack", logging.ScrubErrorText(string(debug.Stack())),
			)
		}
		close(c.readDone)
		c.shutdown()
	}()
	for {
		var msg wireMessage
		if err := wsjson.Read(c.connCtx, c.conn, &msg); err != nil {
			return
		}
		if msg.ID != 0 {
			c.mu.Lock()
			p := c.pending[msg.ID]
			delete(c.pending, msg.ID)
			c.mu.Unlock()
			if p != nil {
				p.ch <- msg
			}
			continue
		}
		if msg.Method == "" {
			continue
		}
		ev := Event{Method: msg.Method, SessionID: msg.SessionID, Params: msg.Params}
		if len(c.events) >= telemetryQueueLimit && isLossyTelemetryEvent(ev) {
			c.droppedTelemetry.Add(1)
			continue
		}
		select {
		case c.events <- ev:
		default:
			if isLossyTelemetryEvent(ev) {
				c.droppedTelemetry.Add(1)
				continue
			}
			// The dispatcher is more than a full queue
			// behind on non-lossy/control-plane events:
			// close the connection rather than blocking
			// command responses or silently dropping a
			// critical event.
			return
		}
	}
}

// isLossyTelemetryEvent reports whether ev is a high-rate
// Runtime.bindingCalled payload carrying pointermove or wheel
// telemetry that may be shed under queue pressure to protect
// control-plane and discrete input events.
func isLossyTelemetryEvent(ev Event) bool {
	if ev.Method != "Runtime.bindingCalled" || len(ev.Params) == 0 {
		return false
	}
	var p struct {
		Payload string `json:"payload"`
	}
	if err := json.Unmarshal(ev.Params, &p); err != nil || p.Payload == "" {
		return false
	}
	var inner struct {
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal([]byte(p.Payload), &inner); err != nil {
		return false
	}
	return inner.Kind == "pointermove" || inner.Kind == "wheel"
}

// dispatchLoop is the connection's single event dispatcher:
// handlers run sequentially, in receive order.
func (c *Client) dispatchLoop() {
	defer close(c.drained)
	// A handler panic ends this connection (and with it the
	// session or follower that owns it) instead of the process.
	defer func() {
		if r := recover(); r != nil {
			slog.Default().Warn("cdp dispatchLoop handler panicked",
				"panic", logging.ScrubErrorText(fmt.Sprint(r)),
				"stack", logging.ScrubErrorText(string(debug.Stack())),
			)
			c.shutdown()
			<-c.readDone
		}
	}()
	for {
		select {
		case <-c.done:
			// The connection is over, but events the read
			// loop already received must NOT be dropped:
			// a Target.targetDestroyed delivered just
			// before the browser exited is exactly the
			// event the owner needs to mirror the final
			// tab closure. Wait for readLoop to exit (its
			// conn is already closed by shutdown and its
			// event send is non-blocking) so no new events
			// can arrive after we drain, then exit.
			<-c.readDone
			c.drainEvents()
			return
		case ev := <-c.events:
			c.deliver(ev)
		}
	}
}

// drainEvents delivers every still-queued event in receive
// order. Used when the connection has ended: the queue is
// final at that point (the read loop has stopped).
func (c *Client) drainEvents() {
	for {
		select {
		case ev := <-c.events:
			c.deliver(ev)
		default:
			return
		}
	}
}

func (c *Client) deliver(ev Event) {
	c.handlersMu.RLock()
	hs := append([]EventHandler(nil), c.handlers[ev.Method]...)
	c.handlersMu.RUnlock()
	for _, h := range hs {
		h(ev)
	}
}

// keepaliveLoop periodically pings the browser WebSocket so a hung or
// half-open peer cannot leave readLoop blocked indefinitely.
func (c *Client) keepaliveLoop(interval, timeout time.Duration) {
	if interval <= 0 {
		return
	}
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-c.connCtx.Done():
			return
		case <-ticker.C:
			pctx, cancel := context.WithTimeout(c.connCtx, timeout)
			err := c.conn.Ping(pctx)
			cancel()
			if err != nil && c.connCtx.Err() == nil {
				c.shutdown()
				return
			}
		}
	}
}

func (c *Client) shutdown() {
	c.doneOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		pending := c.pending
		c.pending = map[int64]*pendingCall{}
		c.mu.Unlock()
		for _, p := range pending {
			p.ch <- wireMessage{Error: &struct {
				Code    int    `json:"code"`
				Message string `json:"message"`
			}{Code: -1, Message: "连接已关闭"}}
		}
		c.connCancel()
		// Use CloseNow instead of a blocking close handshake so tearing
		// down a hung or half-open browser never stalls callers for 5s.
		_ = c.conn.CloseNow()
		close(c.done)
	})
}

// Close ends the connection and fails every pending call.
func (c *Client) Close() { c.shutdown() }

var errClosed = errors.New("调试连接已关闭")

// Call sends one command and waits for its response or the
// context. sessionID may be empty for browser-level commands.
func (c *Client) Call(ctx context.Context, sessionID, method string, params any) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var rawParams json.RawMessage
	if params != nil {
		b, err := json.Marshal(params)
		if err != nil {
			return nil, err
		}
		rawParams = b
	}
	id := c.nextID.Add(1)
	p := &pendingCall{ch: make(chan wireMessage, 1)}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, errClosed
	}
	c.pending[id] = p
	c.mu.Unlock()

	msg := wireMessage{ID: id, Method: method, SessionID: sessionID, Params: rawParams}
	// Use a connection-scoped write context rather than the caller's ctx so
	// a tight caller deadline expiring mid-write never poisons a healthy
	// shared WebSocket connection.
	wctx, wcancel := context.WithTimeout(c.connCtx, callWriteTimeout)
	err := wsjson.Write(wctx, c.conn, msg)
	wcancel()
	if err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		// A failed Write against the connection-scoped context leaves the
		// coder/websocket connection unusable; tear it down immediately so
		// callers observe Done and no in-flight requests hang.
		c.shutdown()
		return nil, err
	}
	select {
	case resp := <-p.ch:
		if resp.Error != nil {
			return nil, fmt.Errorf("调试命令 %s 失败（%d）：%s", method, resp.Error.Code, resp.Error.Message)
		}
		return resp.Result, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, ctx.Err()
	case <-c.done:
		return nil, errClosed
	}
}

// CallString is Call for handlers that need one string field of
// the result (e.g. Target.createTarget's targetId).
func (c *Client) CallString(ctx context.Context, sessionID, method string, params any, field string) (string, error) {
	raw, err := c.Call(ctx, sessionID, method, params)
	if err != nil {
		return "", err
	}
	var out map[string]json.RawMessage
	if err := json.Unmarshal(raw, &out); err != nil {
		return "", err
	}
	var v *string
	if err := json.Unmarshal(out[field], &v); err != nil || v == nil {
		return "", fmt.Errorf("调试命令 %s 的响应缺少字段 %s", method, field)
	}
	return *v, nil
}
