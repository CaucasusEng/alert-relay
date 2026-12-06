package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/NoobforAl/alert-relay/internal/secrets"
)

const (
	// EnvPrefix is the prefix of every configuration environment variable.
	EnvPrefix = "ALERT_RELAY_"
	// EnvConfigFile names the variable holding the config file path. It is a
	// reserved non-config name.
	EnvConfigFile = EnvPrefix + "CONFIG"
	// EnvAllowDev must be "1" for the development-only subcommands (dev seed).
	// It is a reserved non-config name and is never set in the image or compose file.
	EnvAllowDev = EnvPrefix + "ALLOW_DEV"
)

const secretMapKey = "crypto.keys"

// isReservedEnv reports whether name is an ALERT_RELAY_* variable that is not
// a configuration key: the config file path, the test-gating switches
// (ALERT_RELAY_REQUIRE_PG and ALERT_RELAY_REQUIRE_REDIS), the test-only family and the
// dev-only family (ALERT_RELAY_DEV_BOT_TOKEN of the dev seed command).
func isReservedEnv(name string) bool {
	return name == EnvConfigFile || name == EnvPrefix+"REQUIRE_PG" || name == EnvPrefix+"REQUIRE_REDIS" || name == EnvAllowDev || strings.HasPrefix(name, EnvPrefix+"TEST_") || strings.HasPrefix(name, EnvPrefix+"DEV_")
}

// envKey converts an environment variable name to a dotted config key: the
// prefix is dropped, the rest lower-cased and "__" turned into ".".
func envKey(name string) string {
	return strings.ToLower(strings.ReplaceAll(strings.TrimPrefix(name, EnvPrefix), "__", "."))
}

// envTransformer builds the koanf env TransformFunc. It is schema-aware: values
// are coerced to the target field's kind so mapstructure can keep
// WeaklyTypedInput=false; durations, slices and strings stay strings and are
// decoded by hooks. Problems (unknown variables, uncoercible values) are
// appended to *problems; the offending variable is dropped. Messages carry the
// variable name only, never its value.
func envTransformer(idx map[string]field, problems *[]string) func(k, v string) (string, any) {
	return func(name, value string) (string, any) {
		if isReservedEnv(name) {
			return "", nil
		}
		key := envKey(name)
		if f, ok := idx[key]; ok {
			switch f.Kind {
			case kindSecretMap:
				*problems = append(*problems, fmt.Sprintf("%s: %s is a map; set one variable per key id, %s<ID>", name, key, EnvName(key)+"__"))
				return "", nil
			case kindBool:
				switch strings.ToLower(value) {
				case "true", "1":
					return key, true
				case "false", "0":
					return key, false
				}
				*problems = append(*problems, name+": invalid boolean (use true, false, 1 or 0)")
				return "", nil
			case kindInt:
				n, err := strconv.Atoi(strings.TrimSpace(value))
				if err != nil {
					*problems = append(*problems, name+": invalid integer")
					return "", nil
				}
				return key, n
			case kindFloat:
				n, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
				if err != nil {
					*problems = append(*problems, name+": invalid number")
					return "", nil
				}
				return key, n
			case kindSecret:
				return key, secrets.Secret(value)
			default: // string, duration, []string
				return key, value
			}
		}
		if id, ok := strings.CutPrefix(key, secretMapKey+"."); ok {
			if !secrets.ValidKeyID(id) {
				*problems = append(*problems, name+": invalid crypto key id (lower-case letters and digits, 1 to 16 characters)")
				return "", nil
			}
			return key, secrets.Secret(value)
		}
		*problems = append(*problems, name+": unknown environment variable")
		return "", nil
	}
}

// osEnviron is the default environment source.
func osEnviron() []string { return os.Environ() }
