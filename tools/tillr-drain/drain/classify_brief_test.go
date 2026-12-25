package drain

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/boundedoutput"
	"github.com/mschulkind-oss/tillr-drain/internal/contextdag"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestExpansionBriefClassifyStepUsesShortBriefWithTaskAndForkList(t *testing.T) {
	t.Run("without_forks", func(t *testing.T) {
		f, l := generatedFixture(t)
		l.cfg.ClassifyUnanchored = true
		id := fileFixtureRequest(t, f, "build", singleWorkerWorkflow, nil)
		d := planFor(t, l, id)
		if d.Action != ActionDispatch || d.Seat != "classify" || d.Workflow == nil || d.Workflow.Stages[d.NodeIndex].ID != "classify" {
			t.Fatalf("expected classify dispatch, got action=%s seat=%s workflow=%+v", d.Action, d.Seat, d.Workflow)
		}
		if d.RunRequest == nil || d.RunRequest.MaxTurns != 45 {
			t.Fatalf("classify dispatch MaxTurns = %v, want 45", d.RunRequest)
		}
		node := d.Workflow.Stages[d.NodeIndex]
		s := &LaneStager{ContextDAG: true,
			Root:     f.root,
			Store:    f.storePath,
			LaneRoot: f.laneRoot,
			Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"),
		}
		spec := StageSpec{
			ItemID:     d.ItemID,
			LaneID:     d.LaneID,
			RunID:      d.RunRequest.RunID,
			Backend:    d.RunRequest.Backend,
			WorkingDir: WorktreeDir,
			BaseSHA:    runGit(t, f.root, "rev-parse", TrunkRef),
			Node:       &node,
		}
		if err := s.Stage(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
		briefPath := filepath.Join(f.laneRoot, d.LaneID, BriefFile)
		raw, err := os.ReadFile(briefPath)
		if err != nil {
			t.Fatal(err)
		}
		brief := string(raw)
		for _, want := range []string{"## Precomputed context", "repo:build-contract", "tool-free", `"outcome": "no-decision"`, `"kind": "no-change"`, "explanation", "evidence", "Never emit repo with empty write_paths", "tillr-drain context query <node_id> [--param k=v]", "use only"} {
			if !strings.Contains(brief, want) {
				t.Fatalf("classify brief missing precomputed context marker %q:\n%s", want, brief)
			}
		}
		if !strings.Contains(brief, "Classify delivery") {
			t.Fatalf("classify brief missing classify task:\n%s", brief)
		}
		if !strings.Contains(brief, "write_paths") || !strings.Contains(brief, "do not run tests or diagnose") {
			t.Fatalf("classify brief missing write_paths / no-test-or-diagnose guidance:\n%s", brief)
		}
		if !strings.Contains(brief, "never grep, search, or read `.tillr/`") {
			t.Fatalf("classify brief missing .tillr/ grep prohibition:\n%s", brief)
		}
		if !strings.Contains(brief, "Output delivery (json):") {
			t.Fatalf("classify brief missing delivery output path:\n%s", brief)
		}
		if strings.Contains(brief, "Valid forks") {
			t.Fatalf("classify brief carries a fork list after fork delivery was removed:\n%s", brief)
		}
		if strings.Contains(brief, "bin/pi-forks.list") {
			t.Fatalf("classify brief names non-existent bin/pi-forks.list:\n%s", brief)
		}
		for _, unwanted := range []string{
			"commit it in the target worktree",
			"TestArchitecture",
			"just pack-sync",
			"The goal is the commit",
		} {
			if strings.Contains(brief, unwanted) {
				t.Fatalf("classify brief carried build brief text %q:\n%s", unwanted, brief)
			}
		}
		if suffix := requestWordsSuffix([]byte(requestWords)); !strings.HasSuffix(brief, suffix) {
			t.Fatalf("classify brief does not end with saved request words:\n%s", brief)
		}
		if err := probePreflight(t, briefPath); err != nil {
			t.Fatalf("adapter preflight rejected classify brief: %v", err)
		}
	})
}

type classifyReportSteps struct {
	*workflowSteps
	classifyReport   string
	classifyDelivery string
	briefs           map[string][]string
}

func (s *classifyReportSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	if s.briefs == nil {
		s.briefs = map[string][]string{}
	}
	lane := filepath.Join(s.f.laneRoot, req.LaneID)
	target := filepath.Join(lane, WorktreeDir)
	briefPath := filepath.Join(lane, BriefFile)
	for i, arg := range req.Command {
		if arg == "--brief" && i+1 < len(req.Command) {
			briefPath = req.Command[i+1]
		}
	}
	if raw, err := os.ReadFile(briefPath); err == nil {
		s.briefs[req.NodeID] = append(s.briefs[req.NodeID], string(raw))
	}
	switch req.NodeID {
	case "classify":
		outDir := nodeOutputsDir(s.f.root, req.RunID)
		if err := os.MkdirAll(outDir, 0o755); err != nil {
			return run.Record{}, "", err
		}
		delivery := s.classifyDelivery
		if delivery == "" {
			delivery = `{"kind":"repo","write_paths":["tools/item-a/built.go"]}`
		}
		if err := os.WriteFile(filepath.Join(outDir, "delivery"), []byte(delivery), 0o644); err != nil {
			return run.Record{}, "", err
		}
		durable := run.DurableDir(lane, req.RunID)
		reportPath := filepath.Join(durable, "report.md")
		writeForkFile(s.t, reportPath, s.classifyReport)
		rec := run.Record{
			RunID:        req.RunID,
			ItemID:       req.ItemID,
			LaneID:       req.LaneID,
			Backend:      req.Backend,
			State:        run.StateExited,
			ExitCode:     countPtr(0),
			StartedAt:    "2026-11-20T10:00:00Z",
			FinishedAt:   "2026-11-20T10:01:00Z",
			ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
		}
		st, err := store.Open(ctx, s.f.storePath, true)
		if err != nil {
			return rec, s.classifyReport, err
		}
		defer st.Close()
		err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		return rec, s.classifyReport, err
	case "work":
		s.firstHead = runGit(s.t, target, "rev-parse", "HEAD")
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0o755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/built.go"), "package itema\n")
		runGit(s.t, target, "add", "tools/item-a/built.go")
		runGit(s.t, target, "commit", "-qm", "feat: implement tools/item-a/built.go")
		durable := run.DurableDir(lane, req.RunID)
		report := "Built.\nRESULT: done\n"
		reportPath := filepath.Join(durable, "report.md")
		writeForkFile(s.t, reportPath, report)
		rec := run.Record{
			RunID:        req.RunID,
			ItemID:       req.ItemID,
			LaneID:       req.LaneID,
			Backend:      req.Backend,
			State:        run.StateExited,
			ExitCode:     countPtr(0),
			StartedAt:    "2026-11-20T10:00:00Z",
			FinishedAt:   "2026-11-20T10:01:00Z",
			ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}},
		}
		st, err := store.Open(ctx, s.f.storePath, true)
		if err != nil {
			return rec, report, err
		}
		defer st.Close()
		err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
		return rec, report, err
	default:
		return s.workflowSteps.Run(ctx, req)
	}
}

