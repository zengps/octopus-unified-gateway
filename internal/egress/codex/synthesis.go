package codex

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// jsonObject keeps the member order of a decoded JSON object: the Codex wire
// body is a reproduction of the client's own key order, not a canonical form.
type jsonObject struct {
	keys []string
	vals map[string]any
}

func newJSONObject() *jsonObject {
	return &jsonObject{vals: make(map[string]any, 16)}
}

func (o *jsonObject) get(key string) (any, bool) {
	value, ok := o.vals[key]
	return value, ok
}

func (o *jsonObject) has(key string) bool {
	_, ok := o.vals[key]
	return ok
}

func (o *jsonObject) set(key string, value any) {
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = value
}

// decodeJSONValue decodes one JSON value preserving object member order and
// number literals (so a value handed through is written back byte for byte).
func decodeJSONValue(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	value, err := decodeJSONChild(decoder)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("trailing data after JSON value")
	}
	return value, nil
}

func decodeJSONChild(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	switch value := token.(type) {
	case json.Delim:
		switch value {
		case '{':
			object := newJSONObject()
			for decoder.More() {
				name, err := decoder.Token()
				if err != nil {
					return nil, err
				}
				key, ok := name.(string)
				if !ok {
					return nil, errors.New("object member name is not a string")
				}
				child, err := decodeJSONChild(decoder)
				if err != nil {
					return nil, err
				}
				object.set(key, child)
			}
			if _, err := decoder.Token(); err != nil {
				return nil, err
			}
			return object, nil
		case '[':
			items := []any{}
			for decoder.More() {
				child, err := decodeJSONChild(decoder)
				if err != nil {
					return nil, err
				}
				items = append(items, child)
			}
			if _, err := decoder.Token(); err != nil {
				return nil, err
			}
			return items, nil
		default:
			return nil, fmt.Errorf("unexpected JSON delimiter %q", value)
		}
	default:
		return value, nil
	}
}

type jsonStyle struct {
	spaced  bool // Python default separators ", " and ": "
	ascii   bool // Python ensure_ascii=True
	sortKey bool
}

func appendJSON(dst []byte, value any, style jsonStyle) ([]byte, error) {
	switch typed := value.(type) {
	case nil:
		return append(dst, "null"...), nil
	case bool:
		return strconv.AppendBool(dst, typed), nil
	case json.Number:
		return append(dst, typed.String()...), nil
	case string:
		return appendJSONString(dst, typed, style.ascii), nil
	case []any:
		dst = append(dst, '[')
		for index, item := range typed {
			if index > 0 {
				if style.spaced {
					dst = append(dst, ',', ' ')
				} else {
					dst = append(dst, ',')
				}
			}
			var err error
			if dst, err = appendJSON(dst, item, style); err != nil {
				return nil, err
			}
		}
		return append(dst, ']'), nil
	case *jsonObject:
		keys := typed.keys
		if style.sortKey {
			keys = append([]string(nil), keys...)
			sortStrings(keys)
		}
		dst = append(dst, '{')
		for index, key := range keys {
			if index > 0 {
				if style.spaced {
					dst = append(dst, ',', ' ')
				} else {
					dst = append(dst, ',')
				}
			}
			dst = appendJSONString(dst, key, style.ascii)
			if style.spaced {
				dst = append(dst, ':', ' ')
			} else {
				dst = append(dst, ':')
			}
			var err error
			if dst, err = appendJSON(dst, typed.vals[key], style); err != nil {
				return nil, err
			}
		}
		return append(dst, '}'), nil
	default:
		return nil, fmt.Errorf("codex: cannot encode JSON value %T", value)
	}
}

func marshalJSON(value any, style jsonStyle) ([]byte, error) {
	return appendJSON(make([]byte, 0, 512), value, style)
}

