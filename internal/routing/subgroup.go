package routing

import (
	"maps"

	"github.com/NoobforAl/alert-relay/internal/domain"
)

// Subgroup returns g restricted to alerts, as one delivery plan's group
// When alerts holds every alert of g the group is returned
// unchanged (sender-computed values stay valid). For a strict subset:
//
//   - Status is recomputed (firing if any alert fires, else resolved);
//   - CommonLabels and CommonAnnotations are the exact key+value intersection
//     over the subset;
//   - Grafana's sender Title and Message are cleared so the engine computes a
//     correct default title, and State follows the recomputed status;
//   - group-level fields (labels, receiver, URLs, ...) and TruncatedAlerts are
//     copied; the caller decides which plan keeps TruncatedAlerts.
//
// The returned maps are fresh for the recomputed fields and shared (read-only
// by convention) for the copied ones.
func Subgroup(g domain.AlertGroup, alerts []domain.Alert) domain.AlertGroup {
	out := g
	out.Alerts = alerts
	if len(alerts) == len(g.Alerts) {
		return out
	}
	firing, _ := out.Counts()
	if firing > 0 {
		out.Status = domain.StatusFiring
	} else {
		out.Status = domain.StatusResolved
	}
	if g.Source == domain.SourceGrafana && (g.State == "alerting" || g.State == "ok") {
		if firing > 0 {
			out.State = "alerting"
		} else {
			out.State = "ok"
		}
	}
	out.CommonLabels = commonOf(alerts, func(a domain.Alert) map[string]string { return a.Labels })
	out.CommonAnnotations = commonOf(alerts, func(a domain.Alert) map[string]string { return a.Annotations })
	out.Title = ""
	out.Message = ""
	return out
}

// commonOf returns the key+value pairs present in every alert's map. The
// result is never nil.
func commonOf(alerts []domain.Alert, pick func(domain.Alert) map[string]string) map[string]string {
	out := map[string]string{}
	if len(alerts) == 0 {
		return out
	}
	maps.Copy(out, pick(alerts[0]))
	for _, a := range alerts[1:] {
		m := pick(a)
		for k, v := range out {
			if mv, ok := m[k]; !ok || mv != v {
				delete(out, k)
			}
		}
		if len(out) == 0 {
			break
		}
	}
	return out
}
