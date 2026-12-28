package drain

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestConflictBriefDistinguishesRetainedAndFreshCheckouts(t *testing.T) {
	t.Parallel()
	recorded := refusalStagedItem("item-a")
	for _, continued := range []bool{false, true} {
		spec := refusalSpec(recorded.ItemID)
		spec.Continue = continued
		spec.Conflict = &ConflictBrief{HeadSHA: "worker1", TrunkSHA: "trunk1", OriginalRunID: "run-a", PreparedHead: "prepared1"}
		values, err := briefValuesFor(recorded, spec, "/wt", "lane worktree", "base", "/lane/durable", time.Now())
		if err != nil {
			t.Fatal(err)
		}
		task := values.ByName()["TASK"]
		if continued {
			if !strings.Contains(task, "retained") || strings.Contains(task, "lane was reset") || strings.Contains(task, "Re-apply worker1") {
				t.Fatalf("continued checkout described as fresh: %s", task)
			}
		} else if !strings.Contains(task, "lane was reset") || !strings.Contains(task, "Re-apply worker1 only") {
			t.Fatalf("fresh checkout missing reapplication instructions: %s", task)
		}
	}
}

// A brace pair the renderer meets is one of two different faults, and the fault decides who
// fixes it. The template's own residue is the template's — it refuses every item staged from
// it, and the operator edits tools/tillr-run/backends/brief-template.md. A brace pair that
// arrived inside an item's field is the record's, and the operator edits the item. Both used
// to be one message ("the brief ... still carries a '{{'"), which sent an operator to the
// template for a bad criterion.
//
// The table is one case per field because the attribution is the whole point: a renderer
// that names "a value" is not different from the one this replaces, and only a case per
// field proves the field is read rather than inferred.
func TestConflictCodeWithBracePairsSurvivesBriefPreflight(t *testing.T) {
	t.Parallel()
	markers := "### tools/tillr-drain/drain/pass.go\n<<<<<<< trunk\nrows := []row{{ID: 1}}\n=======\nrows := []row{{ID: 2}}\n>>>>>>> candidate\n// Literal template-shaped evidence: {{TITLE}}\n"
	recorded := refusalStagedItem("item-a")
	spec := refusalSpec(recorded.ItemID)
	spec.Conflict = &ConflictBrief{Markers: markers, HeadSHA: strings.Repeat("1", 40), TrunkSHA: strings.Repeat("2", 40), OriginalRunID: "run-original"}
	values, err := briefValuesFor(recorded, spec, "/wt", "lane worktree", strings.Repeat("0", 40), "/lane/durable", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	facts := values.ByName()["FACTS"]
	markerPath := filepath.Join("/lane/durable", "conflict-markers.txt")
	if !strings.Contains(facts, markerPath) || strings.Contains(facts, "{{") {
		t.Fatalf("conflict facts must reference evidence without embedding code: %s", facts)
	}
	rendered, err := renderBrief(writeTemplate(t, refusalTemplate(values)), recorded.ItemID, values)
	if err != nil {
		t.Fatalf("rendering conflict code: %v", err)
	}
	briefDir := scratchUnderDurable(t)
	brief := filepath.Join(briefDir, "brief.md")
	briefBody := strings.Replace(refusalBrief("resolve the conflict"), "## Facts carried\n\nnone", "## Facts carried\n\n"+facts, 1)
	// Use all required sections to exercise the real adapter's preflight as well.
	if err := os.WriteFile(brief, []byte(briefBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(briefDir, braceLiteralsFile), []byte(fmt.Sprintf("%d\n", braceLiteralCount(briefBody))), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(briefDir, endingCapabilityFile), []byte("footer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(rendered, markerPath) {
		t.Fatal("rendered brief lost conflict evidence reference")
	}
	preflight, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "preflight.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", `. "$1"; PROG=probe; preflight_brief "$2"`, "preflight", preflight, brief)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("adapter refused conflict evidence: %v: %s", err, out)
	}
}

func TestABracePairInAnItemFieldIsCarriedIntact(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		itemID string
		item   func(stagedItem) stagedItem
		field  string
	}{
		{
			name: "the item id", itemID: "item-{{x}}", field: "item_id",
			item: func(s stagedItem) stagedItem { return s },
		},
		{
			name: "the title", field: "title",
			item: func(s stagedItem) stagedItem { s.Title = "a {{x}} title"; return s },
		},
		{
			name: "the body reference", field: "body_ref",
			item: func(s stagedItem) stagedItem { s.BodyRef = "briefs/{{x}}.md"; return s },
		},
		{
			name: "the task", field: "task",
			item: func(s stagedItem) stagedItem { s.Task = "do {{x}} now"; return s },
		},
		{
			name: "a criterion", field: "criteria",
			item: func(s stagedItem) stagedItem {
				s.Criteria[0].Text = "the thing {{x}} happens"
				return s
			},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			recorded := c.item(refusalStagedItem("item-a"))
			if c.itemID != "" {
				recorded.ItemID = c.itemID
			}
			values, err := briefValuesFor(recorded, refusalSpec(recorded.ItemID), "/wt", "lane worktree", strings.Repeat("0", 40), "/lane/durable", time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC))
			if err != nil {
				t.Fatalf("building the brief's values failed before the brace pair could be seen: %v", err)
			}
			templatePath := writeTemplate(t, refusalTemplate(values))
			rendered, err := renderBrief(templatePath, recorded.ItemID, values)
			if err != nil {
				t.Fatalf("a brace pair in the %s refused staging, so the item loops through failover: %v", c.field, err)
			}
			if !strings.Contains(rendered, "{{x}}") {
				t.Fatalf("the brief lost the item's own text for the %s:\n%s", c.field, rendered)
			}
			if braceLiteralCount(rendered) < 1 {
				t.Fatalf("staging would state no brace pairs for a brief that carries one:\n%s", rendered)
			}
			// Each adapter shares preflight.sh: it accepts the brief when staging states the
			// pairs it carries, and still refuses the same brief when staging states none.
			preflight, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "preflight.sh"))
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			brief := filepath.Join(dir, "brief.md")
			if err := os.WriteFile(brief, []byte(refusalBrief("a {{x}} title")), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, endingCapabilityFile), []byte("footer\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			run := func() ([]byte, error) {
				return exec.Command("sh", "-c", `. "$1"; PROG=probe; preflight_brief "$2"`, "preflight", preflight, brief).CombinedOutput()
			}
			if out, err := run(); err == nil {
				t.Fatalf("the preflight accepted a brace pair staging did not state: %s", out)
			}
			if err := os.WriteFile(filepath.Join(dir, braceLiteralsFile), []byte(fmt.Sprintf("%d\n", braceLiteralCount(refusalBrief("a {{x}} title")))), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := run(); err != nil {
				t.Fatalf("the preflight refused a brace pair staging stated: %v: %s", err, out)
			}
			if err := os.WriteFile(brief, []byte(refusalBrief("a {{x}} title {{TITLE}}")), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := run(); err == nil || !strings.Contains(string(out), "unfilled template placeholder") {
				t.Fatalf("the preflight accepted an unfilled placeholder beyond the stated count: %v: %s", err, out)
			}
		})
	}
}