func appendJSONString(dst []byte, value string, ascii bool) []byte {
	dst = append(dst, '"')
	for index := 0; index < len(value); {
		c := value[index]
		if c < utf8.RuneSelf {
			switch c {
			case '"', '\\':
				dst = append(dst, '\\', c)
			case '\b':
				dst = append(dst, '\\', 'b')
			case '\t':
				dst = append(dst, '\\', 't')
			case '\n':
				dst = append(dst, '\\', 'n')
			case '\f':
				dst = append(dst, '\\', 'f')
			case '\r':
				dst = append(dst, '\\', 'r')
			default:
				if c < 0x20 || ascii && c > 0x7e {
					dst = appendUnicodeEscape(dst, rune(c))
				} else {
					dst = append(dst, c)
				}
			}
			index++
			continue
		}
		r, size := utf8.DecodeRuneInString(value[index:])
		if r == utf8.RuneError && size == 1 {
			dst = appendUnicodeEscape(dst, utf8.RuneError)
			index++
			continue
		}
		if ascii {
			if r > 0xffff {
				high, low := utf16.EncodeRune(r)
				dst = appendUnicodeEscape(dst, high)
				dst = appendUnicodeEscape(dst, low)
			} else {
				dst = appendUnicodeEscape(dst, r)
			}
		} else {
			dst = append(dst, value[index:index+size]...)
		}
		index += size
	}
	return append(dst, '"')
}

func appendUnicodeEscape(dst []byte, r rune) []byte {
	const digits = "0123456789abcdef"
	return append(dst, '\\', 'u',
		digits[r>>12&0xf], digits[r>>8&0xf], digits[r>>4&0xf], digits[r&0xf])
}

