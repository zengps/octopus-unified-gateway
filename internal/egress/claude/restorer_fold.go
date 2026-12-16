package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

type heldArguments struct {
	name  string
	parts []string
}

type responseRestorer struct {
	undo      map[string]string
	streaming bool
	restored  int
	buffer    []byte
	frame     [][]byte
	args      map[string]*heldArguments
}

func newResponseRestorer(undo map[string]string, streaming bool) *responseRestorer {
	return &responseRestorer{
		undo:      undo,
		streaming: streaming,
		args:      make(map[string]*heldArguments),
	}
}

func (r *responseRestorer) feed(chunk []byte) []byte {
	if !r.streaming {
		r.buffer = append(r.buffer, chunk...)
		return nil
	}
	r.buffer = append(r.buffer, chunk...)
	var output []byte
	for {
		index := bytes.IndexByte(r.buffer, '\n')
		if index < 0 {
			break
		}
		line := bytes.TrimRight(r.buffer[:index], "\r")
		r.buffer = r.buffer[index+1:]
		line = append([]byte(nil), line...)
		if len(bytes.TrimSpace(line)) == 0 {
			if len(r.frame) != 0 {
				output = append(output, r.emit(r.frame)...)
				r.frame = nil
			}
			continue
		}
		if bytes.HasPrefix(line, []byte("event:")) && frameHasData(r.frame) {
			output = append(output, r.emit(r.frame)...)
			r.frame = nil
		}
		r.frame = append(r.frame, line)
	}
	return output
}

func (r *responseRestorer) finish() []byte {
	if !r.streaming {
		raw := r.buffer
		r.buffer = nil
		value, err := decodeOrderedJSON(raw)
		if err != nil {
			return raw
		}
		if r.restore(value) == 0 {
			return raw
		}
		encoded, err := marshalJSON(value, false, false, false)
		if err != nil {
			return raw
		}
		return encoded
	}

	if len(bytes.TrimSpace(r.buffer)) != 0 {
		line := bytes.TrimRight(r.buffer, "\r")
		r.frame = append(r.frame, append([]byte(nil), line...))
	}
	r.buffer = nil
	if len(r.frame) == 0 {
		return nil
	}
	output := r.emit(r.frame)
	r.frame = nil
	return output
}

func (r *responseRestorer) restore(value any) int {
	changed := r.restoreTree(value)
	r.restored += changed
	return changed
}

func (r *responseRestorer) restoreTree(value any) int {
	changed := 0
	switch item := value.(type) {
	case *orderedObject:
		kind, _ := item.get("type")
		name, _ := item.get("name")
		if kind == "tool_use" {
			if sent, ok := name.(string); ok {
				if original, exists := r.undo[sent]; exists {
					item.set("name", original)
					changed++
					if table := argumentRename[original]; table != nil {
						args := orderedObjectValueValue(item, "input")
						if args != nil {
							for upstream, caller := range table {
								if upstreamValue, exists := args.get(upstream); exists {
									if _, already := args.get(caller); !already {
										args.delete(upstream)
										args.set(caller, upstreamValue)
									}
								}
							}
						}
					}
				}
			}
		}
		keys := append([]string(nil), item.keys...)
		for _, key := range keys {
			changed += r.restoreTree(item.values[key])
		}
	case []any:
		for _, child := range item {
			changed += r.restoreTree(child)
		}
	}
	return changed
}

func (r *responseRestorer) emit(lines [][]byte) []byte {
	dataLine := firstDataLine(lines)
	if dataLine == nil {
		return joinSSEFrame(lines)
	}

	object, err := parseEventJSON(bytes.TrimSpace(dataLine[len("data:"):]))
	if err != nil {
		return joinSSEFrame(lines)
	}
	changed := r.restore(object)
	heldFrames, drop := r.holdArguments(object)
	if drop {
		return nil
	}
	if changed == 0 && len(heldFrames) == 0 {
		return joinSSEFrame(lines)
	}

	head := make([][]byte, 0, len(lines))
	for _, line := range lines {
		if !bytes.HasPrefix(line, []byte("data:")) {
			head = append(head, line)
		}
	}
	encoded, err := marshalJSON(object, false, false, false)
	if err != nil {
		return joinSSEFrame(lines)
	}
	current := append(head, append([]byte("data: "), encoded...))
	var output []byte
	for _, frame := range heldFrames {
		output = append(output, joinSSEFrame(frame)...)
	}
	return append(output, joinSSEFrame(current)...)
}

