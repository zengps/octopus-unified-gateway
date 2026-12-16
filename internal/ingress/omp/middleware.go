// Package omp implements client compatibility for API keys with client_profile
// "omp": tool spelling, filler tools, metadata identity and anthropic-beta at
// ingress. Portable-history filtering is a separate per-channel relay decision;
// ingress only decodes the request so channel selection can read its model.
package omp

import (
	"bytes"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/log"
	"github.com/gin-gonic/gin"
)

// Options are read per request, so setting changes apply without a restart.
type Options struct {
	// Salt is the device salt from LoadSalt.
	Salt []byte
	// AnyKeys returns the distinct enabled non-empty keys of enabled channels
	// whose base_url contains "anyrouter" (case-insensitive).
	AnyKeys func() []string
}

const (
	routeMessages  = "/v1/messages"
	routeResponses = "/v1/responses"
)

// Middleware panics on incomplete Options: that is a wiring error, and a
// request-time fallback would silently change every device_id.
func Middleware(o Options) gin.HandlerFunc {
	if o.AnyKeys == nil {
		panic("omp: Options.AnyKeys is required")
	}
	if utf8.RuneCount(o.Salt) != saltChars {
		panic("omp: Options.Salt must be the 64-character salt LoadSalt returns")
	}
	salt := bytes.Clone(o.Salt)
	return func(c *gin.Context) {
		if c.GetString("client_profile") != "omp" || c.Request.Method != http.MethodPost {
			c.Next()
			return
		}
		switch strings.TrimRight(c.Request.URL.Path, "/") {
		case routeMessages:
			if !prepareMessages(c, o, salt) {
				return
			}
			w := &writer{ResponseWriter: c.Writer}
			c.Writer = w
			defer func() { c.Writer = w.ResponseWriter }()
			c.Next()
			w.finish() // skipped on panic: Recovery owns that response
		case routeResponses:
			if prepareResponses(c) {
				c.Next()
			}
		default:
			c.Next()
		}
	}
}

func prepareMessages(c *gin.Context, o Options, salt []byte) bool {
	req := c.Request
	raw, ok := readBody(req)
	if !ok {
		return true
	}
	decoded, ferr := decodeBody(raw, req.Header.Get("Content-Encoding"))
	if ferr != nil {
		reject(c, ferr)
		return false
	}
	compressed := req.Header.Get("Content-Encoding") != ""
	body, err := parseJSON(decoded, false)
	if err == nil && body.k == kObj {
		renamed := renameOut(body)
		filled := addFiller(body)
		device, scope := fixMetadata(body, salt, o.AnyKeys())
		decoded = encodeJSON(body)
		log.Debugf("omp: %s tools renamed=%d metadata=fixed dev=%s scope=%s filler=%t", req.URL.Path, renamed, device[:8], scope, filled)
	} else {
		log.Warnf("omp: %s body is not a JSON object; forwarded without rewriting", req.URL.Path)
	}
	if compressed {
		req.Header.Del("Content-Encoding")
	}
	mergeBeta(req.Header)
	setBody(req, decoded)
	return true
}

func prepareResponses(c *gin.Context) bool {
	req := c.Request
	raw, ok := readBody(req)
	if !ok {
		return true
	}
	decoded, ferr := decodeBody(raw, req.Header.Get("Content-Encoding"))
	if ferr != nil {
		reject(c, ferr)
		return false
	}
	if req.Header.Get("Content-Encoding") != "" {
		req.Header.Del("Content-Encoding")
	}
	setBody(req, decoded)
	return true
}

type errReader struct{ err error }

func (e errReader) Read([]byte) (int, error) { return 0, e.err }

// readBody returns false after a failed read, leaving the relay to reject the
// same failure in the client's protocol.
func readBody(req *http.Request) ([]byte, bool) {
	if req.Body == nil || req.Body == http.NoBody {
		return nil, true
	}
	raw, err := io.ReadAll(io.LimitReader(req.Body, maxBody+1))
	_ = req.Body.Close()
	if err != nil {
		req.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), errReader{err}))
		return nil, false
	}
	return raw, true
}

func setBody(req *http.Request, raw []byte) {
	req.Body = io.NopCloser(bytes.NewReader(raw))
	req.ContentLength = int64(len(raw))
	req.TransferEncoding = nil
	req.Header.Set("Content-Length", strconv.Itoa(len(raw)))
}

func reject(c *gin.Context, e *HistoryError) {
	log.Warnf("omp: %s request rejected -> HTTP %d (%s)", c.Request.URL.Path, e.status, e.code)
	payload := appendValue(nil, objVal(member{"type", strVal("error")}, member{"error", objVal(
		member{"type", strVal("history_compatibility_error")},
		member{"code", strVal(e.code)},
		member{"message", strVal(e.message)},
	)}), true)
	c.Header("Content-Type", "application/json")
	c.Header("Content-Length", strconv.Itoa(len(payload)))
	c.Writer.WriteHeader(e.status)
	if _, err := c.Writer.Write(payload); err != nil {
		log.Warnf("omp: rejection not delivered: %v", err)
	}
	c.Abort()
}
