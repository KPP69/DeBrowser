package service

// Real-time Wails event names pushed from backend mutations to the
// frontend so active pages react immediately without 2.5s/3s polling.
const (
	EventInstancesChanged = "instances:changed"
	EventProxyChanged     = "proxy:changed"
	EventSyncState        = "sync:state"
)

// WireEventEmitter connects backend domain services to the Wails event
// bus without exporting internal setter methods on the bound services.
func WireEventEmitter(inst *InstanceService, proxy *ProxyService, sync *SyncService, emit func(name string, data any)) {
	if inst != nil {
		inst.emitEvent = emit
	}
	if proxy != nil {
		proxy.emitEvent = emit
	}
	if sync != nil {
		sync.emitEvent = emit
	}
}
