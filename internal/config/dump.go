package config

import (
	"fmt"
	"reflect"
	"time"

	"github.com/knadh/koanf/parsers/yaml"

	"github.com/NoobforAl/alert-relay/internal/secrets"
)

// Redacted returns the effective configuration as a nested map with every
// secret replaced by "[REDACTED]" (an unset secret stays ""), durations as Go
// duration strings. Keys sort alphabetically when marshalled.
func (c *Config) Redacted() map[string]any {
	return redactStruct(reflect.ValueOf(c).Elem())
}

// DumpYAML renders Redacted as YAML (the output of `config check`).
func (c *Config) DumpYAML() ([]byte, error) {
	b, err := yaml.Parser().Marshal(c.Redacted())
	if err != nil {
		return nil, fmt.Errorf("marshal config: %w", err)
	}
	return b, nil
}

func redactStruct(v reflect.Value) map[string]any {
	out := map[string]any{}
	t := v.Type()
	for i := range t.NumField() {
		name := t.Field(i).Tag.Get("koanf")
		if name == "" {
			continue
		}
		out[name] = redactValue(v.Field(i))
	}
	return out
}

func redactValue(v reflect.Value) any {
	switch v.Type() {
	case durationType:
		return time.Duration(v.Int()).String()
	case secretType:
		if v.String() == "" {
			return ""
		}
		return secrets.Secret("").String()
	}
	switch v.Kind() {
	case reflect.Struct:
		return redactStruct(v)
	case reflect.Map:
		m := map[string]any{}
		for _, k := range v.MapKeys() {
			if v.MapIndex(k).String() == "" {
				m[k.String()] = ""
			} else {
				m[k.String()] = secrets.Secret("").String()
			}
		}
		return m
	case reflect.Slice:
		s := make([]any, v.Len())
		for i := range s {
			s[i] = v.Index(i).Interface()
		}
		return s
	}
	return v.Interface()
}

// SecretValues returns every non-empty secret value (DSN, metrics token, Redis
// password, password hash, encryption keys) so the caller can register them with the log
// redactor.
func (c *Config) SecretValues() []string {
	var out []string
	add := func(s secrets.Secret) {
		if s != "" {
			out = append(out, s.Reveal())
		}
	}
	add(c.Database.DSN)
	add(c.Metrics.Token)
	add(c.Queue.Redis.Password)
	add(c.Admin.PasswordHash)
	for _, k := range c.Crypto.Keys {
		add(k)
	}
	return out
}