func (r *responseRestorer) holdArguments(event *orderedObject) ([][][]byte, bool) {
	kind, _ := event.get("type")
	index, _ := event.get("index")
	key := eventIndexKey(index)

	switch kind {
	case "content_block_start":
		block, _ := event.get("content_block")
		content := orderedObjectValue(block)
		if content != nil {
			contentType, _ := content.get("type")
			name, _ := content.get("name")
			if contentType == "tool_use" {
				if toolName, ok := name.(string); ok && argumentRename[toolName] != nil {
					r.args[key] = &heldArguments{name: toolName}
				}
			}
		}
		return nil, false

	case "content_block_delta":
		if held := r.args[key]; held != nil {
			delta := orderedObjectValueValue(event, "delta")
			if delta != nil {
				deltaType, _ := delta.get("type")
				if deltaType == "input_json_delta" {
					partial, _ := delta.get("partial_json")
					if pythonTruthy(partial) {
						held.parts = append(held.parts, pythonString(partial))
					} else {
						held.parts = append(held.parts, "")
					}
					return nil, true
				}
			}
		}
		return nil, false

	case "content_block_stop":
		held := r.args[key]
		if held == nil {
			return nil, false
		}
		delete(r.args, key)
		raw := strings.Join(held.parts, "")
		if raw == "" {
			return nil, false
		}

		partialText := raw
		if parsed, err := decodeOrderedJSON([]byte(raw)); err == nil {
			if arguments := orderedObjectValue(parsed); arguments != nil {
				for upstream, caller := range argumentRename[held.name] {
					if value, exists := arguments.get(upstream); exists {
						if _, already := arguments.get(caller); !already {
							arguments.delete(upstream)
							arguments.set(caller, value)
						}
					}
				}
			}
			if encoded, encodeErr := marshalJSON(parsed, false, false, false); encodeErr == nil {
				partialText = string(encoded)
			}
		}

		delta := newOrderedObject()
		delta.set("type", "input_json_delta")
		delta.set("partial_json", partialText)
		frame := newOrderedObject()
		frame.set("type", "content_block_delta")
		frame.set("index", index)
		frame.set("delta", delta)
		encoded, err := marshalJSON(frame, false, false, false)
		if err != nil {
			return nil, false
		}
		return [][][]byte{{
			[]byte("event: content_block_delta"),
			append([]byte("data: "), encoded...),
		}}, false
	}
	return nil, false
}

func eventIndexKey(value any) string {
	switch item := value.(type) {
	case nil:
		return "null"
	case string:
		return "s:" + item
	case bool:
		return "b:" + strconv.FormatBool(item)
	default:
		return fmt.Sprintf("%T:%v", value, value)
	}
}

func frameHasData(lines [][]byte) bool {
	return firstDataLine(lines) != nil
}

func firstDataLine(lines [][]byte) []byte {
	for _, line := range lines {
		if bytes.HasPrefix(line, []byte("data:")) {
			return line
		}
	}
	return nil
}

func joinSSEFrame(lines [][]byte) []byte {
	if len(lines) == 0 {
		return nil
	}
	var output []byte
	for i, line := range lines {
		if i != 0 {
			output = append(output, '\n')
		}
		output = append(output, line...)
	}
	return append(output, '\n', '\n')
}

