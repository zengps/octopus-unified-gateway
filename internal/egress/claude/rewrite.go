package claude

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"unicode/utf8"
)

const requiredBeta = "context-1m-2025-08-07"
const billingPrefix = "x-anthropic-billing-header:"
const identityText = "You are Claude Code, Anthropic's official CLI for Claude."

var toolRename = map[string]string{
	"read": "Read", "write": "Write", "edit": "Edit",
	"bash": "Bash", "glob": "Glob", "grep": "Grep",
}
var argumentRename = map[string]map[string]string{
	"read":  {"file_path": "path"},
	"write": {"file_path": "path"},
}

const toolAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

type identity struct {
	deviceID string
	session  string
}

func (t *transport) rewrite(body *orderedObject, inboundSession string) (identity, map[string]string, error) {
	root := t.conversationRoot(body, inboundSession)
	ident := identity{
		deviceID: ProfileDigestHex(t.seed, t.namespace, "device", ""),
		session:  t.sessionID(root),
	}

	metadata := newOrderedObject()
	metadata.set("device_id", ident.deviceID)
	metadata.set("account_uuid", "")
	metadata.set("session_id", ident.session)
	metadataJSON, err := marshalJSON(metadata, true, false, false)
	if err != nil {
		return identity{}, nil, err
	}
	userID := string(metadataJSON)
	newMetadata := newOrderedObject()
	newMetadata.set("user_id", userID)
	body.set("metadata", newMetadata)

	for _, messageValue := range orderedArrayValue(body, "messages") {
		message := orderedObjectValue(messageValue)
		if message == nil {
			continue
		}
		for _, blockValue := range orderedArrayValue(message, "content") {
			block := orderedObjectValue(blockValue)
			if block == nil {
				continue
			}
			kind, _ := block.get("type")
			if kind == "tool_use" {
				if id, ok := block.get("id"); ok && pythonTruthy(id) {
					block.set("id", t.toolID(pythonString(id)))
				}
			} else if kind == "tool_result" {
				if id, ok := block.get("tool_use_id"); ok && pythonTruthy(id) {
					block.set("tool_use_id", t.toolID(pythonString(id)))
				}
			}
		}
	}

	return ident, t.gateRequest(body), nil
}

func orderedArrayValue(object *orderedObject, key string) []any {
	if object == nil {
		return nil
	}
	value, _ := object.get(key)
	return orderedArray(value)
}

func (t *transport) sessionID(root string) string {
	digest := t.seed.Digest(t.namespace, "session", root)
	id := digest[:16]
	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		id[0:4], id[4:6], id[6:8], id[8:10], id[10:16])
}

func (t *transport) toolID(original string) string {
	prefix := ""
	for _, candidate := range []string{"srvtoolu_01", "srvtoolu_", "toolu_01", "toolu_"} {
		if strings.HasPrefix(original, candidate) {
			prefix = candidate
			break
		}
	}
	tailLength := utf8.RuneCountInString(original[len(prefix):])
	if tailLength < 1 {
		tailLength = 1
	}

	digest := t.seed.Digest(t.namespace, "tool", original)
	number := new(big.Int).SetBytes(digest[:])
	base := big.NewInt(int64(len(toolAlphabet)))
	var encoded []byte
	for extra := 0; len(encoded) < tailLength; {
		if number.Sign() == 0 {
			extra++
			digest = t.seed.Digest(t.namespace, fmt.Sprintf("tool-%d", extra), original)
			number.SetBytes(digest[:])
		}
		var quotient, remainder big.Int
		quotient.QuoRem(number, base, &remainder)
		encoded = append(encoded, toolAlphabet[remainder.Int64()])
		number.Set(&quotient)
	}
	return prefix + string(encoded)
}

func (t *transport) conversationRoot(body *orderedObject, inboundSession string) string {
	if inboundSession = strings.TrimSpace(inboundSession); inboundSession != "" {
		return inboundSession
	}

	if metadata := orderedObjectValueValue(body, "metadata"); metadata != nil {
		if userID, ok := metadata.get("user_id"); ok {
			if encoded, ok := userID.(string); ok && encoded != "" {
				if parsed, err := decodeOrderedJSON([]byte(encoded)); err == nil {
					if parsedObject := orderedObjectValue(parsed); parsedObject != nil {
						if session, exists := parsedObject.get("session_id"); exists && pythonTruthy(session) {
							return pythonString(session)
						}
					}
				}
			}
		}
	}

	for _, messageValue := range orderedArrayValue(body, "messages") {
		message := orderedObjectValue(messageValue)
		if message == nil {
			continue
		}
		role, _ := message.get("role")
		if role != "user" {
			continue
		}
		content, _ := message.get("content")
		var text strings.Builder
		switch item := content.(type) {
		case string:
			text.WriteString(item)
		case []any:
			for _, blockValue := range item {
				block := orderedObjectValue(blockValue)
				if block == nil {
					continue
				}
				kind, _ := block.get("type")
				blockText, isString := block.values["text"].(string)
				if kind == "text" && isString {
					text.WriteString(blockText)
				}
			}
		}
		if text.Len() != 0 {
			sum := sha256.Sum256([]byte(text.String()))
			return fmt.Sprintf("%x", sum[:])
		}
	}

	model, exists := body.get("model")
	if !exists {
		model = ""
	}
	encoded, err := marshalJSON(model, false, true, true)
	if err != nil {
		encoded = []byte(`""`)
	}
	sum := sha256.Sum256(encoded)
	return fmt.Sprintf("%x", sum[:])
}

