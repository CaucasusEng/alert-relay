package source

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// This file holds the tolerant JSON field types shared by every parser:
// a sender may send a number where a string is documented, a null, or a
// garbage timestamp, and none of that may fail a parse. All UnmarshalJSON
// methods here never return an error; callers must have validated the whole
// document with CheckObject first, so the raw values they see are well formed.

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// CheckObject validates that body is a single JSON object and returns it
// without a leading UTF-8 byte order mark and surrounding whitespace. Every
// failure wraps ErrInvalidPayload with a short, payload-free reason.
func CheckObject(body []byte) ([]byte, error) {
	b := bytes.TrimPrefix(body, utf8BOM)
	b = bytes.TrimSpace(b)
	switch {
	case len(b) == 0:
		return nil, fmt.Errorf("%w: empty body", ErrInvalidPayload)
	case !json.Valid(b):
		return nil, fmt.Errorf("%w: not valid JSON", ErrInvalidPayload)
	case b[0] != '{':
		return nil, fmt.Errorf("%w: not a JSON object", ErrInvalidPayload)
	}
	return b, nil
}

// SanitizeUTF8 replaces invalid UTF-8 sequences in s with U+FFFD. The JSON
// decoder already does this for string literals; the helper exists for values
// assembled from other sources (and as a last line of defence).
func SanitizeUTF8(s string) string {
	return strings.ToValidUTF8(s, "�")
}

// StringifyRaw renders one raw JSON value as plain text: strings are
// unquoted, numbers and booleans keep their literal text, null is "" and
// objects or arrays become their compact JSON text.
func StringifyRaw(raw []byte) string {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return ""
	}
	switch raw[0] {
	case '"':
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return ""
		}
		return SanitizeUTF8(s)
	case 'n': // null
		return ""
	case '{', '[':
		var buf bytes.Buffer
		if err := json.Compact(&buf, raw); err != nil {
			return ""
		}
		return SanitizeUTF8(buf.String())
	default: // number, true, false
		return SanitizeUTF8(string(raw))
	}
}

// FlexString accepts a JSON string, number or boolean and yields its text.
// null, objects and arrays yield "" (the value is not an error).
type FlexString string

// UnmarshalJSON implements json.Unmarshaler. It never fails.
func (s *FlexString) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) > 0 && (b[0] == '{' || b[0] == '[') {
		*s = ""
		return nil
	}
	*s = FlexString(StringifyRaw(b))
	return nil
}

// String returns the text value.
func (s FlexString) String() string { return string(s) }

// FlexInt64 accepts a JSON number or a numeric string. Fractions are
// truncated; anything else (and out-of-range values) yields 0.
type FlexInt64 int64

// UnmarshalJSON implements json.Unmarshaler. It never fails.
func (n *FlexInt64) UnmarshalJSON(b []byte) error {
	*n = 0
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return nil
	}
	var text string
	switch b[0] {
	case '"':
		if err := json.Unmarshal(b, &text); err != nil {
			return nil
		}
		text = strings.TrimSpace(text)
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		text = string(b)
	default:
		return nil
	}
	if i, err := strconv.ParseInt(text, 10, 64); err == nil {
		*n = FlexInt64(i)
		return nil
	}
	if f, err := strconv.ParseFloat(text, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) &&
		f > -9.2e18 && f < 9.2e18 {
		*n = FlexInt64(f)
	}
	return nil
}

// Int64 returns the numeric value.
func (n FlexInt64) Int64() int64 { return int64(n) }

// FlexTime parses an RFC 3339 timestamp (fractional seconds allowed, a
// missing zone is read as UTC). Any failure, a non-string value and every
// instant in year 1 or earlier (the "0001-01-01T00:00:00Z" not-ended marker)
// yield the zero time. A parsed time is converted to UTC.
type FlexTime time.Time

// noZoneLayout is RFC 3339 without a zone designator.
const noZoneLayout = "2006-01-02T15:04:05.999999999"

// UnmarshalJSON implements json.Unmarshaler. It never fails.
func (t *FlexTime) UnmarshalJSON(b []byte) error {
	*t = FlexTime{}
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '"' {
		return nil
	}
	var text string
	if err := json.Unmarshal(b, &text); err != nil {
		return nil
	}
	*t = FlexTime(ParseTime(text))
	return nil
}

// Time returns the parsed instant (zero when absent or invalid).
func (t FlexTime) Time() time.Time { return time.Time(t) }

// ParseTime implements the FlexTime rules for one string.
func ParseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		parsed, err = time.Parse(noZoneLayout, s)
		if err != nil {
			return time.Time{}
		}
	}
	parsed = parsed.UTC()
	if parsed.Year() <= 1 {
		return time.Time{}
	}
	return parsed
}

// StringMap is a JSON object whose values are stringified (see
// StringifyRaw), so labels and annotations may carry numbers, booleans or null.
// Anything that is not an object yields an empty map. Duplicate keys: last wins.
type StringMap map[string]string

// UnmarshalJSON implements json.Unmarshaler. It never fails and never leaves
// the map nil.
func (m *StringMap) UnmarshalJSON(b []byte) error {
	out := StringMap{}
	*m = out
	b = bytes.TrimSpace(b)
	if len(b) == 0 || b[0] != '{' {
		return nil
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(b, &raw); err != nil {
		return nil
	}
	for k, v := range raw {
		out[SanitizeUTF8(k)] = StringifyRaw(v)
	}
	return nil
}

// Map returns the value as a plain map; it is never nil.
func (m StringMap) Map() map[string]string {
	if m == nil {
		return map[string]string{}
	}
	return m
}