// The other direction: a template that is itself broken is the template's fault, it is
// refused naming the template, and it is not an item-content refusal — so the loop treats it
// as infrastructure and backs off rather than holding every item staged from it.
func TestABrokenTemplateIsRefusedNamingTheTemplate(t *testing.T) {
	t.Parallel()
	recorded := refusalStagedItem("item-a")
	values, err := briefValuesFor(recorded, refusalSpec(recorded.ItemID), "/wt", "lane worktree", strings.Repeat("0", 40), "/lane/durable", time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("building the brief's values failed: %v", err)
	}
	// `{{not-a-placeholder}}` is a brace pair the template carries that no value can fill:
	// the name is not the uppercase form staging substitutes.
	templatePath := writeTemplate(t, refusalTemplate(values)+"\n{{not-a-placeholder}}\n")
	_, err = renderBrief(templatePath, recorded.ItemID, values)
	if err == nil {
		t.Fatalf("the renderer accepted a template whose own brace pair no value can fill")
	}
	if IsItemContent(err) {
		t.Fatalf("a broken template was classified as the item's own fault, so the loop would hold every item staged from it: %v", err)
	}
	if ExitCode(err) != record.ExitExternal {
		t.Fatalf("a broken template exited %d, want the external class %d: %v", ExitCode(err), record.ExitExternal, err)
	}
	if !strings.Contains(err.Error(), templatePath) {
		t.Fatalf("the refusal does not name the template %s: %v", templatePath, err)
	}
}

// The adapters' own preflight draws the same line, because an operator reads its refusal too
// and must not be sent to a template that is not at fault. The shell file is run as the
// adapters run it — sourced, with `preflight_brief` called on a brief — and not re-spelled
// here, so the case fails if the two spellings drift apart.
func TestTheAdaptersPreflightTellsATemplateFaultFromAnItemFault(t *testing.T) {
	t.Parallel()
	preflight, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "preflight.sh"))
	if err != nil {
		t.Fatalf("resolving the adapters' preflight path failed: %v", err)
	}
	if _, err := os.Stat(preflight); err != nil {
		t.Fatalf("the adapters' preflight %s is not there: %v", preflight, err)
	}
	for _, c := range []struct {
		name  string
		value string
		want  string
	}{
		{"an unfilled template placeholder", "a title {{TITLE}} never filled", "backends/brief-template.md is the thing to fix"},
		{"a literal brace pair from an item field", "a title with {{x}} in it", "the item's record is the thing to fix"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			brief := filepath.Join(dir, "brief.md")
			if err := os.WriteFile(brief, []byte(refusalBrief(c.value)), 0o644); err != nil {
				t.Fatalf("writing the brief failed: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, braceLiteralsFile), []byte("0\n"), 0o644); err != nil {
				t.Fatalf("writing brace-literals failed: %v", err)
			}
			if err := os.WriteFile(filepath.Join(dir, endingCapabilityFile), []byte("footer\n"), 0o644); err != nil {
				t.Fatalf("writing ending-capability failed: %v", err)
			}
			cmd := exec.Command("sh", "-c", `. "$1"; PROG=probe; preflight_brief "$2"`, "preflight", preflight, brief)
			out, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 2 {
				t.Fatalf("the preflight over %s answered %v, want exit 2: %s", c.name, err, out)
			}
			if !strings.Contains(string(out), c.want) {
				t.Fatalf("the refusal for %s does not carry %q: %s", c.name, c.want, out)
			}
		})
	}
}

// refusalBrief is a brief with all ten of the template's sections and the given line in the
// Task section, so the section check cannot fire before the brace-pair check does.
func refusalBrief(task string) string {
	return "# a brief\n\n## Header\n\n- **Item:** item-a\n\n## Task\n\n" + task + "\n\n" +
		"## Scope and boundaries\n\nChange what the work needs.\n\n## Seats\n\nnone\n\n## Settled decisions\n\nnone\n\n" +
		"## Facts carried\n\nnone\n\n## Method\n\nnone\n\n## Verification commands\n\nnone\n\n" +
		"## Report shape\n\nnone\n\n## Stop conditions\n\nnone\n"
}

