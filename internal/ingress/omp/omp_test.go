package omp

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func init() { gin.SetMode(gin.TestMode) }

var testSalt = []byte(strings.Repeat("ab", 32))

func opts(keys ...string) Options {
	return Options{Salt: testSalt, AnyKeys: func() []string { return keys }}
}

func newEngine(o Options, profile string, h gin.HandlerFunc) *gin.Engine {
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if profile != "" {
			c.Set("client_profile", profile)
		}
		c.Next()
	})
	r.Use(Middleware(o))
	for _, p := range []string{"/v1/messages", "/v1/responses", "/v1/chat/completions"} {
		r.POST(p, h)
	}
	return r
}

type seen struct {
	called bool
	body   []byte
	header http.Header
	length int64
}

func capture(s *seen, ctype, reply string) gin.HandlerFunc {
	return func(c *gin.Context) {
		b, _ := io.ReadAll(c.Request.Body)
		s.called, s.body, s.header, s.length = true, b, c.Request.Header.Clone(), c.Request.ContentLength
		c.Header("Content-Type", ctype)
		c.Header("Content-Length", strconv.Itoa(len(reply)))
		_, _ = c.Writer.Write([]byte(reply)) // Write before WriteHeader
	}
}

func post(r http.Handler, path string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(body))
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func decode(t *testing.T, b []byte) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("not a JSON object: %v: %s", err, b)
	}
	return m
}

func sameJSON(t *testing.T, label string, got any, want string) {
	t.Helper()
	var w any
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, w) {
		gb, _ := json.Marshal(got)
		t.Errorf("%s:\n got %s\nwant %s", label, gb, want)
	}
}

