package omp

import (
	"net/http"
	"strings"

	"github.com/charmbracelet/log"
	"github.com/gin-gonic/gin"
)

type writeMode uint8

const (
	modePending writeMode = iota
	modeStream
	modeBuffered
)

// writer sits between the relay and the client. The mode is fixed at the first
// commit from Content-Type: event-stream frames stream through the rewriter
// (headers and Flush forwarded at once, Content-Length dropped); anything else
// is buffered and renamed in finish, after c.Next().
type writer struct {
	gin.ResponseWriter
	mode writeMode
	buf  []byte
	sse  *sseRewriter
}

var _ gin.ResponseWriter = (*writer)(nil)

func (w *writer) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *writer) decide() {
	if w.mode != modePending {
		return
	}
	if strings.Contains(w.Header().Get("Content-Type"), "event-stream") {
		w.mode = modeStream
		w.Header().Del("Content-Length")
		w.sse = newSSERewriter(w.ResponseWriter)
		w.ResponseWriter.WriteHeaderNow()
		return
	}
	w.mode = modeBuffered
}

// WriteHeader records the status until the first commit, as gin does.
func (w *writer) WriteHeader(code int) {
	if w.mode == modePending {
		w.ResponseWriter.WriteHeader(code)
	}
}

func (w *writer) WriteHeaderNow() { w.decide() }

func (w *writer) Write(p []byte) (int, error) {
	w.decide()
	if w.mode == modeStream {
		if err := w.sse.feed(p); err != nil {
			return 0, err
		}
		return len(p), nil
	}
	w.buf = append(w.buf, p...)
	return len(p), nil
}

func (w *writer) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

func (w *writer) Flush() {
	w.decide()
	if w.mode == modeStream {
		w.ResponseWriter.Flush()
	}
}

func (w *writer) Written() bool { return w.mode == modeBuffered || w.ResponseWriter.Written() }

func (w *writer) Size() int {
	if w.mode == modeBuffered {
		return len(w.buf)
	}
	return w.ResponseWriter.Size()
}

func (w *writer) finish() {
	switch w.mode {
	case modeStream:
		if err := w.sse.finish(); err != nil {
			log.Warnf("omp: stream tail not delivered: %v", err)
		}
		w.ResponseWriter.Flush()
	case modeBuffered:
		out, changed := rewriteJSON(w.buf)
		if changed {
			w.Header().Del("Content-Length")
		}
		w.ResponseWriter.WriteHeaderNow()
		if len(out) > 0 {
			if _, err := w.ResponseWriter.Write(out); err != nil {
				log.Warnf("omp: reply not delivered: %v", err)
			}
		}
	}
}
