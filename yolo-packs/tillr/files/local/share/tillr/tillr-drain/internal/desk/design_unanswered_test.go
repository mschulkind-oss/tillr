package desk

import (
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/internal/triage"
)

func TestDesignReraiseTextRefusalDetail(t *testing.T) {
	t.Run("fence refusal with feedback", func(t *testing.T) {
		detail := "plan-task-missing-path: tools/missing.go"
		for _, feedback := range []string{"\n\n" + detail, detail} {
			got := DesignReraiseText(DesignFinding{
				RunID:    "run-design-1",
				Outcome:  "refused at " + runhistory.RefusalFence,
				Head:     "1234567890abcdef",
				Feedback: feedback,
			})
			wantPrefix := "Design run run-design-1 was refused at fence. Its commit 1234567890ab is pinned at refs/tillr/runs/run-design-1. A refusal is no attempt: answer the conflict again within the refusal.\n\n" + detail
			if got != wantPrefix {
				t.Fatalf("DesignReraiseText(%q) = %q, want %q", feedback, got, wantPrefix)
			}
		}
	})

	t.Run("fence refusal without feedback", func(t *testing.T) {
		got := DesignReraiseText(DesignFinding{
			RunID:   "run-design-2",
			Outcome: "refused at " + runhistory.RefusalFence,
		})
		want := "Design run run-design-2 was refused at fence. A refusal is no attempt: answer the conflict again within the refusal."
		if got != want {
			t.Fatalf("DesignReraiseText = %q, want %q", got, want)
		}
	})

	t.Run("gate refusal preserves existing text", func(t *testing.T) {
		got := DesignReraiseText(DesignFinding{
			RunID:    "run-design-3",
			Outcome:  "refused at " + runhistory.RefusalGate,
			Checks:   []string{"go-test"},
			Feedback: "\n\nFailing check go-test:\nFAIL",
		})
		want := "Design run run-design-3 was refused at the gate (failing checks: go-test). Fix what the gate refused and commit the answer again.\n\nFailing check go-test:\nFAIL"
		if got != want {
			t.Fatalf("DesignReraiseText = %q, want %q", got, want)
		}
	})

	t.Run("no-op refusal preserves existing text", func(t *testing.T) {
		got := DesignReraiseText(DesignFinding{
			RunID:    "run-design-4",
			Outcome:  "refused at " + runhistory.RefusalNoOp,
			Feedback: "ignored detail",
		})
		if !strings.Contains(got, "committed nothing and named no next actor") || !strings.Contains(got, triage.DesignNextActorField) || strings.Contains(got, "ignored detail") {
			t.Fatalf("DesignReraiseText = %q, want existing no-op text without feedback", got)
		}
	})
}