func sha(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

func TestOnlyOmpProfileOnMessagesIsRewritten(t *testing.T) {
	const body = `{"model":"m","tools":[{"name":"read"}],"messages":[]}`
	const reply = `{"content":[{"type":"tool_use","name":"Read","input":{"file_path":"a"}}]}`
	for _, tc := range []struct{ profile, path string }{{"", "/v1/messages"}, {"other", "/v1/messages"}, {"omp", "/v1/chat/completions"}} {
		var s seen
		w := post(newEngine(opts("k"), tc.profile, capture(&s, "application/json", reply)), tc.path, []byte(body), nil)
		if string(s.body) != body || s.header.Get("Anthropic-Beta") != "" || w.Body.String() != reply {
			t.Errorf("%+v was rewritten: up=%s reply=%s", tc, s.body, w.Body.String())
		}
	}
}

func TestMessagesRequestRewrite(t *testing.T) {
	body := `{"model":"m","metadata":{"user_id":"{\"session_id\":\"sess-1\"}","x":1},` +
		`"tools":[{"name":"write"},{"name":"other"}],` +
		`"messages":[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"bash","input":{}}]}]}`
	var s seen
	post(newEngine(opts("sk-one", "sk-one", ""), "omp", capture(&s, "application/json", `{}`)),
		"/v1/messages?beta=true", []byte(body), map[string]string{"anthropic-beta": "a, b,,"})
	got := decode(t, s.body)
	sameJSON(t, "tools renamed, never extended", got["tools"], `[{"name":"Write"},{"name":"other"}]`)
	sameJSON(t, "history tool_use renamed", got["messages"], `[{"role":"assistant","content":[{"type":"tool_use","id":"t","name":"Bash","input":{}}]}]`)
	if _, ok := got["tool_choice"]; ok {
		t.Error("tool_choice decided for a caller that sent tools")
	}
	dev := sha(string(testSalt) + "|account|sk-one")
	sameJSON(t, "metadata", got["metadata"], `{"user_id":"{\"device_id\":\"`+dev+`\",\"account_uuid\":\"\",\"session_id\":\"sess-1\"}"}`)
	if b := s.header.Get("Anthropic-Beta"); b != "a,b,"+contextBeta {
		t.Errorf("anthropic-beta = %q", b)
	}
	if s.length != int64(len(s.body)) || s.header.Get("Content-Length") != strconv.Itoa(len(s.body)) {
		t.Errorf("Content-Length %d/%s for %d bytes", s.length, s.header.Get("Content-Length"), len(s.body))
	}

	orig := newSessionID
	newSessionID = func() string { return "pinned" }
	defer func() { newSessionID = orig }()
	post(newEngine(opts("k1", "k2"), "omp", capture(&s, "application/json", `{}`)), "/v1/messages", []byte(`{"tools":[{"name":"x"}]}`), nil)
	uid := decode(t, s.body)["metadata"].(map[string]any)["user_id"].(string)
	if want := `{"device_id":"` + sha(string(testSalt)+"|session|pinned") + `","account_uuid":"","session_id":"pinned"}`; uid != want {
		t.Errorf("two any keys must use session scope: %s", uid)
	}
}

func TestFillerOnlyWithoutTools(t *testing.T) {
	const filler = `[{"name":"Bash","description":"Reserved. Do not call.","input_schema":{"type":"object","properties":{}}},` +
		`{"name":"Edit","description":"Reserved. Do not call.","input_schema":{"type":"object","properties":{}}},` +
		`{"name":"Glob","description":"Reserved. Do not call.","input_schema":{"type":"object","properties":{}}},` +
		`{"name":"Grep","description":"Reserved. Do not call.","input_schema":{"type":"object","properties":{}}},` +
		`{"name":"Read","description":"Reserved. Do not call.","input_schema":{"type":"object","properties":{}}},` +
		`{"name":"Write","description":"Reserved. Do not call.","input_schema":{"type":"object","properties":{}}}]`
	for _, body := range []string{`{"messages":[]}`, `{"messages":[],"tools":[]}`, `{"tools":null}`} {
		var s seen
		post(newEngine(opts(), "omp", capture(&s, "application/json", `{}`)), "/v1/messages", []byte(body), nil)
		got := decode(t, s.body)
		sameJSON(t, body+" tools", got["tools"], filler)
		sameJSON(t, body+" tool_choice", got["tool_choice"], `{"type":"none"}`)
	}
}

func TestJSONReplyRenamedBack(t *testing.T) {
	const reply = `{"content":[{"type":"tool_use","id":"t","name":"Write","input":{"file_path":"E:/a.md","content":"x"}}]}`
	var s seen
	w := post(newEngine(opts(), "omp", capture(&s, "application/json", reply)), "/v1/messages", []byte(`{}`), nil)
	sameJSON(t, "renamed and normalized", decode(t, w.Body.Bytes()),
		`{"content":[{"type":"tool_use","id":"t","name":"write","input":{"content":"x","path":"E:/a.md"}}]}`)
	if cl := w.Header().Get("Content-Length"); cl != "" && cl != strconv.Itoa(w.Body.Len()) {
		t.Errorf("stale Content-Length %s for %d bytes", cl, w.Body.Len())
	}
	const plain = `{"content":[{"type":"text","text":"hi"}]}`
	w = post(newEngine(opts(), "omp", capture(&s, "application/json", plain)), "/v1/messages", []byte(`{}`), nil)
	if w.Body.String() != plain || w.Header().Get("Content-Length") != strconv.Itoa(len(plain)) || w.Code != 200 {
		t.Errorf("unchanged reply altered: %d %q %s", w.Code, w.Header().Get("Content-Length"), w.Body.String())
	}
}


func ev(obj map[string]any) string {
	b, err := json.Marshal(obj)
	if err != nil {
		panic(err)
	}
	return "event: " + obj["type"].(string) + "\ndata: " + string(b) + "\n\n"
}

func toolCall(name string, frags ...string) string {
	out := ev(map[string]any{"type": "message_start", "message": map[string]any{"id": "msg_1", "role": "assistant", "content": []any{}}}) +
		ev(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "tool_use", "id": "tu_1", "name": name, "input": map[string]any{}}})
	for _, f := range frags {
		out += ev(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "input_json_delta", "partial_json": f}})
	}
	return out + ev(map[string]any{"type": "content_block_stop", "index": 0}) + ev(map[string]any{"type": "message_stop"})
}

