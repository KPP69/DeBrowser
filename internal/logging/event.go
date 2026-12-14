package logging

import (
	"encoding/json"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/KPP69/DeBrowser/internal/store"
)

// Unified event categories (fixed; runtime maps to the historical "run" stream).
const (
	EventCategoryOperation = "operation"
	EventCategoryError     = "error"
	EventCategoryRuntime   = "runtime"
)

// Event types written by the recorder.
const (
	EventTypeOperationStart  = "operation_start"
	EventTypeOperationStep   = "operation_step"
	EventTypeOperationResult = "operation_result"
	EventTypeError           = "error"
	EventTypeRuntime         = "runtime"
	EventTypeLifecycle       = "lifecycle"
	EventTypeClient          = "client"
)

// Event statuses.
const (
	StatusStarted   = "started"
	StatusSuccess   = "success"
	StatusFailed    = "failed"
	StatusCancelled = "cancelled"
	StatusInfo      = "info"
)

// Event is one unified JSONL record.
type Event struct {
	EventID       string            `json:"event_id"`
	Timestamp     string            `json:"timestamp"`
	EventType     string            `json:"event_type"`
	Category      string            `json:"category"`
	Module        string            `json:"module"`
	Action        string            `json:"action"`
	TargetType    string            `json:"target_type,omitempty"`
	TargetID      string            `json:"target_id,omitempty"`
	OperationID   string            `json:"operation_id,omitempty"`
	ParentEventID string            `json:"parent_event_id,omitempty"`
	Trigger       string            `json:"trigger"`
	Status        string            `json:"status,omitempty"`
	DurationMs    int64             `json:"duration_ms"` // always present; meaningful on terminal events, 0 elsewhere
	ErrorCode     string            `json:"error_code,omitempty"`
	ErrorCategory string            `json:"error_category,omitempty"`
	ErrorDetail   string            `json:"error_detail,omitempty"`
	UserMessage   string            `json:"user_message,omitempty"`
	Metadata      map[string]string `json:"metadata,omitempty"`
}

func newEventID() string {
	if id, err := store.NewID(); err == nil {
		return id
	}
	return fmt.Sprintf("id-%d", time.Now().UnixNano())
}

func streamFor(category string) (Category, bool) {
	switch category {
	case EventCategoryOperation:
		return CategoryOperation, true
	case EventCategoryError:
		return CategoryError, true
	case EventCategoryRuntime:
		return CategoryRun, true
	}
	return "", false
}

// StreamCategoryName maps a physical stream back to the unified category name.
func StreamCategoryName(c Category) string {
	if c == CategoryRun {
		return EventCategoryRuntime
	}
	return string(c)
}

var sensitiveMetaKeyParts = []string{
	"password", "passwd", "pwd", "secret", "token", "cookie",
	"credential", "auth", "api_key", "apikey", "vault", "url",
}

// sanitizeEvent scrubs free-text fields and drops sensitive metadata keys
// before persistence without mutating the caller's metadata map.
func sanitizeEvent(e *Event) {
	e.ErrorDetail = ScrubErrorText(e.ErrorDetail)
	e.UserMessage = ScrubErrorText(e.UserMessage)
	if len(e.Metadata) == 0 {
		e.Metadata = nil
		return
	}
	// Fast path: check whether any key must be dropped or any value changes
	// before allocating a replacement map (never mutating caller's map).
	dirty := false
	for k, v := range e.Metadata {
		if isSensitiveMetaKey(k) || ScrubErrorText(v) != v {
			dirty = true
			break
		}
	}
	if !dirty {
		return
	}
	clean := make(map[string]string, len(e.Metadata))
	for k, v := range e.Metadata {
		if isSensitiveMetaKey(k) {
			continue
		}
		clean[k] = ScrubErrorText(v)
	}
	if len(clean) == 0 {
		e.Metadata = nil
	} else {
		e.Metadata = clean
	}
}

// RecordEvent appends one event to its category stream. Failures never panic
// or fail business operations; they increment WriteErrors.
func (s *System) RecordEvent(e Event) {
	if s == nil {
		return
	}
	stream, ok := streamFor(e.Category)
	if !ok {
		atomic.AddInt64(&s.writeErrors, 1)
		return
	}
	if e.EventID == "" {
		e.EventID = newEventID()
	}
	if e.Timestamp == "" {
		e.Timestamp = time.Now().Format(time.RFC3339Nano)
	}
	if e.Trigger == "" {
		e.Trigger = "system"
	}
	sanitizeEvent(&e)
	line, err := json.Marshal(e)
	if err != nil {
		atomic.AddInt64(&s.writeErrors, 1)
		return
	}
	w := s.writers[stream]
	if w == nil {
		atomic.AddInt64(&s.writeErrors, 1)
		return
	}
	if _, err := w.Write(append(line, '\n')); err != nil {
		atomic.AddInt64(&s.writeErrors, 1)
	}
}

// WriteErrors returns how many structured-event writes have failed since startup.
func (s *System) WriteErrors() int64 {
	if s == nil {
		return 0
	}
	return atomic.LoadInt64(&s.writeErrors)
}

// RecordRuntime appends a runtime-category fact.
func (s *System) RecordRuntime(module, action, status string, metadata map[string]string) {
	s.RecordEvent(Event{
		EventType: EventTypeRuntime,
		Category:  EventCategoryRuntime,
		Module:    module,
		Action:    action,
		Trigger:   "system",
		Status:    status,
		Metadata:  metadata,
	})
}

