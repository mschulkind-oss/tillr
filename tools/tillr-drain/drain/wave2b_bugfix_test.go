package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestReportedBlockNoAmendmentNextActorBuild(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	ctx := context.Background()

	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	conflict := item.Conflict{
		ConflictID:      "conflict-run-item-a-a5-n1",
		ItemID:          "item-a",
		RunID:           "run-item-a-a5-n1",
		Text:            "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: check wording",
		Status:          "raised",
		WaitingOn:       "design",
		BlockedCriteria: []string{"c1"},
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.RecordConflict(tx, conflict, l.cfg.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	wf := &Workflow{
		Name:    "conflict-answer",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "answer", Kind: "agent", Seat: "design", Access: "write"},
		},
	}
	d := Decision{
		ItemID:        "item-a",
		Seat:          "design",
		Attempt:       6,
		Workflow:      wf,
		NodeIndex:     0,
		BlockConflict: &conflict,
		RunRequest:    &run.Request{RunID: "run-item-a-a6-n1", ItemID: "item-a", Backend: "fixture"},
	}
	log := "The criterion is already clear.\n\nNO-AMENDMENT: request stands as written\nNEXT-ACTOR: build\nRESULT: blocked\n"
	if err := l.reportedBlock(ctx, d, log); err != nil {
		t.Fatalf("reportedBlock: %v", err)
	}

	r, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	var cause, nextActor, evidence string
	if err := r.ReadTx(ctx, func(rr *store.Reader) error {
		return rr.QueryRow(`SELECT cause, next_actor, evidence FROM node_endings WHERE run_id = ?`, d.RunRequest.RunID).Scan(&cause, &nextActor, &evidence)
	}); err != nil {
		t.Fatalf("query node_endings: %v", err)
	}
	if cause != "objection" || nextActor != "build" {
		t.Fatalf("node_endings = (cause=%q, next_actor=%q, evidence=%q), want (objection, build)", cause, nextActor, evidence)
	}
	if !strings.Contains(evidence, "request stands as written") {
		t.Fatalf("node_endings evidence = %q, want NO-AMENDMENT reason", evidence)
	}

	var payload string
	if err := r.ReadTx(ctx, func(rr *store.Reader) error {
		return rr.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_id = 'item-a' ORDER BY seq DESC LIMIT 1`, item.ConflictKind).Scan(&payload)
	}); err != nil {
		t.Fatalf("query conflict event: %v", err)
	}
	var saved item.Conflict
	if err := json.Unmarshal([]byte(payload), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Status != "answered" || saved.WaitingOn != "build" {
		t.Fatalf("conflict = (status=%q, waiting_on=%q), want (answered, build)", saved.Status, saved.WaitingOn)
	}
}

func TestReportedBlockNoAmendmentWithoutNextActorAndBodyRef(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	ctx := context.Background()

	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	conflict := item.Conflict{
		ConflictID:      "conflict-run-item-a-a2-n0",
		ItemID:          "item-a",
		RunID:           "run-item-a-a1-n1",
		BodyRef:         "docs/design/piano.md#item-a",
		Text:            "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: check wording",
		Status:          "raised",
		WaitingOn:       "design",
		BlockedCriteria: []string{"c1"},
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.RecordConflict(tx, conflict, l.cfg.Now().UTC())
	}); err != nil {
		t.Fatal(err)
	}
	s.Close()

	wf := &Workflow{
		Name:    "conflict-answer",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "answer", Kind: "agent", Seat: "design", Access: "write"},
		},
	}
	d := Decision{
		ItemID:        "item-a",
		Seat:          "design",
		Attempt:       2,
		Workflow:      wf,
		NodeIndex:     0,
		BlockConflict: &conflict,
		RunRequest:    &run.Request{RunID: "run-item-a-a2-n1", ItemID: "item-a", Backend: "fixture"},
	}
	log := "- **NO-AMENDMENT:** preserve existing design thresholds and legacy fixture isolation\nRESULT: blocked\n"
	if err := l.reportedBlock(ctx, d, log); err != nil {
		t.Fatalf("reportedBlock: %v", err)
	}

	r, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	var cause, nextActor, evidence string
	if err := r.ReadTx(ctx, func(rr *store.Reader) error {
		return rr.QueryRow(`SELECT cause, next_actor, evidence FROM node_endings WHERE run_id = ?`, d.RunRequest.RunID).Scan(&cause, &nextActor, &evidence)
	}); err != nil {
		t.Fatalf("query node_endings: %v", err)
	}
	if cause != "objection" || nextActor != "build" {
		t.Fatalf("node_endings = (cause=%q, next_actor=%q, evidence=%q), want (objection, build)", cause, nextActor, evidence)
	}
	if !strings.Contains(evidence, "preserve existing design thresholds") {
		t.Fatalf("node_endings evidence = %q, want NO-AMENDMENT reason", evidence)
	}

	var payload string
	if err := r.ReadTx(ctx, func(rr *store.Reader) error {
		return rr.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_id = 'item-a' ORDER BY seq DESC LIMIT 1`, item.ConflictKind).Scan(&payload)
	}); err != nil {
		t.Fatalf("query conflict event: %v", err)
	}
	var saved item.Conflict
	if err := json.Unmarshal([]byte(payload), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Status != "answered" || saved.WaitingOn != "build" {
		t.Fatalf("conflict = (status=%q, waiting_on=%q), want (answered, build)", saved.Status, saved.WaitingOn)
	}
}

