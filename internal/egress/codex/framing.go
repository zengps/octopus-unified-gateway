package codex

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
)

// maxHeadBytes matches the 64 KiB StreamReader limit the Python bridge read
// the response head with; the same budget bounds a chunked trailer section.
const maxHeadBytes = 64 << 10

// framingError is an upstream body or head that does not match its own
// framing; capError is a body over max-response-bytes. Both end an exchange
// as an error, never as a clean end of body.
type framingError struct{ msg string }

func (e *framingError) Error() string { return e.msg }

type capError struct{ msg string }

func (e *capError) Error() string { return e.msg }

func framingf(format string, args ...any) error { return &framingError{fmt.Sprintf(format, args...)} }

// errIncompleteHead carries the byte count received before the helper's
// stdout ended, for the Python "(%d bytes; exit %s)" diagnostic.
type errIncompleteHead struct{ received int }

func (e *errIncompleteHead) Error() string {
	return fmt.Sprintf("transport ended before complete HTTP response headers (%d bytes)", e.received)
}

type responseHead struct {
	proto       string
	major       int
	minor       int
	code        int
	status      string
	header      http.Header
	chunked     bool
	length      int64 // -1: no Content-Length
	contentType string
	retryAfter  string
}

// readHead reads up to and including the first CRLFCRLF, like asyncio's
// readuntil(b"\r\n\r\n") under its 64 KiB limit.
func readHead(r *bufio.Reader) ([]byte, error) {
	var head []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(head)+len(part) > maxHeadBytes {
			return nil, framingf("upstream response head exceeds %d bytes", maxHeadBytes)
		}
		head = append(head, part...)
		if bytes.HasSuffix(head, []byte("\r\n\r\n")) {
			return head, nil
		}
		if err == bufio.ErrBufferFull || err == nil {
			continue
		}
		return nil, &errIncompleteHead{received: len(head)}
	}
}

// parseHead is hand-written on purpose: net/http folds identical duplicate
// Content-Length values into one, which hides ambiguous upstream framing.
func parseHead(head []byte) (responseHead, error) {
	h := responseHead{header: make(http.Header), length: -1}
	if len(head) < 4 || !bytes.HasSuffix(head, []byte("\r\n\r\n")) {
		return h, framingf("incomplete upstream response head")
	}
	lines := strings.Split(string(head[:len(head)-4]), "\r\n")
	parts := strings.SplitN(lines[0], " ", 3)
	if len(parts) < 2 {
		return h, framingf("malformed upstream status line %q", lines[0])
	}
	var ok bool
	if h.major, h.minor, ok = http.ParseHTTPVersion(parts[0]); !ok || h.major != 1 {
		return h, framingf("unsupported upstream protocol %q", parts[0])
	}
	h.proto = parts[0]
	code, err := strconv.Atoi(parts[1])
	if err != nil || len(parts[1]) != 3 || code < 200 || code > 599 {
		return h, framingf("unsupported upstream status %q", parts[1])
	}
	h.code = code
	h.status = parts[1] + " " + http.StatusText(code)
	if len(parts) == 3 {
		h.status = parts[1] + " " + parts[2]
	}
	err = parseFields(&h, lines[1:])
	return h, err
}

var hopByHop = map[string]bool{
	"connection": true, "keep-alive": true, "proxy-authenticate": true,
	"proxy-authorization": true, "te": true, "trailer": true,
	"transfer-encoding": true, "upgrade": true,
}

func parseFields(h *responseHead, lines []string) error {
	drop := make(map[string]bool, len(hopByHop))
	for name := range hopByHop {
		drop[name] = true
	}
	var codings, lengths []string
	for _, line := range lines {
		colon := strings.IndexByte(line, ':')
		if colon <= 0 || !validFieldName(line[:colon]) {
			continue
		}
		name, value := line[:colon], strings.TrimSpace(line[colon+1:])
		lower := strings.ToLower(name)
		switch lower {
		case "retry-after":
			h.retryAfter = value
		case "content-type":
			h.contentType = value
		case "connection":
			for _, token := range strings.Split(value, ",") {
				if token = strings.ToLower(strings.TrimSpace(token)); token != "" {
					drop[token] = true
				}
			}
		case "transfer-encoding":
			for _, token := range strings.Split(value, ",") {
				codings = append(codings, strings.ToLower(strings.TrimSpace(token)))
			}
		case "content-length":
			lengths = append(lengths, value)
		}
		h.header.Add(name, value)
	}
	if len(codings) != 0 {
		if len(codings) != 1 || codings[0] != "chunked" {
			return framingf("unsupported transfer-coding %s: cannot decode upstream body", strings.Join(codings, ", "))
		}
		h.chunked = true
	}
	if len(lengths) > 1 {
		return framingf("duplicate Content-Length")
	}
	if len(lengths) == 1 {
		length, err := strconv.ParseInt(lengths[0], 10, 64)
		if err != nil {
			return framingf("invalid Content-Length")
		}
		if length < 0 {
			return framingf("negative Content-Length")
		}
		h.length = length
	}
	for name := range h.header {
		lower := strings.ToLower(name)
		if drop[lower] || lower == "content-length" {
			delete(h.header, name)
		}
	}
	return nil
}

