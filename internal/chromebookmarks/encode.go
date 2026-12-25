package chromebookmarks

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"unicode/utf8"
)

const jsonHex = "0123456789abcdef"

type jsonWriter struct {
	w       *bufio.Writer
	keysBuf []string
	numBuf  [64]byte
	err     error
}

func writeIndentedJSON(w io.Writer, doc map[string]any) error {
	bw, ok := w.(*bufio.Writer)
	if !ok {
		bw = bufio.NewWriterSize(w, 64<<10)
	}
	jw := jsonWriter{w: bw, keysBuf: make([]string, 0, 64)}
	jw.writeMap(doc, 0)
	jw.writeByte('\n')
	if jw.err != nil {
		return jw.err
	}
	if !ok {
		return bw.Flush()
	}
	return nil
}

func (jw *jsonWriter) writeByte(c byte) {
	if jw.err != nil {
		return
	}
	jw.err = jw.w.WriteByte(c)
}

func (jw *jsonWriter) writeString(s string) {
	if jw.err != nil {
		return
	}
	_, jw.err = jw.w.WriteString(s)
}

func (jw *jsonWriter) writeBytes(p []byte) {
	if jw.err != nil {
		return
	}
	_, jw.err = jw.w.Write(p)
}

func (jw *jsonWriter) writeIndent(depth int) {
	const spaces = "                                                                "
	n := depth * 2
	for n > len(spaces) {
		jw.writeString(spaces)
		n -= len(spaces)
	}
	if n > 0 {
		jw.writeString(spaces[:n])
	}
}

func (jw *jsonWriter) writeQuotedString(s string) {
	jw.writeByte('"')
	start := 0
	for i := 0; i < len(s); {
		c := s[i]
		if c < utf8.RuneSelf {
			if c >= 0x20 && c != '"' && c != '\\' && c != '<' && c != '>' && c != '&' {
				i++
				continue
			}
			if start < i {
				jw.writeString(s[start:i])
			}
			switch c {
			case '"':
				jw.writeString(`\"`)
			case '\\':
				jw.writeString(`\\`)
			case '\n':
				jw.writeString(`\n`)
			case '\r':
				jw.writeString(`\r`)
			case '\t':
				jw.writeString(`\t`)
			default:
				var esc [6]byte
				esc[0], esc[1], esc[2], esc[3] = '\\', 'u', '0', '0'
				esc[4] = jsonHex[c>>4]
				esc[5] = jsonHex[c&0x0f]
				jw.writeBytes(esc[:])
			}
			i++
			start = i
			continue
		}
		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			if start < i {
				jw.writeString(s[start:i])
			}
			jw.writeString(`\ufffd`)
			i += size
			start = i
			continue
		}
		if r == '\u2028' || r == '\u2029' {
			if start < i {
				jw.writeString(s[start:i])
			}
			jw.writeString(`\u202`)
			jw.writeByte(jsonHex[r&0x0f])
			i += size
			start = i
			continue
		}
		i += size
	}
	if start < len(s) {
		jw.writeString(s[start:])
	}
	jw.writeByte('"')
}

func (jw *jsonWriter) writeMap(m map[string]any, depth int) {
	if jw.err != nil {
		return
	}
	if depth > maxJSONDepth {
		jw.err = fmt.Errorf("JSON nesting exceeds maximum depth %d", maxJSONDepth)
		return
	}
	if len(m) == 0 {
		jw.writeString("{}")
		return
	}
	base := len(jw.keysBuf)
	for k := range m {
		jw.keysBuf = append(jw.keysBuf, k)
	}
	keys := jw.keysBuf[base:]
	slices.Sort(keys)

	jw.writeString("{\n")
	for i, k := range keys {
		if jw.err != nil {
			break
		}
		if i > 0 {
			jw.writeString(",\n")
		}
		jw.writeIndent(depth + 1)
		jw.writeQuotedString(k)
		jw.writeString(": ")
		jw.writeValue(m[k], depth+1)
	}
	jw.writeByte('\n')
	jw.writeIndent(depth)
	jw.writeByte('}')
	jw.keysBuf = jw.keysBuf[:base]
}

func (jw *jsonWriter) writeSlice(s []any, depth int) {
	if jw.err != nil {
		return
	}
	if depth > maxJSONDepth {
		jw.err = fmt.Errorf("JSON nesting exceeds maximum depth %d", maxJSONDepth)
		return
	}
	if len(s) == 0 {
		jw.writeString("[]")
		return
	}
	jw.writeString("[\n")
	for i, elem := range s {
		if jw.err != nil {
			break
		}
		if i > 0 {
			jw.writeString(",\n")
		}
		jw.writeIndent(depth + 1)
		jw.writeValue(elem, depth+1)
	}
	jw.writeByte('\n')
	jw.writeIndent(depth)
	jw.writeByte(']')
}

func (jw *jsonWriter) writeValue(v any, depth int) {
	if jw.err != nil {
		return
	}
	if depth > maxJSONDepth {
		jw.err = fmt.Errorf("JSON nesting exceeds maximum depth %d", maxJSONDepth)
		return
	}
	switch t := v.(type) {
	case string:
		jw.writeQuotedString(t)
	case json.Number:
		jw.writeString(string(t))
	case map[string]any:
		jw.writeMap(t, depth)
	case []any:
		jw.writeSlice(t, depth)
	case bool:
		if t {
			jw.writeString("true")
		} else {
			jw.writeString("false")
		}
	case int:
		jw.writeBytes(strconv.AppendInt(jw.numBuf[:0], int64(t), 10))
	case int64:
		jw.writeBytes(strconv.AppendInt(jw.numBuf[:0], t, 10))
	case float64:
		if math.IsNaN(t) || math.IsInf(t, 0) {
			jw.writeString("null")
		} else {
			jw.writeBytes(strconv.AppendFloat(jw.numBuf[:0], t, 'g', -1, 64))
		}
	case nil:
		jw.writeString("null")
	default:
		data, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			jw.err = err
			return
		}
		jw.writeBytes(data)
	}
}
