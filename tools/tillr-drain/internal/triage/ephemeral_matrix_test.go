package triage

import (
	"context"
	"testing"
)

// ephemeralMatrixRow is one representative command for the four D-ETO1 classes and for the
// negative controls. want names the route each command must take through RouteObstacle.
type ephemeralMatrixRow struct {
	name    string
	command string
	// ephemeral reports whether IsEphemeralToolingCommand must classify the command ad hoc.
	ephemeral bool
	// pathsOutside and unreproducible describe the deps a non-ephemeral row runs under.
	pathsOutside   bool
	unreproducible bool
	want           string // "ephemeral", "defect" or "hold"
}

var ephemeralFourRuleMatrix = []ephemeralMatrixRow{
	{name: "rule1 expanded utility", command: "git rev-parse --verify HEAD", ephemeral: true, want: "ephemeral"},
	{name: "rule2 unquoted compound", command: "go test ./internal/triage | tail -n 3", ephemeral: true, want: "ephemeral"},
	{name: "rule3 inline interpreter", command: `python3 -c "print('probe')"`, ephemeral: true, want: "ephemeral"},
	{name: "rule4 tmp script", command: "/tmp/tc-probe/run.sh --check", ephemeral: true, want: "ephemeral"},
	{name: "rule4 lane scratch script", command: "/workspace/.tillr/lanes/lane-a/scratch/run-1/probe.sh --check", ephemeral: true, want: "ephemeral"},
	{name: "control quoted pipe in repo tool argument", command: `just check-ci "a|b"`, want: "defect"},
	{name: "control bare repository CLI", command: "wharf up --level blocks", want: "defect"},
	{name: "control repository CLI after cd wrapper", command: "cd /workspace/repo && wharf up --level blocks -v", want: "defect"},
	{name: "control plumbing after cd wrapper remains ephemeral", command: "cd /workspace/repo && git status", ephemeral: true, want: "ephemeral"},
	{name: "control repository script path", command: "./scripts/ec2-probe.sh --dry-run", want: "defect"},
	{name: "control interpreter -m module", command: "python3 -m tillr_probe --check", want: "defect"},
	{name: "control build/test runner", command: "go test ./internal/triage -run TestX", want: "defect"},
	{name: "control out-of-repository path", command: "/opt/vendor/probe --check", pathsOutside: true, want: "hold"},
	{name: "control unreproducible command", command: "./scripts/ec2-probe.sh --dry-run", unreproducible: true, want: "hold"},
}

func TestIsEphemeralToolingCommandFourRuleMatrix(t *testing.T) {
	t.Parallel()
	for _, row := range ephemeralFourRuleMatrix {
		if got := IsEphemeralToolingCommand(row.command); got != row.ephemeral {
			t.Errorf("%s: IsEphemeralToolingCommand(%q) = %v, want %v", row.name, row.command, got, row.ephemeral)
		}
	}
}

func TestRouteObstacleEphemeralToolingFourRuleMatrix(t *testing.T) {
	t.Parallel()
	for _, row := range ephemeralFourRuleMatrix {
		t.Run(row.name, func(t *testing.T) {
			evidence := "transient probe output: pid=1234"
			var refused, forgotten, abandoned, filed, held, waited bool
			var detail, key string
			out := RouteObstacle(context.Background(), RouteInput{
				ItemID:   "item-a",
				LaneID:   "lane-1",
				RunID:    "run-1",
				Seat:     "build",
				Backend:  "pi-build",
				BaseSHA:  "base",
				HeadSHA:  "base",
				Obstacle: Obstacle{Kind: ObstacleTooling, Fields: map[string]string{"COMMAND": row.command, "EVIDENCE": evidence, "PATHS": "tools/gate"}},
			}, RouteDeps{
				HasRequestWords: func(context.Context, string) bool { return false },
				RefuseNoOp: func(_ context.Context, _ string, d, k string) error {
					refused, detail, key = true, d, k
					return nil
				},
				ForgetSegment:     func(string) { forgotten = true },
				AbandonFromBase:   func(context.Context, string, string, string, string, string) string { abandoned = true; return "" },
				ToolingPathsExist: func(context.Context, Obstacle) bool { return !row.pathsOutside },
				ToolingUnreproducible: func(context.Context, Obstacle) bool {
					return row.unreproducible
				},
				RecordObstacleHold: func(context.Context, Obstacle) error { held = true; return nil },
				FileDefectItem: func(context.Context, string, Obstacle) (string, error) {
					filed = true
					return "defect-probe", nil
				},
				HoldBehindDefect: func(context.Context, string, string) error { waited = true; return nil },
				Reportf:          func(string, ...any) {},
			})
			if out.Err != nil {
				t.Fatalf("RouteObstacle err = %v", out.Err)
			}
			if !out.Handled {
				t.Fatalf("RouteObstacle Handled=false for %q, want Handled=true", row.command)
			}
			if row.want != "ephemeral" {
				if refused || filed != (row.want == "defect") || held != (row.want == "hold") || waited != (row.want == "defect") {
					t.Fatalf("%s: refused=%v filed=%v held=%v waited=%v, want route %s", row.command, refused, filed, held, waited, row.want)
				}
				return
			}
			if !refused || !out.Refused {
				t.Fatalf("RouteObstacle refused=%v out.Refused=%v, want true for %q", refused, out.Refused, row.command)
			}
			if detail != EphemeralToolingRefusalDetail(row.command) {
				t.Fatalf("refusal detail = %q, want EphemeralToolingRefusalDetail(%q)", detail, row.command)
			}
			if key != EphemeralToolingEvidenceKey(row.command, evidence) {
				t.Fatalf("refusal key = %q, want EphemeralToolingEvidenceKey", key)
			}
			if !forgotten || !abandoned {
				t.Fatalf("worker continuation forgotten=%v abandoned=%v, want both true", forgotten, abandoned)
			}
			if filed || held || waited {
				t.Fatalf("ephemeral route filed=%v held=%v waited=%v, want all false", filed, held, waited)
			}
		})
	}
}
