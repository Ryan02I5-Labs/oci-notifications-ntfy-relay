package event

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

// object is a JSON object whose fields may be missing or have an unexpected type. A
// notification with one odd field must still be shown.
type object map[string]any

func parseObject(body []byte) (object, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber() // float64 would change a timestamp in milliseconds.
	var parsed object
	if err := decoder.Decode(&parsed); err != nil {
		return nil, err
	}
	if parsed == nil {
		return nil, errors.New("the payload is null, not an object")
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("the payload has text after the object")
	}
	return parsed, nil
}

// str returns the trimmed string in a field, or "" when it holds anything else.
func (o object) str(key string) string {
	value, _ := o[key].(string)
	return strings.TrimSpace(value)
}

func (o object) object(key string) object {
	value, _ := o[key].(map[string]any)
	return value
}

// first returns the first object in a list field.
func (o object) first(key string) object {
	items, _ := o[key].([]any)
	for _, item := range items {
		if value, ok := item.(map[string]any); ok {
			return value
		}
	}
	return nil
}

func trimPrefixFold(value, prefix string) string {
	if len(value) >= len(prefix) && strings.EqualFold(value[:len(prefix)], prefix) {
		value = value[len(prefix):]
	}
	return strings.TrimSpace(value)
}

func firstRunes(value string, limit int) string {
	for i := range value {
		if limit == 0 {
			return value[:i]
		}
		limit--
	}
	return value
}