// An item the item model itself cannot describe — no title, no criterion — is
// refused as the record's fault too, because staging it again cannot succeed.
// An item with no allowed_paths list is valid (owner ruling 2026-11-19).
func TestAnItemWithNoTitleOrCriterionOrFenceIsRefusedAgainstItsOwnField(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		field  string
		damage func(*stagedItem)
	}{
		{"no title", "title", func(s *stagedItem) { s.Title = "" }},
		{"no criterion", "criteria", func(s *stagedItem) { s.Criteria = nil }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			recorded := refusalStagedItem("item-a")
			c.damage(&recorded)
			_, err := briefValuesFor(recorded, refusalSpec(recorded.ItemID), "/wt", "lane worktree", strings.Repeat("0", 40), "/lane/durable", time.Now())
			if err == nil {
				t.Fatalf("staging accepted an item with %s", c.name)
			}
			var content *ItemContentError
			if !errors.As(err, &content) {
				t.Fatalf("an item with %s was not refused as the record's own fault: %v", c.name, err)
			}
			if content.Field != c.field || content.ItemID != recorded.ItemID {
				t.Fatalf("the refusal names item %q field %q, want %q and %q", content.ItemID, content.Field, recorded.ItemID, c.field)
			}
		})
	}
	t.Run("no fence accepted", func(t *testing.T) {
		recorded := refusalStagedItem("item-a")
		recorded.AllowedPaths = nil
		if _, err := briefValuesFor(recorded, refusalSpec(recorded.ItemID), "/wt", "lane worktree", strings.Repeat("0", 40), "/lane/durable", time.Now()); err != nil {
			t.Fatalf("staging refused an item with no allowed_paths: %v", err)
		}
	})
}

// The loop's half. One item's record carries a brace pair in its criterion, so staging
// refuses it; its sibling is staged and dispatched anyway, on the same tick, and the refused
// item is held per item — recorded as a `drain.refusal` keyed by the item, with the reason —
// rather than counted as an infrastructure failure that backs the whole loop off.
//
// The negative control is the counterfactual this replaces: with the refusal classified as
// infrastructure, `InfraFailures` is 1 and the batch is unchanged, so the assertions below
// fail on the count and on the hold even though the sibling happens to dispatch.
func TestAnItemItsOwnRecordRefusesIsHeldAndItsSiblingDispatches(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a", "item-b")
	steps := &recordingSteps{}
	loop := f.loop(t, steps, &itemContentStager{refusing: "item-a"})
	var result LoopResult
	stop, err := loop.pass(context.Background(), &result)
	if len(loop.active) > 0 {
		completion := receiveHandoffCompletion(t, loop)
		loop.takeCompletion(completion, &result)
	}
	if err != nil {
		t.Fatalf("dispatching the tick failed: %v", err)
	}
	if stop != "" {
		t.Fatalf("the tick stopped %q, want it to continue past one held item", stop)
	}
	if !steps.ran("item-b") {
		t.Fatalf("the sibling was not dispatched on the same tick: a single unstagleable item stalled the queue")
	}
	if steps.ran("item-a") {
		t.Fatalf("the item whose record cannot be staged was dispatched anyway")
	}
	if result.InfraFailures != 0 {
		t.Fatalf("the item's own refusal counted %d infrastructure failure(s), so the loop would back the whole queue off for one record", result.InfraFailures)
	}
	if loop.infraStreak != 0 {
		t.Fatalf("the item's own refusal left an infrastructure streak of %d", loop.infraStreak)
	}
	if got := loop.held["item-a"].reason; got != ReasonItemUnstagleable {
		t.Fatalf("the refused item is held with %q, want %q", got, ReasonItemUnstagleable)
	}
	if _, held := loop.held["item-b"]; held {
		t.Fatalf("the sibling was held too, so the hold is not per item")
	}
	// The refusal is on disk, keyed by the item and naming what has to be edited.
	event := findItemRefusal(t, f.storePath, "item-a")
	if event.Reason != ReasonItemUnstagleable || event.Step != RefusalStaging {
		t.Fatalf("the refusal reads step=%q reason=%q, want %q and %q",
			event.Step, event.Reason, RefusalStaging, ReasonItemUnstagleable)
	}
	if !strings.Contains(event.Detail, "criteria") {
		t.Fatalf("the refusal does not name the field to edit: %q", event.Detail)
	}
}