func TestReportedBlockNonLandingObstacleHold(t *testing.T) {
	f, l, _ := workflowLoopFixture(t, "")
	l.nonLanding = true
	ctx := context.Background()

	wf := &Workflow{
		Name:    "deep-research",
		Version: 2,
		Stages: []WorkflowStage{
			{ID: "scope", Kind: "agent", Seat: "scout", Access: "read_only"},
		},
	}
	d := Decision{
		ItemID:     "item-a",
		Seat:       "scout",
		Attempt:    1,
		Workflow:   wf,
		NodeIndex:  0,
		RunRequest: &run.Request{RunID: "run-item-a-a1-n1", ItemID: "item-a", Backend: "fixture"},
	}
	report := "OBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: contradictory prompt\nRESULT: blocked\n"
	if err := l.reportedBlock(ctx, d, report); err != nil {
		t.Fatalf("reportedBlock: %v", err)
	}

	r, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	var waitingOn string
	if err := r.ReadTx(ctx, func(rr *store.Reader) error {
		return rr.QueryRow(`SELECT COALESCE(json_extract(payload, '$.waiting_on'), '') FROM events WHERE kind = ? AND object_id = 'item-a' ORDER BY seq DESC LIMIT 1`, item.ConflictKind).Scan(&waitingOn)
	}); err == nil && waitingOn == "design" {
		t.Fatalf("non-landing reportedBlock parked item on waiting_on=design; should record obstacle hold instead")
	}
	var heldCount int
	if err := r.ReadTx(ctx, func(rr *store.Reader) error {
		return rr.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'drain.obstacle-hold' AND object_id = 'item-a'`).Scan(&heldCount)
	}); err != nil {
		t.Fatal(err)
	}
	if heldCount == 0 {
		t.Fatalf("expected obstacle.held event for item-a in non-landing reportedBlock")
	}
}

func TestStderrSummaryExtractsFatalErrorOOM(t *testing.T) {
	tail := strings.Join([]string{
		"<--- Last few GCs --->",
		"[1234:0x5559]   45000 ms: Mark-Compact 4092.1 (4140.2) -> 4091.8 (4140.2) MB",
		"FATAL ERROR: Ineffective mark-compacts near heap limit Allocation failed - JavaScript heap out of memory",
		" 1: 0x555920e7a64f [pi]",
		" 2: 0x555920e7a650 [pi]",
		" 3: 0x555920e7a651 [pi]",
		" 4: 0x555920e7a652 [pi]",
		" 5: 0x555920e7a653 [pi]",
		" 6: 0x555920e7a654 [pi]",
	}, "\n")
	got := stderrSummary(tail)
	if !strings.Contains(got, "FATAL ERROR:") || !strings.Contains(got, "JavaScript heap out of memory") {
		t.Fatalf("stderrSummary = %q, want FATAL ERROR OOM summary", got)
	}
}

func TestApplyGraphProposalNonLandingAllowsUntrackedWorkflow(t *testing.T) {
	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	ctx := context.Background()

	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	// Create untracked workflow files in a plain non-Git directory.
	wfDir := filepath.Join(dir, "config", "tillr", "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	innerWF := `{"name":"research-tracks","version":1,"stages":[{"id":"track-1","kind":"agent","seat":"scout","access":"read_only"}],"edges":[]}`
	if err := os.WriteFile(filepath.Join(wfDir, "research-tracks@v1.json"), []byte(innerWF), 0o644); err != nil {
		t.Fatal(err)
	}
	outerWF := &Workflow{
		Name:    "deep-research",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "scope", Kind: "agent", Seat: "scout", Access: "read_only", MayReplace: map[string][]string{"investigate": {"research-tracks@v1"}}},
			{ID: "investigate", Kind: "agent", Seat: "scout", Access: "read_only"},
		},
		Edges: []WorkflowEdge{{From: "scope", To: "investigate"}},
	}

	l := &Loop{
		cfg: LoopConfig{
			Root:   dir,
			Store:  storePath,
			Policy: &Policy{Seats: map[string]string{"scout": "fixture"}, Backends: map[string]Backend{"fixture": {Adapter: "true"}}},
			Now:    func() time.Time { return time.Unix(1000, 0).UTC() },
		},
		nonLanding: true,
	}

	runID := "run-item-a-a1-n1"
	artDir := filepath.Join(RunDir(dir, runID), "artifacts")
	if err := os.MkdirAll(artDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artDir, "proposal.json"), []byte(`{"target":"investigate","workflow":"research-tracks@v1"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	d := Decision{
		ItemID:     "item-a",
		Attempt:    1,
		Workflow:   outerWF,
		NodeIndex:  0,
		RunRequest: &run.Request{RunID: runID, ItemID: "item-a"},
	}

	s, err = store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO workflow_selections(item_id, workflow, source, graph) VALUES('item-a', 'deep-research@v1', 'policy', '{}')`); err != nil {
			return err
		}
		return l.settleProposal(tx, &d, []nodeArtifact{{Name: "proposal", Type: "graph.proposal", Location: filepath.Join(artDir, "proposal.json")}})
	}); err != nil {
		t.Fatalf("applyGraphProposal: %v", err)
	}

	var rule string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT rule FROM graph_revisions WHERE proposing_run = ?`, runID).Scan(&rule)
	}); err != nil {
		t.Fatal(err)
	}
	if rule != "" {
		t.Fatalf("graph_revisions rule = %q, want empty (accepted)", rule)
	}
}

