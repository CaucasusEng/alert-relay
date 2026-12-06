// Package dedupe computes the two dedupe identities of section 8. Pure functions.
package dedupe

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// Domain-separation prefixes. They version the canonical encodings: changing
// either encoding requires a new version string so old and new keys can never
// collide.
const (
	idemPrefix  = "alert-relay/idem/v1"
	statePrefix = "alert-relay/state/v1"

	// idemTagsPrefix and stateTagsPrefix replace the prefixes above when the
	// request carries webhook tags, so a tagged key can never equal an untagged
	// one and untagged keys stay byte-identical to those of earlier releases.
	idemTagsPrefix  = "alert-relay/idem/v1+tags"
	stateTagsPrefix = "alert-relay/state/v1+tags"
)

// canon accumulates a length-prefixed canonical encoding: every field is
// written as uvarint(len) || bytes, so no concatenation of different field
// lists can produce the same byte stream.
type canon struct {
	buf []byte
}

func (c *canon) str(s string) {
	c.buf = binary.AppendUvarint(c.buf, uint64(len(s)))
	c.buf = append(c.buf, s...)
}

func (c *canon) hexSum() string {
	sum := sha256.Sum256(c.buf)
	return hex.EncodeToString(sum[:])
}

// nanos renders t as decimal unix nanoseconds, "0" for an unknown or "not
// ended" time. Any year <= 1 counts as zero (the parsers normalise the
// Alertmanager "0001-01-01T00:00:00Z" marker, this is a second line of
// defence so the key never depends on which form arrived). The arithmetic
// wraps instead of overflowing for years beyond UnixNano's range, which keeps
// the output deterministic.
func nanos(t time.Time) string {
	if t.IsZero() || t.Year() <= 1 {
		return "0"
	}
	return strconv.FormatInt(t.Unix()*int64(time.Second)+int64(t.Nanosecond()), 10)
}

// idemAlert is one alert reduced to the fields that identify it.
type idemAlert struct {
	fingerprint string
	status      string
	startsAt    string
	endsAt      string
	startsNs    int64
	endsNs      int64
}

func compareIdemAlert(a, b idemAlert) int {
	if c := strings.Compare(a.fingerprint, b.fingerprint); c != 0 {
		return c
	}
	if c := strings.Compare(a.status, b.status); c != 0 {
		return c
	}
	if a.startsNs != b.startsNs {
		if a.startsNs < b.startsNs {
			return -1
		}
		return 1
	}
	if a.endsNs != b.endsNs {
		if a.endsNs < b.endsNs {
			return -1
		}
		return 1
	}
	return 0
}

func reduceAlert(a domain.Alert) idemAlert {
	startsAt, endsAt := nanos(a.StartsAt), nanos(a.EndsAt)
	sn, _ := strconv.ParseInt(startsAt, 10, 64)
	en, _ := strconv.ParseInt(endsAt, 10, 64)
	return idemAlert{
		fingerprint: Fingerprint(a),
		status:      string(a.Status),
		startsAt:    startsAt,
		endsAt:      endsAt,
		startsNs:    sn,
		endsNs:      en,
	}
}

// IdempotencyKey is the retry-idempotency key of ONE outbox row: a hex SHA-256
// over a length-prefixed canonical encoding of
// (endpoint id, source, group key, group status, sorted per-alert
// (fingerprint, status, startsAt, effective endsAt), partition id).
// partition is the rule id ("" for the default rule) plus the destination hash.
// For admin test sends the caller passes a random nonce as partition suffix.
//
// The key does not depend on the order of g.Alerts. An alert without an end
// time contributes "0" as its effective endsAt, so the Alertmanager firing
// quirk (every firing alert carries endsAt 0001-01-01) never leaks into the
// key, and a firing alert never collides with its resolved form.
func IdempotencyKey(endpointID string, g domain.AlertGroup, partition string) string {
	alerts := make([]idemAlert, len(g.Alerts))
	for i, a := range g.Alerts {
		alerts[i] = reduceAlert(a)
	}
	slices.SortFunc(alerts, compareIdemAlert)

	var c canon
	c.buf = make([]byte, 0, 128+len(alerts)*96)
	if len(g.Tags) == 0 {
		c.str(idemPrefix)
	} else {
		c.str(idemTagsPrefix)
	}
	c.str(endpointID)
	c.str(string(g.Source))
	c.str(g.GroupKey)
	c.str(string(g.Status))
	c.str(partition)
	for _, a := range alerts {
		c.str(a.fingerprint)
		c.str(a.status)
		c.str(a.startsAt)
		c.str(a.endsAt)
	}
	c.tags(g.Tags)
	return c.hexSum()
}

// tags appends the sorted tag set (count, then name/value pairs). It writes
// nothing for an empty set, which keeps untagged encodings unchanged.
func (c *canon) tags(t map[string]string) {
	if len(t) == 0 {
		return
	}
	names := make([]string, 0, len(t))
	for k := range t {
		names = append(names, k)
	}
	slices.Sort(names)
	c.str(strconv.Itoa(len(names)))
	for _, k := range names {
		c.str(k)
		c.str(t[k])
	}
}

// Fingerprint returns a.Fingerprint, or, when the sender gave none, a stable
// 16-hex derivation from the sorted label set.
func Fingerprint(a domain.Alert) string {
	if a.Fingerprint != "" {
		return a.Fingerprint
	}
	names := make([]string, 0, len(a.Labels))
	for k := range a.Labels {
		names = append(names, k)
	}
	slices.Sort(names)
	h := sha256.New()
	for _, k := range names {
		h.Write([]byte(k))
		h.Write([]byte{'='})
		h.Write([]byte(a.Labels[k]))
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// StateHash identifies one alert state for repeat suppression:
// hex SHA-256 of (endpoint id, source, fingerprint, status, startsAt).
//
// A resolved notification hashes differently from the firing one (status), and
// an alert that fires again after resolving has a new startsAt, so both are
// new states.
func StateHash(endpointID string, source domain.SourceKind, a domain.Alert) string {
	return StateHashTagged(endpointID, source, a, nil)
}

// StateHashTagged is StateHash for a request carrying webhook tags: the sorted
// tag set is part of the identity, so env=prod and env=staging are separate
// repeat-suppression states. With no tags it equals StateHash byte for byte.
func StateHashTagged(endpointID string, source domain.SourceKind, a domain.Alert, tags map[string]string) string {
	var c canon
	c.buf = make([]byte, 0, 128)
	if len(tags) == 0 {
		c.str(statePrefix)
	} else {
		c.str(stateTagsPrefix)
	}
	c.str(endpointID)
	c.str(string(source))
	c.str(Fingerprint(a))
	c.str(string(a.Status))
	c.str(nanos(a.StartsAt))
	c.tags(tags)
	return c.hexSum()
}
