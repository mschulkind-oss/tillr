package drain

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func gitOutputForTest(t *testing.T, root string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v failed: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func commitFilesForTest(t *testing.T, root string, files map[string]string, msg string) string {
	t.Helper()
	for rel, content := range files {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", abs, err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", abs, err)
		}
	}
	gitOutputForTest(t, root, "add", ".")
	gitOutputForTest(t, root, "commit", "-m", msg)
	return gitOutputForTest(t, root, "rev-parse", "HEAD")
}

func TestDesignerBriefInjectsAndAcknowledgesDependencyNotices(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-design-child")

	// Configure item-design-child on the plan seat with design_doc = docs/design/child.md.
	depDoc := "---\ntitle: \"Dep\"\nstage: DESIGN\n---\n# Dep\n\n## 1. Existing\nBody.\n"
	childDoc := "---\ntitle: \"Child\"\nstage: DESIGN\ndepends-on:\n  - dep.md\n---\n# Child\n"
	base := commitFilesForTest(t, f.root, map[string]string{
		"docs/design/dep.md":   depDoc,
		"docs/design/child.md": childDoc,
	}, "add design docs")

	templatePath := filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")
	stager := &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: templatePath,
		Now:      func() time.Time { return time.Date(2026, 12, 3, 2, 0, 0, 0, time.UTC) },
	}

	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET design_doc = 'docs/design/child.md', seat = 'plan', allowed_paths = '["docs/design/child.md","docs/design/child-plan.md"]' WHERE item_id = 'item-design-child'`); err != nil {
			return err
		}
		_, _, err := item.RecordDocumentChangeNotice(tx, item.DocumentChangeNotice{
			NoticeID:      "notice-child-1",
			DependentDoc:  "docs/design/child.md",
			DependencyDoc: "docs/design/dep.md",
			TrunkSHA:      base,
			OldBlob:       "1111111111111111111111111111111111111111",
			NewBlob:       "2222222222222222222222222222222222222222",
			Summary:       "diffstat: 1 file changed, 3 insertions(+); headings: ## 2. New Rule; ids: D-NEW1",
			CreatedAt:     "2026-12-03T01:55:00Z",
		}, time.Date(2026, 12, 3, 1, 55, 0, 0, time.UTC))
		return err
	})
	s.Close()
	if err != nil {
		t.Fatalf("seed item & notice: %v", err)
	}

	runID := "run-item-design-child-1"
	spec := StageSpec{
		LaneID:     "lane-1",
		ItemID:     "item-design-child",
		RunID:      runID,
		Backend:    "fixture",
		WorkingDir: WorktreeDir,
		BaseSHA:    base,
	}
	if err := stager.Stage(ctx, spec); err != nil {
		t.Fatalf("LaneStager.Stage: %v", err)
	}

	briefPath := filepath.Join(f.laneRoot, "lane-1", BriefFile)
	briefBytes, err := os.ReadFile(briefPath)
	if err != nil {
		t.Fatalf("read brief: %v", err)
	}
	brief := string(briefBytes)
	for _, want := range []string{
		"## Dependency documents changed on trunk",
		"docs/design/dep.md",
		base,
		"diffstat: 1 file changed, 3 insertions(+)",
		"## 2. New Rule",
		"D-NEW1",
		"this notice is advisory and does not hold the queue",
	} {
		if !strings.Contains(brief, want) {
			t.Fatalf("brief missing %q:\n%s", want, brief)
		}
	}

	// Verify adapter preflight accepts the brief with the injected section.
	preflight, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "preflight.sh"))
	if err != nil {
		t.Fatalf("resolve preflight: %v", err)
	}
	if out, err := exec.Command("sh", "-c", `. "$1"; PROG=probe; preflight_brief "$2"`, "preflight", preflight, briefPath).CombinedOutput(); err != nil {
		t.Fatalf("preflight_brief rejected brief: %v\n%s", err, out)
	}

	// Verify delivered_run_id was stamped on launch.
	s, err = store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	var deliveredRunID, acknowledgedAt string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT delivered_run_id, acknowledged_at FROM document_change_notices WHERE notice_id = 'notice-child-1'`).Scan(&deliveredRunID, &acknowledgedAt)
	}); err != nil {
		t.Fatalf("query notice after stage: %v", err)
	}
	s.Close()
	if deliveredRunID != runID {
		t.Fatalf("delivered_run_id = %q, want %q", deliveredRunID, runID)
	}
	if acknowledgedAt != "" {
		t.Fatalf("acknowledged_at before completion = %q, want empty", acknowledgedAt)
	}

	// Clean run completion acknowledges the notice.
	l := f.loop(t, &recordingSteps{}, stager)
	dec := Decision{
		Action:  ActionDispatch,
		ItemID:  "item-design-child",
		LaneID:  "lane-1",
		Seat:    "plan",
		Attempt: 1,
		RunRequest: &run.Request{
			RunID:   runID,
			ItemID:  "item-design-child",
			LaneID:  "lane-1",
			Backend: "fixture",
		},
	}
	ackAt := time.Date(2026, 12, 3, 2, 5, 0, 0, time.UTC)
	if err := l.acknowledgeDependencyNotices(ctx, dec, runID, ackAt); err != nil {
		t.Fatalf("acknowledgeDependencyNotices: %v", err)
	}

	s, err = store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	var unackCount int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT delivered_run_id, acknowledged_at FROM document_change_notices WHERE notice_id = 'notice-child-1'`).Scan(&deliveredRunID, &acknowledgedAt); err != nil {
			return err
		}
		notices, err := item.UnacknowledgedNotices(r, "docs/design/child.md")
		if err != nil {
			return err
		}
		unackCount = len(notices)
		return nil
	}); err != nil {
		t.Fatalf("query notice after ack: %v", err)
	}
	s.Close()
	if acknowledgedAt == "" {
		t.Fatal("expected acknowledged_at to be set after clean completion")
	}
	if unackCount != 0 {
		t.Fatalf("unacknowledged notices = %d, want 0", unackCount)
	}

	// Re-staging after acknowledgment does not inject the notice section again.
	spec2 := spec
	spec2.RunID = "run-item-design-child-2"
	if err := stager.Stage(ctx, spec2); err != nil {
		t.Fatalf("LaneStager.Stage(2): %v", err)
	}
	brief2Bytes, err := os.ReadFile(briefPath)
	if err != nil {
		t.Fatalf("read brief 2: %v", err)
	}
	if strings.Contains(string(brief2Bytes), "## Dependency documents changed on trunk") {
		t.Fatalf("expected no dependency notice section after acknowledgment, got:\n%s", string(brief2Bytes))
	}
}

func TestWholeDocumentDependencyNeverHoldsItem(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-design-active", "item-design-resting", "item-design-decided")

	baseDocV1 := "---\ntitle: \"Base\"\nstage: DESIGN\n---\n# Base\n\n## 1. Initial\nOriginal text.\n"
	activeDoc := "---\ntitle: \"Active\"\nstage: DESIGN\ndepends-on:\n  - base.md\n---\n# Active\n"
	restingDoc := "---\ntitle: \"Resting\"\nstage: DESIGN\ndepends-on:\n  - base.md\n---\n# Resting\n"
	decidedDoc := "---\ntitle: \"Decided\"\nstage: DECIDED\ndepends-on:\n  - base.md\n---\n# Decided\n"

	tip0 := commitFilesForTest(t, f.root, map[string]string{
		"docs/design/base.md":    baseDocV1,
		"docs/design/active.md":  activeDoc,
		"docs/design/resting.md": restingDoc,
		"docs/design/decided.md": decidedDoc,
	}, "seed design docs")

	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET design_doc = 'docs/design/active.md', seat = 'plan', state = 'in-queue', waiting_on = '' WHERE item_id = 'item-design-active'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET design_doc = 'docs/design/resting.md', seat = 'design', state = 'blocked', waiting_on = '{"waiter":"owner","reason":"question-open"}' WHERE item_id = 'item-design-resting'`); err != nil {
			return err
		}
		if _, err := tx.Exec(`UPDATE items SET design_doc = 'docs/design/decided.md', seat = 'plan', state = 'landed', waiting_on = '' WHERE item_id = 'item-design-decided'`); err != nil {
			return err
		}
		_, err := item.Sync(ctx, tx.Reader(), tx, item.SyncInput{
			Root:    f.root,
			Partial: true,
			Documents: []item.SyncDocument{
				{Path: "docs/design/base.md", Content: []byte(baseDocV1)},
				{Path: "docs/design/active.md", Content: []byte(activeDoc)},
				{Path: "docs/design/resting.md", Content: []byte(restingDoc)},
				{Path: "docs/design/decided.md", Content: []byte(decidedDoc)},
			},
			At: time.Date(2026, 12, 3, 2, 0, 0, 0, time.UTC),
		})
		return err
	}); err != nil {
		t.Fatalf("seed items & sync: %v", err)
	}
	s.Close()

	l := f.loop(t, &recordingSteps{}, &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath})
	if l.cfg.Policy != nil {
		if l.cfg.Policy.Seats == nil {
			l.cfg.Policy.Seats = map[string]string{}
		}
		l.cfg.Policy.Seats["plan"] = "fixture"
		l.cfg.Policy.Seats["design"] = "fixture"
		l.cfg.Policy.Seats["build"] = "fixture"
		l.cfg.Policy.Seats["verify"] = "fixture"
		l.cfg.Policy.Seats["review"] = "fixture"
		l.cfg.Policy.Seats["scout"] = "fixture"
	}
	if _, err := l.refreshTrunkCache(ctx, tip0); err != nil {
		t.Fatalf("refreshTrunkCache(tip0): %v", err)
	}

	// Substantive change to base.md on trunk.
	tip1 := commitFilesForTest(t, f.root, map[string]string{
		"docs/design/base.md": baseDocV1 + "\n## 2. Updated\nAdded D-BASE1.\n",
	}, "substantive base change")

	if _, err := l.refreshTrunkCache(ctx, tip1); err != nil {
		t.Fatalf("refreshTrunkCache(tip1): %v", err)
	}

	// Verify notices were emitted for all three dependents, yet resting & DECIDED stay un-woken
	// and active stays runnable with no waiting_on.
	s, err = store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	var activeState, activeWaiting, restingState, decidedState string
	var unack []item.DocumentChangeNotice
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT state, waiting_on FROM items WHERE item_id = 'item-design-active'`).Scan(&activeState, &activeWaiting); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id = 'item-design-resting'`).Scan(&restingState); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT state FROM items WHERE item_id = 'item-design-decided'`).Scan(&decidedState); err != nil {
			return err
		}
		var rErr error
		unack, rErr = item.AllUnacknowledgedNotices(r)
		return rErr
	}); err != nil {
		t.Fatalf("read state after trunk advance: %v", err)
	}
	s.Close()

	if len(unack) != 3 {
		t.Fatalf("len(AllUnacknowledgedNotices) = %d, want 3 (%+v)", len(unack), unack)
	}
	if activeState != StateInQueue || activeWaiting != "" {
		t.Fatalf("active item = (state=%q, waiting_on=%q), want (%q, empty)", activeState, activeWaiting, StateInQueue)
	}
	if restingState != StateBlocked {
		t.Fatalf("resting item state = %q, want %q (OQ-DDQ1 Option A: never wake resting)", restingState, StateBlocked)
	}
	if decidedState != StateLanded {
		t.Fatalf("decided item state = %q, want %q (OQ-DDQ1 Option A: never wake DECIDED)", decidedState, StateLanded)
	}

	// Plan pass on item-design-active dispatches it without holding on whole-doc dependency or unacknowledged notice.
	s, err = store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatalf("store.OpenRead: %v", err)
	}
	var envs []record.Envelope
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var pErr error
		envs, pErr = Plan(r, Pass{
			Root:           f.root,
			StorePath:      f.storePath,
			Now:            "2026-12-03T02:10:00Z",
			AvailableLanes: &l.cfg.Lanes,
		}, l.cfg.Policy, docquestions.NewTreeQuestions(f.root))
		return pErr
	}); err != nil {
		t.Fatalf("Plan: %v", err)
	}
	s.Close()

	var activeDecision *Decision
	for _, env := range envs {
		if env.Kind != DecisionKind {
			continue
		}
		var d Decision
		if err := json.Unmarshal(env.Payload, &d); err != nil {
			t.Fatalf("unmarshal decision: %v", err)
		}
		if d.ItemID == "item-design-active" {
			activeDecision = &d
			break
		}
	}
	if activeDecision == nil || activeDecision.Action != ActionDispatch {
		t.Fatalf("item-design-active decision = %+v, want ActionDispatch", activeDecision)
	}
}
