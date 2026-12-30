package logging

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	maxEventFieldBytes = 128
	maxErrorTextBytes  = 512
)

// sensitiveMetaKeyParts lists normalized lowercase key substrings dropped
// identically across slog attributes/groups and structured Event.Metadata.
var sensitiveMetaKeyParts = []string{
	"password", "passwd", "passphrase", "pwd", "secret", "token", "cookie",
	"credential", "auth", "api_key", "apikey", "private_key", "privatekey",
	"access_key", "accesskey", "config_json", "configjson", "vault", "url",
}

// deniedExactKeys lists normalized exact keys dropped (filesystem paths,
// user identities, raw configs/blobs) not already matched by sensitiveMetaKeyParts.
var deniedExactKeys = map[string]bool{
	"user": true, "username": true, "user_name": true,
	"config": true, "envelope": true, "blob": true,
	"dir": true, "path": true, "file": true, "filename": true, "file_name": true,
	"root": true, "datadir": true, "data_dir": true,
	"profile_dir": true, "userdatadir": true, "user_data_dir": true,
	"database": true,
}

// knownAuthSchemes maps standard non-secret HTTP Authorization scheme labels
// whose prefix is safe to preserve while redacting the entire credential payload
// to header/line/delimiter boundary. Any other scheme is redacted in full.
var knownAuthSchemes = map[string]struct{}{
	"basic":            {},
	"bearer":           {},
	"token":            {},
	"ntlm":             {},
	"negotiate":        {},
	"digest":           {},
	"aws4-hmac-sha256": {},
}

var (
	urlUserinfoRe        = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.\-]*://)[^\s/?#'"]+@`)
	schemeLessUserinfoRe = regexp.MustCompile(`(^|[\s"'=,(])[^\s@:/'"=,]+(?::|%3[aA])[^\s'"]+@((?:\[[0-9a-fA-F:]+\]|[A-Za-z0-9.-]+):\d{1,5})\b`)
	authHeaderStartRe    = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_])((?:(?:x[-_.]?)?(?:proxy[-_ .]?)?)?auth(?:orization)?)\s*(?:[:=]|%3[aAdD])\s*`)
	cookieHeaderStartRe  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_])(set-cookie|cookie)\s*(?::|%3[aA])\s*`)
	kvSecretRe           = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_]|%[0-9a-fA-F]{2})(?:(?:x[-_.]?)?(?:proxy[-_ .]?)?)?auth(?:orization)?|pass(?:word|wd|phrase)|pwd|secret|token|(?:api|private|access|secret)[-_ .]?key|set-cookie|cookie|credential|session(?:[-_.]?id)?)(?:\\?"|')?\s*(?:[:=]|%3[aAdD])\s*(?:\\"(?:\\\\\\"|\\\\\\\\|\\\\[^"\\]|[^"\\])*\\"|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s,;&"'{}]+)`)
	bareKVSecretRe       = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_]|%[0-9a-fA-F]{2})(?:pass|key))\s*(?:=|%3[dD])\s*(?:\\"(?:\\\\\\"|\\\\\\\\|\\\\[^"\\]|[^"\\])*\\"|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s,;&"'{}]+)`)
	bearerRe             = regexp.MustCompile(`(?i)\b(Bearer\s+)[^\s"'{}()[\],;&]{4,}`)
	basicRe              = regexp.MustCompile(`(?i)(basic\s+)([A-Za-z0-9+/=]{12,})`)
	jwtRe                = regexp.MustCompile(`(^|[^A-Za-z0-9])(eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})\b`)
	longTokenRe          = regexp.MustCompile(`[A-Za-z0-9+/=_-]{48,}`)
)