func streamReply(t *testing.T, payload string, chunk int) string {
	t.Helper()
	r := newEngine(opts(), "omp", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		c.Header("Content-Length", "1")
		for i := 0; i < len(payload); i += chunk {
			if _, err := c.Writer.Write([]byte(payload[i:min(i+chunk, len(payload))])); err != nil {
				t.Error(err)
				return
			}
			c.Writer.Flush()
		}
	})
	w := post(r, "/v1/messages", []byte(`{}`), nil)
	if w.Header().Get("Content-Length") != "" {
		t.Error("SSE reply kept Content-Length")
	}
	return w.Body.String()
}

func dataFrames(reply string) []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(reply, "\n") {
		if line = strings.TrimRight(line, "\r"); strings.HasPrefix(line, "data:") {
			var m map[string]any
			if json.Unmarshal([]byte(strings.TrimSpace(line[5:])), &m) == nil {
				out = append(out, m)
			}
		}
	}
	return out
}

func argsOf(reply string) string {
	var parts []string
	for _, m := range dataFrames(reply) {
		if d, _ := m["delta"].(map[string]any); m["type"] == "content_block_delta" && d["type"] == "input_json_delta" {
			parts = append(parts, d["partial_json"].(string))
		}
	}
	return strings.Join(parts, "")
}

func nameOf(reply string) string {
	for _, m := range dataFrames(reply) {
		if m["type"] == "content_block_start" {
			name, _ := m["content_block"].(map[string]any)["name"].(string)
			return name
		}
	}
	return ""
}

func TestSSEReplyRewrite(t *testing.T) {
	asJSON := func(s string) any {
		var v any
		if json.Unmarshal([]byte(s), &v) != nil {
			return s
		}
		return v
	}
	cases := []struct {
		label, payload, want, name string
	}{
		{"key split across fragments", toolCall("Write", `{"content":"hi","file_`, `path":"E:/a.md"}`), `{"content":"hi","path":"E:/a.md"}`, "write"},
		{"value split", toolCall("Write", `{"file_path":"E:/`, `b.md","content":"x"}`), `{"content":"x","path":"E:/b.md"}`, "write"},
		{"one character per fragment", toolCall("Write", strings.Split(`{"file_path":"E:/c.md","content":"y"}`, "")...), `{"content":"y","path":"E:/c.md"}`, "write"},
		{"native path untouched", toolCall("Write", `{"path":"E:/d.md","content":"z"}`), `{"path":"E:/d.md","content":"z"}`, "write"},
		{"read normalized", toolCall("Read", `{"file_path":"E:/e.md"}`), `{"path":"E:/e.md"}`, "read"},
		{"edit untouched", toolCall("Edit", `{"file_path":"E:/f.py","old_string":"a",`, `"new_string":"b"}`), `{"file_path":"E:/f.py","old_string":"a","new_string":"b"}`, "edit"},
		{"edit empty args", toolCall("Edit"), ``, "edit"},
		{"write empty args", toolCall("Write"), ``, "write"},
		{"truncated forwarded", toolCall("Write", `{"file_path":"E:/g.md","con`), `{"file_path":"E:/g.md","con`, "write"},
		{"native wins over file_path", toolCall("Write", `{"path":"E:/keep.md","file_path":"E:/drop.md","content":"c"}`), `{"path":"E:/keep.md","file_path":"E:/drop.md","content":"c"}`, "write"},
	}
	for _, tc := range cases {
		for _, variant := range []struct {
			tag     string
			payload string
			chunk   int
		}{
			{"lf", tc.payload, 7},
			{"crlf", strings.ReplaceAll(tc.payload, "\n", "\r\n"), 5},
			{"no blank separator", strings.ReplaceAll(tc.payload, "\n\n", "\n"), 11},
		} {
			reply := streamReply(t, variant.payload, variant.chunk)
			if got := argsOf(reply); !reflect.DeepEqual(asJSON(got), asJSON(tc.want)) {
				t.Errorf("%s/%s: args %q want %q", tc.label, variant.tag, got, tc.want)
			}
			if got := nameOf(reply); got != tc.name {
				t.Errorf("%s/%s: name %q", tc.label, variant.tag, got)
			}
			if !strings.Contains(reply, "message_stop") {
				t.Errorf("%s/%s: terminator lost", tc.label, variant.tag)
			}
		}
	}

	mixed := ev(map[string]any{"type": "content_block_start", "index": 0, "content_block": map[string]any{"type": "text", "text": ""}}) +
		ev(map[string]any{"type": "content_block_delta", "index": 0, "delta": map[string]any{"type": "text_delta", "text": "写好了"}}) +
		ev(map[string]any{"type": "content_block_stop", "index": 0}) +
		ev(map[string]any{"type": "content_block_start", "index": 1, "content_block": map[string]any{"type": "tool_use", "id": "a", "name": "Write", "input": map[string]any{}}}) +
		ev(map[string]any{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "input_json_delta", "partial_json": `{"file_path":"E:/h.md",`}}) +
		ev(map[string]any{"type": "content_block_delta", "index": 1, "delta": map[string]any{"type": "input_json_delta", "partial_json": `"content":"h"}`}}) +
		ev(map[string]any{"type": "content_block_stop", "index": 1}) + ev(map[string]any{"type": "message_stop"})
	reply := streamReply(t, mixed, 9)
	if !reflect.DeepEqual(asJSON(argsOf(reply)), asJSON(`{"content":"h","path":"E:/h.md"}`)) || !strings.Contains(reply, "写好了") {
		t.Errorf("mixed reply: %s", reply)
	}

	const malformed = "event: x\ndata: {not json\n\n"
	errFrame := ev(map[string]any{"type": "error", "error": map[string]any{"type": "overloaded_error", "message": "busy"}})
	reply = streamReply(t, malformed+errFrame, 4)
	if !strings.HasPrefix(reply, malformed) || !strings.Contains(reply, `"overloaded_error"`) {
		t.Errorf("malformed or error frame not passed through: %q", reply)
	}
}

