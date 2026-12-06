package pipeline

import (
	"context"
	"time"

	"github.com/NoobforAl/alert-relay/internal/domain"
	"github.com/NoobforAl/alert-relay/internal/store"
)

// noopSuppressor is stage 3 for this slice: repeat suppression is not
// implemented yet, so every plan is kept and no repeat marks are
// produced. It already honours the SuppressResult invariants so the pipeline
// code does not change when the real suppressor replaces it.
type noopSuppressor struct{}

// NewNoopSuppressor returns a Suppressor that keeps every plan unchanged.
func NewNoopSuppressor() Suppressor { return noopSuppressor{} }

// Filter implements Suppressor.
func (noopSuppressor) Filter(_ context.Context, _ domain.Endpoint, plans []domain.DeliveryPlan, _ time.Time) (SuppressResult, error) {
	res := SuppressResult{
		Plans: plans,
		Kept:  make([]int, len(plans)),
		Marks: make([][]store.RepeatMark, len(plans)),
	}
	for i := range plans {
		res.Kept[i] = i
	}
	return res, nil
}
