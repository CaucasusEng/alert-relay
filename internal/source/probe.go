package source

import (
	"bytes"
	"encoding/json"
	"slices"
)

// probeAlertLimit is how many leading elements of "alerts" a Probe inspects
// (: "any of the first 5 alerts").
const probeAlertLimit = 5

// probe is the Probe implementation: the top-level object kept as raw values
// plus the key sets of the first few alerts. It is immutable after NewProbe,
// so it is safe for concurrent use.
type probe struct {
	valid     bool
	top       map[string]json.RawMessage
	alertKeys []map[string]struct{}
}

var _ Probe = (*probe)(nil)

// NewProbe builds the Probe for body. It never fails: a body that is not a
// JSON object yields a probe whose Valid is false and whose other methods
// return the zero answer. Duplicate keys: last wins.
func NewProbe(body []byte) Probe {
	b, err := CheckObject(body)
	if err != nil {
		return &probe{}
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil || top == nil {
		return &probe{}
	}
	p := &probe{valid: true, top: top}
	if raw, ok := top["alerts"]; ok && isArray(raw) {
		p.alertKeys = leadingAlertKeys(raw)
	}
	return p
}

// leadingAlertKeys decodes the keys of the first probeAlertLimit elements of
// the JSON array raw. Elements that are not objects contribute an empty set.
func leadingAlertKeys(raw json.RawMessage) []map[string]struct{} {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if _, err := dec.Token(); err != nil { // the opening bracket
		return nil
	}
	var sets []map[string]struct{}
	for i := 0; i < probeAlertLimit && dec.More(); i++ {
		var el json.RawMessage
		if err := dec.Decode(&el); err != nil {
			break
		}
		set := map[string]struct{}{}
		if len(el) > 0 && el[0] == '{' {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(el, &fields); err == nil {
				for k := range fields {
					set[k] = struct{}{}
				}
			}
		}
		sets = append(sets, set)
	}
	return sets
}

func isArray(raw json.RawMessage) bool {
	return len(raw) > 0 && raw[0] == '['
}

// Valid reports whether the body decoded as a JSON object.
func (p *probe) Valid() bool { return p.valid }

// Has reports whether the top-level key is present, whatever its value.
func (p *probe) Has(key string) bool {
	_, ok := p.top[key]
	return ok
}

// String returns the top-level string value of key.
func (p *probe) String(key string) (string, bool) {
	raw, ok := p.top[key]
	if !ok || len(raw) == 0 || raw[0] != '"' {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

// IsNumber reports whether the top-level key holds a JSON number.
func (p *probe) IsNumber(key string) bool {
	raw, ok := p.top[key]
	if !ok || len(raw) == 0 {
		return false
	}
	c := raw[0]
	return c == '-' || (c >= '0' && c <= '9')
}

// IsArray reports whether the top-level key holds a JSON array.
func (p *probe) IsArray(key string) bool {
	raw, ok := p.top[key]
	return ok && isArray(raw)
}

// AnyAlertHasKey reports whether any of the first 5 alerts is an object
// containing any of keys.
func (p *probe) AnyAlertHasKey(keys ...string) bool {
	for _, set := range p.alertKeys {
		if slices.ContainsFunc(keys, func(k string) bool {
			_, ok := set[k]
			return ok
		}) {
			return true
		}
	}
	return false
}
