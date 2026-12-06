package adminauth

import (
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"

	"golang.org/x/crypto/argon2"
	"golang.org/x/crypto/bcrypt"
)

// Bounds accepted from a stored argon2id hash, identical to the
// ones config.ParsePasswordHash enforces at startup.
const (
	maxArgonMemoryKiB = 256 * 1024
	maxArgonTime      = 10
	maxArgonThreads   = 16
	minBcryptCost     = 10
)

// MaxPasswordBytes is the longest password that is hashed; longer ones are
// rejected before any hashing happens.
const MaxPasswordBytes = 1024

// passwordHash is a parsed admin password hash (argon2id PHC or bcrypt).
type passwordHash struct {
	bcryptHash []byte // set for bcrypt

	// argon2id
	memory  uint32
	time    uint32
	threads uint8
	salt    []byte
	key     []byte
}

var errBadHash = errors.New("adminauth: not a valid argon2id PHC string or bcrypt hash")

// parseHash parses and bounds-checks s. Errors never echo s.
func parseHash(s string) (*passwordHash, error) {
	switch {
	case strings.HasPrefix(s, "$argon2id$"):
		return parseArgon2id(s)
	case strings.HasPrefix(s, "$2a$"), strings.HasPrefix(s, "$2b$"):
		cost, err := bcrypt.Cost([]byte(s))
		if err != nil || cost < minBcryptCost {
			return nil, errBadHash
		}
		return &passwordHash{bcryptHash: []byte(s)}, nil
	}
	return nil, errBadHash
}

func parseArgon2id(s string) (*passwordHash, error) {
	parts := strings.Split(s, "$") // "", argon2id, v=19, m=..,t=..,p=.., salt, key
	if len(parts) != 6 || parts[2] != "v="+strconv.Itoa(argon2.Version) {
		return nil, errBadHash
	}
	var m, t, p int
	for kv := range strings.SplitSeq(parts[3], ",") {
		k, v, ok := strings.Cut(kv, "=")
		n, err := strconv.Atoi(v)
		if !ok || err != nil {
			return nil, errBadHash
		}
		switch k {
		case "m":
			m = n
		case "t":
			t = n
		case "p":
			p = n
		default:
			return nil, errBadHash
		}
	}
	if m < 1 || t < 1 || p < 1 || m > maxArgonMemoryKiB || t > maxArgonTime || p > maxArgonThreads {
		return nil, errBadHash
	}
	enc := base64.RawStdEncoding
	salt, err := enc.DecodeString(parts[4])
	if err != nil || len(salt) < 8 {
		return nil, errBadHash
	}
	key, err := enc.DecodeString(parts[5])
	if err != nil || len(key) < 16 {
		return nil, errBadHash
	}
	return &passwordHash{memory: uint32(m), time: uint32(t), threads: uint8(p), salt: salt, key: key}, nil //nolint:gosec // bounds checked above
}

// verify reports whether password matches. The comparison is constant-time.
func (h *passwordHash) verify(password string) bool {
	if h.bcryptHash != nil {
		return bcrypt.CompareHashAndPassword(h.bcryptHash, []byte(password)) == nil
	}
	got := argon2.IDKey([]byte(password), h.salt, h.time, h.memory, h.threads, uint32(len(h.key))) // #nosec G115 -- key length <= decoded string
	return subtle.ConstantTimeCompare(got, h.key) == 1
}
