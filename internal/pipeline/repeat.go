package pipeline

import (
	"context"
	"fmt"
	"time"

	"github.com/NoobforAl/alert-relay/internal/dedupe"
	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/routing"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// repeatSuppressor is the repeat-suppression stage.
type repeatSuppressor struct {
	repo store.RepeatRepo
}

// NewSuppressor returns the real Suppressor. It is a pass-through for an
// endpoint whose RepeatSuppress is 0 (the default, no store access at all).
//
// With a window set, every alert of a deliver plan is identified by
// dedupe.StateHash (endpoint, source, fingerprint, status, startsAt) and
// RepeatRepo.Seen is asked once per plan. Alerts with an unexpired mark are
// removed; a plan left without alerts is reported in Dropped (the pipeline
// stores it as a suppressed row), a plan that loses some alerts continues as a
// sub-group (recomputed status, common labels and annotations, cleared sender
// title). For every kept alert a RepeatMark expiring at now+RepeatSuppress is
// returned; the pipeline hands the marks to the enqueue transaction, which
// writes them only for rows it inserts (so a retried request cannot extend a
// mark) and refreshes the expiry on every delivery. Because a resolved
// notification has another status and a re-fired alert another startsAt, both
// are new states and are delivered.
//
// Mute plans are never marked and are passed through untouched. The pipeline
// does not call the suppressor for test sends.
func NewSuppressor(repo store.RepeatRepo) Suppressor { return &repeatSuppressor{repo: repo} }

// Filter implements Suppressor.
func (s *repeatSuppressor) Filter(ctx context.Context, ep domain.Endpoint, plans []domain.DeliveryPlan, now time.Time) (SuppressResult, error) {
	res := SuppressResult{Marks: make([][]store.RepeatMark, 0, len(plans))}
	if ep.RepeatSuppress <= 0 {
		res.Plans = plans
		res.Kept = make([]int, len(plans))
		for i := range plans {
			res.Kept[i] = i
		}
		res.Marks = make([][]store.RepeatMark, len(plans))
		return res, nil
	}
	expires := now.Add(ep.RepeatSuppress)

	for i, pl := range plans {
		if pl.Action != domain.ActionDeliver {
			res.Plans = append(res.Plans, pl)
			res.Kept = append(res.Kept, i)
			res.Marks = append(res.Marks, nil)
			continue
		}

		hashes := make([]string, len(pl.Group.Alerts))
		for j, a := range pl.Group.Alerts {
			hashes[j] = dedupe.StateHashTagged(ep.ID, pl.Group.Source, a, pl.Group.Tags)
		}
		seen, err := s.repo.Seen(ctx, ep.ID, hashes, now)
		if err != nil {
			return SuppressResult{}, fmt.Errorf("read repeat state: %w", err)
		}

		keptAlerts := make([]domain.Alert, 0, len(pl.Group.Alerts))
		var marks []store.RepeatMark
		marked := make(map[string]struct{}, len(hashes))
		for j, a := range pl.Group.Alerts {
			if seen[hashes[j]] {
				res.Suppressed++
				continue
			}
			keptAlerts = append(keptAlerts, a)
			if _, dup := marked[hashes[j]]; !dup {
				marked[hashes[j]] = struct{}{}
				marks = append(marks, store.RepeatMark{EndpointID: ep.ID, StateHash: hashes[j], ExpiresAt: expires})
			}
		}

		switch {
		case len(keptAlerts) == 0:
			res.Dropped = append(res.Dropped, i)
		case len(keptAlerts) == len(pl.Group.Alerts):
			res.Plans = append(res.Plans, pl)
			res.Kept = append(res.Kept, i)
			res.Marks = append(res.Marks, marks)
		default:
			pl.Group = routing.Subgroup(pl.Group, keptAlerts)
			res.Plans = append(res.Plans, pl)
			res.Kept = append(res.Kept, i)
			res.Marks = append(res.Marks, marks)
		}
	}
	return res, nil
}