func TestSettleNodeDesignMissingOutputOffersFormatRepairPrompt(t *testing.T) {
	_, l, _ := workflowLoopFixture(t, "")
	l.nonLanding = true
	ctx := context.Background()

	wf := &Workflow{
		Name:    "design-doc",
		Version: 1,
		Stages: []WorkflowStage{
			{ID: "plan", Kind: "agent", Seat: "design", Access: "read_only", Outputs: map[string]string{"plan": "json"}},
		},
	}
	d := Decision{
		ItemID:     "item-a",
		Seat:       "design",
		Attempt:    1,
		Workflow:   wf,
		NodeIndex:  0,
		RunRequest: &run.Request{RunID: "run-item-a-a1-n1", ItemID: "item-a", Backend: "fixture"},
	}
	exit0 := 0
	rec := run.Record{
		RunID:    "run-item-a-a1-n1",
		ItemID:   "item-a",
		Backend:  "fixture",
		State:    run.StateExited,
		EndCause: run.EndNormalExit,
		ExitCode: &exit0,
	}
	var formatPrompt string
	handled, err := l.settleNodeFormat(ctx, d, rec, "All done.\nRESULT: done\n", l.cfg.Root, &LoopResult{}, false, &formatPrompt)
	if err != nil || !handled {
		t.Fatalf("settleNodeFormat = (%v, %v), want (true, nil)", handled, err)
	}
	if !strings.Contains(formatPrompt, "without writing the required structured output") {
		t.Fatalf("formatPrompt = %q, want structured output repair prompt", formatPrompt)
	}
}
