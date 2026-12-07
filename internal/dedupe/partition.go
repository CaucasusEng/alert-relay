package dedupe

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// DefaultPartition is the partition prefix of the implicit default rule.
const DefaultPartition = "default"

// Partition builds the partition string of IdempotencyKey for one delivery
// plan: the rule id (DefaultPartition for the implicit default rule, which has
// an empty rule id), a colon, and the hex SHA-256 of the canonical destination
// JSON. Two plans of one request that differ only in destination (fan-out with
// continue) therefore get different keys.
//
// The destination is re-encoded with sorted object keys, so key order and
// insignificant whitespace in the stored JSON do not change the partition. A
// destination that is not valid JSON is hashed as raw bytes.
func Partition(ruleID string, destination json.RawMessage) string {
	if ruleID == "" {
		ruleID = DefaultPartition
	}
	sum := sha256.Sum256(canonicalJSON(destination))
	return ruleID + ":" + hex.EncodeToString(sum[:])
}

// NoncePartition returns Partition(ruleID, destination) with a fresh random
// 16-byte nonce appended, so admin test sends are never deduplicated. It
// returns an error only if the system random source fails.
func NoncePartition(ruleID string, destination json.RawMessage) (string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", fmt.Errorf("dedupe: read random nonce: %w", err)
	}
	return Partition(ruleID, destination) + ":" + hex.EncodeToString(nonce[:]), nil
}

// canonicalJSON re-encodes raw with sorted object keys (encoding/json sorts map
// keys). Numbers keep their literal text via json.Number.
func canonicalJSON(raw json.RawMessage) []byte {
	if len(raw) == 0 {
		return nil
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&v); err != nil {
		return raw
	}
	out, err := json.Marshal(v)
	if err != nil {
		return raw
	}
	return out
}
