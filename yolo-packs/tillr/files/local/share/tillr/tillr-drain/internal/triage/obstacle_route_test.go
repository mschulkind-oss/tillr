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
