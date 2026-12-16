package omp

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type kind uint8

const (
	kNull kind = iota
	kBool
	kNum
	kStr
	kArr
	kObj
)

// value is a decoded JSON value that keeps object key order the way Python's
// json module does, so a rewritten body leaves untouched keys where they were
// and a renamed key moves to the end exactly as dict pop/assign moves it.
type value struct {
	k   kind
	b   bool
	s   string // string contents, or a number literal exactly as written
	arr []*value
	obj []member
}

type member struct {
	key string
	val *value
}

func strVal(s string) *value          { return &value{k: kStr, s: s} }
func objVal(members ...member) *value { return &value{k: kObj, obj: members} }
func (v *value) has(key string) bool  { return v.index(key) >= 0 }
func (v *value) str() (string, bool) {
	if v == nil || v.k != kStr {
		return "", false
	}
	return v.s, true
}

func (v *value) index(key string) int {
	if v == nil || v.k != kObj {
		return -1
	}
	for i := range v.obj {
		if v.obj[i].key == key {
			return i
		}
	}
	return -1
}

func (v *value) get(key string) *value {
	if i := v.index(key); i >= 0 {
		return v.obj[i].val
	}
	return nil
}

// set is dict assignment: replace in place, or append a new key.
func (v *value) set(key string, val *value) {
	if i := v.index(key); i >= 0 {
		v.obj[i].val = val
		return
	}
	v.obj = append(v.obj, member{key, val})
}

func (v *value) del(key string) {
	if i := v.index(key); i >= 0 {
		v.obj = append(v.obj[:i], v.obj[i+1:]...)
	}
}

// truthy is Python truthiness of the decoded value; nil means "key absent".
func truthy(v *value) bool {
	if v == nil {
		return false
	}
	switch v.k {
	case kBool:
		return v.b
	case kNum:
		return !isZeroNumber(v.s)
	case kStr:
		return v.s != ""
	case kArr:
		return len(v.arr) > 0
	case kObj:
		return len(v.obj) > 0
	}
	return false
}

func isZeroNumber(lit string) bool {
	switch lit {
	case "NaN", "Infinity", "-Infinity":
		return false
	}
	for _, c := range strings.TrimPrefix(lit, "-") {
		if c == 'e' || c == 'E' {
			break
		}
		if c >= '1' && c <= '9' {
			return false
		}
	}
	return true
}

var errSyntax = errors.New("invalid JSON")

const maxDepth = 10000

type parser struct {
	b     []byte
	i     int
	depth int
}

// parseJSON follows json.loads: UTF-8 only, NaN/Infinity accepted, Python's
// number grammar, raw control characters rejected, a duplicate key keeps the
// last value at the first key's position. allowBOM is json.loads on bytes,
// which strips a UTF-8 BOM; json.loads on str rejects it.
func parseJSON(b []byte, allowBOM bool) (*value, error) {
	if allowBOM && len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF {
		b = b[3:]
	}
	if !utf8.Valid(b) {
		return nil, errSyntax
	}
	p := &parser{b: b}
	p.ws()
	v, err := p.value()
	if err != nil {
		return nil, err
	}
	p.ws()
	if p.i != len(p.b) {
		return nil, errSyntax
	}
	return v, nil
}

func (p *parser) peek() byte {
	if p.i < len(p.b) {
		return p.b[p.i]
	}
	return 0
}

func (p *parser) ws() {
	for p.i < len(p.b) {
		switch p.b[p.i] {
		case ' ', '\t', '\n', '\r':
			p.i++
		default:
			return
		}
	}
}

func (p *parser) lit(s string) bool {
	if len(p.b)-p.i >= len(s) && string(p.b[p.i:p.i+len(s)]) == s {
		p.i += len(s)
		return true
	}
	return false
}