var (
	safeCookieNames = map[string]bool{
		"theme": true, "lang": true, "locale": true, "ok": true, "tz": true, "timezone": true,
	}
	// safeSetCookieAttrs lists RFC 6265 (plus Priority/Partitioned) non-secret
	// Set-Cookie attribute names. Every other name=value pair is redacted fail-closed.
	safeSetCookieAttrs = map[string]bool{
		"path": true, "domain": true, "expires": true, "max-age": true,
		"samesite": true, "partitioned": true, "secure": true, "httponly": true, "priority": true,
	}
	kvSecretStems = [...]string{"auth", "pass", "pwd", "secret", "token", "key", "cookie", "cred", "session"}
	keyReplacer   = strings.NewReplacer("-", "_", ".", "_")
	hdrReplacer   = strings.NewReplacer("_", "-", ".", "-", " ", "-")
)

func toLowerASCII(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			return strings.ToLower(s)
		}
	}
	return s
}

// containsFoldASCII reports whether s contains needle (lowercase ASCII)
// using case-insensitive ASCII matching, without allocating.
func containsFoldASCII(s, needle string) bool {
	n := len(needle)
	if n == 0 || len(s) < n {
		return false
	}
	for i := 0; i <= len(s)-n; i++ {
		j := 0
		for j < n {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != needle[j] {
				break
			}
			j++
		}
		if j == n {
			return true
		}
	}
	return false
}

// isDeniedKey is the single canonical key-denial matcher shared by guardHandler
// (slog attributes and WithGroup) and sanitizeEvent (Event.Metadata).
func isDeniedKey(key string) bool {
	norm := toLowerASCII(key)
	if strings.ContainsAny(norm, "-.") {
		norm = keyReplacer.Replace(norm)
	}
	if deniedExactKeys[norm] {
		return true
	}
	for _, part := range sensitiveMetaKeyParts {
		if strings.Contains(norm, part) {
			return true
		}
	}
	return false
}

// scanQuoted advances past a quoted string starting at s[i]: "...", \"...\", or '...'.
func scanQuoted(s string, i int) int {
	if i+1 < len(s) && s[i] == '\\' && s[i+1] == '"' {
		for i += 2; i < len(s); i++ {
			if s[i] == '\\' && i+1 < len(s) {
				if s[i+1] == '"' {
					return i + 2
				}
				i++
			}
		}
		return i
	}
	if i >= len(s) || (s[i] != '"' && s[i] != '\'') {
		return i
	}
	q := s[i]
	for i++; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
			continue
		}
		if s[i] == q {
			return i + 1
		}
	}
	return i
}

func scanAuthToken(s string, i int) int {
	if i < len(s) && (s[i] == '"' || s[i] == '\'' || (i+1 < len(s) && s[i] == '\\' && s[i+1] == '"')) {
		return scanQuoted(s, i)
	}
	for i < len(s) && !strings.ContainsRune(" \t\r\n\"'{}()[],;&", rune(s[i])) {
		i++
	}
	return i
}

func scanAuthValueToBoundary(s string, valStart int, allowSchemeTokenQuote bool) int {
	for i := valStart; i < len(s); {
		switch c := s[i]; c {
		case '\r', '\n', '}', ']', ';', '&':
			return i
		case '\\':
			if i+1 < len(s) && s[i+1] == '"' {
				i = scanQuoted(s, i)
				continue
			}
		case '"', '\'':
			if i == valStart || s[i-1] == '=' {
				i = scanQuoted(s, i)
				continue
			}
			j := i - 1
			for j >= valStart && (s[j] == ' ' || s[j] == '\t') {
				j--
			}
			if j >= valStart && (s[j] == '=' || (allowSchemeTokenQuote && scanAuthToken(s, valStart) == j+1)) {
				i = scanQuoted(s, i)
				continue
			}
			return i
		}
		i++
	}
	return len(s)
}

func scanBracketedHeaderValue(s string, i int) int {
	for i++; i < len(s) && s[i] != ']' && s[i] != '\r' && s[i] != '\n'; i++ {
	}
	if i < len(s) && s[i] == ']' {
		i++
	}
	return i
}