func foldAnthropicSSE(raw []byte) (*orderedObject, bool) {
	normalized := bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	lines := bytes.Split(normalized, []byte("\n"))

	var message *orderedObject
	blocks := make(map[int]*orderedObject)
	var blockOrder []int
	openBlocks := make(map[int]bool)
	finished := false

	for _, rawLine := range lines {
		line := bytes.TrimSpace(rawLine)
		if !bytes.HasPrefix(line, []byte("data:")) {
			continue
		}
		payload := bytes.TrimSpace(line[len("data:"):])
		if len(payload) == 0 || bytes.Equal(payload, []byte("[DONE]")) {
			continue
		}

		event, err := parseEventJSON(payload)
		if err != nil {
			return nil, false
		}
		kind, _ := event.get("type")

		switch kind {
		case "message_start":
			candidate := orderedObjectValueValue(event, "message")
			if candidate != nil {
				message = cloneJSON(candidate).(*orderedObject)
				message.set("content", []any{})
			}

		case "content_block_start":
			index, ok := eventIndex(event)
			block := orderedObjectValueValue(event, "content_block")
			if ok && block != nil {
				blocks[index] = cloneJSON(block).(*orderedObject)
				blockOrder = append(blockOrder, index)
				openBlocks[index] = true
			}

		case "content_block_delta":
			index, ok := eventIndex(event)
			block := blocks[index]
			delta := orderedObjectValueValue(event, "delta")
			if !ok || block == nil || delta == nil {
				continue
			}
			deltaType, _ := delta.get("type")
			switch deltaType {
			case "text_delta":
				if !appendEventString(block, "text", delta, "text") {
					return nil, false
				}
			case "thinking_delta":
				if !appendEventString(block, "thinking", delta, "thinking") {
					return nil, false
				}
			case "input_json_delta":
				if !appendEventString(block, "_input_json", delta, "partial_json") {
					return nil, false
				}
			case "signature_delta":
				if !appendEventString(block, "signature", delta, "signature") {
					return nil, false
				}
			}

		case "content_block_stop":
			index, ok := eventIndex(event)
			if ok {
				delete(openBlocks, index)
			}

		case "message_stop":
			finished = true

		case "error":
			return nil, false

		case "message_delta":
			if message != nil {
				delta := orderedObjectValueValue(event, "delta")
				if delta != nil {
					for _, key := range []string{"stop_reason", "stop_sequence"} {
						if value, exists := delta.get(key); exists {
							message.set(key, value)
						}
					}
				}
				if usage := orderedObjectValueValue(event, "usage"); usage != nil {
					messageUsage := orderedObjectValueValue(message, "usage")
					if messageUsage == nil {
						messageUsage = newOrderedObject()
						message.set("usage", messageUsage)
					}
					for _, key := range usage.keys {
						messageUsage.set(key, usage.values[key])
					}
				}
			}
		}
	}

	if message == nil || !finished || len(openBlocks) != 0 {
		return nil, false
	}

	content := make([]any, 0, len(blockOrder))
	for _, index := range blockOrder {
		block := blocks[index]
		if rawInput, exists := block.get("_input_json"); exists {
			block.delete("_input_json")
			inputText, ok := rawInput.(string)
			if !ok {
				return nil, false
			}
			input, err := decodeOrderedJSON([]byte(inputText))
			if err != nil {
				return nil, false
			}
			block.set("input", input)
		}
		content = append(content, block)
	}
	message.set("content", content)
	return message, true
}

func eventIndex(event *orderedObject) (int, bool) {
	value, ok := event.get("index")
	if !ok {
		return 0, false
	}
	number, ok := value.(json.Number)
	if !ok {
		return 0, false
	}
	index, err := strconv.Atoi(number.String())
	return index, err == nil
}

func appendEventString(block *orderedObject, blockKey string, delta *orderedObject, deltaKey string) bool {
	existing, exists := block.get(blockKey)
	if !exists {
		existing = ""
	}
	old, ok := existing.(string)
	if !ok {
		return false
	}
	value, _ := delta.get(deltaKey)
	if !pythonTruthy(value) {
		value = ""
	}
	block.set(blockKey, old+pythonString(value))
	return true
}
