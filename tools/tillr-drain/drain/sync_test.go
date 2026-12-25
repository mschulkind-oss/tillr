package drain_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

// commitDocument commits one tracked document into the fixture repository.
func commitDocument(t *testing.T, f loopFixture, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(f.root, filepath.FromSlash(name))), 0o755); err != nil {
		t.Fatalf("creating the document's directory failed: %v", err)
	}
	writeFile(t, filepath.Join(f.root, filepath.FromSlash(name)), content)
	git(t, f.root, "add", name)
	git(t, f.root, "commit", "-m", "document "+name)
}

// syncLoop is the fixture's loop with the questions source stubbed to answer the documents
// given as present with nothing open, so an item synced from a document is dispatchable on
// its merits rather than held for an index this machine may not have.
func syncLoop(t *testing.T, f loopFixture, steps *drain.ProcessSteps, report *bytes.Buffer, docs ...string) *drain.Loop {
	t.Helper()
	entries := []map[string]any{}
	for _, d := range docs {
		entries = append(entries, map[string]any{"path": d, "questions": []map[string]any{}})
	}
	loop, err := drain.NewLoop(drain.LoopConfig{ExitWhenDrained: true,
		Root: f.root, Store: f.store, LaneRoot: f.laneRoot, Lanes: []string{laneName(1)},
		Policy: f.policy, Steps: &evidenceProcessSteps{steps},
		Stage:        passStager{root: f.root, laneRoot: f.laneRoot, fence: []string{"candidate.txt"}},
		QuestionsCmd: strings.Fields(indexStub(t, entries...)),
		Now:          steps.Now, Report: report,
	})
	if err != nil {
		t.Fatalf("building the loop failed: %v", err)
	}
	return loop
}

// The loop syncs the documents before it plans: an item that exists only as a block in a
// tracked document is in the store by the first tick, so that tick dispatches and lands it.
// A loop that planned first would find an empty store and stop drained with nothing run.
func TestTheLoopSyncsTheDocumentsBeforeItsFirstPlan(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter))
	commitDocument(t, f, "docs/plan.md", "# Plan\n\n### Write the candidate\n\n"+
		"<!-- tillr: item\n     id=\"item-from-doc\"\n     paths=\"candidate.txt\" -->\n\n- **c1:** candidate.txt exists.\n")
	fixtureAt(t, f.store)

	var report bytes.Buffer
	steps := f.steps(t, always(t, "gate", 0), always(t, "land", 0), always(t, "verdict", 0))
	result, err := syncLoop(t, f, steps, &report, "docs/plan.md").Run(context.Background())
	if err != nil {
		t.Fatalf("the loop failed: %v\n%s", err, report.String())
	}
	if result.Sync == nil || result.Sync.Created != 1 || len(result.Sync.Findings) != 0 {
		t.Fatalf("the startup sync did not create the document's item: %+v\n%s", result.Sync, report.String())
	}
	if result.Dispatched != 1 || result.Landed != 1 {
		t.Fatalf("the loop dispatched %d and landed %d, want the synced item run and landed\n%s",
			result.Dispatched, result.Landed, report.String())
	}
	if countMatching(lines(t, f.count), "gate --item item-from-doc") != 1 {
		t.Fatalf("the gate never judged the synced item: %v", lines(t, f.count))
	}
	text := report.String()
	if strings.Index(text, "loop: sync: created 1") < 0 {
		t.Fatalf("the report does not carry the sync line:\n%s", text)
	}
}

