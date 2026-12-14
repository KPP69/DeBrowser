package service

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/KPP69/DeBrowser/internal/logging"
	"github.com/KPP69/DeBrowser/internal/version"
)

var (
	logExportCategories = map[string][]string{
		"all":       {logging.EventCategoryOperation, logging.EventCategoryError, logging.EventCategoryRuntime},
		"operation": {logging.EventCategoryOperation},
		"error":     {logging.EventCategoryError},
		"runtime":   {logging.EventCategoryRuntime},
	}
	newlineBytes = []byte{'\n'}
)

// LogExportInfo is the live date range of one export category on disk.
type LogExportInfo struct {
	Category     string `json:"category"`
	HasRecords   bool   `json:"hasRecords"`
	EarliestDate string `json:"earliestDate"` // YYYY-MM-DD, local
	LatestDate   string `json:"latestDate"`   // YYYY-MM-DD, local
	RecordCount  int    `json:"recordCount"`
}

// GetLogExportInfo returns the live local-date range for one export category
// ("all" | "operation" | "error" | "runtime") computed from retained on-disk logs.
func (s *DataService) GetLogExportInfo(category string) (LogExportInfo, error) {
	cats, ok := logExportCategories[category]
	if !ok {
		return LogExportInfo{}, fmt.Errorf("未知的记录类别：%s", category)
	}
	info := LogExportInfo{Category: category}
	var earliest, latest time.Time
	for _, cat := range cats {
		e, l, n, _, has := s.logs.DateRange(cat)
		if !has {
			continue
		}
		info.HasRecords = true
		info.RecordCount += n
		if earliest.IsZero() || e.Before(earliest) {
			earliest = e
		}
		if latest.IsZero() || l.After(latest) {
			latest = l
		}
	}
	if info.HasRecords {
		// Convert to local time so YYYY-MM-DD bounds match parseExportRange
		// and the UI's local date picker even when records carry UTC offsets.
		info.EarliestDate = earliest.In(time.Local).Format("2006-01-02")
		info.LatestDate = latest.In(time.Local).Format("2006-01-02")
	}
	return info, nil
}

// LogCapacityView is the capacity state shown by the UI.
type LogCapacityView struct {
	LimitBytes     int64 `json:"limitBytes"`
	UsedBytes      int64 `json:"usedBytes"`
	RemainingBytes int64 `json:"remainingBytes"`
}

func (s *DataService) capacityView() LogCapacityView {
	limit := s.logs.CapacityLimit()
	used := s.logs.TotalBytes()
	return LogCapacityView{
		LimitBytes:     limit,
		UsedBytes:      used,
		RemainingBytes: max(limit-used, 0),
	}
}

// SetLogCapacity persists a new total log capacity (so it survives restarts)
// and enforces it immediately, removing the oldest records if current usage
// exceeds the new limit and surfacing any cleanup failure.
func (s *DataService) SetLogCapacity(operationID string, bytes int64) (LogCapacityView, error) {
	op := beginOp(s.logs, operationID, "数据管理", "logs.set_capacity", "settings", "")
	if bytes < logging.MinCapacityBytes || bytes > logging.MaxCapacityBytes {
		err := fmt.Errorf("日志容量必须在 %d MB 到 %d GB 之间", logging.MinCapacityBytes>>20, logging.MaxCapacityBytes>>30)
		finishOp(op, err)
		return LogCapacityView{}, err
	}
	if err := s.app.saveLogCapacity(bytes); err != nil {
		finishOp(op, err)
		return LogCapacityView{}, err
	}
	op.Step("保存容量设置", logging.StatusSuccess, nil)
	if _, err := s.logs.SetCapacityLimit(bytes); err != nil {
		op.Step("执行容量清理", logging.StatusFailed, nil)
		finishOp(op, err)
		return LogCapacityView{}, err
	}
	op.Step("执行容量清理", logging.StatusSuccess, nil)
	finishOp(op, nil)
	return s.capacityView(), nil
}

