package store

import (
	"encoding/json"
	"fmt"
)

// EncodeTags returns the value of a nullable JSON "tags" column: nil (SQL
// NULL) for no tags, otherwise the JSON object text. Both dialects use it.
func EncodeTags(tags map[string]string) (any, error) {
	if len(tags) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(tags)
	if err != nil {
		return nil, fmt.Errorf("store: encode tags: %w", err)
	}
	return string(raw), nil
}

// DecodeTags is the inverse of EncodeTags: NULL and "" give nil.
func DecodeTags(raw *string) (map[string]string, error) {
	if raw == nil || *raw == "" || *raw == "null" {
		return nil, nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(*raw), &m); err != nil {
		return nil, fmt.Errorf("store: decode tags: %w", err)
	}
	if len(m) == 0 {
		return nil, nil
	}
	return m, nil
}
