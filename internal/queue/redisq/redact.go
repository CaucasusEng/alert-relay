package redisq

import "strings"

// redactString replaces every occurrence of secret in s. An empty secret is a
// no-op (a password-less Redis).
func redactString(s, secret string) string {
	if secret == "" {
		return s
	}
	return strings.ReplaceAll(s, secret, "[REDACTED]")
}
