package secrets

// Box is the AES-256-GCM envelope. Blob layout: nonce(12) || ciphertext || tag(16).
// The AAD binds a blob to its row: "<table>|<column>|<row id>" (built by
// the caller with SecretAAD), so a blob copied to another row fails to open.
type Box interface {
	// ActiveKeyID is the key new blobs are sealed with.
	ActiveKeyID() string
	// HasKey reports whether a key id is configured (active or retired).
	HasKey(keyID string) bool
	// Seal encrypts plain with the active key and a fresh random nonce.
	Seal(plain []byte, aad string) (keyID string, blob []byte, err error)
	// Open decrypts a blob sealed with keyID (any configured key). Errors never
	// include plaintext or key material.
	Open(keyID string, blob []byte, aad string) ([]byte, error)
}

// SecretAAD builds the additional authenticated data for one encrypted column.
func SecretAAD(table, column, rowID string) string {
	return table + "|" + column + "|" + rowID
}

// SanitizeError returns an error equivalent to err with any request URL
// (net/url.Error), bot token pattern, bearer/basic credential, and registered
// secret removed from its message. errors.Is/As still work on the result.
func SanitizeError(err error) error {
	return sanitizeError(err)
}