// scrubAuthHeaders performs scheme-agnostic fail-closed redaction on all
// Authorization / Proxy-Authorization / auth headers (including unknown schemes
// and Go fmt.Sprint(http.Header) bracketed slices).
func scrubAuthHeaders(s string) string {
	if authHeaderStartRe.FindStringIndex(s) == nil {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for pos := 0; pos < len(s); {
		m := authHeaderStartRe.FindStringSubmatchIndex(s[pos:])
		if m == nil {
			b.WriteString(s[pos:])
			break
		}
		valStart := pos + m[1]
		b.WriteString(s[pos:valStart])
		if valStart >= len(s) {
			break
		}
		if s[valStart] == '[' {
			b.WriteString("[***]")
			pos = scanBracketedHeaderValue(s, valStart)
			continue
		}
		tokEnd := scanAuthToken(s, valStart)
		if _, known := knownAuthSchemes[toLowerASCII(s[valStart:tokEnd])]; known &&
			tokEnd < len(s) && (s[tokEnd] == ' ' || s[tokEnd] == '\t') {
			credStart := tokEnd
			for credStart < len(s) && (s[credStart] == ' ' || s[credStart] == '\t') {
				credStart++
			}
			if credStart < len(s) && !strings.ContainsRune("\r\n}]", rune(s[credStart])) {
				credEnd := scanAuthValueToBoundary(s, credStart, false)
				if credEnd > credStart {
					b.WriteString(s[valStart:credStart])
					b.WriteString("***")
					pos = credEnd
					continue
				}
			}
		}
		end := scanAuthValueToBoundary(s, valStart, true)
		if end > valStart {
			b.WriteString("***")
		}
		pos = end
	}
	return b.String()
}

// isExpiresDateComma reports whether s[commaIdx] inside Set-Cookie Expires=...
// is the RFC 1123/850 weekday comma rather than a comma-folded next cookie.
func isExpiresDateComma(s string, commaIdx int) bool {
	j := commaIdx + 1
	for j < len(s) && (s[j] == ' ' || s[j] == '\t') {
		j++
	}
	if j >= len(s) || s[j] < '0' || s[j] > '9' {
		return false
	}
	for k := j; k < len(s); k++ {
		switch s[k] {
		case ';', ',', '\r', '\n', '}', '"', ']':
			return true
		case '=':
			return false
		}
	}
	return true
}

// scrubCookieHeaders redacts Cookie and Set-Cookie header values (including
// comma-folded multi-cookie Set-Cookie headers, quoted values containing ';' or ',',
// and Go fmt.Sprint(http.Header) bracketed slices). For Set-Cookie, only RFC 6265
// attributes are preserved; every other name=value pair is redacted fail-closed.
func scrubCookieHeaders(s string) string {
	if cookieHeaderStartRe.FindStringIndex(s) == nil {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for pos := 0; pos < len(s); {
		m := cookieHeaderStartRe.FindStringSubmatchIndex(s[pos:])
		if m == nil {
			b.WriteString(s[pos:])
			break
		}
		valStart := pos + m[1]
		isSetCookie := toLowerASCII(s[pos+m[2]:pos+m[3]]) == "set-cookie"
		b.WriteString(s[pos:valStart])
		if valStart < len(s) && s[valStart] == '[' {
			b.WriteString("[***]")
			pos = scanBracketedHeaderValue(s, valStart)
			continue
		}
		i := valStart
		for i < len(s) && !strings.ContainsRune("\r\n}\"]", rune(s[i])) {
			segStart, eqPos, isExpires := i, -1, false
			for i < len(s) && !strings.ContainsRune(";\r\n}]", rune(s[i])) {
				if isSetCookie && s[i] == ',' {
					if isExpires && isExpiresDateComma(s, i) {
						i++
						continue
					}
					break
				}
				if s[i] == '=' && eqPos < 0 {
					eqPos = i
					isExpires = isSetCookie && toLowerASCII(strings.TrimSpace(s[segStart:eqPos])) == "expires"
					i++
					for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
						i++
					}
					if i < len(s) && (s[i] == '"' || (i+1 < len(s) && s[i] == '\\' && s[i+1] == '"')) {
						i = scanQuoted(s, i)
					}
					continue
				}
				if s[i] == '"' {
					break
				}
				i++
			}
			if eqPos >= 0 {
				namePart := s[segStart:eqPos]
				cleanName := toLowerASCII(strings.TrimSpace(namePart))
				if (isSetCookie && safeSetCookieAttrs[cleanName]) || (!isSetCookie && safeCookieNames[cleanName]) {
					b.WriteString(s[segStart:i])
				} else {
					b.WriteString(namePart)
					b.WriteString("=***")
				}
			} else {
				b.WriteString(s[segStart:i])
			}
			if i < len(s) && (s[i] == ';' || (isSetCookie && s[i] == ',')) {
				b.WriteByte(s[i])
				i++
				continue
			}
			break
		}
		pos = i
	}
	return b.String()
}

// isLikelyBasicCredential rejects plain all-lowercase English words after
// "Basic " while matching Base64-like tokens (>=12 chars).
func isLikelyBasicCredential(tok string) bool {
	if len(tok) < 12 {
		return false
	}
	if strings.HasSuffix(tok, "=") {
		return true
	}
	var hasUpper, hasLower bool
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		if (c >= '0' && c <= '9') || c == '+' || c == '/' {
			return true
		}
		hasUpper = hasUpper || (c >= 'A' && c <= 'Z')
		hasLower = hasLower || (c >= 'a' && c <= 'z')
	}
	return hasUpper && hasLower
}

