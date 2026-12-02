package drain

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

type readOnlyReturnSteps struct {
	*workflowSteps
	acts       map[string][]string
	nodes      []string
	briefs     []string
	heads      []string
	priorFiles []string
}

func (s *readOnlyReturnSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.mu.Lock()
	s.runs = append(s.runs, req)
	node := req.NodeID
	n := 0
	for _, seen := range s.nodes {
		if seen == node {
			n++
		}
	}
	s.nodes = append(s.nodes, node)
	s.mu.Unlock()

	lane := filepath.Join(s.f.laneRoot, req.LaneID)
	target := filepath.Join(lane, WorktreeDir)
	brief, err := os.ReadFile(filepath.Join(lane, BriefFile))
	if err != nil {
		return run.Record{}, "", err
	}
	head := runGit(s.t, target, "rev-parse", "HEAD")

	s.mu.Lock()
	s.briefs = append(s.briefs, string(brief))
	s.heads = append(s.heads, head)
	if len(s.runs) == 1 {
		s.firstHead = head
	}
	s.mu.Unlock()

	act := "clean"
	if acts := s.acts[node]; n < len(acts) {
		act = acts[n]
	}

	switch act {
	case "commit":
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/ro-commit.txt"), "unauthorized commit\n")
		runGit(s.t, target, "add", ".")
		runGit(s.t, target, "commit", "-qm", "unauthorized read-only commit")
	case "dirty":
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/ro-dirty.txt"), "unauthorized dirty\n")
	case "dirty-other":
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/ro-dirty-other.txt"), "second violation\n")
	case "write-build":
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/built.txt"), "built work\n")
		runGit(s.t, target, "add", ".")
		runGit(s.t, target, "commit", "-qm", "build work")
	case "clean":
		for _, p := range s.priorFiles {
			if _, statErr := os.Stat(filepath.Join(target, p)); statErr != nil {
				s.t.Errorf("expected prior work %s at nodeBase, got: %v", p, statErr)
			}
		}
	}

	report := "Node " + node + " completed.\nRESULT: done\n"
	path := filepath.Join(lane, "report-"+req.RunID+".md")
	if err := os.WriteFile(path, []byte(report), 0644); err != nil {
		return run.Record{}, "", err
	}
	rec := run.Record{
		RunID:        req.RunID,
		ItemID:       req.ItemID,
		LaneID:       req.LaneID,
		Backend:      req.Backend,
		State:        run.StateExited,
		ExitCode:     countPtr(0),
		StartedAt:    "2026-12-02T00:00:00Z",
		FinishedAt:   "2026-12-02T00:00:00Z",
		ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: path}},
	}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, err
}

func readRefusalsForItem(t *testing.T, storePath, itemID string) []refusalPayload {
	t.Helper()
	st, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	var out []refusalPayload
	if err := st.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind=? AND json_extract(payload,'$.item_id')=? ORDER BY seq`, RefusalKind, itemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var p refusalPayload
			if err := json.Unmarshal([]byte(raw), &p); err != nil {
				return err
			}
			out = append(out, p)
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func gitRefExists(t *testing.T, repo, ref string) (string, bool) {
	t.Helper()
	cmd := exec.Command("git", "-C", repo, "rev-parse", "--verify", "--quiet", ref)
	out, err := cmd.Output()
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(out)), true
}

func setupReadOnlyWorkflowLoop(t *testing.T, workflowJSON string, acts map[string][]string, priorFiles []string) (refusalLoopFixture, *Loop, *readOnlyReturnSteps, string) {
	t.Helper()
	f := newRefusalLoopFixtureWithLanes(t, 2, "item-a", "item-b")
	for _, p := range []string{"config/tillr/workflows", "briefs"} {
		if err := os.MkdirAll(filepath.Join(f.root, p), 0755); err != nil {
			t.Fatal(err)
		}
	}
	writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/ro-test@v1.json"), workflowJSON)
	writeForkFile(t, filepath.Join(f.root, "briefs/item-a.md"), "# Task\nBuild a result.\n")
	runGit(t, f.root, "add", ".")
	runGit(t, f.root, "commit", "-qm", "read-only workflow fixture")
	base := runGit(t, f.root, "rev-parse", "HEAD")

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id='item-b'`); err != nil {
			return err
		}
		_, err := tx.Exec(`UPDATE items SET workflow='ro-test@v1', body_ref='' WHERE item_id='item-a'`)
		return err
	})
	stage := &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
	}
	steps := &readOnlyReturnSteps{
		workflowSteps: &workflowSteps{t: t, f: f},
		acts:          acts,
		priorFiles:    priorFiles,
	}
	l := f.loop(t, steps, stage)
	holdWALKeeper(t, f.storePath)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.Policy.Seats = map[string]string{
		"classify": "fixture",
		"build":    "fixture",
		"verify":   "fixture",
	}
	return f, l, steps, base
}