// A sync finding is the documents' defect, not the loop's: the loop reports it, records it
// in its result, and drains what was written.
func TestASyncFindingDoesNotStopTheLoop(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter))
	commitDocument(t, f, "docs/bad.md", "### Bad\n<!-- tillr: item id=\"item-bad\" paths=\"candidate.txt\" rank=\"a\" -->\n- **c1:** x\n")
	fixtureAt(t, f.store)

	var report bytes.Buffer
	steps := f.steps(t, always(t, "gate", 0), always(t, "land", 0), always(t, "verdict", 0))
	result, err := syncLoop(t, f, steps, &report, "docs/bad.md").Run(context.Background())
	if err != nil {
		t.Fatalf("a sync finding failed the loop: %v\n%s", err, report.String())
	}
	if result.Stop != drain.StopQueueDrained {
		t.Fatalf("the loop stopped %q, want %q", result.Stop, drain.StopQueueDrained)
	}
	if result.Sync == nil || len(result.Sync.Findings) != 1 || !strings.Contains(result.Sync.Findings[0], "unknown-attribute") {
		t.Fatalf("the result does not record the finding: %+v", result.Sync)
	}
	if !strings.Contains(report.String(), "loop: sync finding: docs/bad.md:2 (Bad) item-bad: unknown-attribute") {
		t.Fatalf("the report does not name the finding:\n%s", report.String())
	}
}

func TestSyncFindingHoldsTheStaleDefinitionWhileAnotherItemLands(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter))
	fixtureAt(t, f.store, itemRecord("item-bad", "in-queue"), itemRecord("item-good", "in-queue"))
	commitDocument(t, f, "docs/good.md", "### Add independent work\n\nThe sibling remains dispatchable.\n\n<!-- tillr: item id=\"item-good\" paths=\"candidate.txt\" -->\n- **c1:** The candidate exists.\n")
	commitDocument(t, f, "docs/bad.md", "### Bad\n<!-- tillr: item id=\"item-bad\" paths=\"candidate.txt\" rank=\"a\" -->\n- **c1:** x\n")
	var report bytes.Buffer
	steps := f.steps(t, always(t, "gate", 0), always(t, "land", 0), always(t, "verdict", 0))
	result, err := syncLoop(t, f, steps, &report, "docs/bad.md", "docs/good.md").Run(context.Background())
	if err != nil || result.Stop != drain.StopQueueDrained || result.Landed != 1 {
		t.Fatalf("finding stopped sibling: %+v / %v; %s", result, err, &report)
	}
	fault := faultOf(t, f.store, "item-bad")
	if fault.Reason != drain.ReasonDefinitionSyncFailed || !strings.Contains(fault.Detail, "unknown-attribute") || !strings.Contains(fault.Detail, "docs/bad.md") {
		t.Fatalf("finding lost attribution: %+v", fault)
	}
	if countMatching(lines(t, f.count), "gate --item item-bad") != 0 || countMatching(lines(t, f.count), "gate --item item-good") != 1 {
		t.Fatalf("stale definition reached gate: %v", lines(t, f.count))
	}
}

func TestSkippedSyncFileHoldsEveryStoredDefinitionInIt(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter))
	fixtureAt(t, f.store, itemRecord("item-independent", "in-queue"))
	commitDocument(t, f, "docs/independent.md", "### Add independent work\n\nThe sibling remains dispatchable.\n\n<!-- tillr: item id=\"item-independent\" paths=\"candidate.txt\" -->\n- **c1:** The candidate exists.\n")
	good := "### A\n<!-- tillr: item id=\"item-a\" paths=\"candidate.txt\" -->\n- **c1:** old A\n\n### B\n<!-- tillr: item id=\"item-b\" paths=\"candidate.txt\" -->\n- **c1:** old B\n"
	commitDocument(t, f, "docs/definitions.md", good)
	steps := f.steps(t, always(t, "gate", 0), always(t, "land", 0), always(t, "verdict", 0))
	if _, err := steps.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	bad := strings.Replace(strings.Replace(good, "id=\"item-a\"", "id=\"item-a\" rank=\"bad\"", 1), "old B", "new B", 1)
	commitDocument(t, f, "docs/definitions.md", bad)
	var report bytes.Buffer
	result, err := syncLoop(t, f, steps, &report, "docs/definitions.md", "docs/independent.md").Run(context.Background())
	if err != nil || result.Landed != 1 {
		t.Fatalf("skipped-file definitions escaped: %+v / %v; %s", result, err, &report)
	}
	for _, id := range []string{"item-a", "item-b"} {
		fault := faultOf(t, f.store, id)
		if fault.Reason != drain.ReasonDefinitionSyncFailed || !strings.Contains(fault.Detail, "docs/definitions.md") {
			t.Fatalf("skipped definition %s was not held: %+v", id, fault)
		}
		if countMatching(lines(t, f.count), "gate --item "+id) != 0 {
			t.Fatalf("stale definition %s reached gate", id)
		}
	}
}

