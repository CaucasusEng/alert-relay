package config

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"
)

// Argon2id parameters used by HashPassword.
const (
	argonMemoryKiB = 64 * 1024
	argonTime      = 3
	argonThreads   = 2
	argonSaltLen   = 16
	argonKeyLen    = 32

	// Upper bounds accepted when parsing a stored hash.
	maxArgonMemoryKiB = 256 * 1024
	maxArgonTime      = 10
	maxArgonThreads   = 16
	minBcryptCost     = 10
)

// HashPassword returns an argon2id PHC string for password:
// $argon2id$v=19$m=65536,t=3,p=2$<salt>$<key>.
func HashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("generate salt: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemoryKiB, argonThreads, argonKeyLen)
	enc := base64.RawStdEncoding
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s", argon2.Version,
		argonMemoryKiB, argonTime, argonThreads, enc.EncodeToString(salt), enc.EncodeToString(key)), nil
}

// ParsePasswordHash checks that s is an argon2id PHC string with sane
// parameters or a bcrypt hash with cost >= 10. Errors never echo s.
func ParsePasswordHash(s string) error {
	switch {
	case strings.HasPrefix(s, "$argon2id$"):
		return parseArgon2id(s)
	case strings.HasPrefix(s, "$2a$") || strings.HasPrefix(s, "$2b$"):
		cost, err := bcrypt.Cost([]byte(s))
		if err != nil {
			return errors.New("is not a valid bcrypt hash")
		}
		if cost < minBcryptCost {
			return fmt.Errorf("bcrypt cost must be at least %d", minBcryptCost)
		}
		return nil
	}
	return errors.New("must be an argon2id PHC string or a bcrypt hash ($2a$/$2b$); create one with: alert-relay hash-password")
}

func parseArgon2id(s string) error {
	bad := errors.New("is not a valid argon2id PHC string")
	parts := strings.Split(s, "$") // "", argon2id, v=19, m=..,t=..,p=.., salt, key
	if len(parts) != 6 {
		return bad
	}
	if parts[2] != "v="+strconv.Itoa(argon2.Version) {
		return errors.New("unsupported argon2 version (want v=19)")
	}
	var m, t, p int
	for kv := range strings.SplitSeq(parts[3], ",") {
		k, v, ok := strings.Cut(kv, "=")
		n, err := strconv.Atoi(v)
		if !ok || err != nil {
			return bad
		}
		switch k {
		case "m":
			m = n
		case "t":
			t = n
		case "p":
			p = n
		default:
			return bad
		}
	}
	if m < 1 || t < 1 || p < 1 || m > maxArgonMemoryKiB || t > maxArgonTime || p > maxArgonThreads {
		return errors.New("argon2id parameters out of bounds (m<=256MiB, t<=10, p<=16)")
	}
	enc := base64.RawStdEncoding
	if salt, err := enc.DecodeString(parts[4]); err != nil || len(salt) < 8 {
		return bad
	}
	if key, err := enc.DecodeString(parts[5]); err != nil || len(key) < 16 {
		return bad
	}
	return nil
}
