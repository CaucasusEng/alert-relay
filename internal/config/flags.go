package config

import (
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/spf13/pflag"
)

// FlagConfig is the name of the flag that selects the config file.
const FlagConfig = "config"

// NewFlagSet returns a FlagSet with one flag per non-secret configuration key
// (--<dotted.key>, typed, defaulting to the compiled default) plus --config.
// Secret-bearing keys (database.dsn, admin.password_hash, crypto.keys,
// metrics.token, queue.redis.password) deliberately have no flag: they would show up in the process
// list. The caller parses it and hands it to Load; only flags the user actually
// set override lower layers.
func NewFlagSet(name string) *pflag.FlagSet {
	fs := pflag.NewFlagSet(name, pflag.ContinueOnError)
	fs.SortFlags = true
	def := reflect.ValueOf(DefaultConfig()).Elem()
	fs.String(FlagConfig, "", "path to the YAML config file (default ./config.yaml; env "+EnvConfigFile+")")
	for _, f := range schema() {
		if f.Kind.secretBearing() {
			continue
		}
		v := valueAt(def, f.Path)
		usage := fmt.Sprintf("config key %s (env %s)", f.Path, EnvName(f.Path))
		switch f.Kind {
		case kindString:
			fs.String(f.Path, v.String(), usage)
		case kindBool:
			fs.Bool(f.Path, v.Bool(), usage)
		case kindInt:
			fs.Int(f.Path, int(v.Int()), usage)
		case kindFloat:
			fs.Float64(f.Path, v.Float(), usage)
		case kindDuration:
			fs.Duration(f.Path, time.Duration(v.Int()), usage)
		case kindStringSlice:
			fs.StringSlice(f.Path, v.Interface().([]string), usage)
		}
	}
	return fs
}

// valueAt resolves a dotted koanf path inside a struct value.
func valueAt(root reflect.Value, path string) reflect.Value {
	v := root
	for part := range strings.SplitSeq(path, ".") {
		t := v.Type()
		found := false
		for i := range t.NumField() {
			if t.Field(i).Tag.Get("koanf") == part {
				v = v.Field(i)
				found = true
				break
			}
		}
		if !found {
			panic("config: no field for key " + path)
		}
	}
	return v
}
