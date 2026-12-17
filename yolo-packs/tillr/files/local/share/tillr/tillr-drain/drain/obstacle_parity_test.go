package drain

import (
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/claude"
)

// The claude obstacle tool validates a call against its own kind table, and the settle parser
// reads the footer against ObstacleRequired. The two must hold the same kinds and fields, or a
// tool call accepts a kind settle later faults on (a kind the settle parser refuses).
func TestTheClaudeObstacleToolAcceptsTheSettleKindsAndFieldsExactly(t *testing.T) {
	t.Parallel()
	toolKinds := make([]string, 0, len(claude.ObstacleRequired))
	for kind := range claude.ObstacleRequired {
		toolKinds = append(toolKinds, kind)
	}
	slices.Sort(toolKinds)
	if got, want := strings.Join(toolKinds, ","), strings.Join(ObstacleKinds(), ","); got != want {
		t.Fatalf("tool kinds %q, settle kinds %q", got, want)
	}
	for _, kind := range ObstacleKinds() {
		if !slices.Equal(claude.ObstacleRequired[kind], obstacleRequired[kind]) {
			t.Fatalf("%s: tool requires %v, settle requires %v", kind, claude.ObstacleRequired[kind], obstacleRequired[kind])
		}
		if !slices.Equal(claude.ObstacleOptional[kind], obstacleOptional[kind]) {
			t.Fatalf("%s: tool allows %v, settle allows %v", kind, claude.ObstacleOptional[kind], obstacleOptional[kind])
		}
	}
	for _, kind := range []string{"delivery", "fence", "time"} {
		if _, ok := claude.ObstacleRequired[kind]; ok {
			t.Fatalf("the tool accepts %q, which settle refuses", kind)
		}
		if problem := workerEndingProblem("OBSTACLE: " + kind + "\nFORK: pi\nRESULT: blocked"); problem == "" {
			t.Fatalf("settle accepts %q", kind)
		}
	}
}