// A staging refusal changes the next plan's position and identity, not a stored
// dispatch's payload. Replanning the unchanged record repeats an unwritten hold.
func TestStagingRefusalPlansADifferentIdentityWithoutRecordingAHold(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a")
	steps := &recordingSteps{}
	loop := f.loop(t, steps, &itemContentStager{refusing: "item-a"})
	loop.cfg.Policy.Backends = map[string]Backend{"fixture": {Adapter: "/bin/true"}}
	ctx := context.Background()
	plans := mustPlan(t, loop)
	if len(plans) != 1 || plans[0].decision.Action != ActionDispatch {
		t.Fatalf("initial plan: %+v", plans)
	}
	original := plans[0].decision
	var result LoopResult
	if _, err := loop.pass(ctx, &result); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if _, err := loop.pass(ctx, &result); err != nil {
			t.Fatal(err)
		}
		holds := mustPlan(t, loop)
		if len(holds) != 1 || holds[0].decision.DecisionID == original.DecisionID || holds[0].decision.From != "held" || holds[0].decision.To != "" {
			t.Fatalf("staging hold: %+v", holds)
		}
	}
	s, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT COUNT(*) FROM dispatches`).Scan(&count); err != nil {
			return err
		}
		if count != 0 {
			t.Errorf("failed staging left %d dispatch rows", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// A hold is about the record as it was. An item whose bad field an operator has edited is a
// different input, so the hold must drop rather than keep a fixed item out of the queue for
// the life of the process — while a record nobody touched stays held, which is what stops
// the loop re-staging the same refusal on every tick.
func TestTheHoldDropsWhenTheItemRecordIsWrittenAgain(t *testing.T) {
	t.Parallel()
	scratchDir := scratchUnderDurable(t)
	storePath := filepath.Join(scratchDir, "board.sqlite3")
	s, err := store.InitFixture(context.Background(), storePath)
	if err != nil {
		t.Fatalf("creating the fixture store failed: %v", err)
	}
	defer s.Close()
	seedRefusalItem(t, s, "item-a")
	heldAt := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	loop := &Loop{cfg: LoopConfig{Store: storePath}, held: map[string]heldItem{
		"item-a": {reason: ReasonItemUnstagleable, at: heldAt},
	}}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		if reason, held, err := loop.heldFor(r, "item-a"); err != nil || !held || reason != ReasonItemUnstagleable {
			t.Fatalf("an unedited record dropped its hold: held=%v reason=%q err=%v", held, reason, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("reading the store failed: %v", err)
	}
	// The operator fixes the item: a new record, written after the refusal.
	seedRefusalItemAt(t, s, "item-a", heldAt.Add(time.Minute))
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		if reason, held, err := loop.heldFor(r, "item-a"); err != nil || held {
			t.Fatalf("an edited record is still held as %q (err=%v), so a fixed item never dispatches again", reason, err)
		}
		return nil
	}); err != nil {
		t.Fatalf("reading the store failed: %v", err)
	}
	if _, held := loop.held["item-a"]; held {
		t.Fatalf("the dropped hold is still in the loop's map")
	}
}

// The other direction, at the loop's boundary: a staging failure the item's record did not
// cause is still infrastructure. It counts, it feeds the backoff, nothing is held, and the
// whole batch waits — because a template that will not render is the machine's fault and
// retrying it is right.
func TestABrokenTemplateStillFailsTheWholeStageAndBacksOff(t *testing.T) {
	t.Parallel()
	f := newRefusalLoopFixture(t, "item-a", "item-b")
	steps := &recordingSteps{}
	loop := f.loop(t, steps, &brokenTemplateStager{template: "/repo/tools/tillr-run/backends/brief-template.md"})
	var result LoopResult
	stop, err := loop.pass(context.Background(), &result)
	if err != nil {
		t.Fatalf("dispatching the tick failed: %v", err)
	}
	if stop != "" {
		t.Fatalf("the tick stopped %q, want the batch to be reported and retried", stop)
	}
	loop.workers.Wait()
	if stop, err := loop.drainCompletions(context.Background(), &result); stop != "" || err != nil {
		t.Fatalf("collecting staging failures: stop=%q err=%v", stop, err)
	}
	if len(steps.items()) != 0 {
		t.Fatalf("a batch with no stagable item dispatched %v", steps.items())
	}
	if result.InfraFailures != 2 || loop.infraStreak != 2 {
		t.Fatalf("the broken template counted %d infrastructure failure(s) and a streak of %d, want 2 and 2",
			result.InfraFailures, loop.infraStreak)
	}
	if len(loop.held) != 0 {
		t.Fatalf("a broken template held %v: the item is not the fault", loop.held)
	}
}

// itemContentStager refuses one item as its own record's fault and stages the rest.
type itemContentStager struct {
	refusing string
	root     string
	laneRoot string
}

func (s *itemContentStager) Stage(_ context.Context, spec StageSpec) error {
	if spec.ItemID == s.refusing {
		return ItemContentf(spec.ItemID, "criteria", "item %s: its criteria field carries a literal '{{', which a brief cannot carry. The template is fine, so the record is the thing to fix", spec.ItemID)
	}
	if s.root == "" || s.laneRoot == "" || spec.LaneID == "" {
		return nil
	}
	sessionID := spec.SessionID
	if sessionID == "" {
		var err error
		sessionID, err = NewSessionID()
		if err != nil {
			return err
		}
	}
	baseSHA := spec.BaseSHA
	itemBaseSHA := baseSHA
	if spec.KeptItemBaseSHA != "" {
		baseSHA, itemBaseSHA = spec.KeptItemBaseSHA, spec.KeptItemBaseSHA
	} else if spec.ItemBaseSHA != "" {
		itemBaseSHA = spec.ItemBaseSHA
	}
	laneDir := filepath.Join(s.laneRoot, spec.LaneID)
	if err := os.MkdirAll(laneDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(laneDir, SessionIDFile), []byte(sessionID+"\n"), 0o644); err != nil {
		return err
	}
	if baseSHA != "" {
		if err := os.WriteFile(filepath.Join(laneDir, BaseSHAFile), []byte(baseSHA+"\n"), 0o644); err != nil {
			return err
		}
	}
	if itemBaseSHA != "" {
		if err := os.WriteFile(filepath.Join(laneDir, ItemBaseSHAFile), []byte(itemBaseSHA+"\n"), 0o644); err != nil {
			return err
		}
	}
	fenceBody := ""
	if err := os.WriteFile(filepath.Join(laneDir, FenceFile), []byte(fenceBody), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(laneDir, ItemFenceFile), []byte(fenceBody), 0o644); err != nil {
		return err
	}
	if spec.RunID != "" {
		runDir := RunDir(s.root, spec.RunID)
		if err := os.MkdirAll(runDir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(runDir, SessionIDFile), []byte(sessionID+"\n"), 0o644); err != nil {
			return err
		}
		if baseSHA != "" {
			if err := os.WriteFile(filepath.Join(runDir, BaseSHAFile), []byte(baseSHA+"\n"), 0o644); err != nil {
				return err
			}
		}
		if itemBaseSHA != "" {
			if err := os.WriteFile(filepath.Join(runDir, ItemBaseSHAFile), []byte(itemBaseSHA+"\n"), 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

// brokenTemplateStager refuses every item the way a template that will not render does: an
// external failure, which names the template and blames nobody's record.
type brokenTemplateStager struct{ template string }

func (s *brokenTemplateStager) Stage(_ context.Context, _ StageSpec) error {
	return Externalf("the brief template %s carries a '{{' that is not one of its placeholders", s.template)
}

// recordingSteps answers a completed run that committed nothing, and records which items
// reached it. A run that made no commit is enough to prove the dispatch happened: what the
// loop does with a candidate is not this case's subject.
type recordingSteps struct {
	mu  sync.Mutex
	hit map[string]bool
}

func (s *recordingSteps) Run(_ context.Context, request run.Request) (run.Record, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hit == nil {
		s.hit = map[string]bool{}
	}
	s.hit[request.ItemID] = true
	exit := 0
	return run.Record{RunID: request.RunID, Backend: request.Backend, State: run.StateExited, ExitCode: &exit}, "", nil
}

func (s *recordingSteps) ran(itemID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.hit[itemID]
}

func (s *recordingSteps) items() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.hit))
	for id := range s.hit {
		out = append(out, id)
	}
	return out
}

func (s *recordingSteps) Gate(_ context.Context, _ Candidate) (GateOutcome, error) {
	return GateOutcome{Outcome: GatePassed}, nil
}
func (s *recordingSteps) Land(_ context.Context, _ Candidate) (LandOutcome, error) {
	return LandOutcome{Result: LandLanded}, nil
}
func (s *recordingSteps) Verdict(_ context.Context, _ Candidate, _ string) error { return nil }
func (s *recordingSteps) ItemState(_ context.Context, _, _, _ string, _ ...item.WaitingOn) error {
	return nil
}
func (s *recordingSteps) Sync(_ context.Context) (SyncOutcome, error) {
	return SyncOutcome{Skipped: "a recording step set reads no documents"}, nil
}

// refusalLoopFixture is a repository with one worktree per item and a store holding those
// items, which is the minimum a real tick needs: the boundary bracket reads the worktrees,
// and the refusal is written to the store.
type refusalLoopFixture struct {
	root      string
	laneRoot  string
	storePath string
	items     []string
}

func makeConsumerRepoFixture(t *testing.T, f refusalLoopFixture) {
	t.Helper()
	runGit(t, f.root, "rm", "tools/tillr/go.mod")
	runGit(t, f.root, "commit", "-qm", "model consumer repository")
	entries, err := os.ReadDir(f.laneRoot)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		worktree := filepath.Join(f.laneRoot, entry.Name(), WorktreeDir)
		if _, err := os.Stat(filepath.Join(worktree, ".git")); err == nil {
			runGit(t, worktree, "rm", "-f", "tools/tillr/go.mod")
			runGit(t, worktree, "commit", "-qm", "model consumer repository")
			runGit(t, worktree, "reset", "--hard", TrunkRef)
		}
	}
}

func newRefusalLoopFixture(t *testing.T, ids ...string) refusalLoopFixture {
	t.Helper()
	return newRefusalLoopFixtureWithLanes(t, len(ids), ids...)
}

// sharedFixtureGitConfig is the identity file TestMain writes once and points GIT_CONFIG_GLOBAL
// at for the whole suite, so no case sets that variable itself and every case may run in parallel.
var sharedFixtureGitConfig string

// fixtureGitConfigBody is the identity every refusal-style fixture commits under.
const fixtureGitConfigBody = "[user]\n name = tillr\n email = tillr@example.invalid\n[maintenance]\n auto = false\n autoDetach = false\n[gc]\n auto = 0\n autoDetach = false\n"

// newRefusalLoopFixtureWithLanes is the fixture with laneCount lane worktrees, however
// many items it seeds.
func newRefusalLoopFixtureWithLanes(t *testing.T, laneCount int, ids ...string) refusalLoopFixture {
	t.Helper()
	// Fixture commits and the deployed identity check must agree, without
	// writing the owner's shared Git configuration.
	baseDir := scratchUnderDurable(t)
	if !filepath.IsAbs(baseDir) {
		abs, err := filepath.Abs(baseDir)
		if err != nil {
			t.Fatalf("resolving fixture scratch path failed: %v", err)
		}
		baseDir = abs
	}
	tpl := getRefusalTemplate(t)
	root := filepath.Join(baseDir, "repo")
	if err := copyTemplateDir(filepath.Join(tpl, "repo"), root); err != nil {
		t.Fatalf("copying the fixture repository failed: %v", err)
	}
	mainSHABytes, err := os.ReadFile(filepath.Join(root, ".git", "refs", "heads", TrunkRef))
	if err != nil {
		t.Fatalf("reading template trunk ref failed: %v", err)
	}
	mainSHA := strings.TrimSpace(string(mainSHABytes))
	laneRoot := filepath.Join(baseDir, "lanes")
	for i := 0; i < laneCount; i++ {
		lane := fmt.Sprintf("lane-%d", i+1)
		wtPath := filepath.Join(laneRoot, lane, WorktreeDir)
		if err := os.MkdirAll(wtPath, 0o755); err != nil {
			t.Fatalf("creating the fixture lane failed: %v", err)
		}
		if err := copyTemplateFile(filepath.Join(root, "base.txt"), filepath.Join(wtPath, "base.txt"), 0o644); err != nil {
			t.Fatalf("copying worktree base.txt failed: %v", err)
		}
		// The template index tracks the default single-worker workflow, so the lane must hold it on disk too.
		if err := os.MkdirAll(filepath.Join(wtPath, "config", "tillr", "workflows"), 0o755); err != nil {
			t.Fatalf("creating worktree workflow dir failed: %v", err)
		}
		if err := copyTemplateFile(filepath.Join(root, "config", "tillr", "workflows", "single-worker@v1.json"), filepath.Join(wtPath, "config", "tillr", "workflows", "single-worker@v1.json"), 0o644); err != nil {
			t.Fatalf("copying worktree single-worker workflow failed: %v", err)
		}
		if err := os.MkdirAll(filepath.Join(wtPath, "tools", "tillr"), 0o755); err != nil {
			t.Fatalf("creating worktree source marker dir failed: %v", err)
		}
		if err := copyTemplateFile(filepath.Join(root, "tools", "tillr", "go.mod"), filepath.Join(wtPath, "tools", "tillr", "go.mod"), 0o644); err != nil {
			t.Fatalf("copying worktree source marker failed: %v", err)
		}
		wtName := lane + "-" + WorktreeDir
		wtMeta := filepath.Join(root, ".git", "worktrees", wtName)
		if err := os.MkdirAll(wtMeta, 0o755); err != nil {
			t.Fatalf("creating worktree metadata failed: %v", err)
		}
		wtGit := filepath.Join(wtPath, ".git")
		writeForkFile(t, wtGit, "gitdir: "+wtMeta+"\n")
		writeForkFile(t, filepath.Join(wtMeta, "gitdir"), wtGit+"\n")
		writeForkFile(t, filepath.Join(wtMeta, "commondir"), "../..\n")
		branch := LaneBranch(laneRoot, lane)
		writeForkFile(t, filepath.Join(wtMeta, "HEAD"), "ref: refs/heads/"+branch+"\n")
		if err := copyTemplateFile(filepath.Join(root, ".git", "index"), filepath.Join(wtMeta, "index"), 0o644); err != nil {
			t.Fatalf("copying worktree index failed: %v", err)
		}
		refPath := filepath.Join(root, ".git", "refs", "heads", filepath.FromSlash(branch))
		if err := os.MkdirAll(filepath.Dir(refPath), 0o755); err != nil {
			t.Fatalf("creating lane branch ref dir failed: %v", err)
		}
		writeForkFile(t, refPath, mainSHA+"\n")
	}
	f := refusalLoopFixture{
		root: root, laneRoot: laneRoot, items: ids,
		storePath: filepath.Join(baseDir, "board.sqlite3"),
	}
	if err := copyTemplateFile(filepath.Join(tpl, "board.sqlite3"), f.storePath, 0o644); err != nil {
		t.Fatalf("copying the fixture store failed: %v", err)
	}
	if len(ids) > 0 {
		s, err := store.Open(context.Background(), f.storePath, true)
		if err != nil {
			t.Fatalf("opening the fixture store failed: %v", err)
		}
		t.Cleanup(func() { _ = s.Close() })
		if rs, rerr := store.OpenRead(context.Background(), f.storePath); rerr == nil {
			t.Cleanup(func() { _ = rs.Close() })
		}
		for _, id := range ids {
			seedRefusalItem(t, s, id)
		}
	}
	return f
}

var (
	refusalTemplateOnce sync.Once
	refusalTemplateDir  string
	refusalTemplateErr  error
)

func getRefusalTemplate(t testing.TB) string {
	t.Helper()
	refusalTemplateOnce.Do(func() {
		durable := scratchParentRoot()
		if err := os.MkdirAll(durable, 0o755); err != nil {
			refusalTemplateErr = err
			return
		}
		if !filepath.IsAbs(durable) {
			abs, err := filepath.Abs(durable)
			if err != nil {
				refusalTemplateErr = err
				return
			}
			durable = abs
		}
		dir, err := os.MkdirTemp(durable, "tillr-drain-refusal-tpl-")
		if err != nil {
			refusalTemplateErr = err
			return
		}
		RegisterTestCleanup(func() { _ = os.RemoveAll(dir) })
		cfg := filepath.Join(dir, "gitconfig")
		const tplGitConfig = "[user]\n name = tillr\n email = tillr@example.invalid\n[maintenance]\n auto = false\n autoDetach = false\n[gc]\n auto = 0\n autoDetach = false\n"
		if err := os.WriteFile(cfg, []byte(tplGitConfig), 0o600); err != nil {
			refusalTemplateErr = err
			return
		}
		repo := filepath.Join(dir, "repo")
		if err := os.MkdirAll(repo, 0o755); err != nil {
			refusalTemplateErr = err
			return
		}
		runGitTpl := func(args ...string) error {
			cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
			cmd.Env = append(clearGitRepoEnv(os.Environ()), "GIT_CONFIG_GLOBAL="+cfg)
			if out, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("git %v: %v: %s", args, err, out)
			}
			return nil
		}
		if err := runGitTpl("init", "-q", "-b", TrunkRef); err != nil {
			refusalTemplateErr = err
			return
		}
		if err := os.WriteFile(filepath.Join(repo, "base.txt"), []byte("base\n"), 0o644); err != nil {
			refusalTemplateErr = err
			return
		}
		tillrModule := filepath.Join(repo, "tools", "tillr", "go.mod")
		if err := os.MkdirAll(filepath.Dir(tillrModule), 0o755); err != nil {
			refusalTemplateErr = err
			return
		}
		if err := os.WriteFile(tillrModule, []byte("module github.com/mschulkind-oss/tillr\n"), 0o644); err != nil {
			refusalTemplateErr = err
			return
		}
		if err := runGitTpl("add", "."); err != nil {
			refusalTemplateErr = err
			return
		}
		if err := runGitTpl("commit", "-qm", "base"); err != nil {
			refusalTemplateErr = err
			return
		}
		// The default single-worker graph an item without a workflow selection dispatches on. An
		// unconfigured fixture root resolves workflows from its own tree, not from the git-lean
		// charter, so the template carries the charter's embedded copy. The embedded copy is
		// read from the definition package, so the seed works from the packaged module too.
		wfDir := filepath.Join(repo, "config", "tillr", "workflows")
		if err := os.MkdirAll(wfDir, 0o755); err != nil {
			refusalTemplateErr = err
			return
		}
		wfBytes, ok := definition.BuiltinWorkflow(definition.GitLeanName, "single-worker@v1")
		if !ok {
			refusalTemplateErr = fmt.Errorf("git-lean charter bundles no single-worker@v1 workflow")
			return
		}
		if err := os.WriteFile(filepath.Join(wfDir, "single-worker@v1.json"), wfBytes, 0o644); err != nil {
			refusalTemplateErr = err
			return
		}
		if err := runGitTpl("add", "config/tillr/workflows/single-worker@v1.json"); err != nil {
			refusalTemplateErr = err
			return
		}
		if err := runGitTpl("commit", "-qm", "add default single-worker workflow"); err != nil {
			refusalTemplateErr = err
			return
		}
		tplDB := filepath.Join(dir, "board.sqlite3")
		s, err := store.InitFixture(context.Background(), tplDB)
		if err != nil {
			refusalTemplateErr = err
			return
		}
		if err := s.Close(); err != nil {
			refusalTemplateErr = err
			return
		}
		// Checkpoint WAL into the main database file so zero-item callers copying only
		// board.sqlite3 receive the full migrated schema on disk.
		db, err := sql.Open("sqlite", "file:"+tplDB)
		if err != nil {
			refusalTemplateErr = err
			return
		}
		_, ckptErr := db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
		closeErr := db.Close()
		if ckptErr != nil {
			refusalTemplateErr = ckptErr
			return
		}
		if closeErr != nil {
			refusalTemplateErr = closeErr
			return
		}
		refusalTemplateDir = dir
	})
	if refusalTemplateErr != nil {
		t.Fatalf("initializing refusal fixture template: %v", refusalTemplateErr)
	}
	return refusalTemplateDir
}

func TestRefusalTemplateDisablesBackgroundMaintenanceAndAutoGC(t *testing.T) {
	t.Parallel()
	tpl := getRefusalTemplate(t)
	tplRepo := filepath.Join(tpl, "repo")
	tplGitCfg := filepath.Join(tpl, "gitconfig")
	raw, err := os.ReadFile(tplGitCfg)
	if err != nil {
		t.Fatalf("reading refusal template gitconfig failed: %v", err)
	}
	for _, want := range []struct {
		key  string
		want string
	}{
		{"maintenance.auto", "false"},
		{"maintenance.autoDetach", "false"},
		{"gc.auto", "0"},
		{"gc.autoDetach", "false"},
	} {
		cmd := exec.Command("git", "-C", tplRepo, "config", "--get", want.key)
		cmd.Env = append(clearGitRepoEnv(os.Environ()), "GIT_CONFIG_GLOBAL="+tplGitCfg)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git config --get %s failed: %v (%s)\ngitconfig:\n%s", want.key, err, out, raw)
		}
		if got := strings.TrimSpace(string(out)); got != want.want {
			t.Fatalf("%s = %q, want %q\ngitconfig:\n%s", want.key, got, want.want, raw)
		}
	}
	if _, err := os.Stat(filepath.Join(tplRepo, ".git", "objects", "maintenance.lock")); !os.IsNotExist(err) {
		t.Fatalf("refusal template repo has unexpected maintenance.lock state: %v", err)
	}
}

func copyTemplateDir(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyTemplateFile(path, target, info.Mode())
	})
}

func copyTemplateFile(src, dst string, mode os.FileMode) error {
	data, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, data, mode)
}

// decisions is the tick's batch: one dispatch per item on its own lane, which is what the
// planner would have produced.
func (f refusalLoopFixture) decisions() []Decision {
	decisions := make([]Decision, 0, len(f.items))
	for i, id := range f.items {
		lane := fmt.Sprintf("lane-%d", i+1)
		decisions = append(decisions, Decision{
			ItemID: id, Action: ActionDispatch, Reason: ReasonReady, LaneID: lane,
			RunRequest: &run.Request{
				RunID: "run-" + id + "-1", ItemID: id, LaneID: lane, Backend: "fixture",
				WorkingDir: WorktreeDir, TimeoutMS: 60000,
			},
		})
	}
	return decisions
}

func (f refusalLoopFixture) loop(t *testing.T, steps Steps, stage Stager) *Loop {
	t.Helper()
	if st, ok := stage.(*itemContentStager); ok && st.root == "" && st.laneRoot == "" {
		st.root = f.root
		st.laneRoot = f.laneRoot
	}
	now := func() time.Time { return time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC) }
	loop, err := NewLoop(LoopConfig{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, ExitWhenDrained: true,
		Lanes:  []string{"lane-1", "lane-2"},
		Policy: &Policy{DefaultBackend: "fixture", Backends: map[string]Backend{"fixture": {Adapter: fixtureAdapterPath(t)}}},
		Steps:  steps, Stage: stage, Now: now,
	})
	if err != nil {
		t.Fatalf("building the loop failed: %v", err)
	}
	return loop
}

// seedRefusalItem writes one item with a criterion and a fence: the minimum staging reads,
// and the values the loop's hold and the renderer's attribution are about.
func seedRefusalItem(t *testing.T, s *store.Store, itemID string) {
	t.Helper()
	seedRefusalItemAt(t, s, itemID, time.Date(2026, 11, 15, 0, 0, 0, 0, time.UTC))
}

// seedRefusalItemAt writes the item as of one record timestamp, which is the item's
// `updated_at`: the value the hold is compared against.
func seedRefusalItemAt(t *testing.T, s *store.Store, itemID string, at time.Time) {
	t.Helper()
	seedRefusalItemWithBodyRef(t, s, itemID, at, "")
}

func seedRefusalItemWithBodyRef(t testing.TB, s *store.Store, itemID string, at time.Time, bodyRef string) {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"item_id":       itemID,
		"title":         "the item " + itemID,
		"body_ref":      bodyRef,
		"state":         StateInQueue,
		"blocked_by":    []string{},
		"allowed_paths": []string{"tools/" + itemID + "/"},
		"criteria": []map[string]string{
			{"criterion_id": "c1", "text": "the first criterion of " + itemID, "state": ""},
		},
	})
	if err != nil {
		t.Fatalf("encoding the item failed: %v", err)
	}
	env := record.Envelope{
		RecordVersion: 1,
		Kind:          item.RecordKind,
		ID:            "item-" + itemID,
		Producer:      record.Producer{System: "tillr", Utility: "drain", Version: "0.1.0"},
		CreatedAt:     at,
		Payload:       body,
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Apply(context.Background(), tx, env)
		return err
	}); err != nil {
		t.Fatalf("seeding item %s failed: %v", itemID, err)
	}
}

// findItemRefusal answers the `drain.refusal` the loop wrote for one item.
func findItemRefusal(t *testing.T, storePath, itemID string) refusalPayload {
	t.Helper()
	read := openFixture(t, storePath)
	defer read.Close()
	var found []refusalPayload
	if err := read.ReadTx(context.Background(), func(r *store.Reader) error {
		events, err := r.Events(0)
		if err != nil {
			return err
		}
		for _, e := range events {
			if e.Kind != RefusalKind || e.ObjectType != "item" || e.ObjectID == nil || *e.ObjectID != itemID {
				continue
			}
			var payload refusalPayload
			if err := json.Unmarshal(e.Payload, &payload); err != nil {
				return err
			}
			found = append(found, payload)
		}
		return nil
	}); err != nil {
		t.Fatalf("reading the refusal events failed: %v", err)
	}
	if len(found) != 1 {
		t.Fatalf("item %s has %d item-keyed refusal event(s), want exactly 1", itemID, len(found))
	}
	return found[0]
}

// refusalStagedItem is a valid item: every field staging needs, so a case that breaks one on
// purpose is testing that field and nothing else.
func refusalStagedItem(itemID string) stagedItem {
	s := stagedItem{
		ItemID:       itemID,
		Title:        "the item " + itemID,
		BodyRef:      "briefs/" + itemID + ".md",
		AllowedPaths: []string{"tools/" + itemID + "/"},
	}
	s.Criteria = append(s.Criteria, struct {
		CriterionID string `json:"criterion_id"`
		Text        string `json:"text"`
	}{CriterionID: "c1", Text: "the first criterion of " + itemID})
	return s
}

func refusalSpec(itemID string) StageSpec {
	return StageSpec{
		LaneID: "lane-1", ItemID: itemID, RunID: "run-" + itemID + "-1",
		Backend: "pi", BaseSHA: strings.Repeat("0", 40), WorkingDir: WorktreeDir, TimeoutMS: 60000,
	}
}

// refusalTemplate spells every placeholder the values cover, so the renderer's `missing`
// check cannot fire before the brace pair the case is about.
func refusalTemplate(values briefValues) string {
	names := make([]string, 0, len(values))
	for _, value := range values {
		names = append(names, "{{"+value.Placeholder+"}}")
	}
	return strings.Join(names, "\n") + "\n"
}

func writeTemplate(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "brief-template.md")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("writing the template failed: %v", err)
	}
	return path
}

// compile-time proof that the fixtures satisfy the interfaces the loop drives, so a
// signature change is a build failure rather than a nil-method panic in a case.
var (
	_ Stager = (*itemContentStager)(nil)
	_ Stager = (*brokenTemplateStager)(nil)
	_ Steps  = (*recordingSteps)(nil)
)

// TestRefusalTemplateSeedsEmbeddedSingleWorkflow pins that the template's default workflow is
// the git-lean charter's embedded single-worker@v1 bytes, not a copy read from a repo-relative
// charter path that a packaged module does not carry.
func TestRefusalTemplateSeedsEmbeddedSingleWorkflow(t *testing.T) {
	t.Parallel()
	tpl := getRefusalTemplate(t)
	want, ok := definition.BuiltinWorkflow(definition.GitLeanName, "single-worker@v1")
	if !ok {
		t.Fatalf("git-lean charter bundles no single-worker@v1 workflow")
	}
	got, err := os.ReadFile(filepath.Join(tpl, "repo", "config", "tillr", "workflows", "single-worker@v1.json"))
	if err != nil {
		t.Fatalf("reading the seeded single-worker@v1.json failed: %v", err)
	}
	if string(got) != string(want) {
		t.Fatalf("seeded single-worker@v1.json does not match the embedded git-lean workflow")
	}
}
