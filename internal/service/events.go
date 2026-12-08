package service

import (
	"sync"
	"time"
)

// Real-time Wails event names pushed from backend mutations to the
// frontend so active pages react immediately without high-frequency polling.
const (
	EventInstancesChanged = "instances:changed"
	EventProxyChanged     = "proxy:changed"
	EventSyncState        = "sync:state"
)

const eventCoalesceWindow = 50 * time.Millisecond

// coalescedEmitter collapses bursts of identical event names (e.g. batch
// starting 50 instances) into a single trailing emission per event name.
type coalescedEmitter struct {
	emit   func(name string, data any)
	window time.Duration

	mu      sync.Mutex
	timers  map[string]*time.Timer
	payload map[string]any
}

func newCoalescedEmitter(emit func(name string, data any), window time.Duration) *coalescedEmitter {
	return &coalescedEmitter{
		emit:    emit,
		window:  window,
		timers:  make(map[string]*time.Timer),
		payload: make(map[string]any),
	}
}

func (e *coalescedEmitter) Emit(name string, data any) {
	if e == nil || e.emit == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.payload[name] = data
	if _, pending := e.timers[name]; pending {
		return
	}
	e.timers[name] = time.AfterFunc(e.window, func() {
		e.mu.Lock()
		p := e.payload[name]
		delete(e.payload, name)
		delete(e.timers, name)
		e.mu.Unlock()
		e.emit(name, p)
	})
}

// WireEventEmitter connects backend domain services to the Wails event
// bus with 50ms tail coalescing without exporting internal setter methods
// on the bound services.
func WireEventEmitter(inst *InstanceService, proxy *ProxyService, sync *SyncService, emit func(name string, data any)) {
	var fn func(name string, data any)
	if emit != nil {
		ce := newCoalescedEmitter(emit, eventCoalesceWindow)
		fn = ce.Emit
	}
	if inst != nil {
		inst.emitEvent = fn
	}
	if proxy != nil {
		proxy.emitEvent = fn
	}
	if sync != nil {
		sync.emitEvent = fn
	}
}
