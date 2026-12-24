package logging

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"unicode/utf8"
)

// deniedAttrKeys lists exact attribute keys dropped by guardHandler (credential
// fields and filesystem paths that must not leak into exportable logs).
// Substring matches from sensitiveMetaKeyParts are also dropped in sanitizeAttr.
var deniedAttrKeys = map[string]bool{
	"password": true, "passwd": true, "pwd": true,
	"secret": true, "secrets": true, "secret_ref": true, "secretref": true,
	"token": true, "access_token": true, "refresh_token": true,
	"cookie": true, "cookies": true, "set-cookie": true,
	"url": true, "subscription_url": true, "proxy_url": true,
	"username": true, "user_name": true, "user": true,
	"auth": true, "authorization": true, "proxy_auth": true,
	"credential": true, "credentials": true,
	"config": true, "config_json": true, "configjson": true,
	"apikey": true, "api_key": true, "api-key": true,
	"vault": true, "envelope": true, "blob": true,
	"dir": true, "path": true, "file": true, "filename": true,
	"root": true, "datadir": true, "data_dir": true,
	"profile_dir": true, "userdatadir": true, "database": true,
}

var (
	urlUserinfoRe        = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.\-]*://)[^\s/?#'"]+@`)
	schemeLessUserinfoRe = regexp.MustCompile(`(^|[\s"'=,(])[^\s@:/'"=,]+(?::|%3[aA])[^\s'"]+@((?:\[[0-9a-fA-F:]+\]|[A-Za-z0-9.-]+):\d{1,5})\b`)
	kvSecretRe           = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_])(?:(?:x[-_.]?)?(?:proxy[-_ .]?)?)?auth(?:orization)?|password|passwd|pwd|secret|token|(?:api|private|access|secret)[-_ .]?key|set-cookie|cookie|credential|session(?:[-_.]?id)?)(?:\\?"|')?\s*[:=]\s*(?:\\"(?:\\\\\\"|\\\\\\\\|\\\\[^"\\]|[^"\\])*\\"|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s,;&"'{}]+)`)
	bareKVSecretRe       = regexp.MustCompile(`(?i)((?:^|[^A-Za-z0-9_])(?:pass|key))\s*=\s*(?:\\"(?:\\\\\\"|\\\\\\\\|\\\\[^"\\]|[^"\\])*\\"|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s,;&"'{}]+)`)
	bearerRe             = regexp.MustCompile(`(?i)(Bearer\s+)[A-Za-z0-9._~+/=-]{8,}`)
	authSchemeHeaderRe   = regexp.MustCompile(`(?i)((?:(?:^|[^A-Za-z0-9_])(?:(?:x[-_.]?)?(?:proxy[-_ .]?)?)?auth(?:orization)?)\s*[:=]\s*(?:basic|bearer|token|digest|ntlm|negotiate|aws4-hmac-sha256)\s+)(?:[A-Za-z0-9._~+/-]+=(?:\\"(?:\\\\\\"|[^"\\])*\\"|"(?:\\.|[^"\\])*"|[^,\r\n"'}]+)(?:\s*,\s*[A-Za-z0-9._~+/-]+=(?:\\"(?:\\\\\\"|[^"\\])*\\"|"(?:\\.|[^"\\])*"|[^,\r\n"'}]+))*|[A-Za-z0-9._~+/=*-]+)`)
	cookieHeaderStartRe  = regexp.MustCompile(`(?i)(?:^|[^A-Za-z0-9_])(set-cookie|cookie)\s*:\s*`)
	basicRe              = regexp.MustCompile(`(?i)(basic\s+)([A-Za-z0-9+/=]{12,})`)
	jwtRe                = regexp.MustCompile(`(^|[^A-Za-z0-9])(eyJ[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,}\.[A-Za-z0-9_-]{8,})\b`)
	longTokenRe          = regexp.MustCompile(`[A-Za-z0-9+/=_-]{48,}`)
)

var safeCookieNames = map[string]bool{
	"theme": true, "lang": true, "locale": true, "ok": true, "tz": true, "timezone": true,
}

func toLowerASCII(s string) string {
	for i := 0; i < len(s); i++ {
		if c := s[i]; c >= 'A' && c <= 'Z' {
			return strings.ToLower(s)
		}
	}
	return s
}

// containsFoldASCII reports whether s contains needle (which must be lowercase ASCII)
// using case-insensitive ASCII matching, without allocating.
func containsFoldASCII(s, needle string) bool {
	n := len(needle)
	if n == 0 || len(s) < n {
		return false
	}
	for i := 0; i <= len(s)-n; i++ {
		match := true
		for j := 0; j < n; j++ {
			c := s[i+j]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != needle[j] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

func isSensitiveMetaKeyLower(lk string) bool {
	norm := lk
	if strings.ContainsAny(lk, "-.") {
		norm = strings.NewReplacer("-", "_", ".", "_").Replace(lk)
	}
	for _, part := range sensitiveMetaKeyParts {
		if strings.Contains(norm, part) {
			return true
		}
	}
	return false
}

func isSensitiveMetaKey(key string) bool {
	return isSensitiveMetaKeyLower(toLowerASCII(key))
}

// isPathLike avoids redacting long slash-separated filesystem paths (such as
// /home/user/projects/DeBrowser/data/profiles/inst1) as base64 tokens.
func isPathLike(tok string) bool {
	if strings.ContainsAny(tok, "+=") {
		return false
	}
	nonEmpty := 0
	segStart := 0
	slashes := 0
	allUpperSegs := 0
	digitHeavySegs := 0
	for i := 0; i <= len(tok); i++ {
		if i == len(tok) || tok[i] == '/' {
			if i < len(tok) {
				slashes++
			}
			segLen := i - segStart
			if segLen > 0 {
				if segLen > 20 {
					return false
				}
				var hasUpper, hasLower, hasDigit bool
				var caseFlips, alphaDigitFlips, digits int
				prevKind := byte(0) // 'U', 'L', 'D', or 0
				for j := segStart; j < i; j++ {
					c := tok[j]
					kind := byte(0)
					switch {
					case c >= 'A' && c <= 'Z':
						hasUpper = true
						kind = 'U'
					case c >= 'a' && c <= 'z':
						hasLower = true
						kind = 'L'
					case c >= '0' && c <= '9':
						hasDigit = true
						digits++
						kind = 'D'
					}
					if prevKind != 0 && kind != 0 && prevKind != kind {
						if (prevKind == 'U' && kind == 'L') || (prevKind == 'L' && kind == 'U') {
							// Ignore leading TitleCase transition (e.g. "Users", "AppData").
							if !(j == segStart+1 && prevKind == 'U' && kind == 'L') {
								caseFlips++
							}
						} else if prevKind == 'D' || kind == 'D' {
							alphaDigitFlips++
						}
					}
					prevKind = kind
				}
				if hasUpper && hasLower && hasDigit {
					return false
				}
				if caseFlips >= 3 || alphaDigitFlips >= 2 {
					return false
				}
				if segLen >= 2 && hasUpper && !hasLower && !hasDigit {
					allUpperSegs++
				}
				if (hasUpper || hasLower) && digits >= 4 {
					digitHeavySegs++
				}
				nonEmpty++
			}
			segStart = i + 1
		}
	}
	if allUpperSegs >= 3 || digitHeavySegs >= 2 {
		return false
	}
	return slashes >= 3 && nonEmpty >= 4
}

// scrubCookieHeaders redacts quoted cookie values (including embedded ';') and
// multi-value Cookie header pairs while preserving Set-Cookie attributes
// (HttpOnly, Secure, Path) and explicitly benign Cookie attributes (e.g. theme).
// Scanning stops cleanly at newlines, unquoted '}', or closing JSON quotes.
func scrubCookieHeaders(s string) string {
	loc := cookieHeaderStartRe.FindStringSubmatchIndex(s)
	if loc == nil {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	pos := 0
	for pos < len(s) {
		m := cookieHeaderStartRe.FindStringSubmatchIndex(s[pos:])
		if m == nil {
			b.WriteString(s[pos:])
			break
		}
		valStart := pos + m[1]
		isSetCookie := toLowerASCII(s[pos+m[2]:pos+m[3]]) == "set-cookie"
		b.WriteString(s[pos:valStart])

		// Scan cookie header pairs until EOL, unquoted '}', or a closing quote
		// that does not belong to a cookie value.
		i := valStart
		pairIdx := 0
		for i < len(s) {
			if s[i] == '\r' || s[i] == '\n' || s[i] == '}' || s[i] == '"' {
				break
			}
			segStart := i
			eqPos := -1
			for i < len(s) && s[i] != ';' && s[i] != '\r' && s[i] != '\n' && s[i] != '}' {
				if s[i] == '=' && eqPos < 0 {
					eqPos = i
					i++
					// Handle quoted cookie value: name="a;b" or JSON-escaped name=\"a;b\"
					if i < len(s) && s[i] == '"' {
						i++
						for i < len(s) {
							if s[i] == '\\' && i+1 < len(s) {
								i += 2
								continue
							}
							if s[i] == '"' {
								i++
								break
							}
							i++
						}
						continue
					}
					if i+1 < len(s) && s[i] == '\\' && s[i+1] == '"' {
						i += 2
						for i < len(s) {
							if i+1 < len(s) && s[i] == '\\' && s[i+1] == '"' {
								i += 2
								break
							}
							i++
						}
						continue
					}
					continue
				}
				if s[i] == '"' {
					break
				}
				i++
			}
			seg := s[segStart:i]
			if eqPos >= 0 {
				namePart := s[segStart:eqPos]
				cleanName := toLowerASCII(strings.TrimSpace(namePart))
				if isSetCookie {
					if pairIdx == 0 {
						b.WriteString(namePart)
						b.WriteString("=***")
					} else {
						b.WriteString(seg)
					}
				} else if safeCookieNames[cleanName] {
					b.WriteString(seg)
				} else {
					b.WriteString(namePart)
					b.WriteString("=***")
				}
			} else {
				b.WriteString(seg)
			}
			pairIdx++
			if i < len(s) && s[i] == ';' {
				b.WriteByte(';')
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
// "Basic " (e.g. "basic authentication required") while matching genuine
// Base64-like tokens (>= 12 chars with trailing '=', digits, '+', '/', or
// mixed upper/lower case).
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
		if c >= 'A' && c <= 'Z' {
			hasUpper = true
		} else if c >= 'a' && c <= 'z' {
			hasLower = true
		}
	}
	return hasUpper && hasLower
}

func isTokenByte(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
		c == '+' || c == '/' || c == '=' || c == '_' || c == '-'
}

func hasLongTokenRun(s string) bool {
	run := 0
	for i := 0; i < len(s); i++ {
		if isTokenByte(s[i]) {
			run++
			if run >= 48 {
				return true
			}
		} else {
			if len(s)-i-1 < 48 {
				return false
			}
			run = 0
		}
	}
	return false
}

// kvSecretStems is an exact superset of the key stems matched by kvSecretRe;
// pre-gating avoids running the multi-branch regex on clean log lines containing ':'.
var kvSecretStems = [...]string{
	"auth", "pass", "pwd", "secret", "token", "key", "cookie", "cred", "session",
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
	return longTokenRe.ReplaceAllStringFunc(s, func(tok string) string {
		if isPathLike(tok) {
			return tok
		}
		return "***"
	})
}

func isRedactedPlaceholderPrefix(s string) bool {
	if !strings.HasPrefix(s, "***") {
		return false
	}
	if len(s) == 3 {
		return true
	}
	switch s[3] {
	case ' ', '\t', '\r', '\n', ',', ';', '"', '\'', '}', ')', ']':
		return true
	default:
		return false
	}
}

func normalizeHeaderKey(key string) string {
	key = toLowerASCII(strings.TrimLeftFunc(key, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_')
	}))
	if strings.IndexAny(key, "_. ") < 0 {
		return key
	}
	var b strings.Builder
	b.Grow(len(key))
	for i := 0; i < len(key); i++ {
		switch key[i] {
		case '_', '.', ' ':
			b.WriteByte('-')
		default:
			b.WriteByte(key[i])
		}
	}
	return b.String()
}

// scrubKVSecrets applies kvSecretRe while preserving unquoted HTTP header outputs
// already sanitized by authSchemeHeaderRe ("Authorization: Digest ***") and
// scrubCookieHeaders ("Cookie: theme=dark; sid=***" / "Set-Cookie: sid=***; HttpOnly").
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
		m := s[loc[0]:loc[1]]
		keyRaw := s[loc[2]:loc[3]]
		rest := s[loc[3]:loc[1]]
		trimmedRest := strings.TrimLeft(rest, " \t\r\n")
		keep := false
		if len(trimmedRest) > 0 && trimmedRest[0] == ':' {
			keyNorm := normalizeHeaderKey(keyRaw)
			val := strings.TrimLeft(trimmedRest[1:], " \t\r\n")
			if keyNorm == "cookie" || keyNorm == "set-cookie" {
				if eq := strings.IndexByte(val, '='); eq > 0 {
					cname := toLowerASCII(strings.TrimSpace(val[:eq]))
					cval := strings.TrimSpace(val[eq+1:])
					if cval == "***" || (keyNorm == "cookie" && safeCookieNames[cname]) {
						keep = true
					}
				}
			} else {
				switch keyNorm {
				case "auth", "authorization", "proxy-auth", "proxy-authorization", "x-auth", "x-authorization", "x-proxy-auth", "x-proxy-authorization":
					valLower := toLowerASCII(val)
					afterMatch := strings.TrimLeft(s[loc[1]:], " \t")
					if isRedactedPlaceholderPrefix(afterMatch) {
						for _, scheme := range []string{"basic", "bearer", "token", "digest", "ntlm", "negotiate", "aws4-hmac-sha256"} {
							if valLower == scheme {
								keep = true
								break
							}
						}
					}
				}
			}
		}
		if keep {
			b.WriteString(m)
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
// key=value secrets including quoted values with spaces, Bearer tokens,
// and 48+ char token-like runs) from any free-text string.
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
	if strings.ContainsAny(s, ":=") && containsFoldASCII(s, "auth") {
		s = authSchemeHeaderRe.ReplaceAllString(s, "${1}***")
	}
	if strings.IndexByte(s, ':') >= 0 && containsFoldASCII(s, "cookie") {
		s = scrubCookieHeaders(s)
	}
	if len(s) >= 15 && containsFoldASCII(s, "bearer") {
		s = bearerRe.ReplaceAllString(s, "${1}***")
	}
	if len(s) >= 14 && containsFoldASCII(s, "basic") {
		s = basicRe.ReplaceAllStringFunc(s, func(m string) string {
			idx := strings.LastIndexAny(m, " \t\r\n")
			if idx < 0 {
				return m
			}
			if isLikelyBasicCredential(m[idx+1:]) {
				return m[:idx+1] + "***"
			}
			return m
		})
	}
	if strings.ContainsAny(s, ":=") && hasKVSecretKeyword(s) {
		s = scrubKVSecrets(s)
	}
	if strings.IndexByte(s, '=') >= 0 && (containsFoldASCII(s, "pass") || containsFoldASCII(s, "key")) {
		s = bareKVSecretRe.ReplaceAllString(s, "${1}=***")
	}
	if len(s) >= 29 && strings.Contains(s, "eyJ") && strings.IndexByte(s, '.') >= 0 {
		s = jwtRe.ReplaceAllString(s, "${1}***")
	}
	s = scrubLongTokens(s)
	return s
}

// ScrubErrorText reduces an error message to a log-safe string by stripping
// explicit credentials, masking 48+ char token-like runs, and capping length
// at 512 bytes on a valid UTF-8 boundary.
func ScrubErrorText(s string) string {
	if s == "" {
		return ""
	}
	s = scrubCredentials(s)
	if len(s) > 512 {
		s = truncateUTF8(s, 512) + "…"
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
// values before they reach the log files. KindAny values are either scrubbed as
// errors or formatted and credential-scrubbed so arbitrary structs/types cannot
// smuggle credentials into logs.
func sanitizeAttr(a slog.Attr) (slog.Attr, bool) {
	key := toLowerASCII(a.Key)
	if deniedAttrKeys[key] || isSensitiveMetaKeyLower(key) {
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
		if key == "error" || key == "err" {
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

type guardHandler struct{ next slog.Handler }

func newGuardHandler(next slog.Handler) *guardHandler { return &guardHandler{next: next} }

func (h *guardHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *guardHandler) Handle(ctx context.Context, r slog.Record) error {
	clean := slog.NewRecord(r.Time, r.Level, scrubCredentials(r.Message), r.PC)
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
	return h.next.Handle(ctx, clean)
}

func (h *guardHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &guardHandler{next: h.next.WithAttrs(sanitizeAttrs(attrs))}
}

func (h *guardHandler) WithGroup(name string) slog.Handler {
	return &guardHandler{next: h.next.WithGroup(name)}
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
