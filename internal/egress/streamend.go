package egress

import "bytes"

// streamEndPrefix bounds how much of each line StreamEnd keeps: terminal
// markers sit at the start of their line, so a large data payload costs
// nothing to watch.
const streamEndPrefix = 128

// StreamEnd watches a server-sent event stream for its protocol's terminal
// event. The relay stops reading once it has parsed that event and closes the
// body before EOF; a transport uses Seen to record such an exchange as
// complete instead of truncated.
type StreamEnd struct {
	events [][]byte // whole `event:` lines naming a terminal type
	data   [][]byte // `data:` prefixes whose first JSON key is a terminal type
	line   []byte
	seen   bool
}

// NewStreamEnd returns a watcher for the given terminal event types. It
// matches `event: <type>` lines and `data: {"type":"<type>"` lines, with or
// without the optional space after the colon.
func NewStreamEnd(types ...string) *StreamEnd {
	w := &StreamEnd{line: make([]byte, 0, streamEndPrefix)}
	for _, name := range types {
		w.events = append(w.events, []byte("event: "+name), []byte("event:"+name))
		w.data = append(w.data, []byte(`data: {"type":"`+name+`"`), []byte(`data:{"type":"`+name+`"`))
	}
	return w
}

// Feed inspects the next bytes of the stream. A nil watcher ignores input.
func (w *StreamEnd) Feed(p []byte) {
	if w == nil || w.seen {
		return
	}
	for len(p) > 0 {
		i := bytes.IndexByte(p, '\n')
		chunk := p
		if i >= 0 {
			chunk = p[:i]
		}
		if room := streamEndPrefix - len(w.line); room > 0 {
			if len(chunk) > room {
				chunk = chunk[:room]
			}
			w.line = append(w.line, chunk...)
		}
		if i < 0 {
			return
		}
		w.check()
		w.line = w.line[:0]
		if w.seen {
			return
		}
		p = p[i+1:]
	}
}

func (w *StreamEnd) check() {
	line := bytes.TrimRight(w.line, "\r")
	for _, name := range w.events {
		if bytes.Equal(line, name) {
			w.seen = true
			return
		}
	}
	for _, prefix := range w.data {
		if bytes.HasPrefix(line, prefix) {
			w.seen = true
			return
		}
	}
}

// Seen reports whether a terminal event has passed. A nil watcher reports false.
func (w *StreamEnd) Seen() bool { return w != nil && w.seen }
