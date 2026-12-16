package omp

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"errors"
	"io"
	"strings"
)

// HistoryError describes a request that cannot safely be made portable.
type HistoryError struct {
	status        int
	code, message string
}

func (e *HistoryError) Error() string   { return e.code + ": " + e.message }
func (e *HistoryError) StatusCode() int { return e.status }

const maxBody = 64 << 20

const historicalReasoning = "[Historical reasoning — original text]"

var portableItems = map[string]bool{"message": true, "function_call": true, "function_call_output": true,
	"custom_tool_call": true, "custom_tool_call_output": true}

func errIncomplete() *HistoryError {
	return &HistoryError{400, "invalid_compressed_request", "Incomplete or trailing compressed request data."}
}

// decodeBody is also used at ingress, before the relay needs to read model.
// Decoding must not depend on whether a subsequently selected channel filters history.
func decodeBody(raw []byte, encoding string) ([]byte, *HistoryError) {
	if len(raw) > maxBody {
		return nil, &HistoryError{413, "request_too_large", "Request exceeds 64 MiB."}
	}
	enc := strings.ToLower(strings.TrimSpace(encoding))
	if enc == "" {
		enc = "identity"
	}
	switch enc {
	case "identity":
		return raw, nil
	case "gzip", "deflate":
	default:
		return nil, &HistoryError{415, "unsupported_content_encoding", "omp accepts identity, gzip or deflate requests."}
	}
	src := bytes.NewReader(raw) // implements flate.Reader, preventing read-ahead
	var zr io.Reader
	var err error
	if enc == "gzip" {
		var gz *gzip.Reader
		if gz, err = gzip.NewReader(src); err == nil {
			gz.Multistream(false)
			zr = gz
		}
	} else {
		zr, err = zlib.NewReader(src)
	}
	if err != nil {
		return nil, compressedError(err)
	}
	decoded, err := io.ReadAll(io.LimitReader(zr, maxBody+1))
	if len(decoded) > maxBody {
		return nil, &HistoryError{413, "request_too_large", "Decoded request exceeds 64 MiB."}
	}
	if err != nil {
		return nil, compressedError(err)
	}
	if src.Len() > 0 {
		return nil, errIncomplete()
	}
	return decoded, nil
}

func compressedError(err error) *HistoryError {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return errIncomplete()
	}
	return &HistoryError{400, "invalid_compressed_request", "Cannot decode compressed request."}
}

// FilterHistory makes full client-supplied history portable for one selected
// channel. It never modifies raw or current-generation/output options. Unchanged
// identity requests are returned byte-for-byte, without JSON re-encoding.
// messages selects Anthropic Messages rather than OpenAI Responses history.
func FilterHistory(raw []byte, encoding string, messages bool) ([]byte, *HistoryError) {
	decoded, ferr := decodeBody(raw, encoding)
	if ferr != nil {
		return nil, ferr
	}
	body, err := parseJSON(decoded, true)
	if err != nil || body.k != kObj {
		return nil, &HistoryError{400, "invalid_request_json", "History filter requires a JSON object request."}
	}
	if ferr = rejectHistoryReferences(body); ferr != nil {
		return nil, ferr
	}
	var changed bool
	if messages {
		changed, ferr = filterMessages(body)
	} else {
		changed, ferr = filterResponses(body)
	}
	if ferr != nil {
		return nil, ferr
	}
	if !changed {
		return decoded, nil
	}
	return encodeJSON(body), nil
}

func rejectHistoryReferences(body *value) *HistoryError {
	notNull := func(v *value) bool { return v != nil && v.k != kNull }
	if notNull(body.get("previous_response_id")) || notNull(body.get("conversation")) {
		return &HistoryError{400, "response_reference_not_portable",
			"Full message and tool history is required. Start a new session with a text summary instead of server references."}
	}
	if hasCompaction(body.get("context_management")) {
		return &HistoryError{400, "encrypted_compaction_disabled",
			"Automatic compaction is incompatible with portable history. Use a text summary and a new session."}
	}
	return nil
}

func compactionType(t string) bool {
	return t == "compaction" || t == "compaction_summary"
}

// Only context_management is traversed: similarly named business data in tools
// and message contents is not a history-control instruction.
func hasCompaction(v *value) bool {
	if v == nil {
		return false
	}
	if t, _ := v.get("type").str(); compactionType(t) || t == "compact" || strings.HasPrefix(t, "compact_") {
		return true
	}
	for _, item := range v.arr {
		if hasCompaction(item) {
			return true
		}
	}
	for _, field := range v.obj {
		if hasCompaction(field.val) {
			return true
		}
	}
	return false
}