// ClientEventInput is one client-side record sent by the frontend.
type ClientEventInput struct {
	Category    string            `json:"category"`
	EventType   string            `json:"eventType"`
	Module      string            `json:"module"`
	Action      string            `json:"action"`
	TargetType  string            `json:"targetType"`
	TargetID    string            `json:"targetId"`
	OperationID string            `json:"operationId"`
	Status      string            `json:"status"`
	UserMessage string            `json:"userMessage"`
	Metadata    map[string]string `json:"metadata"`
}

// RecordClientEvent records one frontend-originated event. Only an unknown
// category returns an error; write failures are counted via WriteErrors.
func (s *DataService) RecordClientEvent(input ClientEventInput) error {
	switch input.Category {
	case logging.EventCategoryOperation, logging.EventCategoryError, logging.EventCategoryRuntime:
	default:
		return fmt.Errorf("未知的记录类别：%s", input.Category)
	}
	eventType := input.EventType
	if eventType == "" {
		eventType = logging.EventTypeClient
	}
	s.logs.RecordEvent(logging.Event{
		EventType:   eventType,
		Category:    input.Category,
		Module:      input.Module,
		Action:      input.Action,
		TargetType:  input.TargetType,
		TargetID:    input.TargetID,
		OperationID: input.OperationID,
		Trigger:     "user",
		Status:      input.Status,
		UserMessage: input.UserMessage,
		Metadata:    input.Metadata,
	})
	return nil
}

// ExportRecords exports one record category (or "all") as a ZIP with manifest,
// SHA-256 digests, and README. For "error" or "operation" exports, matching
// counterpart records (same operation_id) are attached under context/ without
// being counted as primary records.
func (s *DataService) ExportRecords(operationID string, category string, startDate string, endDate string) (ExportResult, error) {
	op := beginOp(s.logs, operationID, "数据管理", "logs.export", "logs", category)
	cats, ok := logExportCategories[category]
	if !ok {
		err := fmt.Errorf("未知的记录类别：%s", category)
		finishOp(op, err)
		return ExportResult{}, err
	}
	from, to, err := parseExportRange(startDate, endDate)
	if err != nil {
		finishOp(op, err)
		return ExportResult{}, err
	}
	if s.SavePathPicker == nil {
		err := fmt.Errorf("保存对话框不可用")
		finishOp(op, err)
		return ExportResult{}, err
	}
	defaultName := "debrowser-logs-" + category + "-" + time.Now().Format("20060102-150405") + ".zip"
	dest, err := s.SavePathPicker(defaultName)
	if err != nil {
		finishOp(op, err)
		return ExportResult{}, fmt.Errorf("打开保存对话框失败：%w", err)
	}
	if dest == "" {
		op.Cancelled("用户取消保存对话框")
		return ExportResult{Cancelled: true}, nil
	}
	op.Step("读取记录并生成导出包", logging.StatusInfo, nil)
	summary, err := s.exportRecordsTo(dest, category, cats, from, to)
	finishOp(op, err)
	if err != nil {
		return ExportResult{}, err
	}
	s.mu.Lock()
	s.lastExport = &summary
	s.mu.Unlock()
	return ExportResult{Path: summary.Path, Files: summary.Files, Bytes: summary.Bytes}, nil
}

// parseExportRange converts local YYYY-MM-DD bounds (empty = open) into an inclusive range.
func parseExportRange(startDate, endDate string) (from, to time.Time, err error) {
	if startDate != "" {
		if from, err = time.ParseInLocation("2006-01-02", startDate, time.Local); err != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("开始日期无效：%s", startDate)
		}
	}
	if endDate != "" {
		d, perr := time.ParseInLocation("2006-01-02", endDate, time.Local)
		if perr != nil {
			return time.Time{}, time.Time{}, fmt.Errorf("结束日期无效：%s", endDate)
		}
		to = d.AddDate(0, 0, 1).Add(-time.Nanosecond)
	}
	if !from.IsZero() && !to.IsZero() && from.After(to) {
		return time.Time{}, time.Time{}, fmt.Errorf("开始日期不能晚于结束日期")
	}
	return from, to, nil
}

