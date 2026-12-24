package triage

import (
	"context"
	"strings"
	"testing"
)

func TestParseObstacleRejectsLaneLocalToolingCommand(t *testing.T) {
	t.Parallel()
	o := ParseObstacle("OBSTACLE: tooling\nCOMMAND: sh -c 'go test ./.tillr/lanes/lane-a/scratch/log'\nPATHS: tools/tillr-drain/\nEVIDENCE: failed\nRESULT: blocked\n")
	if !strings.Contains(o.Problem, "fresh repo worktree") || !strings.Contains(o.Problem, "lane-local scratch path") {
		t.Fatalf("ParseObstacle problem = %q", o.Problem)
	}
}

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

	// Mixed or non-heavy checks -> normal replay path, including for filed requests.
	replayed, repaired, _, _, handled = runCase(t, true, false, false)
	if !handled || !replayed || repaired {
		t.Fatalf("non-heavy in normal mode = (replayed=%v repaired=%v handled=%v), want (true, false, true)", replayed, repaired, handled)
	}
	replayed, repaired, _, _, handled = runCase(t, true, true, false)
	if !handled || !replayed || repaired {
		t.Fatalf("filed request with non-heavy check = (replayed=%v repaired=%v handled=%v), want (true, false, true)", replayed, repaired, handled)
	}

	// Release mode (decouple=false) -> normal replay path even for heavy checks and filed requests.
	for _, isRequest := range []bool{false, true} {
		replayed, repaired, _, _, handled = runCase(t, false, isRequest, true)
		if !handled || !replayed || repaired {
			t.Fatalf("release mode isRequest=%v = (replayed=%v repaired=%v handled=%v), want (true, false, true)", isRequest, replayed, repaired, handled)
		}
	}
}

func TestRouteObstacleToolingMissingPathsHoldsForOperator(t *testing.T) {
	t.Parallel()
	var held, abandoned, filed, heldBehind bool
	out := RouteObstacle(context.Background(), RouteInput{
		ItemID:   "item-a",
		LaneID:   "lane-1",
		RunID:    "run-1",
		Seat:     "build",
		Backend:  "pi-build",
		BaseSHA:  "base",
		HeadSHA:  "base",
		Obstacle: Obstacle{Kind: ObstacleTooling, Fields: map[string]string{"COMMAND": "tillr-gate check", "EVIDENCE": "offer-check failed", "PATHS": "tools/tillr-gate"}},
	}, RouteDeps{
		HasRequestWords:   func(context.Context, string) bool { return false },
		ToolingPathsExist: func(context.Context, Obstacle) bool { return false },
		RecordObstacleHold: func(context.Context, Obstacle) error {
			held = true
			return nil
		},
		AbandonFromBase: func(context.Context, string, string, string, string, string) string {
			abandoned = true
			return ""
		},
		FileDefectItem: func(context.Context, string, Obstacle) (string, error) {
			filed = true
			return "defect-should-not-file", nil
		},
		HoldBehindDefect: func(context.Context, string, string) error {
			heldBehind = true
			return nil
		},
		Reportf: func(string, ...any) {},
	})
	if !out.Handled || out.Err != nil {
		t.Fatalf("RouteObstacle(tooling missing paths) = %+v, want Handled=true, Err=nil", out)
	}
	if !held || !abandoned {
		t.Fatalf("held=%v abandoned=%v, want both true", held, abandoned)
	}
	if filed || heldBehind {
		t.Fatalf("filed=%v heldBehind=%v, want both false", filed, heldBehind)
	}
}

