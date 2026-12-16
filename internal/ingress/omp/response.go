package omp

import (
	"bytes"
	"io"
	"strconv"
	"strings"

	"github.com/charmbracelet/log"
)

func normalizeArgs(tool string, args *value) int {
	if args == nil || args.k != kObj {
		return 0
	}
	moved := 0
	for _, pair := range argRename[tool] {
		// omp's own spelling wins; dropping it would lose the real value.
		if i := args.index(pair[0]); i >= 0 && !args.has(pair[1]) {
			v := args.obj[i].val
			args.del(pair[0])
			args.set(pair[1], v)
			moved++
		}
	}
	return moved
}

// renameBack restores omp's tool names on every tool_use object and normalizes
// their input; it reports whether anything changed.
func renameBack(v *value) bool {
	if v == nil {
		return false
	}
	changed := false
	switch v.k {
	case kObj:
		if t, _ := v.get("type").str(); t == "tool_use" {
			if n := v.get("name"); n != nil && n.k == kStr {
				if name, ok := toOMP[n.s]; ok {
					n.s = name
					changed = true
					if moved := normalizeArgs(name, v.get("input")); moved > 0 {
						log.Debugf("omp: normalized %d arg name(s) on %s", moved, name)
					}
				}
			}
		}
		for _, m := range v.obj {
			if renameBack(m.val) {
				changed = true
			}
		}
	case kArr:
		for _, e := range v.arr {
			if renameBack(e) {
				changed = true
			}
		}
	}
	return changed
}

// rewriteJSON renames a complete JSON reply; anything unparsable passes as-is.
func rewriteJSON(body []byte) ([]byte, bool) {
	tree, err := parseJSON(body, false)
	if err != nil || !renameBack(tree) {
		return body, false
	}
	return encodeJSON(tree), true
}

var (
	dataPrefix  = []byte("data:")
	eventPrefix = []byte("event:")
)

func pyStripBytes(b []byte) []byte { return bytes.Trim(b, " \t\n\r\v\f") }

type heldArgs struct {
	name  string
	index *value
	parts []string
}

// sseRewriter is the bridges' pump_sse over the relay's writes: frames are
// buffered so half a frame is never rewritten, read/write argument fragments
// are held until content_block_stop and re-sent as one normalized delta, and
// every other frame goes out as soon as it is complete.
type sseRewriter struct {
	out     io.Writer
	pending []byte
	frame   []byte
	ends    []int
	views   [][]byte
	hasData bool
	held    map[string]*heldArgs
	order   []string
	sawStop bool
	emitBuf []byte
}

func newSSERewriter(out io.Writer) *sseRewriter {
	return &sseRewriter{out: out, held: map[string]*heldArgs{}}
}

func (s *sseRewriter) feed(p []byte) error {
	s.pending = append(s.pending, p...)
	start := 0
	for {
		i := bytes.IndexByte(s.pending[start:], '\n')
		if i < 0 {
			break
		}
		line := bytes.TrimRight(s.pending[start:start+i], "\r")
		start += i + 1
		if err := s.line(line); err != nil {
			s.pending = append(s.pending[:0], s.pending[start:]...)
			return err
		}
	}
	s.pending = append(s.pending[:0], s.pending[start:]...)
	return nil
}

func (s *sseRewriter) line(line []byte) error {
	if len(pyStripBytes(line)) == 0 {
		if len(s.ends) > 0 {
			return s.flushFrame()
		}
		return nil
	}
	// Insurance against a stream that omits the blank separator.
	if bytes.HasPrefix(line, eventPrefix) && s.hasData {
		if err := s.flushFrame(); err != nil {
			return err
		}
	}
	s.appendLine(line)
	return nil
}

func (s *sseRewriter) appendLine(line []byte) {
	s.frame = append(s.frame, line...)
	s.ends = append(s.ends, len(s.frame))
	if bytes.HasPrefix(line, dataPrefix) {
		s.hasData = true
	}
}

func (s *sseRewriter) flushFrame() error {
	s.views = s.views[:0]
	start := 0
	for _, end := range s.ends {
		s.views = append(s.views, s.frame[start:end])
		start = end
	}
	err := s.emit(s.fix(s.views))
	s.frame, s.ends, s.hasData = s.frame[:0], s.ends[:0], false
	return err
}

func (s *sseRewriter) emit(frames [][][]byte) error {
	if len(frames) == 0 {
		return nil
	}
	b := s.emitBuf[:0]
	for _, f := range frames {
		for _, l := range f {
			b = append(append(b, l...), '\n')
		}
		b = append(b, '\n')
	}
	s.emitBuf = b
	_, err := s.out.Write(b)
	return err
}

