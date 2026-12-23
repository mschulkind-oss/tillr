package drain_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestDesignAmendmentLandsThenDispatchesOriginalSeat(t *testing.T) {
	testDesignAmendment(t, false)
}

// An identical repeat of a worker's refused ending goes to the design seat with both
// records, and the design amendment then sends the item back to its own seat (the owner's
// ruling of 2026-11-17 replaced the second-failure route with this one).
func TestAnIdenticalRepeatDesignAmendmentDispatchesOriginalSeat(t *testing.T) {
	testDesignAmendment(t, true)
}

func testDesignAmendment(t *testing.T, repeat bool) {
	failure := "Conflict: c1 contradicts the API\nOBSTACLE: definition\nCRITERIA: c1\nEVIDENCE: c1 contradicts the API\nRESULT: blocked\n"
	if repeat {
		failure = "c1 impossible contract failed\nRESULT: failed\n"
	}
	worker := counting + `if grep -q 'impossible contract' docs/work.md; then
 printf '` + failure + `'
else
 ` + committingAdapterBody + `printf 'RESULT: done\n'
fi
`
	designer := counting + `python3 - <<'PY'
from pathlib import Path
p=Path('docs/work.md')
p.write_text(p.read_text().replace('impossible contract','implementable contract'))
PY
git add docs/work.md
git -c user.name=stub -c user.email=stub@example.invalid commit -qm 'amend contract'
printf 'RESULT: done\n'
`
	f := blockedRouteFixture(t, worker, designer)
	land := stub(t, "land", counting+fmt.Sprintf(`unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
root=%q
run_id=''
while [ "$#" -gt 0 ]; do
 if [ "$1" = --head ]; then shift; head=$1; fi
 if [ "$1" = --run ] || [ "$1" = --run-id ]; then shift; run_id=$1; fi
 shift
done
# The real lander normalizes both identities when publishing a worker's change.
git -C %q merge --squash -q "$head" >/dev/null
git -C "$root" commit -qm "$(git -C "$root" log -1 --format=%%B "$head")"
printf '{"record_version":1,"kind":"land","id":"1","producer":{"system":"tillr","utility":"tillr-land","version":"test"},"created_at":"2026-11-15T00:00:00Z","payload":{"result":"landed","lock_observation":{"run_id":"%%s","events":[{"kind":"acquired","at_ns":1},{"kind":"released","at_ns":2}]}}}\n' "$run_id"
`, f.root, f.root))
	gate := stub(t, "gate", counting+`set -eu
if git show HEAD:docs/work.md | grep -q 'id="item-route"'; then
 git show HEAD:docs/work.md | grep -q 'implementable contract'
else
 [ "$(git log -1 --format=%s)" = 'chore: retire landed document block' ]
 ! git show HEAD:docs/work.md | grep -q 'id="item-route"'
fi
`)
	steps := f.steps(t, gate, land, always(t, "verdict", 0))
	stage := &drain.LaneStager{Root: f.root, Store: f.store, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: func() time.Time { return steps.Now() }}
	// A repeat needs no operator act: the first refusal goes back to the worker with its
	// evidence, and the second, identical one goes to the design seat.
	result, err := routeLoop(t, f, steps, stage, os.Stderr).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if repeat {
		if result.Dispatched != 4 || result.Landed != 2 {
			t.Fatalf("result: %+v", result)
		}
	} else if (result.Dispatched != 3 && result.Dispatched != 4) || (result.Landed != 1 && result.Landed != 2) {
		t.Fatalf("result: %+v", result)
	}
	if got := itemStateOf(t, f.store, "item-route"); got != "landed" {
		t.Fatalf("state %s", got)
	}
	if countMatching(lines(t, f.count), "verdict") != 1 {
		t.Fatalf("design run retired original criteria: %v", lines(t, f.count))
	}
	var routed, answered string
	for _, e := range eventsOf(t, f.store) {
		if e.Kind == "item.conflict" {
			var c map[string]any
			if err := json.Unmarshal(e.Payload, &c); err != nil {
				t.Fatal(err)
			}
			if c["status"] == "awaiting" {
				routed = c["design_run_id"].(string)
			}
		}
		if e.Kind == "drain.started" {
			var w struct {
				Decision drain.Decision `json:"decision"`
			}
			if err := json.Unmarshal(e.Payload, &w); err != nil {
				t.Fatal(err)
			}
			if w.Decision.Reason == "conflict-answered" {
				answered = w.Decision.ConflictID
				if w.Decision.Seat != "build" || w.Decision.RunRequest.Backend != "fixture" {
					t.Fatalf("wrong own seat: %+v", w.Decision)
				}
			}
		}
	}
	if routed == "" || answered == "" {
		t.Fatalf("routing=%s answering=%s", routed, answered)
	}
	// Staging retains each run's actual brief and fence for later inspection.
	fence, err := os.ReadFile(filepath.Join(f.root, ".tillr", "loop", routed, "fence.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(fence) != "docs/work.md\ndocs/work-plan.md\n" {
		t.Fatalf("design fence %q", fence)
	}
	brief, err := os.ReadFile(filepath.Join(f.root, ".tillr", "loop", routed, "brief.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(brief), "conflict.json") || !strings.Contains(string(brief), answered) {
		t.Fatalf("brief lost conflict: %s", brief)
	}
	record, err := os.ReadFile(filepath.Join(f.root, ".tillr", "loop", routed, "conflict.json"))
	wantEvidence := "c1 contradicts the API"
	if repeat {
		wantEvidence = drain.IdenticalRepeatPrefix + " run run-item-route-a2-n1 ended (refused at no-op) with the same evidence as run run-item-route-a1-n1"
	}
	if err != nil || !strings.Contains(string(record), wantEvidence) {
		t.Fatalf("conflict record %s / %v", record, err)
	}
}

func TestWorkerMayEditAnotherSectionOfItsDefinitionDocument(t *testing.T) {
	f := blockedRouteFixture(t, counting+`printf '\n### Other\n\nUnrelated prose.\n' >> docs/work.md
git add docs/work.md
git -c user.name=stub -c user.email=stub@example.invalid commit -qm other
printf 'RESULT: done\n'
`, "exit 2")
	stage := passStager{root: f.root, laneRoot: f.laneRoot, fence: []string{"docs/work.md"}}
	steps := f.steps(t, always(t, "gate", 0), always(t, "land", 0), always(t, "verdict", 0))
	_, err := routeLoop(t, f, steps, stage, os.Stderr).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if countMatching(lines(t, f.count), "gate") != 1 {
		t.Fatal("unrelated section was refused")
	}
}

func filedRequestObstacleFixture(t *testing.T, words string, criteria []string, worker, designer string) (loopFixture, string, *drain.ProcessSteps) {
	t.Helper()
	f := newLoopFixture(t, stub(t, "worker", worker))
	if err := os.MkdirAll(filepath.Join(f.root, "docs", "design"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f.root, "docs/design/example.md"), "# Example\n\n## Section A\n\nInitial design.\n")
	git(t, f.root, "add", "docs/design/example.md")
	git(t, f.root, "commit", "-m", "initial design")
	f.policy.Seats = map[string]string{"design": "designer", "build": "fixture"}
	f.policy.Backends["designer"] = drain.Backend{Adapter: stub(t, "designer", designer), Model: "design-model"}

	ctx := context.Background()
	s, err := store.Open(ctx, f.store, true)
	if err != nil {
		t.Fatal(err)
	}
	def := docintake.DefaultDefinition()
	def.DocumentPaths = []string{"docs/**/*.md"}
	defRaw, err := json.Marshal(def)
	if err != nil {
		s.Close()
		t.Fatal(err)
	}
	var itemID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := definition.SetTx(ctx, tx, defRaw); err != nil {
			return err
		}
		out, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte(words),
			Title:       "Implement feature X",
			Seat:        "build",
			Workflow:    item.SingleWorkerWorkflow,
			Criteria:    criteria,
			Destination: item.Destination{To: "last"},
			At:          time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		})
		if err != nil {
			return err
		}
		itemID = out.ID
		return nil
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	land := stub(t, "land", counting+fmt.Sprintf(`unset GIT_DIR GIT_WORK_TREE GIT_INDEX_FILE
root=%q
store=%q
item_id=""
run_id=""
base=""
head=""
while [ "$#" -gt 0 ]; do
  case "$1" in
    --item) shift; item_id=$1 ;;
    --run) shift; run_id=$1 ;;
    --base) shift; base=$1 ;;
    --head) shift; head=$1 ;;
  esac
  shift
done
before=$(git -C "$root" rev-parse HEAD)
git -C "$root" cherry-pick --no-commit "$head"
git -C "$root" commit -qm "$(git -C "$root" log -1 --format=%%B "$head")"
after=$(git -C "$root" rev-parse HEAD)
python3 - "$store" "$item_id" "$run_id" "$base" "$head" "$before" "$after" <<'PY'
import json, sqlite3, sys
db, item_id, run_id, base, head, before, after = sys.argv[1:]
con = sqlite3.connect(db)
seq = con.execute("SELECT COALESCE(MAX(seq), 1) FROM events").fetchone()[0]
con.execute(
    "INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq) VALUES(?,?,?,'verdict-1','landed',?,?,?,?,?)",
    (f"land-{run_id}", item_id, run_id, base, head, before, after, seq),
)
con.commit()
con.close()
print(json.dumps({
    "record_version": 1,
    "kind": "tillr.landing",
    "id": f"land-{run_id}",
    "producer": {"system": "tillr", "component": "stub", "version": "1"},
    "created_at": "2026-12-01T00:00:00Z",
    "payload": {
        "result": "landed",
        "trunk_after": after,
        "lock_observation": {
            "run_id": run_id,
            "events": [
                {"kind": "acquired", "at_ns": 1},
                {"kind": "released", "at_ns": 2},
            ],
        },
    },
}))
PY
`, f.root, f.store))
	gate := stub(t, "gate", counting+"exit 0\n")
	steps := f.steps(t, gate, land, always(t, "verdict", 0))
	return f, itemID, steps
}