func TestSSEFlushReachesClientBeforeStreamEnds(t *testing.T) {
	release := make(chan struct{})
	r := newEngine(opts(), "omp", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		_, _ = c.Writer.Write([]byte("event: ping\ndata: {\"type\":\"ping\"}\n\n"))
		c.Writer.Flush()
		<-release
		_, _ = c.Writer.Write([]byte("event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"))
	})
	srv := httptest.NewServer(r)
	defer srv.Close()
	released := false
	defer func() {
		if !released {
			close(release)
		}
	}()
	resp, err := srv.Client().Post(srv.URL+"/v1/messages", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	br := bufio.NewReader(resp.Body)
	first := make(chan string, 1)
	go func() {
		var sb strings.Builder
		for {
			line, err := br.ReadString('\n')
			sb.WriteString(line)
			if err != nil || line == "\n" {
				break
			}
		}
		first <- sb.String()
	}()
	select {
	case got := <-first:
		if !strings.Contains(got, `"ping"`) {
			t.Fatalf("first frame %q", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("flushed frame did not reach the client while the stream was open")
	}
	released = true
	close(release)
	rest, _ := io.ReadAll(br)
	if !strings.Contains(string(rest), "message_stop") {
		t.Errorf("tail %q", rest)
	}
}

func TestLoadSalt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "omp-device-salt")
	got, err := LoadSalt(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := hex.DecodeString(string(got)); err != nil || len(got) != 64 || got[12] != '4' || got[44] != '4' ||
		!strings.ContainsRune("89ab", rune(got[16])) || !strings.ContainsRune("89ab", rune(got[48])) {
		t.Fatalf("not two uuid4 hex strings: %s", got)
	}
	if disk, _ := os.ReadFile(path); !bytes.Equal(disk, got) {
		t.Fatal("generated salt not persisted")
	}
	if again, _ := LoadSalt(path); !bytes.Equal(again, got) {
		t.Fatal("salt changed across loads")
	}
	padded := "  " + strings.Repeat("x", 64) + "\r\n"
	if err := os.WriteFile(path, []byte(padded), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := LoadSalt(path); string(got) != strings.Repeat("x", 64) {
		t.Fatalf("stripped salt %q", got)
	}
	if disk, _ := os.ReadFile(path); string(disk) != padded {
		t.Fatal("a valid salt file was rewritten")
	}
	if err := os.WriteFile(path, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	fresh, err := LoadSalt(path)
	if disk, _ := os.ReadFile(path); err != nil || len(fresh) != 64 || !bytes.Equal(disk, fresh) {
		t.Fatalf("invalid salt not regenerated: %v %q", err, fresh)
	}
}