// RecordLifecycle appends an application-lifecycle runtime event.
func (s *System) RecordLifecycle(action, status string, metadata map[string]string) {
	s.RecordEvent(Event{
		EventType: EventTypeLifecycle,
		Category:  EventCategoryRuntime,
		Module:    "应用",
		Action:    action,
		Trigger:   "system",
		Status:    status,
		Metadata:  metadata,
	})
}

// Operation is one in-flight user operation being recorded (safe on nil, concurrent-safe).
type Operation struct {
	sys       *System
	id        string
	rootID    string
	module    string
	action    string
	startedAt time.Time
	lastStep  atomic.Value // string: most recent step event ID
}

// ID returns the operation's correlation ID.
func (o *Operation) ID() string {
	if o == nil {
		return ""
	}
	return o.id
}

// BeginOperation starts recording a user operation and writes its root event.
func (s *System) BeginOperation(operationID, module, action, targetType, targetID, trigger string) *Operation {
	if s == nil {
		return nil
	}
	if operationID == "" {
		operationID = newEventID()
	}
	if trigger == "" {
		trigger = "user"
	}
	root := Event{
		EventID:     newEventID(),
		EventType:   EventTypeOperationStart,
		Category:    EventCategoryOperation,
		Module:      module,
		Action:      action,
		TargetType:  targetType,
		TargetID:    targetID,
		OperationID: operationID,
		Trigger:     trigger,
		Status:      StatusStarted,
	}
	s.RecordEvent(root)
	return &Operation{
		sys:       s,
		id:        operationID,
		rootID:    root.EventID,
		module:    module,
		action:    action,
		startedAt: time.Now(),
	}
}

// Step records one backend step of the operation.
func (o *Operation) Step(action, status string, metadata map[string]string) {
	if o == nil || o.sys == nil {
		return
	}
	ev := Event{
		EventID:       newEventID(),
		EventType:     EventTypeOperationStep,
		Category:      EventCategoryOperation,
		Module:        o.module,
		Action:        action,
		OperationID:   o.id,
		ParentEventID: o.rootID,
		Trigger:       "system",
		Status:        status,
		Metadata:      metadata,
	}
	o.sys.RecordEvent(ev)
	o.lastStep.Store(ev.EventID)
}

func (o *Operation) parentForTerminal() string {
	if v := o.lastStep.Load(); v != nil {
		if id, ok := v.(string); ok && id != "" {
			return id
		}
	}
	return o.rootID
}

func (o *Operation) terminalEvent(eventType, category, status string, dur int64, metadata map[string]string) Event {
	return Event{
		EventType:     eventType,
		Category:      category,
		Module:        o.module,
		Action:        o.action,
		OperationID:   o.id,
		ParentEventID: o.parentForTerminal(),
		Trigger:       "system",
		Status:        status,
		DurationMs:    dur,
		Metadata:      metadata,
	}
}

// Succeed records the operation's successful terminal event.
func (o *Operation) Succeed(metadata map[string]string) {
	if o == nil || o.sys == nil {
		return
	}
	o.sys.RecordEvent(o.terminalEvent(EventTypeOperationResult, EventCategoryOperation, StatusSuccess, time.Since(o.startedAt).Milliseconds(), metadata))
}

// Cancelled records the operation's cancelled terminal event.
func (o *Operation) Cancelled(reason string) {
	if o == nil || o.sys == nil {
		return
	}
	var md map[string]string
	if reason != "" {
		md = map[string]string{"reason": reason}
	}
	o.sys.RecordEvent(o.terminalEvent(EventTypeOperationResult, EventCategoryOperation, StatusCancelled, time.Since(o.startedAt).Milliseconds(), md))
}

func errDetailAndMessage(err error, userMessage string) (detail, msg string) {
	if err != nil {
		detail = err.Error()
	}
	if userMessage == "" {
		userMessage = detail
	}
	return detail, userMessage
}

// Fail records both the failed terminal event in the operation stream and the
// full error record (with ErrorDetail) in the error stream, linked by OperationID.
func (o *Operation) Fail(err error, errorCode, errorCategory, userMessage string) {
	if o == nil || o.sys == nil {
		return
	}
	detail, userMessage := errDetailAndMessage(err, userMessage)
	dur := time.Since(o.startedAt).Milliseconds()
	res := o.terminalEvent(EventTypeOperationResult, EventCategoryOperation, StatusFailed, dur, nil)
	res.ErrorCode = errorCode
	res.ErrorCategory = errorCategory
	res.UserMessage = userMessage
	o.sys.RecordEvent(res)

	errEv := res
	errEv.EventType = EventTypeError
	errEv.Category = EventCategoryError
	errEv.ErrorDetail = detail
	o.sys.RecordEvent(errEv)
}

// RecordError records a standalone error not tied to a user operation.
func (s *System) RecordError(module, action string, err error, errorCode, errorCategory, userMessage string) {
	if s == nil {
		return
	}
	detail, userMessage := errDetailAndMessage(err, userMessage)
	s.RecordEvent(Event{
		EventType:     EventTypeError,
		Category:      EventCategoryError,
		Module:        module,
		Action:        action,
		Trigger:       "system",
		Status:        StatusFailed,
		ErrorCode:     errorCode,
		ErrorCategory: errorCategory,
		ErrorDetail:   detail,
		UserMessage:   userMessage,
	})
}
