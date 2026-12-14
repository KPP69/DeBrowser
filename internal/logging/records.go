package logging

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

// RecordRef is the export-relevant summary of one log line.
type RecordRef struct {
	Timestamp   time.Time
	Category    string // unified category name (operation/error/runtime)
	OperationID string // "" for legacy lines and non-operation records
	EventType   string // "" for legacy lines
}

// scanStream reads every line of one stream, oldest file first.
// damaged counts lines that are not parseable JSON objects with a timestamp.
func (s *System) scanStream(cat Category, fn func(line []byte, ref RecordRef) bool) (damaged int) {
	files, _, _ := s.writers[cat].stats()
	catName := StreamCategoryName(cat)
	buf := make([]byte, 0, 64<<10)
	for _, f := range files {
		fh, err := os.Open(filepath.Join(s.dir, f.name))
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(buf, 8<<20)
		for sc.Scan() {
			line := sc.Bytes()
			if len(line) == 0 {
				continue
			}
			ref, ok := parseRecordMeta(line, catName)
			if !ok {
				damaged++
				continue
			}
			if !fn(line, ref) {
				_ = fh.Close()
				return damaged
			}
		}
		_ = fh.Close()
	}
	return damaged
}

// DateRange returns the earliest and latest record timestamps and record count
// of one unified category ("operation", "error" or "runtime").
func (s *System) DateRange(category string) (earliest, latest time.Time, count int, damaged int, ok bool) {
	stream, valid := streamFor(category)
	if !valid || s == nil {
		return time.Time{}, time.Time{}, 0, 0, false
	}
	damaged = s.scanStream(stream, func(_ []byte, ref RecordRef) bool {
		count++
		if !ok || ref.Timestamp.Before(earliest) {
			earliest = ref.Timestamp
		}
		if !ok || ref.Timestamp.After(latest) {
			latest = ref.Timestamp
		}
		ok = true
		return true
	})
	return earliest, latest, count, damaged, ok
}

// StreamLines visits each raw line of one unified category whose record
// timestamp falls inside [from, to] (inclusive; zero bound is open), oldest first.
func (s *System) StreamLines(category string, from, to time.Time, fn func(line []byte, ref RecordRef) error) (damaged int, err error) {
	stream, valid := streamFor(category)
	if !valid || s == nil {
		return 0, nil
	}
	damaged = s.scanStream(stream, func(line []byte, ref RecordRef) bool {
		if !from.IsZero() && ref.Timestamp.Before(from) {
			return true
		}
		if !to.IsZero() && ref.Timestamp.After(to) {
			return true
		}
		if cbErr := fn(line, ref); cbErr != nil {
			err = cbErr
			return false
		}
		return true
	})
	return damaged, err
}

func parseRecordMeta(line []byte, catName string) (RecordRef, bool) {
	var probe struct {
		Timestamp   string `json:"timestamp"`
		Time        string `json:"time"`
		OperationID string `json:"operation_id"`
		EventType   string `json:"event_type"`
	}
	if err := json.Unmarshal(line, &probe); err != nil {
		return RecordRef{}, false
	}
	raw := probe.Timestamp
	if raw == "" {
		raw = probe.Time
	}
	if raw == "" {
		return RecordRef{}, false
	}
	ts, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return RecordRef{}, false
	}
	return RecordRef{
		Timestamp:   ts,
		Category:    catName,
		OperationID: probe.OperationID,
		EventType:   probe.EventType,
	}, true
}