func nonPortableHistory() *HistoryError {
	return &HistoryError{400, "encrypted_context_not_portable",
		"Compacted or encrypted context and item references cannot safely cross accounts. Start a new session with a text summary; context was not silently discarded."}
}

func rejectHistoryItem(item *value) *HistoryError {
	t, _ := item.get("type").str()
	if compactionType(t) || t == "item_reference" || (item.k == kObj && len(item.obj) == 1 && item.has("id")) {
		return nonPortableHistory()
	}
	return nil
}

func filterMessages(body *value) (bool, *HistoryError) {
	msgs := body.get("messages")
	if msgs == nil {
		return false, nil
	}
	if msgs.k != kArr {
		return false, &HistoryError{400, "invalid_messages", "Messages must be an array."}
	}
	cleaned := msgs.arr[:0]
	changed := false
	for _, m := range msgs.arr {
		content := m.get("content")
		if content == nil || content.k != kArr {
			cleaned = append(cleaned, m)
			continue
		}
		role, _ := m.get("role").str()
		kept := content.arr[:0]
		for _, blk := range content.arr {
			if ferr := rejectHistoryItem(blk); ferr != nil {
				return false, ferr
			}
			t, _ := blk.get("type").str()
			if role == "assistant" && (t == "thinking" || t == "redacted_thinking") {
				changed = true
				var texts []string
				for _, field := range blk.obj {
					if field.key == "thinking" || field.key == "text" {
						texts = appendReasoningText(texts, field.val)
					}
				}
				if len(texts) > 0 {
					kept = append(kept, objVal(member{"type", strVal("text")}, member{"text", strVal(markReasoning(texts))}))
				}
				continue
			}
			kept = append(kept, blk)
		}
		if len(kept) == 0 && len(content.arr) > 0 {
			continue // no invented text for a turn containing only opaque thinking
		}
		content.arr = kept
		cleaned = append(cleaned, m)
	}
	msgs.arr = cleaned
	return changed, nil
}

func filterResponses(body *value) (bool, *HistoryError) {
	in := body.get("input")
	if in == nil || in.k == kStr {
		return false, nil
	}
	if in.k != kArr {
		return false, &HistoryError{400, "invalid_input", "input must be a string or an array."}
	}
	cleaned := in.arr[:0]
	changed := false
	for _, item := range in.arr {
		if ferr := rejectHistoryItem(item); ferr != nil {
			return false, ferr
		}
		typ := item.get("type")
		t, typIsStr := typ.str()
		_, roleIsStr := item.get("role").str()
		implicitMsg := typ == nil && roleIsStr && item.has("content")
		if content := item.get("content"); (t == "message" || t == "reasoning" || implicitMsg) && content != nil && content.k == kArr {
			for _, blk := range content.arr {
				if ferr := rejectHistoryItem(blk); ferr != nil {
					return false, ferr
				}
			}
		}
		if t == "reasoning" {
			changed = true
			var texts []string
			for _, field := range item.obj {
				switch field.key {
				case "summary", "content", "reasoning_content", "reasoning_text":
					texts = appendReasoningText(texts, field.val)
				}
			}
			if len(texts) > 0 {
				text := objVal(member{"type", strVal("output_text")}, member{"text", strVal(markReasoning(texts))})
				cleaned = append(cleaned, objVal(member{"type", strVal("message")}, member{"role", strVal("assistant")},
					member{"content", &value{k: kArr, arr: []*value{text}}}))
			}
			continue
		}
		if truthy(item.get("encrypted_content")) {
			return false, nonPortableHistory()
		}
		if ((typIsStr && portableItems[t]) || implicitMsg) && item.has("id") {
			item.del("id")
			changed = true
		}
		cleaned = append(cleaned, item)
	}
	in.arr = cleaned
	return changed, nil
}

// Read only known text carriers within a reasoning item, in field/array order.
// Never interpret encrypted_content, signatures, IDs or arbitrary nested data.
func appendReasoningText(texts []string, v *value) []string {
	if v == nil {
		return texts
	}
	if s, ok := v.str(); ok {
		if s != "" {
			texts = append(texts, s)
		}
		return texts
	}
	for _, item := range v.arr {
		texts = appendReasoningText(texts, item)
	}
	for _, field := range v.obj {
		switch field.key {
		case "text", "summary", "content", "reasoning_content", "reasoning_text":
			texts = appendReasoningText(texts, field.val)
		}
	}
	return texts
}

func markReasoning(texts []string) string {
	return historicalReasoning + "\n\n" + strings.Join(texts, "\n\n")
}
