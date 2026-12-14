package service

import (
	"bytes"
	"regexp"
)

const redactedPath = "[REDACTED_PATH]"

var (
	pathAtom = `[^\s"\\/:*?<>|]+`
	// spaceSeg is used only in non-final positions so trailing prose is not swallowed.
	spaceSeg = pathAtom + `(?: ` + pathAtom + `)+`
	seg      = `(?:` + pathAtom + `|` + spaceSeg + `)`
	// boundary prevents matches from starting mid-word or inside a URL scheme.
	boundary = `(^|[\s"'(=\x60])`

	// UNC and Unix patterns require >=2 segments so JSON-escaped relative paths
	// and single-segment HTTP routes (e.g. "GET /version") are preserved.
	uncPathRe  = regexp.MustCompile(boundary + `\\{2,4}` + pathAtom + `(?:\\{1,2}|/)(?:` + seg + `(?:\\{1,2}|/))*` + pathAtom)
	winPathRe  = regexp.MustCompile(boundary + `[A-Za-z]:(?:\\{1,2}|/)(?:` + seg + `(?:\\{1,2}|/))*` + pathAtom)
	winRootRe  = regexp.MustCompile(boundary + `[A-Za-z]:(?:\\{1,2}|/)`)
	unixPathRe = regexp.MustCompile(boundary + `/` + seg + `/(?:` + seg + `/)*` + pathAtom)

	redactedPathRepl = []byte("$1" + redactedPath)
	doubleBackslash  = []byte(`\\`)
)

// redactPaths replaces absolute-path-shaped substrings (Windows drive, UNC, and
// Unix paths, including JSON-escaped separators) in memory at export time without
// altering on-disk logs, while preserving URLs, timestamps, and ordinary prose.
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