// A sync that cannot run at all is a fault before the first tick, recorded like every other
// startup fault.
func TestASyncThatCannotRunIsAFault(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter))
	fixtureAt(t, f.store)
	steps := f.steps(t, always(t, "gate", 0), always(t, "land", 0), always(t, "verdict", 0))
	steps.ItemBin = filepath.Join(scratch(t, "no-item"), "tillr-item")

	var report bytes.Buffer
	result, err := syncLoop(t, f, steps, &report).Run(context.Background())
	if err == nil {
		t.Fatalf("a missing item binary did not fail the loop")
	}
	if result.Stop != drain.StopFault || result.Ticks != 0 || !strings.Contains(result.Detail, "sync could not run") {
		t.Fatalf("the loop stopped %q after %d tick(s): %s", result.Stop, result.Ticks, result.Detail)
	}
	if len(lines(t, f.count)) != 0 {
		t.Fatalf("something ran after a failed sync: %v", lines(t, f.count))
	}
}

func TestSyncNegativeExitWithoutRecordReturnsRefusalWithStderr(t *testing.T) {
	const refusal = `tillr-item: cannot place item "item-tasks-reliability-campaign-rc1" without changing a roadmap rank`
	steps := &drain.ProcessSteps{
		ItemBin: stub(t, "tillr-item", "echo '"+refusal+"' >&2; exit 1"),
		Root:    scratch(t, "sync-refused"),
	}
	_, err := steps.Sync(context.Background())
	var refused *drain.SyncRefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("sync error = %v, want SyncRefusedError", err)
	}
	if !strings.Contains(refused.Error(), refusal) {
		t.Fatalf("sync refusal lost stderr: %v", refused)
	}
}

// A sync the item binary refuses (exit 1 without a record or exit 2) must
// not end the loop: it keeps running on the items the store already holds, records the
// refusal as a drain.sync-refused event the alert rules read, and does not repeat it.
func TestARefusedSyncKeepsTheLoopRunningAndRecordsTheRefusal(t *testing.T) {
	for _, exitCode := range []string{"1", "2"} {
		t.Run("exit="+exitCode, func(t *testing.T) {
			testRefusedSyncKeepsTheLoopRunningAndRecordsTheRefusal(t, exitCode)
		})
	}
}