// exportRecordsTo streams selected records into a same-directory temp ZIP,
// redacting paths, validating JSON, and scanning for secrets line by line
// (O(single line) memory). Any failure removes the temp file without touching dest.
func (s *DataService) exportRecordsTo(dest string, category string, cats []string, from, to time.Time) (ExportSummary, error) {
	exportedAt := time.Now()
	tmp, err := os.CreateTemp(filepath.Dir(dest), ".logs-export-*.tmp")
	if err != nil {
		return ExportSummary{}, fmt.Errorf("创建导出文件失败：%w", err)
	}
	tmpName := tmp.Name()
	tmpClosed := false
	defer func() {
		if !tmpClosed {
			_ = tmp.Close()
		}
		_ = os.Remove(tmpName)
	}()
	zw := zip.NewWriter(tmp)

	manifestFiles := make([]map[string]any, 0, len(cats)+1)
	primaryCounts := map[string]int{}
	contextCounts := map[string]int{}
	var damagedTotal, totalRecords int
	var actualEarliest, actualLatest time.Time

	streamToZIP := func(arcName, label, kind, cat string, sFrom, sTo time.Time, match func(logging.RecordRef) bool, onRef func(logging.RecordRef)) (int, error) {
		var (
			mw      io.Writer
			hasher  = sha256.New()
			size    int64
			records int
		)
		damaged, streamErr := s.logs.StreamLines(cat, sFrom, sTo, func(line []byte, ref logging.RecordRef) error {
			if match != nil && !match(ref) {
				return nil
			}
			redacted := redactPaths(line)
			if !json.Valid(redacted) {
				return fmt.Errorf("记录格式验证未通过（%s）：第 %d 行不是合法的 JSON 记录", label, records+1)
			}
			if err := ScanForSecrets(redacted); err != nil {
				return fmt.Errorf("敏感信息检查未通过（%s）：%w", label, err)
			}
			if mw == nil {
				w, err := zw.Create(arcName)
				if err != nil {
					return fmt.Errorf("写入导出文件失败：%w", err)
				}
				mw = io.MultiWriter(w, hasher)
			}
			if _, err := mw.Write(redacted); err != nil {
				return fmt.Errorf("写入导出文件失败：%w", err)
			}
			if _, err := mw.Write(newlineBytes); err != nil {
				return fmt.Errorf("写入导出文件失败：%w", err)
			}
			size += int64(len(redacted) + 1)
			records++
			if onRef != nil {
				onRef(ref)
			}
			return nil
		})
		damagedTotal += damaged
		if streamErr != nil {
			return 0, streamErr
		}
		if records > 0 {
			manifestFiles = append(manifestFiles, map[string]any{
				"path": arcName, "size": size,
				"sha256":  hex.EncodeToString(hasher.Sum(nil)),
				"records": records, "kind": kind,
			})
			totalRecords += records
		}
		return records, nil
	}

	primaryOpIDs := map[string]bool{}
	for _, cat := range cats {
		records, err := streamToZIP("records/"+cat+".jsonl", cat, "primary", cat, from, to, nil, func(r logging.RecordRef) {
			if actualEarliest.IsZero() || r.Timestamp.Before(actualEarliest) {
				actualEarliest = r.Timestamp
			}
			if actualLatest.IsZero() || r.Timestamp.After(actualLatest) {
				actualLatest = r.Timestamp
			}
			if r.OperationID != "" {
				primaryOpIDs[r.OperationID] = true
			}
		})
		if err != nil {
			return ExportSummary{}, err
		}
		if records > 0 {
			primaryCounts[cat] = records
		}
	}
	// Attach counterpart records sharing an operation_id; "all" already includes every stream.
	if category == "error" || category == "operation" {
		ctxCat := logging.EventCategoryOperation
		if category == "operation" {
			ctxCat = logging.EventCategoryError
		}
		records, err := streamToZIP("context/"+ctxCat+"-context.jsonl", "关联上下文", "context", ctxCat, time.Time{}, time.Time{}, func(r logging.RecordRef) bool {
			return r.OperationID != "" && primaryOpIDs[r.OperationID]
		}, nil)
		if err != nil {
			return ExportSummary{}, err
		}
		if records > 0 {
			contextCounts[ctxCat] = records
		}
	}

	manifest := map[string]any{
		"formatVersion":  1,
		"exportKind":     "log-records",
		"appName":        version.Name,
		"appVersion":     version.Version,
		"exportedAt":     exportedAt.Format(time.RFC3339),
		"category":       category,
		"primaryCounts":  primaryCounts,
		"contextCounts":  contextCounts,
		"totalRecords":   totalRecords,
		"damagedSkipped": damagedTotal,
		"requestedRange": map[string]any{"start": dateOrEmpty(from), "end": dateOrEmpty(to)},
		"files":          manifestFiles,
	}
	if !actualEarliest.IsZero() {
		manifest["actualEarliest"] = actualEarliest.Format(time.RFC3339)
		manifest["actualLatest"] = actualLatest.Format(time.RFC3339)
	}
	manifestJSON, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return ExportSummary{}, err
	}
	manifestJSON = redactPaths(manifestJSON)
	if err := ScanForSecrets(manifestJSON); err != nil {
		return ExportSummary{}, fmt.Errorf("敏感信息检查未通过（manifest.json）：%w", err)
	}
	readme := buildRecordsReadme(category, exportedAt, primaryCounts, contextCounts)
	if err := ScanForSecrets(readme); err != nil {
		return ExportSummary{}, fmt.Errorf("敏感信息检查未通过（README.md）：%w", err)
	}

	for _, entry := range []struct {
		name string
		data []byte
	}{
		{"manifest.json", manifestJSON},
		{"README.md", readme},
	} {
		w, err := zw.Create(entry.name)
		if err != nil {
			return ExportSummary{}, fmt.Errorf("写入导出文件失败：%w", err)
		}
		if _, err := w.Write(entry.data); err != nil {
			return ExportSummary{}, fmt.Errorf("写入导出文件失败：%w", err)
		}
	}
	if err := zw.Close(); err != nil {
		return ExportSummary{}, fmt.Errorf("完成导出文件失败：%w", err)
	}
	tmpClosed = true
	if err := tmp.Close(); err != nil {
		return ExportSummary{}, fmt.Errorf("完成导出文件失败：%w", err)
	}
	if err := s.replaceFile(tmpName, dest); err != nil {
		return ExportSummary{}, fmt.Errorf("保存导出文件失败：%w", err)
	}
	st, err := os.Stat(dest)
	if err != nil {
		return ExportSummary{}, err
	}
	return ExportSummary{
		At:    exportedAt.Format(time.RFC3339),
		Path:  dest,
		Files: len(manifestFiles),
		Bytes: st.Size(),
	}, nil
}