func TestSingleJobRequestWorkBriefContainsClassifyReport(t *testing.T) {
	f, l, base := plannedFixture(t)
	l.cfg.ClassifyUnanchored = true
	l.cfg.Policy.Seats["classify"] = "fixture"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-a'`)
		return err
	})
	// Use a general unanchored request (without a single concrete file path) so
	// the planner runs classify rather than taking the trivial single-file fast-path.
	reqID := fileFixtureRequestWith(t, f, "Investigate the item-a workflow and implement the fix across the affected packages.\n", "build", singleWorkerWorkflow, nil, false)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE request_words SET seat_explicit = 1 WHERE item_id = ?`, reqID)
		return err
	})

	classifyReport := "Classify findings: target is repo; touch only tools/item-a/built.go.\nRESULT: done\n"
	steps := &classifyReportSteps{workflowSteps: base, classifyReport: classifyReport}
	l.cfg.Steps = steps
	result := &LoopResult{}
	for i := 0; i < 8 && result.Landed == 0; i++ {
		graphPass(t, l, result)
	}
	if result.Landed != 1 {
		t.Fatalf("single-job request did not land: %+v", result)
	}
	workBriefs := steps.briefs["work"]
	if len(workBriefs) != 1 {
		t.Fatalf("work briefs=%d, want 1", len(workBriefs))
	}
	for _, want := range []string{
		"Read the previous node report:",
		"Previous node report:",
		"Classify findings: target is repo; touch only tools/item-a/built.go.",
	} {
		if !strings.Contains(workBriefs[0], want) {
			t.Fatalf("work brief missing classify report line %q:\n%s", want, workBriefs[0])
		}
	}
}

func TestClassifyBriefRoutesCachedTopicsFromWordsAndItemMetadata(t *testing.T) {
	f, _ := generatedFixture(t)
	baseSHA := runGit(t, f.root, "rev-parse", TrunkRef)
	requestWords := []byte("Inspect docs/design/body.md before classifying.")
	seedSeatTopicDigest(t, f.root, baseSHA, "cached body topic marker", contextdag.RouteInput{Body: string(requestWords)})
	seedSeatTopicDigest(t, f.root, baseSHA, "cached source topic marker", contextdag.RouteInput{SourceDoc: "docs/design/source.md"})
	seedSeatTopicDigest(t, f.root, baseSHA, "cached touched topic marker", contextdag.RouteInput{TouchedPaths: []string{"docs/design/touched.md"}})

	stager := &LaneStager{ContextDAG: true, Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot}
	values := briefValues{
		{Placeholder: "ITEM_ID", Text: "item-context"}, {Placeholder: "TITLE", Text: "Context routing"},
		{Placeholder: "TASK", Text: "fallback task"}, {Placeholder: "RUN_ID", Text: "run-context"},
		{Placeholder: "BACKEND", Text: "fixture"}, {Placeholder: "BASE_SHA", Text: baseSHA},
		{Placeholder: "TARGET", Text: f.root}, {Placeholder: "TARGET_KIND", Text: "trunk"},
		{Placeholder: "DATE", Text: "2026-01-02"}, {Placeholder: "TIMEOUT_SECONDS", Text: "60"},
	}
	brief, err := stager.classifyBrief(StageSpec{
		RunID: "run-context",
		Node:  &WorkflowStage{ID: "classify", Seat: "classify", Access: "read", Prompt: "Classify delivery."},
	}, stagedItem{
		ItemID: "item-context", Title: "Context routing", DesignDoc: "docs/design/source.md",
		AllowedPaths: []string{"docs/design/touched.md"},
	}, values, requestWords, nil, filepath.Join(f.laneRoot, "lane-1", "scratch", "run-context"))
	if err != nil {
		t.Fatalf("classifyBrief: %v", err)
	}
	for _, marker := range []string{"cached body topic marker", "cached source topic marker", "cached touched topic marker"} {
		if !strings.Contains(brief, marker) {
			t.Fatalf("classify brief missing %q:\n%s", marker, brief)
		}
	}
}

func TestClassifyBriefCapsFactsCarriedAndKeepsFullLog(t *testing.T) {
	f, _ := generatedFixture(t)
	stager := &LaneStager{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot}
	durableDir := filepath.Join(f.laneRoot, "lane-1", "scratch", "run-capped")
	detail := strings.Repeat("界", boundedoutput.MaxBytes/len("界")+100) + "unique-classify-tail"
	values := briefValues{
		{Placeholder: "ITEM_ID", Text: "item-capped"}, {Placeholder: "TITLE", Text: "Capped facts"},
		{Placeholder: "TASK", Text: "classify"}, {Placeholder: "RUN_ID", Text: "run-capped"},
		{Placeholder: "BACKEND", Text: "fixture"}, {Placeholder: "BASE_SHA", Text: "deadbeef"},
		{Placeholder: "TARGET", Text: f.root}, {Placeholder: "TARGET_KIND", Text: "trunk"},
		{Placeholder: "DATE", Text: "2026-01-02"}, {Placeholder: "TIMEOUT_SECONDS", Text: "60"},
	}
	brief, err := stager.classifyBrief(StageSpec{
		RunID: "run-capped", Node: &WorkflowStage{ID: "classify", Seat: "classify", Access: "read", Prompt: "Classify delivery."},
		Returned: &ReturnedEnding{RunID: "run-before", Cause: RefusalGate, Detail: detail},
	}, stagedItem{ItemID: "item-capped", Title: "Capped facts"}, values, nil, nil, durableDir)
	if err != nil {
		t.Fatal(err)
	}
	facts := strings.SplitN(strings.SplitN(brief, "## Facts carried\n\n", 2)[1], "\n\n## Method", 2)[0]
	if len(facts) > boundedoutput.MaxBytes {
		t.Fatalf("classify Facts carried is %d bytes, want <= %d", len(facts), boundedoutput.MaxBytes)
	}
	log, err := os.ReadFile(filepath.Join(durableDir, "facts-carried.log"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(log), "unique-classify-tail") {
		t.Fatal("classify facts log did not preserve full output")
	}
}

func TestClassifyRepoEmptyWritePathsStillRefused(t *testing.T) {
	f, _ := generatedFixture(t)
	path := filepath.Join(t.TempDir(), "delivery.json")
	if err := os.WriteFile(path, []byte(`{"kind":"repo","write_paths":[]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := classifyDelivery(f.root, []nodeArtifact{{Name: "delivery", Type: "json", Location: path}}, false)
	if d != nil || err == nil || !strings.Contains(err.Error(), "repo delivery needs write_paths") {
		t.Fatalf("empty repo delivery = (%+v, %v), want repo delivery needs write_paths", d, err)
	}
}

