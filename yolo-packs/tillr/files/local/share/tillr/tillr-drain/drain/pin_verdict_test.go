package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/judgesettle"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-item/item"
)

// pinVerdictRepo is a repository whose item pin refs the verdict tests move by hand. The
// lane root is a sibling directory, so the stager's git calls run against the repo itself.
func pinVerdictRepo(t *testing.T) (*LaneStager, string) {
	t.Helper()
	root := filepath.Join(t.TempDir(), "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "init", "-q", "-b", "main")
	runGit(t, root, "config", "user.email", "t@example.com")
	runGit(t, root, "config", "user.name", "t")
	if err := os.WriteFile(filepath.Join(root, "f.txt"), []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", "f.txt")
	runGit(t, root, "commit", "-q", "-m", "one")
	s := &LaneStager{Root: root, LaneRoot: filepath.Join(t.TempDir(), "lanes")}
	return s, root
}

func TestBuildAttemptScopeGate(t *testing.T) {
	operator := &RetryCandidate{RunID: "r", Available: true, Origin: internalplanner.RetryOriginOperator}
	automatic := &RetryCandidate{RunID: "r", Available: true, Origin: internalplanner.RetryOriginAutomatic}
	unavailable := &RetryCandidate{RunID: "r", Available: false, Origin: internalplanner.RetryOriginOperator}
	cases := []struct {
		name string
		spec StageSpec
		want bool
	}{
		{"plain build attempt", StageSpec{}, false},
		{"block conflict", StageSpec{BlockConflict: &item.Conflict{}}, true},
		{"design continuation", StageSpec{DesignContinuationHead: "abc"}, true},
		{"split call", StageSpec{SplitCall: &item.SplitCall{}}, true},
		{"rewrite call", StageSpec{RewriteCall: &item.RewriteCall{}}, true},
		{"filing read", StageSpec{FilingRead: true}, true},
		{"left undone", StageSpec{LeftUndone: []item.LeftUndoneEntry{{}}}, true},
		{"operator retry", StageSpec{RetryCandidate: operator}, true},
		{"automatic retry", StageSpec{RetryCandidate: automatic}, false},
		{"unavailable operator retry", StageSpec{RetryCandidate: unavailable}, false},
	}
	for _, tc := range cases {
		if got := StageSpecOutOfScope(tc.spec); got != tc.want {
			t.Errorf("%s: StageSpecOutOfScope = %v, want %v", tc.name, got, tc.want)
		}
	}
	if !DecisionOutOfScope(Decision{LeftUndoneCandidate: &judgesettle.Candidate{}}) {
		t.Error("a left_undone candidate decision must be out of scope")
	}
	if !DecisionOutOfScope(Decision{DesignContinuationFrom: "run-1"}) {
		t.Error("a design continuation decision must be out of scope")
	}
	if DecisionOutOfScope(Decision{}) {
		t.Error("a plain decision must be in scope")
	}
}

func TestRetryCandidateEmptyOriginRejected(t *testing.T) {
	if err := checkRetryOrigin(&RetryCandidate{RunID: "r", Available: true}); err == nil {
		t.Fatal("an available candidate with empty Origin must be refused")
	}
	if err := checkRetryOrigin(&RetryCandidate{RunID: "r", Available: false}); err != nil {
		t.Fatalf("an unavailable candidate needs no origin: %v", err)
	}
	if err := checkRetryOrigin(nil); err != nil {
		t.Fatalf("no candidate: %v", err)
	}
}

func TestItemPinInspectionTwoProbes(t *testing.T) {
	ctx := context.Background()
	s, root := pinVerdictRepo(t)
	id := "item-pin-probe"
	ref := itemPinRef(id)

	exists, sha, err := s.itemPinInspection(ctx, id)
	if err != nil || exists || sha != "" {
		t.Fatalf("no pin: exists=%v sha=%q err=%v", exists, sha, err)
	}

	head := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
	runGit(t, root, "update-ref", ref, head)
	exists, sha, err = s.itemPinInspection(ctx, id)
	if err != nil || !exists || sha != head {
		t.Fatalf("commit pin: exists=%v sha=%q err=%v", exists, sha, err)
	}

	// A pin on a blob exists but does not resolve to a commit: an error, not an absent pin.
	blob := strings.TrimSpace(runGit(t, root, "hash-object", "-w", "--stdin", "--no-filters"))
	runGit(t, root, "update-ref", ref, blob)
	exists, _, err = s.itemPinInspection(ctx, id)
	if err == nil || !exists {
		t.Fatalf("blob pin: want an error with exists=true, got exists=%v err=%v", exists, err)
	}
}

func TestRestoreSourcePinVerdicts(t *testing.T) {
	ctx := context.Background()
	s, root := pinVerdictRepo(t)
	id := "item-verdicts"
	head := strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
	runGit(t, root, "update-ref", itemPinRef(id), head)

	// absent: a proved absence is not re-probed into a restore. It starts clean at the base, so
	// nothing is restored from the pin, and it errors only with no commit to start from.
	if sha, err := s.restoreSourcePin(ctx, StageSpec{ItemID: id, BaseSHA: head, PinVerdict: PinVerdict{Kind: PinVerdictAbsent}}); err != nil || sha != "" {
		t.Errorf("absent verdict with a base: sha=%q err=%v, want empty and no error", sha, err)
	}
	if _, err := s.restoreSourcePin(ctx, StageSpec{ItemID: id, PinVerdict: PinVerdict{Kind: PinVerdictAbsent}}); err == nil {
		t.Error("absent verdict with no start commit must return the missing-pin error")
	}
	// dropped: nothing is restored, even with a pin present.
	if sha, err := s.restoreSourcePin(ctx, StageSpec{ItemID: id, PinVerdict: PinVerdict{Kind: PinVerdictDropped}}); err != nil || sha != "" {
		t.Errorf("dropped verdict: sha=%q err=%v, want empty", sha, err)
	}
	// keep(P): the proved commit is restored by SHA.
	if sha, err := s.restoreSourcePin(ctx, StageSpec{ItemID: id, PinVerdict: PinVerdict{Kind: PinVerdictKeep, SHA: "deadbeef"}}); err != nil || sha != "deadbeef" {
		t.Errorf("keep verdict: sha=%q err=%v, want deadbeef", sha, err)
	}
	// exempt: keeps the existing itemPinRef resolution.
	if sha, err := s.restoreSourcePin(ctx, StageSpec{ItemID: id, PinVerdict: PinVerdict{Kind: PinVerdictExempt}}); err != nil || sha != head {
		t.Errorf("exempt verdict: sha=%q err=%v, want %s", sha, err, head)
	}
}

func TestEffectivePinVerdictOutOfScopeIsExempt(t *testing.T) {
	ctx := context.Background()
	s, _ := pinVerdictRepo(t)
	v, err := s.effectivePinVerdict(ctx, StageSpec{ItemID: "item-x", LeftUndone: []item.LeftUndoneEntry{{}}})
	if err != nil || v.Kind != PinVerdictExempt {
		t.Fatalf("out-of-scope unset verdict: kind=%v err=%v, want exempt", v.Kind, err)
	}
	if _, err := s.effectivePinVerdict(ctx, StageSpec{ItemID: "item-x", RetryCandidate: &RetryCandidate{RunID: "r", Available: true}}); err == nil {
		t.Fatal("an available retry with no origin must be refused before any mutation")
	}
}
