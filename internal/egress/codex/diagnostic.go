package codex

import "unicode/utf8"

// backslashReplace keeps valid UTF-8 and writes each invalid byte as \xNN,
// like Python's backslashreplace error handler.
func backslashReplace(data []byte) string {
	const digits = "0123456789abcdef"
	out := make([]byte, 0, len(data))
	for len(data) > 0 {
		r, size := utf8.DecodeRune(data)
		if r == utf8.RuneError && size == 1 {
			out = append(out, '\\', 'x', digits[data[0]>>4], digits[data[0]&0xf])
		} else {
			out = append(out, data[:size]...)
		}
		data = data[size:]
	}
	return string(out)
}
