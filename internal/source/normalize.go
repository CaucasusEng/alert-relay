package source

import (
	"encoding/json"
	"math"
	"strings"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// This file holds the output-normalisation rules shared by every
// parser, so that the Alertmanager and Grafana parsers cannot drift apart.

// MaxCount caps counters such as TruncatedAlerts so that adding the sender and
// relay counts cannot overflow on any platform.
const MaxCount = math.MaxInt32

// NormalizeStatus maps a wire status to a domain status (case-insensitive,
// surrounding blanks ignored). ok is false for anything but firing or resolved.
func NormalizeStatus(s string) (st domain.AlertStatus, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case string(domain.StatusFiring):
		return domain.StatusFiring, true
	case string(domain.StatusResolved):
		return domain.StatusResolved, true
	}
	return "", false
}

// DeriveAlertStatus returns the status of one alert: the alert's
// own status when valid; otherwise resolved when endsAt is set and not after
// receivedAt; otherwise the group status when valid; otherwise firing.
func DeriveAlertStatus(raw string, endsAt, receivedAt time.Time, groupStatus domain.AlertStatus, groupValid bool) domain.AlertStatus {
	if st, ok := NormalizeStatus(raw); ok {
		return st
	}
	switch {
	case !endsAt.IsZero() && !endsAt.After(receivedAt):
		return domain.StatusResolved
	case groupValid:
		return groupStatus
	default:
		return domain.StatusFiring
	}
}

// GroupStatusFromAlerts is the group status when the sender sent none:
// firing if any alert fires, else resolved.
func GroupStatusFromAlerts(alerts []domain.Alert) domain.AlertStatus {
	for _, a := range alerts {
		if a.Status == domain.StatusFiring {
			return domain.StatusFiring
		}
	}
	return domain.StatusResolved
}

// ClampCount converts a wire counter to a non-negative int no larger than
// MaxCount.
func ClampCount(v int64) int {
	return int(min(max(v, 0), MaxCount))
}

// ArrayElements splits raw into its elements when it is a JSON array.
func ArrayElements(raw json.RawMessage) ([]json.RawMessage, bool) {
	if len(raw) == 0 || raw[0] != '[' {
		return nil, false
	}
	var els []json.RawMessage
	if err := json.Unmarshal(raw, &els); err != nil {
		return nil, false
	}
	return els, true
}

// ObjectOrNil decodes raw as a string map and reports whether it was a JSON
// object (an empty object is present; null and other types are absent).
func ObjectOrNil(raw json.RawMessage) (map[string]string, bool) {
	if len(raw) == 0 || raw[0] != '{' {
		return nil, false
	}
	var m StringMap
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, false
	}
	return m.Map(), true
}