func TestClassifyNoChangeParsesAndSettlesWithoutWorkDispatch(t *testing.T) {
	f, l, base := plannedFixture(t)
	l.cfg.ClassifyUnanchored = true
	l.cfg.Policy.Seats["classify"] = "fixture"
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state = 'closed' WHERE item_id = 'item-a'`)
		return err
	})
	itemID := fileFixtureRequestWith(t, f, "Resolve the reported failure across the affected packages.\n", "build", singleWorkerWorkflow, nil, false)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE request_words SET seat_explicit = 1 WHERE item_id = ?`, itemID)
		return err
	})
	steps := &classifyReportSteps{
		workflowSteps:    base,
		classifyReport:   "Classify findings: the request is already satisfied.\nRESULT: done\n",
		classifyDelivery: `{"kind":"no-change","explanation":"the reported failure is stale","evidence":"the repository's real targeted test command passes"}`,
	}
	l.cfg.Steps = steps
	result := &LoopResult{}
	for i := 0; i < 4; i++ {
		graphPass(t, l, result)
		if itemStateOf(t, f.storePath, itemID) == "closed" {
			break
		}
	}
	if got := itemStateOf(t, f.storePath, itemID); got != "closed" {
		t.Fatalf("item state = %q, want closed", got)
	}
	if len(steps.briefs["classify"]) != 1 || len(steps.briefs["work"]) != 0 {
		t.Fatalf("classify briefs=%d work briefs=%d, want one classify and no work", len(steps.briefs["classify"]), len(steps.briefs["work"]))
	}
	delivery, err := l.recordedDelivery(context.Background(), itemID)
	if err != nil {
		t.Fatalf("recorded no-change delivery: %v", err)
	}
	if delivery.Kind != "no-change" || delivery.Explanation == "" || delivery.Evidence == "" {
		t.Fatalf("recorded delivery = %+v, want explicit no-change evidence", delivery)
	}
}