func TestReadOnlyBoundaryReturnAndRepeatHold(t *testing.T) {
	classifyThenBuild := `{
  "name": "ro-test",
  "version": 1,
  "stages": [
    {"id": "classify", "seat": "classify", "kind": "agent", "access": "read_only"},
    {"id": "build", "seat": "build", "kind": "agent", "access": "write"}
  ],
  "edges": [
    {"from_node": "classify", "to_node": "build"}
  ]
}`

	t.Run("first_commit_returns_clean_and_lands", func(t *testing.T) {
		f, l, steps, base := setupReadOnlyWorkflowLoop(t, classifyThenBuild, map[string][]string{
			"classify": {"commit", "clean"},
			"build":    {"write-build"},
		}, nil)
		result := &LoopResult{}

		// Pass 1-2: classify commits -> refused with ReadOnlyEscape=true, pinned at runs/<run1>, item pin NOT created.
		for i := 0; i < 2; i++ {
			if _, err := l.pass(context.Background(), result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)
		}
		refusals := readRefusalsForItem(t, f.storePath, "item-a")
		if len(refusals) != 1 {
			t.Fatalf("refusals = %d, want 1 (%+v)", len(refusals), refusals)
		}
		r1 := refusals[0]
		if r1.Step != RefusalFence || !r1.ReadOnlyEscape || r1.WorkerSession == nil {
			t.Fatalf("refusal = %+v, want Step=fence ReadOnlyEscape=true with WorkerSession", r1)
		}
		if r1.WorkerSession.SessionID != "" || r1.WorkerSession.NodeIndex != 0 || r1.WorkerSession.HeadSHA != base || r1.WorkerSession.NodeBaseSHA != base {
			t.Fatalf("worker session = %+v, want fresh session at node 0 and base %s", r1.WorkerSession, base)
		}
		run1 := steps.runs[0].RunID
		if _, ok := gitRefExists(t, f.root, pinRef(run1)); !ok {
			t.Fatalf("expected unauthorized commit pinned at %s", pinRef(run1))
		}
		if sha, ok := gitRefExists(t, f.root, itemPinRef("item-a")); ok {
			t.Fatalf("item pin must not be created when nodeBase==base, got %s", sha)
		}
		wt := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
		if head := runGit(t, wt, "rev-parse", "HEAD"); head != base {
			t.Fatalf("worktree HEAD = %s, want reset to %s", head, base)
		}

		// Verify not held on boundary-scope-escape.
		plans := mustPlan(t, l)
		for _, p := range plans {
			if p.decision.ItemID == "item-a" && p.decision.Action == ActionHold {
				t.Fatalf("expected returned read-only stage not to hold, got %+v", p.decision)
			}
		}

		// Pass 3-6: returned classify runs cleanly, then build runs and lands.
		for i := 0; i < 4; i++ {
			if _, err := l.pass(context.Background(), result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)
		}
		if result.Landed != 1 {
			t.Fatalf("Landed = %d, want 1 (result=%+v)", result.Landed, result)
		}
		if len(steps.runs) != 3 || steps.runs[0].NodeID != "classify" || steps.runs[1].NodeID != "classify" || steps.runs[2].NodeID != "build" {
			t.Fatalf("runs = %+v, want [classify classify build]", steps.runs)
		}
		returnedBriefText := steps.briefs[1]
		if !strings.Contains(returnedBriefText, "classify") || !strings.Contains(returnedBriefText, "read_only") || !strings.Contains(returnedBriefText, pinRef(run1)) {
			t.Fatalf("returned brief missing classify/read_only/runPin:\n%s", returnedBriefText)
		}
	})

	t.Run("first_dirty_after_write_preserves_prior_work", func(t *testing.T) {
		buildThenVerify := `{
  "name": "ro-test",
  "version": 1,
  "stages": [
    {"id": "build", "seat": "build", "kind": "agent", "access": "write"},
    {"id": "verify", "seat": "verify", "kind": "agent", "access": "read_only"}
  ],
  "edges": [
    {"from_node": "build", "to_node": "verify"}
  ]
}`
		f, l, steps, base := setupReadOnlyWorkflowLoop(t, buildThenVerify, map[string][]string{
			"build":  {"write-build"},
			"verify": {"dirty", "clean"},
		}, []string{"tools/item-a/built.txt"})
		result := &LoopResult{}

		// Pass 1-3: build commits (advancing nodeBase != base), verify leaves dirty file.
		for i := 0; i < 3; i++ {
			if _, err := l.pass(context.Background(), result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)
		}
		if len(steps.runs) != 2 || steps.runs[0].NodeID != "build" || steps.runs[1].NodeID != "verify" {
			t.Fatalf("runs = %+v, want [build verify]", steps.runs)
		}
		nodeBase := steps.heads[1]
		if nodeBase == base {
			t.Fatalf("expected nodeBase != base after build commit")
		}
		verifyRun1 := steps.runs[1].RunID
		if _, ok := gitRefExists(t, f.root, preservedPrefix+verifyRun1); !ok {
			t.Fatalf("expected dirty edit preserved at %s%s", preservedPrefix, verifyRun1)
		}
		if itemPin, ok := gitRefExists(t, f.root, itemPinRef("item-a")); ok && itemPin != nodeBase {
			t.Fatalf("item pin = %s, want %s (nodeBase)", itemPin, nodeBase)
		}
		wt := filepath.Join(f.laneRoot, "lane-1", WorktreeDir)
		if dirty := strings.TrimSpace(runGit(t, wt, "status", "--porcelain", "--untracked-files=all")); dirty != "" {
			t.Fatalf("worktree not clean after reset: %q", dirty)
		}
		if head := runGit(t, wt, "rev-parse", "HEAD"); head != nodeBase {
			t.Fatalf("worktree HEAD = %s, want %s", head, nodeBase)
		}

		// Pass 4-5: returned verify runs cleanly from nodeBase and lands.
		for i := 0; i < 2; i++ {
			if _, err := l.pass(context.Background(), result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)
		}
		if result.Landed != 1 {
			t.Fatalf("Landed = %d, want 1 (result=%+v)", result.Landed, result)
		}
		if len(steps.runs) != 3 || steps.runs[2].NodeID != "verify" || steps.heads[2] != nodeBase {
			t.Fatalf("expected verify to rerun at nodeBase %s, got runs=%+v heads=%+v", nodeBase, steps.runs, steps.heads)
		}
		if !strings.Contains(steps.briefs[2], preservedPrefix+verifyRun1) {
			t.Fatalf("returned verify brief missing preserved ref %s%s:\n%s", preservedPrefix, verifyRun1, steps.briefs[2])
		}
	})

	t.Run("second_violation_on_returned_run_holds", func(t *testing.T) {
		f, l, steps, _ := setupReadOnlyWorkflowLoop(t, classifyThenBuild, map[string][]string{
			"classify": {"commit", "dirty-other"},
		}, nil)
		result := &LoopResult{}

		for i := 0; i < 4; i++ {
			if _, err := l.pass(context.Background(), result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)
		}
		if len(steps.runs) != 2 || steps.runs[0].NodeID != "classify" || steps.runs[1].NodeID != "classify" {
			t.Fatalf("runs = %+v, want two classify runs", steps.runs)
		}
		refusals := readRefusalsForItem(t, f.storePath, "item-a")
		if len(refusals) != 2 {
			t.Fatalf("refusals = %d, want 2 (%+v)", len(refusals), refusals)
		}
		if !refusals[0].ReadOnlyEscape || refusals[1].ReadOnlyEscape {
			t.Fatalf("ReadOnlyEscape flags = [%v, %v], want [true, false]", refusals[0].ReadOnlyEscape, refusals[1].ReadOnlyEscape)
		}
		run1, run2 := steps.runs[0].RunID, steps.runs[1].RunID
		if !strings.Contains(refusals[1].Detail, run1) || !strings.Contains(refusals[1].Detail, run2) {
			t.Fatalf("second refusal detail missing both runs' preserved refs:\n%s", refusals[1].Detail)
		}
		if _, ok := gitRefExists(t, f.root, pinRef(run1)); !ok {
			t.Fatalf("expected run1 commit pinned at %s", pinRef(run1))
		}
		if _, ok := gitRefExists(t, f.root, preservedPrefix+run2); !ok {
			t.Fatalf("expected run2 dirty edit preserved at %s%s", preservedPrefix, run2)
		}
		plans := mustPlan(t, l)
		held := false
		for _, p := range plans {
			if p.decision.ItemID == "item-a" {
				if p.decision.Action != ActionHold || p.decision.Reason != ReasonBoundaryScopeEscape {
					t.Fatalf("decision = %+v, want hold on %s", p.decision, ReasonBoundaryScopeEscape)
				}
				held = true
			}
		}
		if !held {
			t.Fatalf("expected item-a to be held on %s", ReasonBoundaryScopeEscape)
		}
	})

	t.Run("read_only_command_node_holds_immediately", func(t *testing.T) {
		cmdWorkflow := `{
  "name": "ro-test",
  "version": 1,
  "stages": [
    {"id": "check", "kind": "command", "command_ref": "check", "access": "read_only"}
  ],
  "edges": []
}`
		f, l, _, _ := setupReadOnlyWorkflowLoop(t, cmdWorkflow, map[string][]string{
			"check": {"dirty"},
		}, nil)
		cmdCfg, _ := json.Marshal(map[string]any{"check": CommandEntry{Argv: []string{"true"}, Flags: map[string]string{}}})
		writeForkFile(t, filepath.Join(f.root, "config/tillr/commands.json"), string(cmdCfg))
		runGit(t, f.root, "add", "config/tillr/commands.json")
		runGit(t, f.root, "commit", "-qm", "add command entry")

		result := &LoopResult{}
		for i := 0; i < 2; i++ {
			if _, err := l.pass(context.Background(), result); err != nil {
				t.Fatal(err)
			}
			drainOwned(t, l, result)
		}
		refusals := readRefusalsForItem(t, f.storePath, "item-a")
		if len(refusals) != 1 || refusals[0].Step != RefusalFence || refusals[0].ReadOnlyEscape {
			t.Fatalf("refusals = %+v, plans = %+v, want single RefusalFence with ReadOnlyEscape=false", refusals, mustPlan(t, l))
		}
		plans := mustPlan(t, l)
		held := false
		for _, p := range plans {
			if p.decision.ItemID == "item-a" {
				if p.decision.Action != ActionHold || p.decision.Reason != ReasonBoundaryScopeEscape {
					t.Fatalf("decision = %+v, want immediate hold on %s", p.decision, ReasonBoundaryScopeEscape)
				}
				held = true
			}
		}
		if !held {
			t.Fatalf("expected read_only command node to hold immediately on %s", ReasonBoundaryScopeEscape)
		}
	})
}