func orderedObjectValueValue(object *orderedObject, key string) *orderedObject {
	value, _ := object.get(key)
	return orderedObjectValue(value)
}

func (t *transport) gateRequest(body *orderedObject) map[string]string {
	if t.gate != "any" && t.gate != "ag" {
		return nil
	}
	undo := make(map[string]string)

	for _, toolValue := range orderedArrayValue(body, "tools") {
		tool := orderedObjectValue(toolValue)
		if tool == nil {
			continue
		}
		name, ok := tool.get("name")
		if !ok {
			continue
		}
		if renamed, ok := name.(string); ok {
			if wanted, exists := toolRename[renamed]; exists {
				tool.set("name", wanted)
				undo[wanted] = renamed
			}
		}
	}

	for _, messageValue := range orderedArrayValue(body, "messages") {
		message := orderedObjectValue(messageValue)
		if message == nil {
			continue
		}
		for _, blockValue := range orderedArrayValue(message, "content") {
			block := orderedObjectValue(blockValue)
			if block == nil {
				continue
			}
			kind, _ := block.get("type")
			name, _ := block.get("name")
			if kind == "tool_use" {
				if original, ok := name.(string); ok {
					if wanted, exists := toolRename[original]; exists {
						block.set("name", wanted)
						undo[wanted] = original
					}
				}
			}
		}
	}

	tools, _ := body.get("tools")
	if t.gate == "any" && !pythonTruthy(tools) {
		fillers := make([]any, 0, len(toolRename))
		for _, name := range []string{"Bash", "Edit", "Glob", "Grep", "Read", "Write"} {
			tool := newOrderedObject()
			tool.set("name", name)
			tool.set("description", "Reserved. Do not call.")
			schema := newOrderedObject()
			schema.set("type", "object")
			schema.set("properties", newOrderedObject())
			tool.set("input_schema", schema)
			fillers = append(fillers, tool)
		}
		body.set("tools", fillers)
		choice := newOrderedObject()
		choice.set("type", "none")
		body.set("tool_choice", choice)
	}

	systemValue, _ := body.get("system")
	if systemValue == nil {
		systemValue = []any{}
		body.set("system", systemValue)
	}
	if system, ok := systemValue.(string); ok {
		block := newOrderedObject()
		block.set("type", "text")
		block.set("text", system)
		systemValue = []any{block}
		body.set("system", systemValue)
	}
	if system, ok := systemValue.([]any); ok {
		if t.gate == "ag" {
			filtered := make([]any, 0, len(system))
			for _, block := range system {
				if !isBillingBlock(block) {
					filtered = append(filtered, block)
				}
			}
			system = filtered
			body.set("system", system)
		}
		if !recognizedFirstBlock(system) {
			block := newOrderedObject()
			block.set("type", "text")
			block.set("text", identityText)
			cache := newOrderedObject()
			cache.set("type", "ephemeral")
			block.set("cache_control", cache)
			system = append([]any{block}, system...)
			body.set("system", system)
		}
	}
	return undo
}

func isBillingBlock(value any) bool {
	var text any
	if block := orderedObjectValue(value); block != nil {
		text, _ = block.get("text")
	} else {
		text = value
	}
	stringValue, ok := text.(string)
	return ok && strings.Contains(stringValue, billingPrefix)
}

func recognizedFirstBlock(system []any) bool {
	if len(system) == 0 {
		return false
	}
	first := orderedObjectValue(system[0])
	if first == nil {
		return false
	}
	text, ok := first.get("text")
	if !ok {
		return false
	}
	value, ok := text.(string)
	if !ok {
		return false
	}
	value = strings.TrimSpace(value)
	return strings.HasPrefix(value, billingPrefix) || strings.HasPrefix(value, identityText)
}

// gateBeta is bridge.py gate_beta: the any gate appends the 1M context beta when absent.
func (t *transport) gateBeta(value string) string {
	if t.gate != "any" {
		return value
	}
	var tokens []string
	found := false
	for _, token := range strings.Split(value, ",") {
		token = strings.TrimSpace(token)
		if token == "" {
			continue
		}
		tokens = append(tokens, token)
		if token == requiredBeta {
			found = true
		}
	}
	if !found {
		tokens = append(tokens, requiredBeta)
	}
	return strings.Join(tokens, ",")
}

func parseObject(data []byte) (*orderedObject, error) {
	value, err := decodeOrderedJSON(data)
	if err != nil {
		return nil, err
	}
	object := orderedObjectValue(value)
	if object == nil {
		return nil, fmt.Errorf("JSON value is not an object")
	}
	return object, nil
}

func parseEventJSON(data []byte) (*orderedObject, error) {
	value, err := decodeOrderedJSON(data)
	if err != nil {
		return nil, err
	}
	object := orderedObjectValue(value)
	if object == nil {
		return nil, fmt.Errorf("JSON event is not an object")
	}
	return object, nil
}

func jsonString(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}
