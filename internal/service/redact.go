package service

import (
	"bytes"
	"regexp"
)

const redactedPath = "[REDACTED_PATH]"

var (
	pathAtom = `[^\s"\\/:*?<>|]+`
	spaceSeg = pathAtom + `(?: ` + pathAtom + `)+`
	seg      = `(?:` + pathAtom + `|` + spaceSeg + `)`
	boundary = `(^|[\s"'(=\x60])`

	uncPathRe  = regexp.MustCompile(boundary + `\\{2,4}` + pathAtom + `(?:\\{1,2}|/)(?:` + seg + `(?:\\{1,2}|/))*` + pathAtom)
	winPathRe  = regexp.MustCompile(boundary + `[A-Za-z]:(?:\\{1,2}|/)(?:` + seg + `(?:\\{1,2}|/))*` + pathAtom)
	winRootRe  = regexp.MustCompile(boundary + `[A-Za-z]:(?:\\{1,2}|/)`)
	unixPathRe = regexp.MustCompile(boundary + `/` + seg + `/(?:` + seg + `/)*` + pathAtom)

	redactedPathRepl = []byte("$1" + redactedPath)
	doubleBackslash  = []byte(`\\`)
)

// redactPaths replaces every absolute-path-shaped substring of data with a
// stable placeholder while preserving URLs, timestamps and ordinary prose.
func redactPaths(data []byte) []byte {
	hasSlash := bytes.IndexByte(data, '/') >= 0
	hasBackslash := bytes.IndexByte(data, '\\') >= 0
	if !hasSlash && !hasBackslash {
		return data
	}
	out := data
	if hasBackslash && bytes.Contains(out, doubleBackslash) {
		out = uncPathRe.ReplaceAll(out, redactedPathRepl)
	}
	if bytes.IndexByte(out, ':') >= 0 {
		out = winPathRe.ReplaceAll(out, redactedPathRepl)
		out = winRootRe.ReplaceAll(out, redactedPathRepl)
	}
	if hasSlash {
		out = unixPathRe.ReplaceAll(out, redactedPathRepl)
	}
	return out
}
