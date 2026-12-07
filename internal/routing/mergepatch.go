package routing

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
)

// ErrNotObject describes a rejected override: the router logs it when a
// destination override is not a JSON object and falls back to the endpoint destination.
var ErrNotObject = errors.New("routing: destination override is not a JSON object")

// MergePatch applies the RFC 7386 JSON merge patch to target and returns the
// result with sorted object keys and numbers kept verbatim:
//
//   - a patch that is not an object replaces the target outright;
//   - an object patch merges key by key, recursing into nested objects;
//   - a null value deletes the key (a missing key stays missing);
//   - a target that is empty, null or not an object is treated as {}.
//
// Nested objects that arrive through a patch have their own nulls removed, as
// the RFC specifies. It returns an error only for malformed JSON input.
func MergePatch(target, patch json.RawMessage) (json.RawMessage, error) {
	pv, err := decodeJSON(patch)
	if err != nil {
		return nil, fmt.Errorf("routing: merge patch: patch: %w", err)
	}
	pm, isObj := pv.(map[string]any)
	if !isObj {
		return encodeJSON(pv)
	}
	var tm map[string]any
	if len(bytes.TrimSpace(target)) > 0 {
		tv, err := decodeJSON(target)
		if err != nil {
			return nil, fmt.Errorf("routing: merge patch: target: %w", err)
		}
		tm, _ = tv.(map[string]any)
	}
	if tm == nil {
		tm = map[string]any{}
	}
	return encodeJSON(mergeObjects(tm, pm))
}

func mergeObjects(target, patch map[string]any) map[string]any {
	for k, v := range patch {
		switch pv := v.(type) {
		case nil:
			delete(target, k)
		case map[string]any:
			sub, _ := target[k].(map[string]any)
			if sub == nil {
				sub = map[string]any{}
			}
			target[k] = mergeObjects(sub, pv)
		default:
			target[k] = v
		}
	}
	return target
}

func decodeJSON(raw json.RawMessage) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, fmt.Errorf("decode JSON: %w", err)
	}
	if dec.More() {
		return nil, errors.New("trailing data after the JSON value")
	}
	return v, nil
}

// encodeJSON marshals v without HTML escaping (destinations are not HTML).
func encodeJSON(v any) (json.RawMessage, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, fmt.Errorf("encode JSON: %w", err)
	}
	return json.RawMessage(bytes.TrimRight(buf.Bytes(), "\n")), nil
}

// isJSONObject reports whether raw is a JSON object.
func isJSONObject(raw json.RawMessage) bool {
	s := bytes.TrimSpace(raw)
	return len(s) > 0 && s[0] == '{' && json.Valid(s)
}