func TestClassifyNoDecisionOutcome(t *testing.T) {
	f, _ := generatedFixture(t)
	section := contextdag.ClassifyContextSection(context.Background(), contextdag.RouteInput{RepoRoot: f.root}, "deadbeef")
	if !strings.Contains(section, contextdag.NoDecisionOutcome) {
		t.Fatalf("classify context section lacks the no-decision bail-out:\n%s", section)
	}
	for _, outcome := range []string{"no-decision", " No-Decision ", "needs-more-context"} {
		path := filepath.Join(t.TempDir(), "delivery.json")
		body := `{"outcome": "` + outcome + `", "reason": "cross-package ambiguity"}`
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		d, err := classifyDelivery(f.root, []nodeArtifact{{Name: "delivery", Type: "json", Location: path}}, false)
		var parseErr deliveryParseError
		var nd *boundary.NoDecisionError
		if d != nil || !errors.As(err, &parseErr) || !errors.As(err, &nd) || nd.Reason != "cross-package ambiguity" {
			t.Fatalf("outcome %q: want no-decision parse refusal, got %v, %v", outcome, d, err)
		}
	}
}

func TestClassifyBriefInjectsPrecomputedBundleAndNoDecisionHandling(t *testing.T) {
	f, _ := generatedFixture(t)
	baseSHA := runGit(t, f.root, "rev-parse", TrunkRef)
	stager := &LaneStager{ContextDAG: true, Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot}
	values := briefValues{
		{Placeholder: "ITEM_ID", Text: "item-bundle"}, {Placeholder: "TITLE", Text: "Bundle routing"},
		{Placeholder: "TASK", Text: "fallback task"}, {Placeholder: "RUN_ID", Text: "run-bundle"},
		{Placeholder: "BACKEND", Text: "fixture"}, {Placeholder: "BASE_SHA", Text: baseSHA},
		{Placeholder: "TARGET", Text: f.root}, {Placeholder: "TARGET_KIND", Text: "trunk"},
		{Placeholder: "DATE", Text: "2026-01-02"}, {Placeholder: "TIMEOUT_SECONDS", Text: "60"},
	}
	brief, err := stager.classifyBrief(StageSpec{
		RunID: "run-bundle",
		Node:  &WorkflowStage{ID: "classify", Seat: "classify", Access: "read", Prompt: "Classify delivery."},
	}, stagedItem{ItemID: "item-bundle", Title: "Bundle routing"}, values, []byte("Route the bundle."), nil,
		filepath.Join(f.laneRoot, "lane-1", "scratch", "run-bundle"))
	if err != nil {
		t.Fatalf("classifyBrief: %v", err)
	}
	for _, want := range []string{
		"## Precomputed context",
		"### Context: repo:build-contract",
		"### Context: repo:tree-and-packages",
		"### Context: docs:index",
		"### Context: seat:intake-rules",
		"## Targeted context expansion",
		`{"outcome": "no-decision", "reason": "<missing context>"}`,
	} {
		if !strings.Contains(brief, want) {
			t.Fatalf("classify brief missing %q", want)
		}
	}
	if strings.Index(brief, "## Precomputed context") > strings.Index(brief, "## Settled decisions") {
		t.Fatal("precomputed context must precede the settled decisions section")
	}
}
