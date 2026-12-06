package config

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/env/v2"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/providers/posflag"
	"github.com/knadh/koanf/providers/structs"
	"github.com/knadh/koanf/v2"
	"github.com/spf13/pflag"
)

// DefaultConfigFile is read when neither --config nor ALERT_RELAY_CONFIG is
// given; a missing default file is not an error.
const DefaultConfigFile = "./config.yaml"

// Error carries every problem found while loading or validating the
// configuration, each as "path: reason". Messages never contain secret values.
type Error struct {
	Problems []string
}

// Error joins the problems, one per line.
func (e *Error) Error() string {
	return "invalid configuration:\n  " + strings.Join(e.Problems, "\n  ")
}

// LoadOptions tunes Load; the zero value reads the real environment.
type LoadOptions struct {
	// Environ replaces os.Environ (tests).
	Environ func() []string
	// ConfigFile forces the config file path (treated as explicitly given).
	ConfigFile string
	// DSNCheck is an optional stricter parser for database.dsn (the app wires
	// pgxpool.ParseConfig; config may not import pgx).
	DSNCheck func(dsn string) error
}

// Load builds the effective configuration: defaults < file < environment <
// flags, strict decode (unknown keys fail), then validation. fs may be nil.
// When fs is given it must already be parsed. All problems are reported
// together in a *Error.
func Load(fs *pflag.FlagSet, o LoadOptions) (*Config, error) {
	environ := o.Environ
	if environ == nil {
		environ = osEnviron
	}
	idx := schemaIndex()
	var problems []string
	k := koanf.New(".")

	if err := k.Load(structs.Provider(DefaultConfig(), "koanf"), nil); err != nil {
		return nil, fmt.Errorf("load defaults: %w", err)
	}

	// File.
	path, explicit := o.ConfigFile, o.ConfigFile != ""
	if !explicit && fs != nil {
		if f := fs.Lookup(FlagConfig); f != nil && f.Changed {
			path, explicit = f.Value.String(), true
		}
	}
	if !explicit {
		for _, kv := range environ() {
			if v, ok := strings.CutPrefix(kv, EnvConfigFile+"="); ok && v != "" {
				path, explicit = v, true
			}
		}
	}
	if !explicit {
		path = DefaultConfigFile
	}
	if _, err := os.Stat(path); err != nil {
		if explicit || !errors.Is(err, os.ErrNotExist) {
			problems = append(problems, fmt.Sprintf("config file %q: %s", path, errReason(err)))
		}
	} else {
		fk := koanf.New(".")
		if err := fk.Load(file.Provider(path), yaml.Parser()); err != nil {
			problems = append(problems, fmt.Sprintf("config file %q: %s", path, errReason(err)))
		} else {
			problems = append(problems, sectionProblems(fk.Raw(), idx, "")...)
			_ = k.Load(file.Provider(path), yaml.Parser())
		}
	}

	// Environment.
	var envProblems []string
	envProv := env.Provider(".", env.Opt{
		Prefix:        EnvPrefix,
		EnvironFunc:   environ,
		TransformFunc: envTransformer(idx, &envProblems),
	})
	if err := k.Load(envProv, nil); err != nil {
		return nil, fmt.Errorf("load environment: %w", err)
	}
	problems = append(problems, envProblems...)

	// Flags (only the ones the user set; secret keys have none).
	if fs != nil {
		fp := posflag.ProviderWithFlag(fs, ".", k, func(f *pflag.Flag) (string, any) {
			if _, ok := idx[f.Name]; !ok {
				return "", nil // --config and friends are not config keys
			}
			return f.Name, posflag.FlagVal(fs, f)
		})
		if err := k.Load(fp, nil); err != nil {
			return nil, fmt.Errorf("load flags: %w", err)
		}
	}

	cfg := &Config{}
	dc := &mapstructure.DecoderConfig{
		TagName:          "koanf",
		ErrorUnused:      true,  // unknown keys in file/env/flags fail startup
		WeaklyTypedInput: false, // env values are coerced by the schema-aware transform
		Result:           cfg,
		DecodeHook: mapstructure.ComposeDecodeHookFunc(
			mapstructure.StringToTimeDurationHookFunc(), // "10s", "336h"
			mapstructure.StringToSliceHookFunc(","),     // env/flag lists
			mapstructure.TextUnmarshallerHookFunc(),     // secrets.Secret
		),
	}
	if err := k.UnmarshalWithConf("", cfg, koanf.UnmarshalConf{Tag: "koanf", DecoderConfig: dc}); err != nil {
		problems = append(problems, decodeProblems(err)...)
	}

	if len(problems) > 0 {
		return nil, &Error{Problems: problems}
	}
	if err := cfg.validate(o.DSNCheck); err != nil {
		return nil, err
	}
	return cfg, nil
}

// errReason strips the path from filesystem errors (the caller prints it).
func errReason(err error) string {
	if pe, ok := errors.AsType[*os.PathError](err); ok {
		return pe.Err.Error()
	}
	return err.Error()
}

// decodeProblems flattens a mapstructure error tree into "path: reason"
// lines. mapstructure's own messages do not echo values.
func decodeProblems(err error) []string {
	var out []string
	var walkErr func(error)
	walkErr = func(e error) {
		if e == nil {
			return
		}
		if j, ok := e.(interface{ Unwrap() []error }); ok { //nolint:errorlint // walking the tree
			for _, c := range j.Unwrap() {
				walkErr(c)
			}
			return
		}
		if de, ok := errors.AsType[*mapstructure.DecodeError](e); ok {
			out = append(out, decodeErrLines(de.Name(), de.Unwrap())...)
			return
		}
		out = append(out, "config: "+e.Error())
	}
	walkErr(err)
	return out
}

func decodeErrLines(name string, inner error) []string {
	var lines []string
	msg := inner.Error()
	if after, ok := strings.CutPrefix(msg, "has invalid keys: "); ok {
		for key := range strings.SplitSeq(after, ", ") {
			p := key
			if name != "" {
				p = name + "." + key
			}
			lines = append(lines, p+": unknown key")
		}
		return lines
	}
	var uc *mapstructure.UnconvertibleTypeError
	var pe *mapstructure.ParseError
	switch {
	case errors.As(inner, &uc):
		msg = fmt.Sprintf("has the wrong type (expected %s)", uc.Expected.Type())
	case errors.As(inner, &pe):
		msg = fmt.Sprintf("is not a valid %s", pe.Expected.Type())
	}
	if name == "" {
		name = "config"
	}
	return []string{name + ": " + msg}
}

// sectionProblems reports file values that put a scalar or list where the
// schema has a section (koanf would silently keep the defaults).
func sectionProblems(raw map[string]any, idx map[string]field, prefix string) []string {
	var out []string
	keys := make([]string, 0, len(raw))
	for k := range raw {
		keys = append(keys, k)
	}
	sortStrings(keys)
	for _, k := range keys {
		path := k
		if prefix != "" {
			path = prefix + "." + k
		}
		v := raw[k]
		if _, leaf := idx[path]; leaf {
			continue
		}
		isSection := false
		for p := range idx {
			if strings.HasPrefix(p, path+".") {
				isSection = true
				break
			}
		}
		if !isSection || v == nil {
			continue
		}
		if m, ok := v.(map[string]any); ok {
			out = append(out, sectionProblems(m, idx, path)...)
			continue
		}
		out = append(out, path+": must be a mapping")
	}
	return out
}
