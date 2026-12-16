package policy

import (
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

func TestResolveInterruptedBackend(t *testing.T) {
	policy := &Policy{
		DefaultBackend: "current",
		Seats:          map[string]string{"build": "current"},
		Backends: map[string]Backend{
			"recorded": {Adapter: "old", Model: "old-model"},
			"current":  {Adapter: "new", Model: "new-model"},
		},
	}

	t.Run("keeps backend still allowed by seat shares", func(t *testing.T) {
		policy.Seats["build"] = "current"
		policy.SeatLists = map[string][]string{"build": {"current", "recorded"}}
		backend, move, ok := ResolveInterruptedBackend(policy, "item-a", "build", "recorded", nil)
		if !ok || backend != "recorded" || move != nil {
			t.Fatalf("ResolveInterruptedBackend = %q, %+v, %v", backend, move, ok)
		}
	})

	t.Run("moves from open unmapped backend after profile change", func(t *testing.T) {
		policy.SeatLists = nil
		backend, move, ok := ResolveInterruptedBackend(policy, "item-a", "build", "recorded", map[string]bool{})
		if !ok || backend != "current" {
			t.Fatalf("ResolveInterruptedBackend = %q, %+v, %v", backend, move, ok)
		}
		if move == nil || move.Reason != "profile-changed" || move.FromBackend != "recorded" || move.ToBackend != "current" {
			t.Fatalf("move = %+v", move)
		}
	})

	t.Run("reports a shut unmapped backend as a window move", func(t *testing.T) {
		_, move, ok := ResolveInterruptedBackend(policy, "item-a", "build", "recorded", map[string]bool{"recorded": true})
		if !ok || move == nil || move.Reason != drainmodel.ReasonBackendWindow {
			t.Fatalf("move = %+v, ok = %v", move, ok)
		}
	})

	t.Run("reports a removed backend as missing", func(t *testing.T) {
		_, move, ok := ResolveInterruptedBackend(policy, "item-a", "build", "removed", nil)
		if !ok || move == nil || move.Reason != drainmodel.ReasonBackendMissing {
			t.Fatalf("move = %+v, ok = %v", move, ok)
		}
	})

	t.Run("refuses when seat has no current backend", func(t *testing.T) {
		withoutSeat := *policy
		withoutSeat.Seats = map[string]string{}
		withoutSeat.DefaultBackend = ""
		_, _, ok := ResolveInterruptedBackend(&withoutSeat, "item-a", "build", "recorded", nil)
		if ok {
			t.Fatal("ResolveInterruptedBackend succeeded without a current backend")
		}
	})
}