func TestRouteObstacleToolingOnPlumbingReturnsToWorkerWithoutDefect(t *testing.T) {
	t.Parallel()
	var held, filed, refused, forgotten, abandoned bool
	var detail, key string
	command := "git rev-parse --verify HEAD"
	evidence := "fatal: Needed a single revision"
	out := RouteObstacle(context.Background(), RouteInput{
		ItemID:   "item-a",
		LaneID:   "lane-1",
		RunID:    "run-1",
		Seat:     "build",
		Backend:  "pi-build",
		BaseSHA:  "base",
		HeadSHA:  "base",
		Obstacle: Obstacle{Kind: ObstacleTooling, Fields: map[string]string{"COMMAND": command, "EVIDENCE": evidence, "PATHS": "tools/tillr-drain"}},
	}, RouteDeps{
		HasRequestWords: func(context.Context, string) bool { return false },
		RefuseNoOp: func(_ context.Context, _ string, gotDetail, gotKey string) error {
			refused, detail, key = true, gotDetail, gotKey
			return nil
		},
		ForgetSegment: func(string) { forgotten = true },
		RecordObstacleHold: func(context.Context, Obstacle) error {
			held = true
			return nil
		},
		AbandonFromBase: func(context.Context, string, string, string, string, string) string {
			abandoned = true
			return "returned"
		},
		FileDefectItem: func(context.Context, string, Obstacle) (string, error) {
			filed = true
			return "defect-should-not-file", nil
		},
		HoldBehindDefect: func(context.Context, string, string) error { return nil },
		Reportf:          func(string, ...any) {},
	})
	if !out.Handled || !out.Refused || out.Err != nil || out.Stop != "returned" {
		t.Fatalf("RouteObstacle(tooling on plumbing) = %+v, want handled worker return", out)
	}
	if held || filed || !refused || !forgotten || !abandoned {
		t.Fatalf("held=%v filed=%v refused=%v forgotten=%v abandoned=%v", held, filed, refused, forgotten, abandoned)
	}
	if detail == "" || key != EphemeralToolingEvidenceKey(command, evidence) {
		t.Fatalf("detail=%q key=%q, want worker guidance and deterministic key", detail, key)
	}
}

func TestRouteObstacleToolingOnRepoToolFilesDefect(t *testing.T) {
	t.Parallel()
	var filed bool
	RouteObstacle(context.Background(), RouteInput{
		ItemID:   "item-a",
		LaneID:   "lane-1",
		RunID:    "run-1",
		Seat:     "build",
		Backend:  "pi-build",
		BaseSHA:  "base",
		HeadSHA:  "base",
		Obstacle: Obstacle{Kind: ObstacleTooling, Fields: map[string]string{"COMMAND": "just check-ci", "EVIDENCE": "recipe failed", "PATHS": "tools/gate"}},
	}, RouteDeps{
		HasRequestWords:   func(context.Context, string) bool { return false },
		ToolingPathsExist: func(context.Context, Obstacle) bool { return true },
		RecordObstacleHold: func(context.Context, Obstacle) error {
			t.Fatal("repo tool obstacle held for operator instead of filing a defect")
			return nil
		},
		AbandonFromBase: func(context.Context, string, string, string, string, string) string { return "" },
		FileDefectItem: func(context.Context, string, Obstacle) (string, error) {
			filed = true
			return "defect-check-ci", nil
		},
		HoldBehindDefect: func(context.Context, string, string) error { return nil },
		Reportf:          func(string, ...any) {},
	})
	if !filed {
		t.Fatal("repo tool obstacle did not file a defect item")
	}
}

// A tooling obstacle whose command has no shim-compatible reproduction is held for the operator
// instead of filing a defect item that no build lane could satisfy.
func TestRouteObstacleToolingUnreproducibleHoldsForOperator(t *testing.T) {
	t.Parallel()
	var held, filed bool
	out := RouteObstacle(context.Background(), RouteInput{
		ItemID:   "item-a",
		LaneID:   "lane-1",
		RunID:    "run-1",
		Seat:     "build",
		Backend:  "pi-build",
		BaseSHA:  "base",
		HeadSHA:  "base",
		Obstacle: Obstacle{Kind: ObstacleTooling, Fields: map[string]string{"COMMAND": "./scripts/ec2-probe.sh", "EVIDENCE": "ssh timed out", "PATHS": "scripts/"}},
	}, RouteDeps{
		HasRequestWords:       func(context.Context, string) bool { return false },
		ToolingPathsExist:     func(context.Context, Obstacle) bool { return true },
		ToolingUnreproducible: func(context.Context, Obstacle) bool { return true },
		RecordObstacleHold: func(context.Context, Obstacle) error {
			held = true
			return nil
		},
		AbandonFromBase: func(context.Context, string, string, string, string, string) string { return "" },
		FileDefectItem: func(context.Context, string, Obstacle) (string, error) {
			filed = true
			return "defect-should-not-file", nil
		},
		HoldBehindDefect: func(context.Context, string, string) error { return nil },
		Reportf:          func(string, ...any) {},
	})
	if !out.Handled || out.Err != nil {
		t.Fatalf("RouteObstacle(unreproducible tooling) = %+v, want Handled=true, Err=nil", out)
	}
	if !held || filed {
		t.Fatalf("held=%v filed=%v, want held=true filed=false", held, filed)
	}
}
