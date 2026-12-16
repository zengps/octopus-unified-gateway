package codex

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
)

// Profile contains the ordered, non-identity portion of a captured request.
// Raw values are compact JSON. Header names are lowercase.
type Profile struct {
	HeaderOrder   []string
	StaticHeaders map[string]string
	BodyOrder     []string
	CMOrder       []string
	TMOrder       []string
	TMStatic      map[string]json.RawMessage
	BodyDefaults  map[string]json.RawMessage
}

type profileCapture struct {
	Requests []struct {
		Method   string          `json:"method"`
		Path     string          `json:"path"`
		Headers  json.RawMessage `json:"headers"`
		BodyText string          `json:"body_text"`
	} `json:"requests"`
}

// LoadProfile reads the first captured POST to a Responses endpoint. Overrides
// is an optional object with header_order, static_headers, body_order,
// client_metadata_order, turn_metadata_order, turn_metadata_static and
// body_defaults. Orders replace captured orders; maps merge by key. UA,
// originator and beta values belong in static_headers. Unknown override keys,
// missing required slots/values and static identity fields are rejected.
//
// The 0.156.1 capture lacks instructions and tools. Reproducing codex_bridge.py
// requires this explicit body_order override (no other overrides are needed):
// ["model","instructions","input","tools","tool_choice","parallel_tool_calls",
// "reasoning","store","stream","include","prompt_cache_key","text","client_metadata"].
func LoadProfile(capturePath string, overrides json.RawMessage) (*Profile, error) {
	data, err := os.ReadFile(capturePath)
	if err != nil {
		return nil, fmt.Errorf("codex profile: read capture: %w", err)
	}
	var capture profileCapture
	if err := json.Unmarshal(data, &capture); err != nil {
		return nil, fmt.Errorf("codex profile: decode capture: %w", err)
	}
	return profileFromCapture(capture, overrides)
}

func profileFromCapture(capture profileCapture, overrides json.RawMessage) (*Profile, error) {
	index := -1
	for i, request := range capture.Requests {
		path, _, _ := strings.Cut(request.Path, "?")
		if request.Method == "POST" && strings.HasSuffix(path, "/responses") {
			index = i
			break
		}
	}
	if index < 0 {
		return nil, fmt.Errorf("codex profile: capture has no POST Responses request")
	}
	request := capture.Requests[index]
	p := &Profile{
		StaticHeaders: make(map[string]string),
		TMStatic:      make(map[string]json.RawMessage),
		BodyDefaults:  make(map[string]json.RawMessage),
	}
	tmHeader, err := readProfileHeaders(p, request.Headers)
	if err != nil {
		return nil, err
	}
	bodyOrder, body, err := readProfileObject([]byte(request.BodyText))
	if err != nil {
		return nil, fmt.Errorf("codex profile: captured body: %w", err)
	}
	p.BodyOrder = bodyOrder
	for _, key := range profileDefaultKeys {
		if value, ok := body[key]; ok {
			p.BodyDefaults[key] = value
		}
	}
	if err := readProfileMetadata(p, body["client_metadata"], tmHeader); err != nil {
		return nil, err
	}
	if err := applyProfileOverrides(p, overrides); err != nil {
		return nil, err
	}
	if err := validateProfile(p); err != nil {
		return nil, err
	}
	return p, nil
}

var profileDefaultKeys = []string{
	"tool_choice", "parallel_tool_calls", "reasoning", "include", "text",
}

func readProfileHeaders(p *Profile, raw json.RawMessage) (string, error) {
	var pairs [][]string
	if err := json.Unmarshal(raw, &pairs); err != nil {
		return "", fmt.Errorf("codex profile: ordered capture headers: %w", err)
	}
	seen := make(map[string]bool, len(pairs))
	var metadata string
	for i, pair := range pairs {
		if len(pair) != 2 {
			return "", fmt.Errorf("codex profile: header %d is not a name/value pair", i)
		}
		name := strings.ToLower(pair[0])
		if seen[name] {
			return "", fmt.Errorf("codex profile: duplicate header %q", name)
		}
		seen[name] = true
		p.HeaderOrder = append(p.HeaderOrder, name)
		if name == "x-codex-turn-metadata" {
			metadata = pair[1]
		}
		if !profileDynamicHeader(name) {
			p.StaticHeaders[name] = pair[1]
		}
	}
	return metadata, nil
}

