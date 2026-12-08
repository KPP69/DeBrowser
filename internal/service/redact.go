package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
)

const redactedPath = "[REDACTED_PATH]"

var (
	// pathAtom excludes whitespace, quotes, path delimiters, and Chinese punctuation.
	pathAtom = `[^\s"\\/:*?<>|：；，。（）【】]+`
	spaceSeg = pathAtom + `(?: ` + pathAtom + `)+`
	seg      = `(?:` + pathAtom + `|` + spaceSeg + `)`
	boundary = `(^|[\s"'(=\x60：；，。（）【】])`

	// winPathRe runs BEFORE uncPathRe so C:\Users\... is never partially matched as UNC.
	winPathRe  = regexp.MustCompile(boundary + `[A-Za-z]:(?:\\{1,2}|/)(?:` + seg + `(?:\\{1,2}|/))*` + pathAtom)
	winRootRe  = regexp.MustCompile(boundary + `[A-Za-z]:(?:\\{1,2}|/)`)
	uncPathRe  = regexp.MustCompile(`\\{2,4}(?:` + seg + `(?:\\{1,2}|/))*` + pathAtom)
	unixPathRe = regexp.MustCompile(boundary + `/(?:` + seg + `/)*` + pathAtom)
)

func redactString(s string) string {
	out := winPathRe.ReplaceAllString(s, "$1"+redactedPath)
	out = winRootRe.ReplaceAllString(out, "$1"+redactedPath)
	out = uncPathRe.ReplaceAllString(out, redactedPath)
	out = unixPathRe.ReplaceAllString(out, "$1"+redactedPath)
	return out
}

func redactJSONValue(v any) any {
	switch val := v.(type) {
	case string:
		return redactString(val)
	case map[string]any:
		for k, child := range val {
			val[k] = redactJSONValue(child)
		}
		return val
	case []any:
		for i, child := range val {
			val[i] = redactJSONValue(child)
		}
		return val
	default:
		return v
	}
}

// redactPaths replaces every absolute-path-shaped substring of data with
// [REDACTED_PATH]. For JSON Lines records, each line is parsed, redacted
// recursively across all string values, and re-marshaled so the output is
// guaranteed to remain valid JSON.
func redactPaths(data []byte) []byte {
	lines := bytes.Split(data, []byte("\n"))
	var out bytes.Buffer
	out.Grow(len(data))
	for i, line := range lines {
		if i > 0 {
			out.WriteByte('\n')
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			out.Write(line)
			continue
		}
		var parsed any
		if err := json.Unmarshal(trimmed, &parsed); err == nil {
			redacted := redactJSONValue(parsed)
			if enc, merr := json.Marshal(redacted); merr == nil {
				out.Write(enc)
				continue
			}
		}
		out.WriteString(redactString(string(line)))
	}
	return out.Bytes()
}

// validateJSONLines verifies that data is well-formed JSON Lines:
// every non-empty line must be valid JSON.
func validateJSONLines(data []byte) error {
	for i, line := range bytes.Split(data, []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		if !json.Valid(line) {
			return fmt.Errorf("第 %d 行不是合法的 JSON 记录", i+1)
		}
	}
	return nil
}