func hasLongTokenRun(s string) bool {
	for i, run := 0, 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '+' || c == '/' || c == '=' || c == '_' || c == '-' {
			run++
			if run >= 48 {
				return true
			}
		} else if len(s)-i-1 < 48 {
			return false
		} else {
			run = 0
		}
	}
	return false
}

func hasKVSecretKeyword(s string) bool {
	for _, stem := range kvSecretStems {
		if containsFoldASCII(s, stem) {
			return true
		}
	}
	return false
}

func scrubLongTokens(s string) string {
	if len(s) < 48 || !hasLongTokenRun(s) {
		return s
	}
	return longTokenRe.ReplaceAllString(s, "***")
}

func isRedactedPlaceholderPrefix(s string) bool {
	return strings.HasPrefix(s, "***") && (len(s) == 3 || strings.ContainsRune(" \t\r\n,;\"'})]", rune(s[3])))
}

func normalizeHeaderKey(key string) string {
	key = toLowerASCII(strings.TrimLeftFunc(key, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_')
	}))
	if !strings.ContainsAny(key, "_. ") {
		return key
	}
	return hdrReplacer.Replace(key)
}

// scrubKVSecrets applies kvSecretRe while preserving unquoted HTTP header outputs
// already sanitized by scrubAuthHeaders and scrubCookieHeaders.
func scrubKVSecrets(s string) string {
	matches := kvSecretRe.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for _, loc := range matches {
		b.WriteString(s[last:loc[0]])
		keyRaw := s[loc[2]:loc[3]]
		trimmedRest := strings.TrimLeft(s[loc[3]:loc[1]], " \t\r\n")
		keep := false
		if len(trimmedRest) > 0 && (trimmedRest[0] == ':' || trimmedRest[0] == '=') {
			sep := trimmedRest[0]
			keyNorm := normalizeHeaderKey(keyRaw)
			val := strings.TrimLeft(trimmedRest[1:], " \t\r\n")
			switch keyNorm {
			case "cookie", "set-cookie":
				if sep == ':' {
					if val == "[***]" {
						keep = true
					} else if eq := strings.IndexByte(val, '='); eq > 0 {
						cname := toLowerASCII(strings.TrimSpace(val[:eq]))
						cval := strings.TrimSpace(val[eq+1:])
						keep = cval == "***" || (keyNorm == "cookie" && safeCookieNames[cname])
					}
				}
			case "auth", "authorization", "proxy-auth", "proxy-authorization", "x-auth", "x-authorization", "x-proxy-auth", "x-proxy-authorization":
				if val == "***" || val == "[***]" {
					keep = true
				} else if _, known := knownAuthSchemes[toLowerASCII(val)]; known {
					keep = isRedactedPlaceholderPrefix(strings.TrimLeft(s[loc[1]:], " \t"))
				}
			}
		}
		if keep {
			b.WriteString(s[loc[0]:loc[1]])
		} else {
			b.WriteString(keyRaw)
			b.WriteString("=***")
		}
		last = loc[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

// scrubCredentials removes explicit credential patterns (URL userinfo,
// Authorization/Cookie headers, KV secrets incl. %3D and quoted values,
// Bearer/Basic tokens, JWTs, and 48+ char token runs) fail-closed.
func scrubCredentials(s string) string {
	if s == "" {
		return ""
	}
	if strings.IndexByte(s, '@') >= 0 {
		if strings.Contains(s, "://") {
			s = urlUserinfoRe.ReplaceAllString(s, "$1***@")
		}
		if strings.IndexByte(s, ':') >= 0 || containsFoldASCII(s, "%3a") {
			s = schemeLessUserinfoRe.ReplaceAllString(s, "${1}***@${2}")
		}
	}
	hasPctColon := containsFoldASCII(s, "%3a")
	hasPctEq := containsFoldASCII(s, "%3d")
	if (strings.ContainsAny(s, ":=") || hasPctColon || hasPctEq) && containsFoldASCII(s, "auth") {
		s = scrubAuthHeaders(s)
	}
	if (strings.IndexByte(s, ':') >= 0 || hasPctColon) && containsFoldASCII(s, "cookie") {
		s = scrubCookieHeaders(s)
	}
	if len(s) >= 11 && containsFoldASCII(s, "bearer") {
		s = bearerRe.ReplaceAllString(s, "${1}***")
	}
	if len(s) >= 14 && containsFoldASCII(s, "basic") {
		s = basicRe.ReplaceAllStringFunc(s, func(m string) string {
			if idx := strings.LastIndexAny(m, " \t\r\n"); idx >= 0 && isLikelyBasicCredential(m[idx+1:]) {
				return m[:idx+1] + "***"
			}
			return m
		})
	}
	hasPctDelim := hasPctEq || hasPctColon
	if (strings.ContainsAny(s, ":=") || hasPctDelim) && hasKVSecretKeyword(s) {
		s = scrubKVSecrets(s)
	}
	if (strings.IndexByte(s, '=') >= 0 || hasPctEq) && (containsFoldASCII(s, "pass") || containsFoldASCII(s, "key")) {
		s = bareKVSecretRe.ReplaceAllString(s, "${1}=***")
	}
	if len(s) >= 29 && strings.Contains(s, "eyJ") && strings.IndexByte(s, '.') >= 0 {
		s = jwtRe.ReplaceAllString(s, "${1}***")
	}
	return scrubLongTokens(s)
}

func stripControlChars(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			var b strings.Builder
			b.Grow(len(s))
			b.WriteString(s[:i])
			for j := i + 1; j < len(s); j++ {
				if c := s[j]; c >= 0x20 && c != 0x7f {
					b.WriteByte(c)
				}
			}
			return b.String()
		}
	}
	return s
}

func scrubEventField(s string, maxBytes int) string {
	if s == "" {
		return ""
	}
	s = stripControlChars(scrubCredentials(s))
	if len(s) > maxBytes {
		s = truncateUTF8(s, maxBytes) + "…"
	}
	return s
}

// ScrubErrorText reduces an error message to a log-safe string by stripping
// explicit credentials, masking 48+ char token-like runs, and capping length
// at 512 bytes on a valid UTF-8 boundary.
func ScrubErrorText(s string) string {
	if s == "" {
		return ""
	}
	s = stripControlChars(scrubCredentials(s))
	if len(s) > maxErrorTextBytes {
		s = truncateUTF8(s, maxErrorTextBytes) + "…"
	}
	return s
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	i := maxBytes
	for i > 0 && !utf8.RuneStart(s[i]) {
		i--
	}
	return s[:i]
}

// sanitizeAttr drops denied or sensitive-substring keys and scrubs remaining
// values before they reach the log files.
func sanitizeAttr(a slog.Attr) (slog.Attr, bool) {
	if isDeniedKey(a.Key) {
		return slog.Attr{}, false
	}
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindGroup:
		kept := sanitizeAttrs(v.Group())
		if len(kept) == 0 {
			return slog.Attr{}, false
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(kept...)}, true
	case slog.KindAny:
		if err, isErr := v.Any().(error); isErr {
			return slog.Attr{Key: a.Key, Value: slog.StringValue(ScrubErrorText(err.Error()))}, true
		}
		return slog.Attr{Key: a.Key, Value: slog.StringValue(scrubCredentials(fmt.Sprint(v.Any())))}, true
	case slog.KindString:
		lk := toLowerASCII(a.Key)
		if lk == "error" || lk == "err" {
			return slog.Attr{Key: a.Key, Value: slog.StringValue(ScrubErrorText(v.String()))}, true
		}
		return slog.Attr{Key: a.Key, Value: slog.StringValue(scrubCredentials(v.String()))}, true
	default:
		return a, true
	}
}

