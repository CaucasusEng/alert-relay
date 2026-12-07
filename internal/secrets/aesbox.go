package secrets

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

// KeySize is the required size in bytes of every AES-256 key.
const KeySize = 32

const (
	nonceSize = 12
	tagSize   = 16
)

var (
	// ErrUnknownKey is returned by Open when the key id is not configured.
	ErrUnknownKey = errors.New("secrets: unknown key id")
	// ErrOpen is returned by Open when a blob cannot be authenticated or
	// decrypted (wrong key, wrong AAD, tampered or truncated blob). It carries
	// no detail on purpose.
	ErrOpen = errors.New("secrets: cannot open blob")
	// ErrInvalidKey is returned by ParseKey and NewBox for malformed keys.
	ErrInvalidKey = errors.New("secrets: invalid key")
)

var keyIDPattern = regexp.MustCompile(`^[a-z0-9]{1,16}$`)

// ValidKeyID reports whether id matches the key id rule ^[a-z0-9]{1,16}$.
func ValidKeyID(id string) bool { return keyIDPattern.MatchString(id) }

// ParseKey decodes a base64 key (standard or URL alphabet, padded or not) and
// checks that it is exactly KeySize bytes. The error never echoes the input.
func ParseKey(s string) ([]byte, error) {
	s = strings.TrimSpace(s)
	encodings := []*base64.Encoding{
		base64.StdEncoding, base64.URLEncoding, base64.RawStdEncoding, base64.RawURLEncoding,
	}
	for _, enc := range encodings {
		b, err := enc.DecodeString(s)
		if err != nil {
			continue
		}
		if len(b) != KeySize {
			return nil, fmt.Errorf("%w: must decode to exactly %d bytes", ErrInvalidKey, KeySize)
		}
		return b, nil
	}
	return nil, fmt.Errorf("%w: not valid base64", ErrInvalidKey)
}

// GenerateKey returns a fresh random key as standard base64.
func GenerateKey() (string, error) {
	b := make([]byte, KeySize)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate key: %w", err)
	}
	return base64.StdEncoding.EncodeToString(b), nil
}

type gcmBox struct {
	active string
	aeads  map[string]cipher.AEAD
}

// NewBox builds the AES-256-GCM Box from raw 32-byte keys by id. activeID must
// be one of the keys. The key bytes are copied into the cipher state; callers
// may zero their slices afterwards.
func NewBox(activeID string, keys map[string][]byte) (Box, error) {
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: no keys configured", ErrInvalidKey)
	}
	aeads := make(map[string]cipher.AEAD, len(keys))
	for id, key := range keys {
		if !ValidKeyID(id) {
			return nil, fmt.Errorf("%w: key id must match ^[a-z0-9]{1,16}$", ErrInvalidKey)
		}
		if len(key) != KeySize {
			return nil, fmt.Errorf("%w: key %q must be exactly %d bytes", ErrInvalidKey, id, KeySize)
		}
		block, err := aes.NewCipher(key)
		if err != nil {
			return nil, fmt.Errorf("%w: key %q: cipher setup failed", ErrInvalidKey, id)
		}
		gcm, err := cipher.NewGCM(block)
		if err != nil {
			return nil, fmt.Errorf("%w: key %q: gcm setup failed", ErrInvalidKey, id)
		}
		aeads[id] = gcm
	}
	if _, ok := aeads[activeID]; !ok {
		return nil, fmt.Errorf("%w: active key id %q is not among the configured keys", ErrInvalidKey, activeID)
	}
	return &gcmBox{active: activeID, aeads: aeads}, nil
}

// NewBoxFromBase64 is NewBox for keys given as base64 strings (the form used
// by configuration).
func NewBoxFromBase64(activeID string, keys map[string]string) (Box, error) {
	raw := make(map[string][]byte, len(keys))
	for id, s := range keys {
		b, err := ParseKey(s)
		if err != nil {
			return nil, fmt.Errorf("key %q: %w", id, err)
		}
		raw[id] = b
	}
	return NewBox(activeID, raw)
}

func (b *gcmBox) ActiveKeyID() string { return b.active }

func (b *gcmBox) HasKey(keyID string) bool {
	_, ok := b.aeads[keyID]
	return ok
}

func (b *gcmBox) Seal(plain []byte, aad string) (string, []byte, error) {
	aead, ok := b.aeads[b.active]
	if !ok || aead == nil {
		return "", nil, fmt.Errorf("secrets: active key %q is not loaded", b.active)
	}
	blob := make([]byte, nonceSize, nonceSize+len(plain)+tagSize)
	if _, err := rand.Read(blob); err != nil {
		return "", nil, fmt.Errorf("secrets: read nonce: %w", err)
	}
	blob = aead.Seal(blob, blob[:nonceSize], plain, []byte(aad))
	return b.active, blob, nil
}

func (b *gcmBox) Open(keyID string, blob []byte, aad string) ([]byte, error) {
	aead, ok := b.aeads[keyID]
	if !ok {
		return nil, ErrUnknownKey
	}
	if len(blob) < nonceSize+tagSize {
		return nil, ErrOpen
	}
	plain, err := aead.Open(nil, blob[:nonceSize], blob[nonceSize:], []byte(aad))
	if err != nil {
		return nil, ErrOpen
	}
	return plain, nil
}