// fix is one frame in, the frames to send out: usually one, never reordered.
func (s *sseRewriter) fix(lines [][]byte) [][][]byte {
	dataAt := -1
	for i, l := range lines {
		if bytes.HasPrefix(l, dataPrefix) {
			if dataAt >= 0 {
				return [][][]byte{lines}
			}
			dataAt = i
		}
	}
	if dataAt < 0 {
		return [][][]byte{lines}
	}
	payload := pyStripBytes(lines[dataAt][len(dataPrefix):])
	if len(payload) == 0 || string(payload) == "[DONE]" {
		return [][][]byte{lines}
	}
	obj, err := parseJSON(payload, false)
	if err != nil || obj.k != kObj {
		return [][][]byte{lines}
	}
	typ, _ := obj.get("type").str()
	switch typ {
	case "message_stop":
		s.sawStop = true
	case "error":
		e := obj.get("error")
		et, _ := e.get("type").str()
		msg := "None"
		if m := e.get("message"); m != nil {
			if m.k == kStr {
				msg = m.s
			} else {
				msg = string(encodeJSON(m))
			}
		}
		if r := []rune(msg); len(r) > 120 {
			msg = string(r[:120])
		}
		log.Warnf("omp: upstream error frame: type=%s message=%s", et, msg)
	}
	changed := renameBack(obj)
	extra, drop := s.hold(obj, typ)
	if drop {
		return extra
	}
	cur := lines
	if changed {
		cur = make([][]byte, 0, len(lines))
		for i, l := range lines {
			if i != dataAt {
				cur = append(cur, l)
			}
		}
		cur = append(cur, append([]byte("data: "), encodeJSON(obj)...))
	}
	return append(extra, cur)
}

// indexKey is the dict key Python would use for the block index: numbers by
// value (0 == 0.0 == False), strings and None distinct; unhashable is not held.
func indexKey(v *value) (string, bool) {
	if v == nil {
		return "n", true
	}
	switch v.k {
	case kNull:
		return "n", true
	case kBool:
		if v.b {
			return "f1", true
		}
		return "f0", true
	case kNum:
		f, err := strconv.ParseFloat(v.s, 64)
		if err != nil {
			return "x" + v.s, true
		}
		return "f" + strconv.FormatFloat(f, 'g', -1, 64), true
	case kStr:
		return "s" + v.s, true
	}
	return "", false
}

func (s *sseRewriter) hold(obj *value, typ string) ([][][]byte, bool) {
	idx := obj.get("index")
	key, ok := indexKey(idx)
	if !ok {
		return nil, false
	}
	switch typ {
	case "content_block_start":
		var extra [][][]byte
		if s.held[key] != nil {
			extra = s.release(key, "a new block started at the same index")
		}
		blk := obj.get("content_block")
		if t, _ := blk.get("type").str(); t == "tool_use" {
			if name, _ := blk.get("name").str(); argRename[name] != nil {
				s.held[key] = &heldArgs{name: name, index: idx}
				s.order = append(s.order, key)
			}
		}
		return extra, false
	case "content_block_delta":
		h := s.held[key]
		if h == nil {
			return nil, false
		}
		delta := obj.get("delta")
		if t, _ := delta.get("type").str(); t != "input_json_delta" {
			return nil, false
		}
		pj := delta.get("partial_json")
		if pj != nil && pj.k == kStr {
			h.parts = append(h.parts, pj.s)
			return nil, true
		}
		if !truthy(pj) {
			return nil, true
		}
		return s.release(key, "a non-string partial_json arrived"), false
	case "content_block_stop":
		h := s.held[key]
		if h == nil {
			return nil, false
		}
		s.forget(key)
		raw := strings.Join(h.parts, "")
		if raw == "" {
			// No arguments: inventing some would hide the model's mistake.
			return nil, false
		}
		out := raw
		if args, err := parseJSON([]byte(raw), false); err != nil {
			log.Warnf("omp: held args for %s did not parse; forwarded as-is", h.name)
		} else {
			// The bridges re-encoded every parsed argument object, renamed or not.
			if moved := normalizeArgs(h.name, args); moved > 0 {
				log.Debugf("omp: %s: renamed %d arg(s) to omp spelling", h.name, moved)
			}
			out = string(encodeJSON(args))
		}
		return [][][]byte{deltaFrame(h.index, out)}, false
	}
	return nil, false
}

func (s *sseRewriter) forget(key string) {
	delete(s.held, key)
	for i, k := range s.order {
		if k == key {
			s.order = append(s.order[:i], s.order[i+1:]...)
			break
		}
	}
}

// release sends what was held for key unmodified, so a malformed stream never
// silently loses argument text.
func (s *sseRewriter) release(key, why string) [][][]byte {
	h := s.held[key]
	s.forget(key)
	log.Warnf("omp: released held args for %s unmodified: %s", h.name, why)
	if raw := strings.Join(h.parts, ""); raw != "" {
		return [][][]byte{deltaFrame(h.index, raw)}
	}
	return nil
}

func deltaFrame(index *value, partial string) [][]byte {
	if index == nil {
		index = &value{k: kNull}
	}
	frame := objVal(member{"type", strVal("content_block_delta")}, member{"index", index},
		member{"delta", objVal(member{"type", strVal("input_json_delta")}, member{"partial_json", strVal(partial)})})
	return [][]byte{[]byte("event: content_block_delta"), append([]byte("data: "), encodeJSON(frame)...)}
}

func (s *sseRewriter) finish() error {
	if len(pyStripBytes(s.pending)) > 0 {
		s.appendLine(bytes.TrimRight(s.pending, "\r"))
	}
	s.pending = s.pending[:0]
	if len(s.ends) > 0 {
		if err := s.flushFrame(); err != nil {
			return err
		}
	}
	var extra [][][]byte
	for len(s.order) > 0 {
		extra = append(extra, s.release(s.order[0], "the stream ended inside the block")...)
	}
	if err := s.emit(extra); err != nil {
		return err
	}
	if !s.sawStop {
		log.Warnf("omp: stream ended without message_stop")
	}
	return nil
}
