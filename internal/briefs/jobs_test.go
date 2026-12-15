package briefs

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type updateQueue struct {
	claim    func(context.Context, string) (*Slot, error)
	complete func(context.Context, string, Slot, ProductView) error
}

func (q updateQueue) ClaimBriefUpdate(ctx context.Context, id string) (*Slot, error) {
	return q.claim(ctx, id)
}

func (q updateQueue) CompleteBriefUpdate(ctx context.Context, id string, slot Slot, view ProductView) error {
	return q.complete(ctx, id, slot, view)
}

func TestM7UpdateWorker(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	const worker = "fixture-worker"
	var claims, projections, completions int
	failure := errors.New("temporarily unavailable")
	var expected Slot
	q := updateQueue{
		claim: func(ctx context.Context, id string) (*Slot, error) {
			if id != worker || ctx.Err() != nil {
				t.Fatal("wrong identity or claim after cancellation")
			}
			claims++
			switch claims {
			case 1:
				return nil, nil
			case 2:
				return nil, failure
			case 3, 4, 5:
				expected = Slot{ScheduleID: "stream", Generation: int64(claims - 2)}
				slot := expected
				return &slot, nil
			default:
				t.Fatal("claimed again after cancellation")
				return nil, nil
			}
		},
		complete: func(ctx context.Context, id string, slot Slot, v ProductView) error {
			completions++
			if id != worker || ctx.Err() != nil || !reflect.DeepEqual(slot, expected) ||
				slot.Generation != int64(completions+1) || v.Digest != "projected" {
				t.Fatal("completed failed projection, wrong lease, or wrong result")
			}
			if completions == 1 {
				return failure // ambiguous completion must return to claim
			}
			cancel()
			return nil
		},
	}
	project := func(ctx context.Context, slot Slot) (ProductView, error) {
		projections++
		if ctx.Err() != nil || !reflect.DeepEqual(slot, expected) || slot.Generation != int64(projections) {
			t.Fatal("projection did not use current lease")
		}
		if projections == 1 {
			return ProductView{}, failure
		}
		return ProductView{Digest: "projected"}, nil
	}
	if err := RunUpdateWorker(ctx, q, project, worker); !errors.Is(err, context.Canceled) || claims != 5 || projections != 3 || completions != 2 {
		t.Fatalf("claims=%d projections=%d completions=%d err=%v", claims, projections, completions, err)
	}
	if err := RunUpdateWorker(t.Context(), q, project, ""); err == nil {
		t.Fatal("accepted empty worker identity")
	}
}