func sortStrings(values []string) {
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && values[j] < values[j-1]; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

func pythonTruthy(value any) bool {
	switch typed := value.(type) {
	case nil:
		return false
	case bool:
		return typed
	case string:
		return typed != ""
	case json.Number:
		number, err := typed.Float64()
		return err != nil || number != 0
	case []any:
		return len(typed) != 0
	case *jsonObject:
		return len(typed.keys) != 0
	default:
		return true
	}
}

func pythonString(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case bool:
		if typed {
			return "True"
		}
		return "False"
	case json.Number:
		return typed.String()
	case nil:
		return "None"
	default:
		return ""
	}
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func conversationRoot(body *jsonObject, inbound string) string {
	if inbound = strings.TrimSpace(inbound); inbound != "" {
		return inbound
	}
	items, _ := body.vals["input"].([]any)
	for _, item := range items {
		message, ok := item.(*jsonObject)
		if !ok || message.vals["role"] != "user" {
			continue
		}
		text, _ := message.vals["content"].(string)
		if blocks, ok := message.vals["content"].([]any); ok {
			var joined strings.Builder
			for _, item := range blocks {
				block, ok := item.(*jsonObject)
				if !ok {
					continue
				}
				kind, _ := block.vals["type"].(string)
				if kind == "input_text" || kind == "text" {
					part, _ := block.vals["text"].(string)
					joined.WriteString(part)
				}
			}
			text = joined.String()
		}
		if text != "" {
			return sha256Hex([]byte(text))
		}
	}
	model, ok := body.get("model")
	if !ok {
		model = ""
	}
	raw, _ := marshalJSON(model, jsonStyle{spaced: true, ascii: true, sortKey: true})
	return sha256Hex(raw)
}

func buildMetadata(p *Profile, body *jsonObject, id Identity) (string, *jsonObject, error) {
	values := map[string]any{
		"installation_id": id.InstallationID, "session_id": id.SessionID, "thread_id": id.ThreadID,
		"turn_id": id.TurnID, "window_id": id.WindowID, "context_window_id": id.ContextWindowID,
		"root_turn_id": id.RootTurnID, "turn_started_at_unix_ms": json.Number(strconv.FormatInt(id.TurnStartedAtUnixMS, 10)),
	}
	model := body.vals["model"]
	if !pythonTruthy(model) {
		model = "gpt-5.6-sol"
	}
	values["model"] = pythonString(model)
	effort := any("xhigh")
	if reasoning, ok := body.vals["reasoning"].(*jsonObject); ok && pythonTruthy(reasoning.vals["effort"]) {
		effort = reasoning.vals["effort"]
	}
	values["reasoning_effort"] = pythonString(effort)
	tm := newJSONObject()
	for _, key := range p.TMOrder {
		value, ok := values[key]
		if !ok {
			raw, exists := p.TMStatic[key]
			if !exists {
				return "", nil, fmt.Errorf("codex: missing turn metadata %s", key)
			}
			var err error
			value, err = decodeJSONValue(raw)
			if err != nil {
				return "", nil, err
			}
		}
		tm.set(key, value)
	}
	encoded, err := marshalJSON(tm, jsonStyle{})
	if err != nil {
		return "", nil, err
	}
	text := string(encoded)
	cmValues := map[string]any{
		"root_turn_id": id.RootTurnID, "x-codex-turn-metadata": text, "thread_id": id.ThreadID,
		"session_id": id.SessionID, "x-codex-installation-id": id.InstallationID,
		"x-codex-window-id": id.WindowID, "turn_id": id.TurnID,
	}
	cm := newJSONObject()
	for _, key := range p.CMOrder {
		value, ok := cmValues[key]
		if !ok {
			return "", nil, fmt.Errorf("codex: unknown client metadata %s", key)
		}
		cm.set(key, value)
	}
	return text, cm, nil
}

func inputMessage(role, text string) *jsonObject {
	block := newJSONObject()
	block.set("type", "input_text")
	block.set("text", text)
	message := newJSONObject()
	message.set("type", "message")
	message.set("role", role)
	message.set("content", []any{block})
	return message
}

func buildBody(p *Profile, body *jsonObject, id Identity, cm *jsonObject, fold bool) ([]byte, error) {
	instr, _ := body.vals["instructions"].(string)
	if strings.TrimSpace(instr) == "" {
		instr = ""
	}
	out := newJSONObject()
	for _, key := range p.BodyOrder {
		switch key {
		case "store":
			out.set(key, false)
		case "stream":
			out.set(key, true)
		case "prompt_cache_key":
			out.set(key, id.SessionID)
		case "instructions":
			if instr != "" && !fold {
				out.set(key, instr)
			}
		case "input":
			// The generic Responses converter shortens a single text message
			// to a string. Native Codex input is always an array, independent
			// of whether instructions are top-level, folded or absent.
			caller, present := body.get(key)
			if text, ok := caller.(string); ok {
				caller = []any{inputMessage("user", text)}
			}
			if !fold || instr == "" {
				if present {
					out.set(key, caller)
				}
				continue
			}
			items := []any{inputMessage("developer", instr)}
			if pythonTruthy(caller) {
				switch value := caller.(type) {
				case []any:
					items = append(items, value...)
				case *jsonObject:
					for _, name := range value.keys {
						items = append(items, name)
					}
				default:
					return nil, fmt.Errorf("codex: fold input is not iterable")
				}
			}
			out.set(key, items)
		case "client_metadata":
			out.set(key, cm)
		default:
			if value, ok := body.get(key); ok {
				out.set(key, value)
			} else if raw, ok := p.BodyDefaults[key]; ok {
				value, err := decodeJSONValue(raw)
				if err != nil {
					return nil, err
				}
				out.set(key, value)
			}
		}
	}
	return marshalJSON(out, jsonStyle{})
}

// A terminal event is required even for upstream failures: a created object
// or an in-progress object is not a complete response and must not fake 200.
func foldResponsesSSE(raw []byte) ([]byte, error) {
	for len(raw) > 0 {
		line, rest, found := bytes.Cut(raw, []byte{'\n'})
		if found {
			raw = rest
		} else {
			raw = nil
		}
		line = bytes.TrimSpace(line)
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(line[5:])
		if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
			continue
		}
		value, err := decodeJSONValue(payload)
		if err != nil {
			continue
		}
		event, ok := value.(*jsonObject)
		if !ok {
			continue
		}
		kind, _ := event.vals["type"].(string)
		if kind != "response.completed" && kind != "response.failed" && kind != "response.incomplete" {
			continue
		}
		response, ok := event.vals["response"].(*jsonObject)
		if !ok {
			continue
		}
		return marshalJSON(response, jsonStyle{spaced: true})
	}
	return nil, errors.New("upstream stream carried no terminal response object")
}