func readProfileMetadata(p *Profile, raw json.RawMessage, metadata string) error {
	if len(raw) != 0 {
		order, cm, err := readProfileObject(raw)
		if err != nil {
			return fmt.Errorf("codex profile: client_metadata: %w", err)
		}
		p.CMOrder = order
		if metadata == "" && len(cm["x-codex-turn-metadata"]) != 0 {
			if err := json.Unmarshal(cm["x-codex-turn-metadata"], &metadata); err != nil {
				return fmt.Errorf("codex profile: embedded turn metadata: %w", err)
			}
		}
	}
	if metadata != "" {
		order, values, err := readProfileObject([]byte(metadata))
		if err != nil {
			return fmt.Errorf("codex profile: turn metadata: %w", err)
		}
		p.TMOrder = order
		for key, value := range values {
			if !profileDynamicTM(key) {
				p.TMStatic[key] = value
			}
		}
	}
	return nil
}

func readProfileObject(data []byte) ([]string, map[string]json.RawMessage, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	token, err := decoder.Token()
	if err != nil {
		return nil, nil, err
	}
	if token != json.Delim('{') {
		return nil, nil, fmt.Errorf("expected a JSON object")
	}
	values := make(map[string]json.RawMessage)
	var order []string
	for decoder.More() {
		token, err = decoder.Token()
		if err != nil {
			return nil, nil, err
		}
		key, ok := token.(string)
		if !ok {
			return nil, nil, fmt.Errorf("invalid object key")
		}
		if _, exists := values[key]; exists {
			return nil, nil, fmt.Errorf("duplicate object key %q", key)
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, nil, err
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, value); err != nil {
			return nil, nil, err
		}
		order = append(order, key)
		values[key] = json.RawMessage(compact.Bytes())
	}
	if _, err := decoder.Token(); err != nil {
		return nil, nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			err = fmt.Errorf("trailing JSON value")
		}
		return nil, nil, err
	}
	return order, values, nil
}

func applyProfileOverrides(p *Profile, raw json.RawMessage) error {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil
	}
	order, fields, err := readProfileObject(raw)
	if err != nil {
		return fmt.Errorf("codex profile: overrides: %w", err)
	}
	for _, key := range order {
		value := fields[key]
		var target *[]string
		switch key {
		case "header_order":
			target = &p.HeaderOrder
		case "body_order":
			target = &p.BodyOrder
		case "client_metadata_order":
			target = &p.CMOrder
		case "turn_metadata_order":
			target = &p.TMOrder
		case "static_headers":
			err = mergeProfileHeaders(p.StaticHeaders, value)
		case "turn_metadata_static":
			err = mergeProfileValues(p.TMStatic, value)
		case "body_defaults":
			err = mergeProfileValues(p.BodyDefaults, value)
		default:
			return fmt.Errorf("codex profile: unknown override %q", key)
		}
		if target != nil {
			err = json.Unmarshal(value, target)
			if err == nil && len(*target) == 0 {
				err = fmt.Errorf("must be a nonempty string array")
			}
			if key == "header_order" {
				for i, name := range *target {
					(*target)[i] = strings.ToLower(name)
				}
			}
		}
		if err != nil {
			return fmt.Errorf("codex profile: override %s: %w", key, err)
		}
	}
	return nil
}

func mergeProfileHeaders(dst map[string]string, raw json.RawMessage) error {
	var values map[string]string
	if err := json.Unmarshal(raw, &values); err != nil {
		return err
	}
	for name, value := range values {
		name = strings.ToLower(name)
		if name == "" || strings.ContainsAny(name, "\r\n\x00") ||
			strings.ContainsAny(value, "\r\n\x00") {
			return fmt.Errorf("invalid header %q", name)
		}
		dst[name] = value
	}
	return nil
}

func mergeProfileValues(dst map[string]json.RawMessage, raw json.RawMessage) error {
	order, values, err := readProfileObject(raw)
	if err != nil {
		return err
	}
	for _, key := range order {
		if key == "" {
			return fmt.Errorf("empty value name")
		}
		if string(values[key]) == "null" {
			return fmt.Errorf("value %q must not be null", key)
		}
		dst[key] = values[key]
	}
	return nil
}

func profileDynamicHeader(name string) bool {
	switch name {
	case "authorization", "host", "content-length", "x-codex-window-id",
		"x-codex-turn-metadata", "x-client-request-id", "session-id", "thread-id":
		return true
	}
	return false
}

