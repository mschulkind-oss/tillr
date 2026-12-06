package triage

import (
	"context"
	"testing"
)

func TestRouteObstacleSeatLeavesRoutingToDesignSeat(t *testing.T) {
	t.Parallel()
	var refused, abandoned bool
	out := RouteObstacle(context.Background(), RouteInput{
		ItemID:   "item-a",
		LaneID:   "lane-1",
		RunID:    "run-1",
		Seat:     "build",
		Backend:  "pi-build",
		BaseSHA:  "base",
		HeadSHA:  "head",
		Obstacle: Obstacle{Kind: ObstacleSeat, Fields: map[string]string{"TRIED": "t", "MISSING": "m"}},
	}, RouteDeps{
		HasRequestWords: func(context.Context, string) bool { return false },
		RefuseNoOp: func(context.Context, string, string, string) error {
			refused = true
			return nil
		},
		Abandon: func(context.Context, string, string, string, string) string {
			abandoned = true
			return ""
		},
		Reportf: func(string, ...any) {},
	})
	if out.Handled || out.Err != nil || out.Stop != "" {
		t.Fatalf("RouteObstacle(ObstacleSeat) = %+v, want Handled=false, Err=nil, Stop=\"\"", out)
	}
	if refused || abandoned {
		t.Fatalf("RouteObstacle(ObstacleSeat) refused=%v abandoned=%v, want both false", refused, abandoned)
	}
}

func TestRouteObstacleDecoupledHeavyChecks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	runCase := func(t *testing.T, decouple, isRequest, allHeavy bool) (replayed, repaired, refused, abandoned, handled bool) {
		t.Helper()
		out := RouteObstacle(ctx, RouteInput{
			ItemID:                "item-a",
			LaneID:                "lane-1",
			RunID:                 "run-1",
			Seat:                  "build",
			Backend:               "pi-build",
			BaseSHA:               "base",
			HeadSHA:               "base",
			HasReplayStep:         true,
			DecoupleHeavyFailures: decouple,
			Obstacle:              Obstacle{Kind: ObstacleTrunk, Fields: map[string]string{"CHECKS": "e2e-heavy", "BASE": "base"}},
		}, RouteDeps{
			HasRequestWords: func(context.Context, string) bool { return isRequest },
			AreHeavyPostMergeChecks: func(context.Context, []string) (bool, error) {
				return allHeavy, nil
			},
			FileBestEffortHeavyRepair: func(context.Context, string, []string, string) error {
				repaired = true
				return nil
			},
			ReplayTrunkChecks: func(context.Context, []string) (TrunkRedReading, error) {
				replayed = true
				return TrunkRedReading{}, nil
			},
			RefuseNoOp: func(context.Context, string, string, string) error {
				refused = true
				return nil
			},
			ForgetSegment: func(string) {},
			AbandonFromBase: func(context.Context, string, string, string, string, string) string {
				abandoned = true
				return ""
			},
			Reportf: func(string, ...any) {},
		})
		if out.Err != nil {
			t.Fatalf("RouteObstacle err = %v", out.Err)
		}
		return replayed, repaired, refused, abandoned, out.Handled
	}

	// Normal decoupled mode + all heavy checks -> file heavy-repair, refuse no-op, no replay.
	replayed, repaired, refused, abandoned, handled := runCase(t, true, false, true)
	if !handled || replayed || !repaired || !refused || !abandoned {
		t.Fatalf("decoupled heavy = (replayed=%v repaired=%v refused=%v abandoned=%v handled=%v), want (false, true, true, true, true)",
			replayed, repaired, refused, abandoned, handled)
	}

	// Filed request in normal decoupled mode + all heavy checks -> also decoupled.
	replayed, repaired, refused, abandoned, handled = runCase(t, true, true, true)
	if !handled || replayed || !repaired || !refused || !abandoned {
		t.Fatalf("decoupled heavy request = (replayed=%v repaired=%v refused=%v abandoned=%v handled=%v), want (false, true, true, true, true)",
			replayed, repaired, refused, abandoned, handled)
	}

	// Mixed or non-heavy checks -> normal replay path.
	replayed, repaired, _, _, handled = runCase(t, true, false, false)
	if !handled || !replayed || repaired {
		t.Fatalf("non-heavy in normal mode = (replayed=%v repaired=%v handled=%v), want (true, false, true)", replayed, repaired, handled)
	}

	// Release mode (decouple=false) -> normal replay path even for heavy checks.
	replayed, repaired, _, _, handled = runCase(t, false, false, true)
	if !handled || !replayed || repaired {
		t.Fatalf("release mode = (replayed=%v repaired=%v handled=%v), want (true, false, true)", replayed, repaired, handled)
	}
}
