package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

type orderedObject struct {
	keys   []string
	values map[string]any
}

func newOrderedObject() *orderedObject {
	return &orderedObject{values: make(map[string]any)}
}

func (o *orderedObject) get(key string) (any, bool) {
	value, ok := o.values[key]
	return value, ok
}

func (o *orderedObject) set(key string, value any) {
	if o.values == nil {
		o.values = make(map[string]any)
	}
	if _, exists := o.values[key]; !exists {
		o.keys = append(o.keys, key)
	}
	o.values[key] = value
}

func (o *orderedObject) delete(key string) {
	if _, exists := o.values[key]; !exists {
		return
	}
	delete(o.values, key)
	for i, existing := range o.keys {
		if existing == key {
			copy(o.keys[i:], o.keys[i+1:])
			o.keys = o.keys[:len(o.keys)-1]
			return
		}
	}
}

func decodeOrderedJSON(data []byte) (any, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	value, err := decodeJSONValue(decoder)
	if err != nil {
		return nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			return nil, fmt.Errorf("unexpected data after JSON value")
		}
		return nil, err
	}
	return value, nil
}

func decodeJSONValue(decoder *json.Decoder) (any, error) {
	token, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	delimiter, ok := token.(json.Delim)
	if !ok {
		return token, nil
	}

	switch delimiter {
	case '{':
		object := newOrderedObject()
		for decoder.More() {
			keyToken, err := decoder.Token()
			if err != nil {
				return nil, err
			}
			key, ok := keyToken.(string)
			if !ok {
				return nil, fmt.Errorf("object key is not a string")
			}
			value, err := decodeJSONValue(decoder)
			if err != nil {
				return nil, err
			}
			object.set(key, value)
		}
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
		return object, nil
	case '[':
		var array []any
		for decoder.More() {
			value, err := decodeJSONValue(decoder)
			if err != nil {
				return nil, err
			}
			array = append(array, value)
		}
		if _, err := decoder.Token(); err != nil {
			return nil, err
		}
		return array, nil
	default:
		return nil, fmt.Errorf("unexpected JSON delimiter %q", delimiter)
	}
}

func marshalJSON(value any, compact, asciiOnly, sortKeys bool) ([]byte, error) {
	out, err := appendJSONValue(nil, value, compact, asciiOnly, sortKeys)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func appendJSONValue(dst []byte, value any, compact, asciiOnly, sortKeys bool) ([]byte, error) {
	switch item := value.(type) {
	case nil:
		return append(dst, "null"...), nil
	case bool:
		return strconv.AppendBool(dst, item), nil
	case string:
		return appendJSONString(dst, item, asciiOnly), nil
	case json.Number:
		if !json.Valid([]byte(item)) {
			return nil, fmt.Errorf("invalid JSON number %q", item)
		}
		return append(dst, item.String()...), nil
	case *orderedObject:
		dst = append(dst, '{')
		keys := item.keys
		if sortKeys {
			keys = append([]string(nil), keys...)
			sortStrings(keys)
		}
		for i, key := range keys {
			if i != 0 {
				dst = append(dst, ',')
				if !compact {
					dst = append(dst, ' ')
				}
			}
			dst = appendJSONString(dst, key, asciiOnly)
			dst = append(dst, ':')
			if !compact {
				dst = append(dst, ' ')
			}
			var err error
			dst, err = appendJSONValue(dst, item.values[key], compact, asciiOnly, sortKeys)
			if err != nil {
				return nil, err
			}
		}
		return append(dst, '}'), nil
	case []any:
		dst = append(dst, '[')
		for i, element := range item {
			if i != 0 {
				dst = append(dst, ',')
				if !compact {
					dst = append(dst, ' ')
				}
			}
			var err error
			dst, err = appendJSONValue(dst, element, compact, asciiOnly, sortKeys)
			if err != nil {
				return nil, err
			}
		}
		return append(dst, ']'), nil
	default:
		encoded, err := json.Marshal(item)
		if err != nil {
			return nil, err
		}
		return append(dst, encoded...), nil
	}
}

func appendJSONString(dst []byte, value string, asciiOnly bool) []byte {
	dst = append(dst, '"')
	for len(value) > 0 {
		r, size := utf8.DecodeRuneInString(value)
		value = value[size:]
		switch r {
		case '"', '\\':
			dst = append(dst, '\\', byte(r))
		case '\b':
			dst = append(dst, `\b`...)
		case '\f':
			dst = append(dst, `\f`...)
		case '\n':
			dst = append(dst, `\n`...)
		case '\r':
			dst = append(dst, `\r`...)
		case '\t':
			dst = append(dst, `\t`...)
		default:
			if r < 0x20 {
				dst = append(dst, `\u00`...)
				const hex = "0123456789abcdef"
				dst = append(dst, hex[byte(r)>>4], hex[byte(r)&0x0f])
			} else if asciiOnly && r > 0x7f {
				if r <= 0xffff {
					dst = appendUnicodeEscape(dst, uint16(r))
				} else {
					r -= 0x10000
					dst = appendUnicodeEscape(dst, uint16(0xd800+(r>>10)))
					dst = appendUnicodeEscape(dst, uint16(0xdc00+(r&0x3ff)))
				}
			} else {
				dst = utf8.AppendRune(dst, r)
			}
		}
	}
	return append(dst, '"')
}

func appendUnicodeEscape(dst []byte, value uint16) []byte {
	const hex = "0123456789abcdef"
	return append(dst, '\\', 'u',
		hex[(value>>12)&0xf], hex[(value>>8)&0xf],
		hex[(value>>4)&0xf], hex[value&0xf])
}

func sortStrings(values []string) {
	// Kept local so JSON ordering does not depend on any map iteration.
	for i := 1; i < len(values); i++ {
		for j := i; j > 0 && strings.Compare(values[j], values[j-1]) < 0; j-- {
			values[j], values[j-1] = values[j-1], values[j]
		}
	}
}

func cloneJSON(value any) any {
	switch item := value.(type) {
	case *orderedObject:
		clone := newOrderedObject()
		for _, key := range item.keys {
			clone.set(key, cloneJSON(item.values[key]))
		}
		return clone
	case []any:
		clone := make([]any, len(item))
		for i, element := range item {
			clone[i] = cloneJSON(element)
		}
		return clone
	default:
		return item
	}
}

func pythonTruthy(value any) bool {
	switch item := value.(type) {
	case nil:
		return false
	case bool:
		return item
	case string:
		return item != ""
	case json.Number:
		n, err := strconv.ParseFloat(item.String(), 64)
		return err != nil || n != 0
	case []any:
		return len(item) != 0
	case *orderedObject:
		return len(item.keys) != 0
	default:
		return true
	}
}

func pythonString(value any) string {
	switch item := value.(type) {
	case nil:
		return "None"
	case string:
		return item
	case bool:
		if item {
			return "True"
		}
		return "False"
	case json.Number:
		return item.String()
	default:
		encoded, err := marshalJSON(value, false, true, false)
		if err != nil {
			return fmt.Sprint(value)
		}
		return string(encoded)
	}
}

func orderedArray(value any) []any {
	array, _ := value.([]any)
	return array
}

func orderedObjectValue(value any) *orderedObject {
	object, _ := value.(*orderedObject)
	return object
}