func testRefusedSyncKeepsTheLoopRunningAndRecordsTheRefusal(t *testing.T, exitCode string) {
	t.Helper()
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter))
	commitDocument(t, f, "docs/plan.md", "# Plan\n\n### Write the candidate\n\n"+
		"<!-- tillr: item\n     id=\"item-from-doc\"\n     paths=\"candidate.txt\" -->\n\n- **c1:** candidate.txt exists.\n")
	fixtureAt(t, f.store)
	steps := f.steps(t, always(t, "gate", 0), always(t, "land", 0), always(t, "verdict", 0))
	// The store already holds the item: an earlier, healthy sync read it from the document.
	if out, err := exec.Command(steps.ItemBin, "sync", "--store", f.store, "--root", f.root, "--now", "2026-11-12T00:00:00Z", "--json").CombinedOutput(); err != nil {
		t.Fatalf("seeding the store from the document failed: %v\n%s", err, out)
	}
	real := steps.ItemBin
	steps.ItemBin = stub(t, "tillr-item", `if [ "$1" = sync ]; then echo 'tillr-item: narrowed sync cannot place item "item-new" after its source "item-src"' >&2; exit `+exitCode+`; fi
exec `+real+` "$@"`)

	var report bytes.Buffer
	result, err := syncLoop(t, f, steps, &report, "docs/plan.md").Run(context.Background())
	if err != nil || result.Stop == drain.StopFault {
		t.Fatalf("a refused sync stopped the loop: %q %v\n%s", result.Stop, err, &report)
	}
	if result.Landed != 1 {
		t.Fatalf("the loop did not dispatch the work the store held: %+v\n%s", result, &report)
	}
	s, err := store.OpenRead(context.Background(), f.store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var n int
	var detail string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*),coalesce(max(json_extract(payload,'$.detail')),'') FROM events WHERE kind='drain.sync-refused'`).Scan(&n, &detail)
	}); err != nil {
		t.Fatal(err)
	}
	if n != 1 || !strings.Contains(detail, `item "item-new" after its source "item-src"`) {
		t.Fatalf("recorded %d refusal(s), detail %q", n, detail)
	}
}

// A whole-document sync that changes the block of a finished item whose criterion is judged
// (it carries a state) is a state-terminal report, not a definition-sync-failed fault.
func TestWholeDocumentSyncDoesNotHoldAFinishedJudgedItem(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter))
	fixtureAt(t, f.store, itemRecordSeatedWithCriterion("item-done", "resolved-elsewhere", ""), itemRecord("item-open", "in-queue"))
	setRenamedLeanDefinition(t, f.store)
	commitDocument(t, f, "docs/done.md", "### Done\n\nThe finished item's block changed.\n\n<!-- tillr: item id=\"item-done\" paths=\"candidate.txt\" -->\n- **c1:** The changed candidate exists.\n")
	commitDocument(t, f, "docs/open.md", "### Open\n\nThe sibling remains dispatchable.\n\n<!-- tillr: item id=\"item-open\" paths=\"candidate.txt\" -->\n- **c1:** The candidate exists.\n")
	var report bytes.Buffer
	steps := f.steps(t, always(t, "gate", 0), always(t, "land", 0), always(t, "verdict", 0))
	result, err := syncLoop(t, f, steps, &report, "docs/done.md", "docs/open.md").Run(context.Background())
	if err != nil {
		t.Fatalf("the loop failed: %v\n%s", err, &report)
	}
	if result.Sync == nil || !strings.Contains(strings.Join(result.Sync.Frozen, "\n"), "state-terminal") {
		t.Fatalf("the sync did not report the finished item as state-terminal: %+v\n%s", result.Sync, &report)
	}
	if strings.Contains(strings.Join(result.Sync.Frozen, "\n"), "definition-frozen") {
		t.Fatalf("the finished item was reported as a judged freeze: %+v", result.Sync.Frozen)
	}
	if fault := faultOf(t, f.store, "item-done"); fault.Reason != "" {
		t.Fatalf("a finished item was held by the whole-document sync: %+v", fault)
	}
	if countMatching(lines(t, f.count), "gate --item item-done") != 0 {
		t.Fatalf("the finished item reached the gate: %v", lines(t, f.count))
	}
}

// setRenamedLeanDefinition declares the git-lean lifecycle under another name. The git-lean
// name skips a stale resolved-elsewhere block before the sync reads its definition, so a
// whole-document test of a finished item's freeze needs a definition that is not git-lean.
func setRenamedLeanDefinition(t *testing.T, storePath string) {
	t.Helper()
	ctx := context.Background()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "tillr", "charters", "git-lean", "definition.json"))
	if err != nil {
		t.Fatalf("read git-lean definition: %v", err)
	}
	raw = bytes.Replace(raw, []byte(`"definition": "git-lean"`), []byte(`"definition": "renamed-lean"`), 1)
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("opening the store: %v", err)
	}
	defer s.Close()
	if _, err := definition.Set(ctx, s, raw); err != nil {
		t.Fatalf("set the renamed lean definition: %v", err)
	}
}