func sanitizeAttrs(attrs []slog.Attr) []slog.Attr {
	var out []slog.Attr
	for _, a := range attrs {
		if sa, ok := sanitizeAttr(a); ok {
			out = append(out, sa)
		}
	}
	return out
}

type guardHandler struct {
	next      slog.Handler
	dropAttrs bool // true when inside a denied WithGroup scope
}

func newGuardHandler(next slog.Handler) *guardHandler { return &guardHandler{next: next} }

func (h *guardHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *guardHandler) Handle(ctx context.Context, r slog.Record) error {
	clean := slog.NewRecord(r.Time, r.Level, stripControlChars(scrubCredentials(r.Message)), r.PC)
	if !h.dropAttrs {
		var stackBuf [8]slog.Attr
		kept := stackBuf[:0]
		r.Attrs(func(a slog.Attr) bool {
			if sa, ok := sanitizeAttr(a); ok {
				kept = append(kept, sa)
			}
			return true
		})
		if len(kept) > 0 {
			clean.AddAttrs(kept...)
		}
	}
	return h.next.Handle(ctx, clean)
}

func (h *guardHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if h.dropAttrs {
		return h
	}
	return &guardHandler{next: h.next.WithAttrs(sanitizeAttrs(attrs))}
}

func (h *guardHandler) WithGroup(name string) slog.Handler {
	if h.dropAttrs || name == "" {
		return h
	}
	if isDeniedKey(name) {
		return &guardHandler{next: h.next, dropAttrs: true}
	}
	cleanName := scrubEventField(name, maxEventFieldBytes)
	if cleanName == "" || isDeniedKey(cleanName) {
		return &guardHandler{next: h.next, dropAttrs: true}
	}
	return &guardHandler{next: h.next.WithGroup(cleanName)}
}

// teeHandler fans records to run and, for errors, additionally to errs.
type teeHandler struct {
	run, errs slog.Handler
	level     slog.Level
}

func (h *teeHandler) Enabled(_ context.Context, level slog.Level) bool { return level >= h.level }

func (h *teeHandler) Handle(ctx context.Context, r slog.Record) error {
	err := h.run.Handle(ctx, r)
	if r.Level >= slog.LevelError {
		if e2 := h.errs.Handle(ctx, r); err == nil {
			err = e2
		}
	}
	return err
}

func (h *teeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &teeHandler{run: h.run.WithAttrs(attrs), errs: h.errs.WithAttrs(attrs), level: h.level}
}

func (h *teeHandler) WithGroup(name string) slog.Handler {
	return &teeHandler{run: h.run.WithGroup(name), errs: h.errs.WithGroup(name), level: h.level}
}

// renameAttr maps slog's built-in time/msg keys to the JSONL schema's timestamp/event.
func renameAttr(_ []string, a slog.Attr) slog.Attr {
	switch a.Key {
	case slog.TimeKey:
		a.Key = "timestamp"
	case slog.MessageKey:
		a.Key = "event"
	}
	return a
}