func TestFiledRequestDefinitionObstacleAmendmentOnlyNoGateNoLand(t *testing.T) {
	words := "Implement feature X and update the slice table."
	worker := counting + `
if grep -q 'Current amendment' ../brief.md; then
  ` + committingAdapterBody + `printf 'RESULT: done\n'
else
  printf 'OBSTACLE: definition\nCRITERIA: c6\nEVIDENCE: slice table is design seat share\nRESULT: blocked\n'
fi
`
	designer := counting + `
amend_out=$(sed -n 's/.*` + "`" + `\([^` + "`" + `]*amendment-statement\.json\)` + "`" + `.*/\1/p' ../brief.md | head -n1)
mkdir -p "$(dirname "$amend_out")"
cat > "$amend_out" <<'JSON'
{
  "reasons": [{"flaw": "F1", "evidence": "slice table is design seat share"}],
  "readings": [{"quote": "update the slice table.", "reading": "design seat marks slice", "share_seat": "design"}],
  "scope": ["Implement feature X"],
  "criteria": {
    "c5": {"action": "keep"},
    "c6": {"action": "replace", "new_text": "Design seat marks slice table", "reason": "F1"}
  }
}
JSON
printf 'RESULT: done\n'
`
	f, itemID, steps := filedRequestObstacleFixture(t, words, []string{"Feature X works", "Slice table is updated"}, worker, designer)
	stage := &drain.LaneStager{Root: f.root, Store: f.store, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: func() time.Time { return steps.Now() }}
	ctx, cancel := filedRequestRunContext(t, filedRequestRunBudget)
	defer cancel()
	result, err := routeLoop(t, f, steps, stage, os.Stderr).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if result.Dispatched != 3 || result.Landed != 1 {
		t.Fatalf("result = %+v, want Dispatched=3 Landed=1", result)
	}
	if got := itemStateOf(t, f.store, itemID); got != "landed" {
		t.Fatalf("state = %s, want landed", got)
	}
	// Only the returned worker commit was gated and landed (zero gate/land for design).
	if g := countMatching(lines(t, f.count), "gate"); g != 1 {
		t.Fatalf("gate count = %d, want 1 (worker only)", g)
	}
	if l := countMatching(lines(t, f.count), "land"); l != 1 {
		t.Fatalf("land count = %d, want 1 (worker only)", l)
	}

	var designRunID, workerResumeBrief string
	for _, e := range eventsOf(t, f.store) {
		if e.Kind == "item.conflict" {
			var c item.Conflict
			if err := json.Unmarshal(e.Payload, &c); err == nil && c.Status == "answered" {
				if c.AnswerHead != "" {
					t.Fatalf("expected empty AnswerHead for amendment-only conflict answer, got %q", c.AnswerHead)
				}
				designRunID = c.DesignRunID
			}
		}
		if e.Kind == "drain.started" {
			var w struct {
				Decision drain.Decision `json:"decision"`
			}
			if err := json.Unmarshal(e.Payload, &w); err == nil && w.Decision.Reason == drain.ReasonConflictAnswered {
				workerResumeBrief = w.Decision.RunRequest.RunID
			}
		}
	}
	if designRunID == "" || workerResumeBrief == "" {
		t.Fatalf("missing designRunID=%q or workerResumeBrief=%q", designRunID, workerResumeBrief)
	}
	designBrief, err := os.ReadFile(filepath.Join(f.root, ".tillr", "loop", designRunID, "brief.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"config/tillr/request-flaws.json", "P6", "amendment-statement.json", "NO-AMENDMENT:", "has no item block"} {
		if !strings.Contains(string(designBrief), want) {
			t.Fatalf("design brief missing %q:\n%s", want, designBrief)
		}
	}
	resumeBrief, err := os.ReadFile(filepath.Join(f.root, ".tillr", "loop", workerResumeBrief, "brief.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resumeBrief), "Current amendment") || !strings.Contains(string(resumeBrief), "Design seat marks slice table") {
		t.Fatalf("returned worker brief missing amendment:\n%s", resumeBrief)
	}
}

// goTestShardTimeout is go-test-shards' DefaultShardTimeout (tools/tillr-gate/shards/runner.go):
// a shard that makes no test progress for this long is killed with its parked tests.
const goTestShardTimeout = 480 * time.Second

// filedRequestRunBudget bounds a filed-request loop run. It must stay strictly under
// goTestShardTimeout so a stalled loop is cancelled and joined before the shard gives up.
const filedRequestRunBudget = 120 * time.Second

// filedRequestRunContext derives the loop's context from t.Context(), so the deadline cancels
// the run and the test's own cancellation still reaches it.
func filedRequestRunContext(t *testing.T, budget time.Duration) (context.Context, context.CancelFunc) {
	t.Helper()
	return context.WithTimeout(t.Context(), budget)
}

func TestFiledRequestRunBudgetFitsShardTimeout(t *testing.T) {
	if filedRequestRunBudget <= 0 || filedRequestRunBudget >= goTestShardTimeout {
		t.Fatalf("filedRequestRunBudget = %v, want 0 < budget < %v", filedRequestRunBudget, goTestShardTimeout)
	}
	start := time.Now()
	ctx, cancel := filedRequestRunContext(t, filedRequestRunBudget)
	defer cancel()
	dl, ok := ctx.Deadline()
	if !ok {
		t.Fatal("filed-request run context has no deadline")
	}
	if dl.Sub(start) >= goTestShardTimeout {
		t.Fatalf("deadline %v from now is not under the shard timeout %v", dl.Sub(start), goTestShardTimeout)
	}
}

// A worker that blocks in flight is the stall the shard saw. The run deadline must cancel it
// and Loop.Run must return only after the blocking step has exited.
func TestFiledRequestLoopRunDeadlineExitsCleanly(t *testing.T) {
	words := "Implement feature X and update the slice table."
	worker := counting + "exec sleep 300\n"
	f, _, steps := filedRequestObstacleFixture(t, words, []string{"Feature X works"}, worker, always(t, "designer", 0))
	stage := &drain.LaneStager{Root: f.root, Store: f.store, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: func() time.Time { return steps.Now() }}
	ctx, cancel := filedRequestRunContext(t, 2*time.Second)
	defer cancel()
	_, _ = routeLoop(t, f, steps, stage, os.Stderr).Run(ctx)
	if err := ctx.Err(); err != context.DeadlineExceeded {
		t.Fatalf("run context err = %v, want DeadlineExceeded", err)
	}
}

func TestFiledRequestDefinitionObstacleNoAmendmentNoGateNoLand(t *testing.T) {
	words := "Implement feature X."
	worker := counting + `
if grep -q 'NO-AMENDMENT: request stands as written' ../brief.md; then
  ` + committingAdapterBody + `printf 'RESULT: done\n'
else
  printf 'OBSTACLE: definition\nCRITERIA: c5\nEVIDENCE: unsure about wording\nRESULT: blocked\n'
fi
`
	designer := counting + `
printf 'NO-AMENDMENT: request stands as written\nRESULT: done\n'
`
	f, itemID, steps := filedRequestObstacleFixture(t, words, []string{"Feature X works"}, worker, designer)
	stage := &drain.LaneStager{Root: f.root, Store: f.store, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: func() time.Time { return steps.Now() }}
	result, err := routeLoop(t, f, steps, stage, os.Stderr).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Dispatched != 3 || result.Landed != 1 {
		t.Fatalf("result = %+v, want Dispatched=3 Landed=1", result)
	}
	if got := itemStateOf(t, f.store, itemID); got != "landed" {
		t.Fatalf("state = %s, want landed", got)
	}
	if g := countMatching(lines(t, f.count), "gate"); g != 1 {
		t.Fatalf("gate count = %d, want 1 (worker only)", g)
	}
	if l := countMatching(lines(t, f.count), "land"); l != 1 {
		t.Fatalf("land count = %d, want 1 (worker only)", l)
	}
}

func TestFiledRequestDefinitionObstacleCombinedDocsCommitAndAmendment(t *testing.T) {
	words := "Implement feature X and update the slice table."
	worker := counting + `
if grep -q 'Current amendment' ../brief.md; then
  ` + committingAdapterBody + `printf 'RESULT: done\n'
else
  printf 'OBSTACLE: definition\nCRITERIA: c6\nEVIDENCE: design doc needs Section A decision and slice table is design share\nRESULT: blocked\n'
fi
`
	designer := counting + `
printf '\nUpdated design decision.\n' >> docs/design/example.md
git add docs/design/example.md
git -c user.name=stub -c user.email=stub@example.invalid commit -qm 'docs: settle section A'
amend_out=$(sed -n 's/.*` + "`" + `\([^` + "`" + `]*amendment-statement\.json\)` + "`" + `.*/\1/p' ../brief.md | head -n1)
mkdir -p "$(dirname "$amend_out")"
cat > "$amend_out" <<'JSON'
{
  "reasons": [{"flaw": "F1", "evidence": "slice table is design seat share"}],
  "readings": [{"quote": "update the slice table.", "reading": "design seat marks slice", "share_seat": "design"}],
  "scope": ["Implement feature X"],
  "criteria": {
    "c5": {"action": "keep"},
    "c6": {"action": "replace", "new_text": "Design seat marks slice table", "reason": "F1"}
  },
  "design_sections": ["docs/design/example.md#section-a"]
}
JSON
printf 'RESULT: done\n'
`
	f, itemID, steps := filedRequestObstacleFixture(t, words, []string{"Feature X works", "Slice table is updated"}, worker, designer)
	stage := &drain.LaneStager{Root: f.root, Store: f.store, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: func() time.Time { return steps.Now() }}
	result, err := routeLoop(t, f, steps, stage, os.Stderr).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Dispatched != 3 || (result.Landed != 1 && result.Landed != 2) {
		t.Fatalf("result = %+v, want Dispatched=3 Landed=1 or 2", result)
	}
	if got := itemStateOf(t, f.store, itemID); got != "landed" {
		t.Fatalf("state = %s, want landed", got)
	}
	if g := countMatching(lines(t, f.count), "gate"); g != 2 {
		t.Fatalf("gate count = %d, want 2 (design + worker)", g)
	}
	if l := countMatching(lines(t, f.count), "land"); l != 2 {
		t.Fatalf("land count = %d, want 2 (design + worker)", l)
	}
	s, err := store.OpenRead(context.Background(), f.store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		ams, err := item.Amendments(r, itemID)
		if err != nil {
			return err
		}
		if len(ams) != 1 || len(ams[0].Statement.DesignSections) != 1 || ams[0].Statement.DesignSections[0] != "docs/design/example.md#section-a" {
			t.Fatalf("unexpected amendments: %+v", ams)
		}
		conflicts, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		if c := conflicts[itemID]; c.AnswerHead == "" {
			t.Fatalf("expected non-empty AnswerHead for combined docs commit + amendment, got %+v", c)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFiledRequestDefinitionObstacleMalformedAmendmentRefusedToDesign(t *testing.T) {
	words := "Implement feature X and update the slice table."
	worker := counting + `
if grep -q 'Current amendment' ../brief.md; then
  ` + committingAdapterBody + `printf 'RESULT: done\n'
else
  printf 'OBSTACLE: definition\nCRITERIA: c6\nEVIDENCE: slice table is design seat share\nRESULT: blocked\n'
fi
`
	designer := counting + `
amend_out=$(sed -n 's/.*` + "`" + `\([^` + "`" + `]*amendment-statement\.json\)` + "`" + `.*/\1/p' ../brief.md | head -n1)
mkdir -p "$(dirname "$amend_out")"
if grep -q 'malformed amendment statement' ../conflict.json; then
  cat > "$amend_out" <<'JSON'
{
  "reasons": [{"flaw": "F1", "evidence": "slice table is design seat share"}],
  "readings": [{"quote": "update the slice table.", "reading": "design seat marks slice", "share_seat": "design"}],
  "scope": ["Implement feature X"],
  "criteria": {
    "c5": {"action": "keep"},
    "c6": {"action": "replace", "new_text": "Design seat marks slice table", "reason": "F1"}
  }
}
JSON
else
  cat > "$amend_out" <<'JSON'
{
  "reasons": [{"flaw": "F1", "evidence": "bad quote"}],
  "readings": [{"quote": "QUOTE NOT IN SAVED WORDS", "reading": "bad"}],
  "criteria": {"c5": {"action": "keep"}, "c6": {"action": "keep"}}
}
JSON
fi
printf 'RESULT: done\n'
`
	f, itemID, steps := filedRequestObstacleFixture(t, words, []string{"Feature X works", "Slice table is updated"}, worker, designer)
	stage := &drain.LaneStager{Root: f.root, Store: f.store, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: func() time.Time { return steps.Now() }}
	result, err := routeLoop(t, f, steps, stage, os.Stderr).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// worker (blocked) -> design (malformed) -> design (valid amendment) -> worker (done) = 4 dispatches, 1 land.
	if result.Dispatched != 4 || result.Landed != 1 {
		t.Fatalf("result = %+v, want Dispatched=4 Landed=1", result)
	}
	if got := itemStateOf(t, f.store, itemID); got != "landed" {
		t.Fatalf("state = %s, want landed", got)
	}
	if g := countMatching(lines(t, f.count), "gate"); g != 1 {
		t.Fatalf("gate count = %d, want 1", g)
	}
	if got := itemStateOf(t, f.store, itemID); got != "landed" {
		t.Fatalf("malformed amendment wedged the item in state %q", got)
	}
	s, err := store.OpenRead(context.Background(), f.store)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		conflicts, err := item.ReadConflicts(r)
		if err != nil {
			return err
		}
		conflict, ok := conflicts[itemID]
		if !ok || !strings.Contains(conflict.Text, "The design seat is dispatched again on the next pass") || !strings.Contains(conflict.Text, "no retry command is accepted while it waits") {
			t.Fatalf("malformed-amendment refusal does not name the accepted correction: %+v", conflict)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFiledRequestSeatObstacleRoutesToDesignAndAnswersOnItem(t *testing.T) {
	words := "Implement lock-free reader for feature X."
	worker := counting + `
if grep -q 'Use atomic snapshot swap' ../brief.md; then
  ` + committingAdapterBody + `printf 'RESULT: done\n'
else
  printf 'attempting lock order\n' > attempt.txt
  printf 'OBSTACLE: seat\nTRIED: two lock-order rewrites\nMISSING: deadlock-free proof across writer and reader\nRESULT: blocked\n'
fi
`
	designer := counting + `
printf 'Use atomic snapshot swap instead of nested locks.\nNEXT-ACTOR: build\nRESULT: done\n'
`
	f, itemID, steps := filedRequestObstacleFixture(t, words, []string{"Feature X works"}, worker, designer)
	stage := &drain.LaneStager{Root: f.root, Store: f.store, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: func() time.Time { return steps.Now() }}
	result, err := routeLoop(t, f, steps, stage, os.Stderr).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Dispatched != 3 || result.Landed != 1 {
		t.Fatalf("result = %+v, want Dispatched=3 Landed=1", result)
	}
	if got := itemStateOf(t, f.store, itemID); got != "landed" {
		t.Fatalf("state = %s, want landed", got)
	}

	var designRunID, workerResumeRunID string
	for _, e := range eventsOf(t, f.store) {
		if e.Kind == "item.conflict" {
			var c item.Conflict
			if err := json.Unmarshal(e.Payload, &c); err == nil && c.Status == "answered" {
				if c.ObstacleKind != drain.ObstacleSeat {
					t.Fatalf("ObstacleKind = %q, want %q", c.ObstacleKind, drain.ObstacleSeat)
				}
				designRunID = c.DesignRunID
			}
		}
		if e.Kind == "drain.started" {
			var w struct {
				Decision drain.Decision `json:"decision"`
			}
			if err := json.Unmarshal(e.Payload, &w); err == nil && w.Decision.Reason == drain.ReasonConflictAnswered {
				workerResumeRunID = w.Decision.RunRequest.RunID
			}
		}
	}
	if designRunID == "" || workerResumeRunID == "" {
		t.Fatalf("missing designRunID=%q or workerResumeRunID=%q", designRunID, workerResumeRunID)
	}
	conflictJSON, err := os.ReadFile(filepath.Join(f.root, ".tillr", "loop", designRunID, "conflict.json"))
	if err != nil {
		conflictJSON, err = os.ReadFile(filepath.Join(f.laneRoot, "lane-1", "conflict.json"))
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, want := range []string{"two lock-order rewrites", "deadlock-free proof across writer and reader"} {
		if !strings.Contains(string(conflictJSON), want) {
			t.Fatalf("conflict.json missing %q:\n%s", want, conflictJSON)
		}
	}
	designBrief, err := os.ReadFile(filepath.Join(f.root, ".tillr", "loop", designRunID, "brief.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(designBrief), "has no item block") {
		t.Fatalf("design brief missing \"has no item block\":\n%s", designBrief)
	}
	resumeBrief, err := os.ReadFile(filepath.Join(f.root, ".tillr", "loop", workerResumeRunID, "brief.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(resumeBrief), "Use atomic snapshot swap") {
		t.Fatalf("returned worker brief missing design answer:\n%s", resumeBrief)
	}
}

func TestFiledRequestTechnicalHoldDesignSeatEscalatesToOwner(t *testing.T) {
	for _, tc := range []struct {
		name         string
		workerReport string
		designReport string
		wantKind     string
	}{
		{
			name:         "seat-obstacle-owner-obstacle",
			workerReport: "printf 'attempting\n' > attempt.txt\nprintf 'OBSTACLE: seat\\nTRIED: local fix\\nMISSING: policy choice\\nRESULT: blocked\\n'\n",
			designReport: "printf 'OBSTACLE: owner\\nQUESTION: Should feature X drop legacy mode?\\nOPTIONS:\\n- Yes\\n- No\\nRESULT: blocked\\n'\n",
			wantKind:     drain.ObstacleSeat,
		},
		{
			name:         "definition-obstacle-next-actor-owner",
			workerReport: "printf 'OBSTACLE: definition\\nCRITERIA: c5\\nEVIDENCE: conflicts with owner ruling\\nRESULT: blocked\\n'\n",
			designReport: "printf 'Only the owner can overturn this ruling.\\nNEXT-ACTOR: owner\\nRESULT: blocked\\n'\n",
			wantKind:     drain.ObstacleDefinition,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, itemID, steps := filedRequestObstacleFixture(t, "Implement feature X.", []string{"Feature X works"}, counting+tc.workerReport, counting+tc.designReport)
			stage := &drain.LaneStager{Root: f.root, Store: f.store, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: func() time.Time { return steps.Now() }}
			result, err := routeLoop(t, f, steps, stage, os.Stderr).Run(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if result.Dispatched != 2 || result.Landed != 0 {
				t.Fatalf("result = %+v, want Dispatched=2 Landed=0", result)
			}
			if got := itemStateOf(t, f.store, itemID); got != "blocked" {
				t.Fatalf("state = %s, want blocked", got)
			}
			s, err := store.OpenRead(context.Background(), f.store)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				conflicts, err := item.ReadConflicts(r)
				if err != nil {
					return err
				}
				c, ok := conflicts[itemID]
				if !ok || c.Status != "whale" || c.WaitingOn != "whale" || c.DesignRunID == "" || c.ObstacleKind != tc.wantKind {
					t.Fatalf("conflict = %+v (ok=%v), want status=whale waiting_on=whale kind=%s with DesignRunID", c, ok, tc.wantKind)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestWorkflowResumesAfterAnsweredConflictWithoutRerunningPlan(t *testing.T) {
	worker := counting + `
if grep -q 'Use atomic snapshot swap' ../brief.md; then
  printf 'implemented\n' > work.txt
  git add work.txt
  git -c user.name=stub -c user.email=stub@example.invalid commit -qm 'implement work'
  printf 'RESULT: done\n'
else
  printf 'OBSTACLE: seat\nTRIED: initial attempt\nMISSING: design guidance\nRESULT: blocked\n'
fi
`
	designer := counting + `
printf 'Use atomic snapshot swap.\nNEXT-ACTOR: build\nRESULT: done\n'
`
	planner := counting + `
printf 'Plan: edit work.txt\nRESULT: done\n'
`
	verifier := counting + `
if [ ! -f work.txt ]; then
  printf 'missing work.txt: base_sha was checked out over work commit\nRESULT: failed\n'
  exit 0
fi
printf 'RESULT: done\n'
`
	f, itemID, steps := filedRequestObstacleFixture(t, "Implement feature X.", []string{"Feature X works"}, worker, designer)
	wfDir := filepath.Join(f.root, "config", "tillr", "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wfJSON := `{
  "name": "plan-work-verify",
  "version": 1,
  "stages": [
    {"id": "plan", "kind": "agent", "seat": "plan", "access": "read_only"},
    {"id": "work", "kind": "agent", "seat": "build", "access": "write"},
    {"id": "verify", "kind": "agent", "seat": "verify", "access": "read_only"}
  ],
  "edges": [
    {"from_node": "plan", "to_node": "work"},
    {"from_node": "work", "to_node": "verify"}
  ],
  "exit": {"requires_nodes": ["plan", "work", "verify"], "requires_candidate": "commit_required"}
}`
	writeFile(t, filepath.Join(wfDir, "plan-work-verify@v1.json"), wfJSON)
	git(t, f.root, "add", "config/tillr/workflows/plan-work-verify@v1.json")
	git(t, f.root, "commit", "-m", "add plan-work-verify workflow")

	f.policy.Seats["plan"] = "planner"
	f.policy.Seats["verify"] = "verifier"
	f.policy.Backends["planner"] = drain.Backend{Adapter: stub(t, "planner", planner), Model: "plan-model"}
	f.policy.Backends["verifier"] = drain.Backend{Adapter: stub(t, "verifier", verifier), Model: "verify-model"}

	s, err := store.Open(context.Background(), f.store, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET workflow='plan-work-verify@v1' WHERE item_id=?`, itemID)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	stage := &drain.LaneStager{Root: f.root, Store: f.store, LaneRoot: f.laneRoot, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md"), Now: func() time.Time { return steps.Now() }}
	result, err := routeLoop(t, f, steps, stage, os.Stderr).Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if result.Landed != 1 {
		t.Fatalf("result = %+v, want Landed=1", result)
	}
	if got := itemStateOf(t, f.store, itemID); got != "landed" {
		t.Fatalf("state = %s, want landed", got)
	}
	if got := countMatching(lines(t, f.count), "planner"); got != 1 {
		t.Fatalf("planner ran %d times, want 1 (lines: %v)", got, lines(t, f.count))
	}
	if got := countMatching(lines(t, f.count), "verifier"); got != 1 {
		t.Fatalf("verifier ran %d times, want 1 (lines: %v)", got, lines(t, f.count))
	}

	var resumedDecision *drain.Decision
	for _, e := range eventsOf(t, f.store) {
		if e.Kind == "drain.started" {
			var w struct {
				Decision drain.Decision `json:"decision"`
			}
			if err := json.Unmarshal(e.Payload, &w); err == nil && w.Decision.Reason == drain.ReasonConflictAnswered {
				d := w.Decision
				resumedDecision = &d
			}
		}
	}
	if resumedDecision == nil {
		t.Fatal("missing conflict-answered drain.started decision")
	}
	if len(resumedDecision.ReusedNodes) != 1 || resumedDecision.ReusedNodes[0] != "plan" {
		t.Fatalf("resumed ReusedNodes = %v, want [plan]", resumedDecision.ReusedNodes)
	}

	rs, err := store.OpenRead(context.Background(), f.store)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	if err := rs.ReadTx(context.Background(), func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT COUNT(*) FROM node_reused WHERE item_id=? AND attempt=? AND node_id='plan'`, itemID, resumedDecision.Attempt).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Fatalf("node_reused count for (item=%s, attempt=%d, node_id=plan) = %d, want 1", itemID, resumedDecision.Attempt, count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