func dateOrEmpty(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.Format("2006-01-02")
}

func writeCountLines(b *strings.Builder, label string, counts map[string]int) {
	keys := make([]string, 0, len(counts))
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(b, "- %s %s：%d 条\n", label, k, counts[k])
	}
}

func buildRecordsReadme(category string, at time.Time, primary, context map[string]int) []byte {
	var b strings.Builder
	b.WriteString("# DeBrowser 记录导出\n\n")
	fmt.Fprintf(&b, "导出时间：%s\n\n导出类别：%s\n\n", at.Format("2006-01-02 15:04:05"), category)
	b.WriteString("## 内容说明\n\n")
	b.WriteString("- `records/` 下是本次选择类别的主要记录（JSON Lines，每行一条记录）。\n")
	b.WriteString("- `context/` 下是为还原操作过程而附加的关联上下文记录，与主要记录分开存放，不计入主要记录数量。\n")
	b.WriteString("- `manifest.json` 记录导出范围、实际包含的最早/最新记录时间、各类别数量与每个文件的 SHA-256。\n\n")
	b.WriteString("## 记录类别\n\n")
	b.WriteString("- operation：操作记录（用户操作及其后台步骤与结果）。\n")
	b.WriteString("- error：错误记录（错误详情与用户实际看到的提示）。\n")
	b.WriteString("- runtime：运行记录（应用生命周期、页面与模块运行事实）。\n\n")
	b.WriteString("## 本次数量\n\n")
	writeCountLines(&b, "主要记录", primary)
	writeCountLines(&b, "关联上下文", context)
	b.WriteString("\n导出内容已经过路径脱敏与敏感信息扫描，不包含凭据、Token、Cookie 或浏览器 Profile 内容。\n")
	return []byte(b.String())
}