func (p *parser) value() (*value, error) {
	switch c := p.peek(); {
	case c == '{':
		return p.object()
	case c == '[':
		return p.array()
	case c == '"':
		s, err := p.str()
		if err != nil {
			return nil, err
		}
		return strVal(s), nil
	case p.lit("null"):
		return &value{k: kNull}, nil
	case p.lit("true"):
		return &value{k: kBool, b: true}, nil
	case p.lit("false"):
		return &value{k: kBool}, nil
	case p.lit("NaN"):
		return &value{k: kNum, s: "NaN"}, nil
	case p.lit("Infinity"):
		return &value{k: kNum, s: "Infinity"}, nil
	case p.lit("-Infinity"):
		return &value{k: kNum, s: "-Infinity"}, nil
	}
	return p.number()
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func (p *parser) number() (*value, error) {
	start := p.i
	if p.peek() == '-' {
		p.i++
	}
	switch c := p.peek(); {
	case c == '0':
		p.i++
	case c >= '1' && c <= '9':
		for isDigit(p.peek()) {
			p.i++
		}
	default:
		return nil, errSyntax
	}
	if p.peek() == '.' && p.i+1 < len(p.b) && isDigit(p.b[p.i+1]) {
		p.i++
		for isDigit(p.peek()) {
			p.i++
		}
	}
	if c := p.peek(); c == 'e' || c == 'E' {
		j := p.i + 1
		if j < len(p.b) && (p.b[j] == '+' || p.b[j] == '-') {
			j++
		}
		if j < len(p.b) && isDigit(p.b[j]) {
			p.i = j
			for isDigit(p.peek()) {
				p.i++
			}
		}
	}
	return &value{k: kNum, s: string(p.b[start:p.i])}, nil
}

func (p *parser) hex4() (rune, bool) {
	if p.i+4 > len(p.b) {
		return 0, false
	}
	n, err := strconv.ParseUint(string(p.b[p.i:p.i+4]), 16, 32)
	if err != nil {
		return 0, false
	}
	p.i += 4
	return rune(n), true
}

func (p *parser) str() (string, error) {
	p.i++ // opening quote
	start := p.i
	for p.i < len(p.b) {
		c := p.b[p.i]
		if c == '"' {
			s := string(p.b[start:p.i])
			p.i++
			return s, nil
		}
		if c == '\\' {
			break
		}
		if c < 0x20 {
			return "", errSyntax
		}
		p.i++
	}
	var sb strings.Builder
	sb.Write(p.b[start:p.i])
	for p.i < len(p.b) {
		c := p.b[p.i]
		switch {
		case c == '"':
			p.i++
			return sb.String(), nil
		case c < 0x20:
			return "", errSyntax
		case c != '\\':
			sb.WriteByte(c)
			p.i++
			continue
		}
		p.i++
		if p.i >= len(p.b) {
			return "", errSyntax
		}
		e := p.b[p.i]
		p.i++
		switch e {
		case '"', '\\', '/':
			sb.WriteByte(e)
		case 'b':
			sb.WriteByte('\b')
		case 'f':
			sb.WriteByte('\f')
		case 'n':
			sb.WriteByte('\n')
		case 'r':
			sb.WriteByte('\r')
		case 't':
			sb.WriteByte('\t')
		case 'u':
			r, ok := p.hex4()
			if !ok {
				return "", errSyntax
			}
			if utf16.IsSurrogate(r) {
				// A lone surrogate cannot be UTF-8 encoded; Python would fail
				// on the way out. It becomes U+FFFD, as encoding/json does.
				low := rune(-1)
				if r < 0xDC00 && p.i+1 < len(p.b) && p.b[p.i] == '\\' && p.b[p.i+1] == 'u' {
					save := p.i
					p.i += 2
					if r2, ok := p.hex4(); ok && r2 >= 0xDC00 && r2 <= 0xDFFF {
						low = r2
					} else {
						p.i = save
					}
				}
				if low >= 0 {
					r = utf16.DecodeRune(r, low)
				} else {
					r = utf8.RuneError
				}
			}
			sb.WriteRune(r)
		default:
			return "", errSyntax
		}
	}
	return "", errSyntax
}

func (p *parser) object() (*value, error) {
	if p.depth++; p.depth > maxDepth {
		return nil, errSyntax
	}
	defer func() { p.depth-- }()
	p.i++
	v := &value{k: kObj}
	p.ws()
	if p.peek() == '}' {
		p.i++
		return v, nil
	}
	for {
		if p.peek() != '"' {
			return nil, errSyntax
		}
		key, err := p.str()
		if err != nil {
			return nil, err
		}
		p.ws()
		if p.peek() != ':' {
			return nil, errSyntax
		}
		p.i++
		p.ws()
		val, err := p.value()
		if err != nil {
			return nil, err
		}
		v.set(key, val)
		p.ws()
		switch p.peek() {
		case ',':
			p.i++
			p.ws()
		case '}':
			p.i++
			return v, nil
		default:
			return nil, errSyntax
		}
	}
}

func (p *parser) array() (*value, error) {
	if p.depth++; p.depth > maxDepth {
		return nil, errSyntax
	}
	defer func() { p.depth-- }()
	p.i++
	v := &value{k: kArr}
	p.ws()
	if p.peek() == ']' {
		p.i++
		return v, nil
	}
	for {
		e, err := p.value()
		if err != nil {
			return nil, err
		}
		v.arr = append(v.arr, e)
		p.ws()
		switch p.peek() {
		case ',':
			p.i++
			p.ws()
		case ']':
			p.i++
			return v, nil
		default:
			return nil, errSyntax
		}
	}
}

// encodeJSON is json.dumps(ensure_ascii=False) with Python's default ", " and
// ": " separators: the bridges sent bodies, replies and SSE frames that way,
// and the whitespace survives inside strings such as partial_json.
func encodeJSON(v *value) []byte { return appendJSON(nil, v, false, true) }

// appendValue is the compact separators=(',', ':') form, used for
// metadata.user_id and rejection bodies.
func appendValue(b []byte, v *value, ascii bool) []byte { return appendJSON(b, v, ascii, false) }

func appendJSON(b []byte, v *value, ascii, spaced bool) []byte {
	switch v.k {
	case kNull:
		return append(b, "null"...)
	case kBool:
		if v.b {
			return append(b, "true"...)
		}
		return append(b, "false"...)
	case kNum:
		return append(b, v.s...)
	case kStr:
		return appendString(b, v.s, ascii)
	case kArr:
		b = append(b, '[')
		for i, e := range v.arr {
			if i > 0 {
				b = appendSeparator(b, ',', spaced)
			}
			b = appendJSON(b, e, ascii, spaced)
		}
		return append(b, ']')
	}
	b = append(b, '{')
	for i, m := range v.obj {
		if i > 0 {
			b = appendSeparator(b, ',', spaced)
		}
		b = appendString(b, m.key, ascii)
		b = appendSeparator(b, ':', spaced)
		b = appendJSON(b, m.val, ascii, spaced)
	}
	return append(b, '}')
}

func appendSeparator(b []byte, separator byte, spaced bool) []byte {
	if spaced {
		return append(b, separator, ' ')
	}
	return append(b, separator)
}

const hexDigits = "0123456789abcdef"

func appendU(b []byte, r rune) []byte {
	return append(b, '\\', 'u', hexDigits[r>>12&0xF], hexDigits[r>>8&0xF], hexDigits[r>>4&0xF], hexDigits[r&0xF])
}

// appendString escapes as Python's encoder: ascii=false is ensure_ascii=False
// (only quote, backslash and C0 controls), ascii=true escapes everything
// outside space..~ with lowercase \u, astral runes as surrogate pairs.
func appendString(b []byte, s string, ascii bool) []byte {
	b = append(b, '"')
	for _, r := range s {
		switch {
		case r == '"':
			b = append(b, '\\', '"')
		case r == '\\':
			b = append(b, '\\', '\\')
		case r == '\n':
			b = append(b, '\\', 'n')
		case r == '\r':
			b = append(b, '\\', 'r')
		case r == '\t':
			b = append(b, '\\', 't')
		case r == '\b':
			b = append(b, '\\', 'b')
		case r == '\f':
			b = append(b, '\\', 'f')
		case r < 0x20 || (ascii && r > 0x7e):
			if r > 0xFFFF {
				r1, r2 := utf16.EncodeRune(r)
				b = appendU(appendU(b, r1), r2)
			} else {
				b = appendU(b, r)
			}
		default:
			b = utf8.AppendRune(b, r)
		}
	}
	return append(b, '"')
}
