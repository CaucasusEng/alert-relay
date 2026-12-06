package config

import (
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func readFileT(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

func cfgString(c *Config) string { return fmt.Sprintf("%v %+v", c.Database.DSN, c.Admin.PasswordHash) }

func TestHashPassword_RoundTripFormat(t *testing.T) {
	t.Parallel()
	h1, err := HashPassword("correct horse")
	require.NoError(t, err)
	h2, err := HashPassword("correct horse")
	require.NoError(t, err)
	assert.NotEqual(t, h1, h2, "salt must differ")
	assert.True(t, strings.HasPrefix(h1, "$argon2id$v=19$m=65536,t=3,p=2$"))
	require.NoError(t, ParsePasswordHash(h1))
	assert.NotContains(t, h1, "correct horse")
}

func TestParsePasswordHash(t *testing.T) {
	t.Parallel()
	good, err := HashPassword("x")
	require.NoError(t, err)
	parts := strings.Split(good, "$")
	with := func(i int, v string) string {
		p := append([]string(nil), parts...)
		p[i] = v
		return strings.Join(p, "$")
	}
	tests := []struct {
		name string
		in   string
		ok   bool
	}{
		{"argon2id", good, true},
		{"bcrypt 2a", devBcrypt, true},
		{"bcrypt 2b", strings.Replace(devBcrypt, "$2a$", "$2b$", 1), true},
		{"bcrypt low cost", "$2a$04$qERKHVTgYoUAV9007ybrfuBT02TaupTTE.cxdeo28/diWRBlcVs4q", false},
		{"bcrypt truncated", devBcrypt[:30], false},
		{"plain text", "hunter2", false},
		{"empty", "", false},
		{"argon2i", strings.Replace(good, "argon2id", "argon2i", 1), false},
		{"wrong version", with(2, "v=16"), false},
		{"memory too high", with(3, "m=999999,t=3,p=2"), false},
		{"time too high", with(3, "m=65536,t=11,p=2"), false},
		{"threads too high", with(3, "m=65536,t=3,p=17"), false},
		{"zero memory", with(3, "m=0,t=3,p=2"), false},
		{"unknown param", with(3, "m=65536,x=3,p=2"), false},
		{"bad salt", with(4, "!!!"), false},
		{"short key", with(5, "AAAA"), false},
		{"too few parts", "$argon2id$v=19$m=1,t=1,p=1$abc", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := ParsePasswordHash(tc.in)
			if tc.ok {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			if tc.in != "" {
				assert.NotContains(t, err.Error(), tc.in)
			}
		})
	}
}
