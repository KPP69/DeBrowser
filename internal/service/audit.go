package service

import (
	"context"
	"errors"
	"strings"

	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/store"
	"github.com/KPP69/DeBrowser/internal/winfs"
)

// Operation recording (unified recording system): every
// user-initiated business operation is recorded through the
// logging system's unified event API — a root event when the
// operation starts, step events for its backend phases, and a
// terminal event with the outcome; failures additionally write a
// full error record (code, category, scrubbed technical detail,
// and a sanitized user-facing message).

// beginOp starts recording an operation; safe when sys is nil.
func beginOp(sys *logging.System, operationID, module, action, targetType, targetID string) *logging.Operation {
	if sys == nil {
		return nil
	}
	return sys.BeginOperation(operationID, module, action, targetType, targetID, "user")
}

// finishOp records the terminal event for an operation started
// with beginOp. Technical details stay in scrubbed ErrorDetail while
// UserMessage is projected to a safe user-facing message without leaking
// internal SQLite/OS paths or driver errors.
func finishOp(op *logging.Operation, err error) {
	if op == nil {
		return
	}
	if err == nil {
		op.Succeed(nil)
		return
	}
	op.Fail(err, "operation_failed", errorCategoryFor(err), sanitizeUserMessage(err))
}

// sanitizeUserMessage projects an arbitrary error into a concise user-facing
// message free of raw SQLite schema details, driver prefixes, or filesystem paths.
func sanitizeUserMessage(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "请求的记录不存在"
	case errors.Is(err, context.DeadlineExceeded):
		return "操作超时，请稍后重试"
	case errors.Is(err, context.Canceled):
		return "操作已取消"
	case errors.Is(err, winfs.ErrReparsePoint):
		return "拒绝访问符号链接路径"
	case errors.Is(err, winfs.ErrPathEscape):
		return "路径超出应用目录范围"
	}
	msg := logging.ScrubErrorText(err.Error())
	if !containsInternalErrorDetail(msg) {
		return msg
	}
	// Preserve a safe Chinese domain prefix before "：" when wrapping an internal error.
	if prefix, _, ok := strings.Cut(msg, "："); ok {
		prefix = strings.TrimSpace(prefix)
		if prefix != "" && !containsInternalErrorDetail(prefix) {
			return prefix
		}
	}
	return "操作失败，请查看错误日志"
}

func containsInternalErrorDetail(s string) bool {
	lower := strings.ToLower(s)
	for _, marker := range []string{
		"store:", "database:", "sqlite", "sql:", "winfs:",
		"constraint failed", "no such table", "no such column",
		`:\`, `:/`, `\\`, "syscall", "errno", "open ", "remove ", "rename ", "mkdir ",
	} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	return false
}

// errorCategoryFor maps an operation error onto the small, safe
// classification vocabulary used in error records.
func errorCategoryFor(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, store.ErrNotFound):
		return "not_found"
	default:
		return "failed"
	}
}
