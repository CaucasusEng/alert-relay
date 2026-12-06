package config

import (
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// fieldKind is the schema-level kind of a configuration leaf.
type fieldKind int

const (
	kindString fieldKind = iota
	kindBool
	kindInt
	kindFloat
	kindDuration
	kindStringSlice
	kindSecret    // secrets.Secret: file/env only, no flag
	kindSecretMap // map[string]secrets.Secret: file/env only, no flag
)

func (k fieldKind) String() string {
	switch k {
	case kindString:
		return "string"
	case kindBool:
		return "bool"
	case kindInt:
		return "int"
	case kindFloat:
		return "float"
	case kindDuration:
		return "duration"
	case kindStringSlice:
		return "[]string"
	case kindSecret:
		return "secret string"
	case kindSecretMap:
		return "map[string]secret"
	}
	return "unknown"
}

// secretBearing reports whether the kind carries a secret (no flag, redacted).
func (k fieldKind) secretBearing() bool { return k == kindSecret || k == kindSecretMap }

// field describes one configuration leaf discovered by walking Config.
type field struct {
	Path     string // dotted koanf key, e.g. "queue.backoff.initial"
	Kind     fieldKind
	Validate string // validate tag, informational
}

var (
	durationType = reflect.TypeFor[time.Duration]()
	secretType   = reflect.TypeFor[secrets.Secret]()
)

// schema returns every configuration leaf in declaration order. It is derived
// from the struct tags, so it can never drift from Config.
func schema() []field {
	var out []field
	walk(reflect.TypeFor[Config](), "", &out)
	return out
}

func walk(t reflect.Type, prefix string, out *[]field) {
	for sf := range t.Fields() {
		name := sf.Tag.Get("koanf")
		if name == "" || name == "-" {
			continue
		}
		path := name
		if prefix != "" {
			path = prefix + "." + name
		}
		ft := sf.Type
		switch {
		case ft == durationType:
			*out = append(*out, field{path, kindDuration, sf.Tag.Get("validate")})
		case ft == secretType:
			*out = append(*out, field{path, kindSecret, sf.Tag.Get("validate")})
		case ft.Kind() == reflect.Struct:
			walk(ft, path, out)
		case ft.Kind() == reflect.Map && ft.Elem() == secretType:
			*out = append(*out, field{path, kindSecretMap, sf.Tag.Get("validate")})
		case ft.Kind() == reflect.Slice && ft.Elem().Kind() == reflect.String:
			*out = append(*out, field{path, kindStringSlice, sf.Tag.Get("validate")})
		case ft.Kind() == reflect.String:
			*out = append(*out, field{path, kindString, sf.Tag.Get("validate")})
		case ft.Kind() == reflect.Bool:
			*out = append(*out, field{path, kindBool, sf.Tag.Get("validate")})
		case ft.Kind() == reflect.Int:
			*out = append(*out, field{path, kindInt, sf.Tag.Get("validate")})
		case ft.Kind() == reflect.Float64:
			*out = append(*out, field{path, kindFloat, sf.Tag.Get("validate")})
		default:
			panic("config: unsupported field type for key " + path + ": " + ft.String())
		}
	}
}

// Keys returns every configuration key (dotted path) in declaration order.
// crypto.keys is listed as a single map-valued key.
func Keys() []string {
	fs := schema()
	out := make([]string, len(fs))
	for i, f := range fs {
		out[i] = f.Path
	}
	return out
}

// SecretKeys returns the keys that carry secrets: they have no flag and are
// redacted in dumps.
func SecretKeys() []string {
	var out []string
	for _, f := range schema() {
		if f.Kind.secretBearing() {
			out = append(out, f.Path)
		}
	}
	sort.Strings(out)
	return out
}

// schemaIndex maps a dotted key to its field.
func schemaIndex() map[string]field {
	fs := schema()
	idx := make(map[string]field, len(fs))
	for _, f := range fs {
		idx[f.Path] = f
	}
	return idx
}

// EnvName returns the environment variable for a dotted key: ALERT_RELAY_ plus
// the key upper-cased with "." replaced by "__".
func EnvName(key string) string {
	return EnvPrefix + strings.ToUpper(strings.ReplaceAll(key, ".", "__"))
}
