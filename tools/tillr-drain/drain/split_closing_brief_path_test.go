package drain

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/splitclosing"
	"github.com/mschulkind-oss/tillr-item/item"
)

// TestSplitClosingRequestBriefPathIsTheStagedLaneBrief pins the path a split closing
// check's pi request hands run-pi: the --brief that ensureRequestBrief gives the request
// must be the brief.md StageBriefFiles wrote, with the same text, and preflight_brief
// (the check run-pi makes before it launches) must accept it.
func TestSplitClosingRequestBriefPathIsTheStagedLaneBrief(t *testing.T) {
	preflightPath, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "preflight.sh"))
	if err != nil {
		t.Fatal(err)
	}
	_, l, _, parent, parts := splitClosingFixture(t)
	// The closing check runs on the pi adapter, as startCheck dispatches it: the review
	// seat's backend names the real run-pi, not a generic fixture adapter.
	runPi, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "pi", "run-pi"))
	if err != nil {
		t.Fatal(err)
	}
	l.cfg.Policy.Backends["reviewer"] = Backend{Adapter: runPi, Model: "review-model"}
	criteria := []splitclosing.Criterion{
		{ID: "c1", Text: "First criterion", ClaimClass: "verification", Hash: item.CriterionHash("First criterion")},
	}
	reqTrue := true
	statement := &item.SplitStatement{
		Parts: []item.SplitPart{{Label: "first", Title: "First", Share: "Part A", Required: &reqTrue}},
		Coverage: map[string][]item.SplitCoverage{
			"c1": {{Part: "first", ClosingCheck: true}},
		},
	}
	const mainSHA = "1234567890abcdef1234567890abcdef12345678"
	landings := []item.SplitPartLanding{
		{Label: "first", ItemID: parts["first"], Required: true, State: StateLanded, Commit: mainSHA},
	}
	words := []byte("Closing check words for the brief path regression.")
	runID := "closing-" + parent + "-n1"

	brief := splitclosing.FormatClosingBrief(
		parent,
		runID,
		l.cfg.Root,
		mainSHA,
		"abcdef1234567890abcdef1234567890abcdef12",
		filepath.Join(t.TempDir(), "eval.output"),
		seatLines(l.currentPolicy()),
		words,
		requestWordsSuffix,
		criteria,
		statement,
		landings,
	)

	laneID, laneDir, durableDir := splitclosing.Dirs(l.cfg.Root, l.cfg.LaneRoot, l.laneDirPath, runID)
	if err := splitclosing.StageBriefFiles(l.cfg.Root, runID, laneDir, durableDir, brief, braceLiteralCount(brief)); err != nil {
		t.Fatalf("StageBriefFiles: %v", err)
	}
	if err := os.WriteFile(filepath.Join(durableDir, endingCapabilityFile), []byte("footer\n"), 0o644); err != nil {
		t.Fatalf("write durable ending-capability: %v", err)
	}

	req := l.currentPolicy().Request(parent, laneID, runID, "reviewer")
	req.Seat = "review"
	if len(req.Command) == 0 || filepath.Base(req.Command[0]) != "run-pi" {
		t.Fatalf("closing request is not a pi run: %v", req.Command)
	}
	for _, arg := range req.Command {
		if arg == "--brief" || strings.HasPrefix(arg, "--brief=") {
			t.Fatalf("closing request already names a --brief before staging: %v", req.Command)
		}
	}
	ensureRequestBrief(l.cfg.LaneRoot, req)

	briefArg := ""
	for i := 1; i+1 < len(req.Command); i++ {
		if req.Command[i] == "--brief" {
			briefArg = req.Command[i+1]
		}
	}
	if briefArg == "" {
		t.Fatalf("closing request carries no --brief: %v", req.Command)
	}
	wantPath, err := filepath.Abs(filepath.Join(laneDir, BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	if briefArg != wantPath {
		t.Fatalf("--brief = %s, want the staged lane brief %s", briefArg, wantPath)
	}
	got, err := os.ReadFile(briefArg)
	if err != nil {
		t.Fatalf("read --brief path: %v", err)
	}
	if string(got) != brief {
		t.Fatalf("--brief path does not hold the staged closing brief")
	}
	out, err := exec.Command("sh", "-c", `PROG=run-pi; . "$1"; preflight_brief "$2"`, "_", preflightPath, briefArg).CombinedOutput()
	if err != nil {
		t.Fatalf("preflight_brief(%s) refused the closing request's brief: %v\n%s", briefArg, err, out)
	}
}