func validFieldName(name string) bool {
	for index := range len(name) {
		c := name[index]
		if c <= ' ' || c >= 0x7f || strings.IndexByte("()<>@,;:\\\"/[]?={}", c) >= 0 {
			return false
		}
	}
	return name != ""
}

type framedReader struct {
	r                                         *bufio.Reader
	chunked                                   bool
	length, limit, sent, chunkLeft, chunkSize int64
	complete                                  bool
	err                                       error
}

func newFramedReader(r *bufio.Reader, h responseHead, limit int64) *framedReader {
	return &framedReader{r: r, chunked: h.chunked, length: h.length, limit: limit}
}

func (b *framedReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	if b.err != nil {
		return 0, b.err
	}
	if b.complete {
		return 0, io.EOF
	}
	n, err := b.read(p)
	b.sent += int64(n)
	if err != nil {
		if err == io.EOF {
			b.complete = true
		} else {
			b.err = err
		}
	}
	return n, err
}

func (b *framedReader) read(p []byte) (int, error) {
	if b.chunked {
		return b.readChunk(p)
	}
	if b.length >= 0 {
		if b.length > b.limit {
			return 0, &capError{fmt.Sprintf("upstream body exceeds max-response-bytes %d", b.limit)}
		}
		remaining := b.length - b.sent
		if remaining == 0 {
			return 0, io.EOF
		}
		if int64(len(p)) > remaining {
			p = p[:int(remaining)]
		}
		n, err := b.r.Read(p)
		if err == io.EOF && int64(n) < remaining {
			err = framingf("upstream closed after %d of %d declared body bytes", b.sent+int64(n), b.length)
		}
		return n, err
	}
	remaining := b.limit - b.sent
	if remaining == 0 {
		_, err := b.r.ReadByte()
		if err == io.EOF {
			return 0, io.EOF
		}
		if err != nil {
			return 0, err
		}
		return 0, &capError{fmt.Sprintf("upstream body exceeds max-response-bytes %d", b.limit)}
	}
	if int64(len(p)) > remaining {
		p = p[:int(remaining)]
	}
	return b.r.Read(p)
}

func (b *framedReader) readChunk(p []byte) (int, error) {
	if b.chunkLeft == 0 {
		line, err := readCRLF(b.r, 1026)
		if err != nil {
			return 0, framingf("chunked body ended before the terminal 0 chunk: %v", err)
		}
		text, _, _ := strings.Cut(line, ";")
		if text == "" || strings.IndexFunc(text, func(c rune) bool { return !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') }) >= 0 {
			return 0, framingf("malformed chunk size %q", line)
		}
		size, err := strconv.ParseUint(text, 16, 64)
		if err != nil || size > uint64(b.limit-b.sent) {
			return 0, &capError{fmt.Sprintf("upstream chunk of %s bytes exceeds max-response-bytes %d", text, b.limit)}
		}
		if size == 0 {
			budget := maxHeadBytes
			for {
				trailer, err := readCRLF(b.r, budget)
				if err != nil {
					return 0, framingf("chunked body ended before trailer terminator: %v", err)
				}
				budget -= len(trailer) + 2
				if trailer == "" {
					return 0, io.EOF
				}
			}
		}
		b.chunkLeft, b.chunkSize = int64(size), int64(size)
	}
	if int64(len(p)) > b.chunkLeft {
		p = p[:int(b.chunkLeft)]
	}
	n, err := io.ReadFull(b.r, p)
	b.chunkLeft -= int64(n)
	if err != nil {
		return n, framingf("chunked body ended inside a %d-byte chunk: %v", b.chunkSize, err)
	}
	if b.chunkLeft == 0 {
		var suffix [2]byte
		if _, err := io.ReadFull(b.r, suffix[:]); err != nil {
			return n, framingf("chunked body ended inside a %d-byte chunk", b.chunkSize)
		}
		if suffix != [2]byte{'\r', '\n'} {
			return n, framingf("chunk data is not followed by CRLF")
		}
	}
	return n, nil
}

func readCRLF(r *bufio.Reader, limit int) (string, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(part) > limit-len(line) {
			return "", errors.New("HTTP framing line exceeds limit")
		}
		line = append(line, part...)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil {
			return "", err
		}
		if len(line) < 2 || line[len(line)-2] != '\r' {
			return "", errors.New("HTTP framing line has no CRLF")
		}
		return string(line[:len(line)-2]), nil
	}
}