func profileDynamicTM(key string) bool {
	switch key {
	case "installation_id", "session_id", "thread_id", "turn_id", "window_id",
		"context_window_id", "root_turn_id", "turn_started_at_unix_ms",
		"model", "reasoning_effort":
		return true
	}
	return false
}

func validateProfile(p *Profile) error {
	required := []struct {
		name  string
		order []string
		keys  string
	}{
		{"header_order", p.HeaderOrder, "x-codex-beta-features x-codex-window-id x-codex-turn-metadata x-openai-internal-codex-responses-lite x-client-request-id session-id thread-id accept content-type authorization originator user-agent host content-length"},
		{"body_order", p.BodyOrder, "model instructions input tools tool_choice parallel_tool_calls reasoning store stream include prompt_cache_key text client_metadata"},
		{"client_metadata_order", p.CMOrder, "root_turn_id x-codex-turn-metadata thread_id session_id x-codex-installation-id x-codex-window-id turn_id"},
		// thread_source and turn_trigger are present in exec/TUI captures but
		// absent from the desktop app-server turn. They are optional slots; a
		// profile may only retain values for slots it actually captured.
		{"turn_metadata_order", p.TMOrder, "installation_id session_id thread_id agent_name turn_id window_id window_number context_window_id request_kind root_turn_id sandbox sandbox_mode auto_review_enabled node_repl_auto_review_required node_repl_disabled turn_started_at_unix_ms analytics_enabled model reasoning_effort"},
	}
	for _, item := range required {
		if err := validateProfileOrder(item.name, item.order, strings.Fields(item.keys)); err != nil {
			return err
		}
	}
	if len(p.CMOrder) != 7 {
		return fmt.Errorf("codex profile: unsupported client_metadata_order key")
	}
	for _, name := range p.HeaderOrder {
		if !profileHeaderName(name) {
			return fmt.Errorf("codex profile: invalid header name %q", name)
		}
		if !profileDynamicHeader(name) {
			if value, ok := p.StaticHeaders[name]; !ok || strings.TrimSpace(value) == "" {
				return fmt.Errorf("codex profile: missing static_headers.%s; supply an override", name)
			}
		}
	}
	for name, value := range p.StaticHeaders {
		if profileDynamicHeader(name) || !profileContains(p.HeaderOrder, name) {
			return fmt.Errorf("codex profile: static_headers.%s has no static header slot", name)
		}
		for _, c := range value {
			if c == 127 || c < 32 && c != '\t' {
				return fmt.Errorf("codex profile: invalid value for static_headers.%s", name)
			}
		}
	}
	return validateProfileValues(p)
}

// validateProfileValues requires a value for every static turn-metadata slot
// and refuses values the transport owns (identity, model, effort) or that have
// no slot, so a profile can never pin an identity field.
func validateProfileValues(p *Profile) error {
	for _, key := range p.TMOrder {
		if profileDynamicTM(key) {
			continue
		}
		if _, ok := p.TMStatic[key]; !ok {
			return fmt.Errorf("codex profile: missing turn_metadata_static.%s; supply an override", key)
		}
	}
	for key := range p.TMStatic {
		if profileDynamicTM(key) || !profileContains(p.TMOrder, key) {
			return fmt.Errorf("codex profile: turn_metadata_static.%s has no static slot", key)
		}
	}
	for key := range p.BodyDefaults {
		if !profileContains(profileDefaultKeys, key) || !profileContains(p.BodyOrder, key) {
			return fmt.Errorf("codex profile: body_defaults.%s is not a defaultable body slot", key)
		}
	}
	return nil
}

func validateProfileOrder(name string, order, required []string) error {
	seen := make(map[string]bool, len(order))
	for _, key := range order {
		if key == "" || seen[key] {
			return fmt.Errorf("codex profile: empty or duplicate %s key %q", name, key)
		}
		seen[key] = true
	}
	for _, key := range required {
		if !seen[key] {
			return fmt.Errorf("codex profile: missing %s slot %q; supply an override", name, key)
		}
	}
	return nil
}

func profileHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' ||
			strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			continue
		}
		return false
	}
	return true
}

func profileContains(order []string, key string) bool {
	for _, candidate := range order {
		if candidate == key {
			return true
		}
	}
	return false
}
