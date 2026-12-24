package drain_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr/store"
)

// failingGateBody writes the two records a red gate leaves behind and exits 1. The failing
// check is `unit`, which reads `src/`; the plan's watch set is what the fixer's fence takes
// its second half from.
const failingGateBody = `dir=$(dirname "$TILLR_GATE_SPANS_OUT")
mkdir -p "$dir"
base=; head=; prev=
for a in "$@"; do
  if [ "$prev" = "--base" ]; then base=$a; fi
  if [ "$prev" = "--head" ]; then head=$a; fi
  prev=$a
done
tree=$(git rev-parse --verify --quiet "$head^{tree}" 2>/dev/null || true)
printf '%s\n' '{"record_version":1,"kind":"gate.verdict","id":"verdict-1","producer":{"system":"tillr","utility":"gate","version":"0.1.0"},"created_at":"2026-11-13T06:21:56Z","payload":{"plan_id":"plan-1","registry_digest":"d1","base_sha":"'"$base"'","tree_sha":"'"$tree"'","result":"fail","checks":[{"check_id":"unit","result":"fail","duration_ms":1,"log_ref":""}]}}' > "$dir/gate.verdict.json"
printf '%s\n' '{"record_version":1,"kind":"gate.plan","id":"plan-1","producer":{"system":"tillr","utility":"gate","version":"0.1.0"},"created_at":"2026-11-13T06:21:56Z","payload":{"plan_id":"plan-1","base_sha":"'"$base"'","tree_sha":"'"$tree"'","registry_digest":"d1","checks":[{"check_id":"unit","kind":"unit","label":"the unit suite","reads":["src/"],"writes":[]}],"in_process":[]}}' > "$dir/gate.plan.json"
exit 1
`

// trunkSteps is a real ProcessSteps with the two optional capabilities stubbed: the base
// replay and the rolling tier. Everything else — the run, the gate, the land, the verdict —
// is the loop's real path, so a case proves the wiring and not a second implementation.
type trunkSteps struct {
	*drain.ProcessSteps
	mu sync.Mutex
	// replays maps a revision to the replay's answer. A revision with no entry replays
	// green.
	replays map[string]drain.ReplayOutcome
	// rolling is the queue of rolling answers; empty answers green.
	rolling []drain.RollingOutcome

	replayCalls  []string
	rollingCalls []string
	// beforeReplay, when set, runs once before the first replay: a case moves the trunk
	// there, the way other landings move it while a run's candidate waits to be judged.
	beforeReplay func()
}

func (s *trunkSteps) Land(ctx context.Context, c drain.Candidate) (drain.LandOutcome, error) {
	return (&evidenceProcessSteps{s.ProcessSteps}).Land(ctx, c)
}
func (s *trunkSteps) Verdict(ctx context.Context, c drain.Candidate, verdict string) error {
	return (&evidenceProcessSteps{s.ProcessSteps}).Verdict(ctx, c, verdict)
}

func (s *trunkSteps) Replay(_ context.Context, _ drain.Candidate, rev string, checks []string) (drain.ReplayOutcome, error) {
	s.mu.Lock()
	if hook := s.beforeReplay; hook != nil {
		s.beforeReplay = nil
		hook()
	}
	s.replayCalls = append(s.replayCalls, rev)
	out, ok := s.replays[rev]
	s.mu.Unlock()
	if ok {
		if out.Rev == "" {
			out.Rev = rev
		}
		return out, nil
	}
	return drain.ReplayOutcome{Rev: rev, Known: true}, nil
}

func (s *trunkSteps) RollingConfigured() bool { return true }

func (s *trunkSteps) Rolling(_ context.Context, base, tip string) (drain.RollingOutcome, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rollingCalls = append(s.rollingCalls, base+".."+tip)
	if len(s.rolling) == 0 {
		return drain.RollingOutcome{Green: true, Known: true}, nil
	}
	out := s.rolling[0]
	s.rolling = s.rolling[1:]
	return out, nil
}

func (s *trunkSteps) calls() (replays, rollings []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string{}, s.replayCalls...), append([]string{}, s.rollingCalls...)
}

// withSeats maps the build seat the fixer asks for onto the fixture backend.
func (f loopFixture) withSeats() loopFixture {
	policy := *f.policy
	policy.Seats = map[string]string{"build": "fixture"}
	f.policy = &policy
	return f
}

// trunkStager also provisions desks that were not among the fixture's initial lanes.
type trunkStager struct {
	passStager
	t    *testing.T
	root string
}

func (s trunkStager) Stage(ctx context.Context, spec drain.StageSpec) error {
	target := filepath.Join(s.laneRoot, spec.LaneID, "worktree")
	if _, err := os.Stat(target); os.IsNotExist(err) {
		git(s.t, s.root, "worktree", "add", "--detach", target, spec.BaseSHA)
	} else if err != nil {
		return err
	}
	return s.passStager.Stage(ctx, spec)
}

func TestTrunkStagerProvisionsNewFixerDesk(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter)).withSeats()
	base := git(t, f.root, "rev-parse", "main")
	target := filepath.Join(f.laneRoot, "desk-trunk-fixer", "worktree")
	stager := trunkStager{passStager: passStager{root: f.root, laneRoot: f.laneRoot, fence: []string{"candidate.txt"}}, t: t, root: f.root}
	if err := stager.Stage(context.Background(), drain.StageSpec{LaneID: "desk-trunk-fixer", WorkingDir: "worktree", BaseSHA: base}); err != nil {
		t.Fatal(err)
	}
	if head := git(t, target, "rev-parse", "HEAD"); head != base {
		t.Fatalf("desk head=%s want=%s", head, base)
	}
}

// runTrunkLoop drives the loop with the trunk capabilities stubbed, and answers the result
// and the steps so a case can read what ran.
func runTrunkLoop(t *testing.T, f loopFixture, steps *trunkSteps, report io.Writer) (drain.LoopResult, error) {
	t.Helper()
	loop, err := drain.NewLoop(drain.LoopConfig{ExitWhenDrained: true,
		Root: f.root, Store: f.store, LaneRoot: f.laneRoot, Lanes: []string{laneName(1)},
		Policy: f.policy, Steps: steps,
		Stage: trunkStager{passStager: passStager{root: f.root, laneRoot: f.laneRoot, fence: []string{"candidate.txt"}}, t: t, root: f.root},
		Now:   steps.Now, Report: report,
		NoNotify:          true,
		StorePollInterval: 250 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("building the loop failed: %v", err)
	}
	return loop.Run(context.Background())
}

// itemExists answers whether the store holds an item row.
func itemExists(t *testing.T, storePath, itemID string) bool {
	t.Helper()
	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatalf("opening %s failed: %v", storePath, err)
	}
	defer s.Close()
	var found int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM items WHERE item_id = ?`, itemID).Scan(&found)
	}); err != nil {
		t.Fatalf("reading item %q failed: %v", itemID, err)
	}
	return found > 0
}

// refusalOf answers the first `drain.refusal` event whose step is the one named.
func refusalOf(t *testing.T, storePath, step string) map[string]any {
	t.Helper()
	for _, e := range eventsOf(t, storePath) {
		if e.Kind != drain.RefusalKind {
			continue
		}
		payload := eventPayload(t, e)
		if payload["step"] == step {
			return payload
		}
	}
	return nil
}

// rollingStateOf reads the one rolling state row.
func rollingStateOf(t *testing.T, storePath string) (watermark string, landings int) {
	t.Helper()
	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatalf("opening %s failed: %v", storePath, err)
	}
	defer s.Close()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT watermark_sha, landings_since FROM rolling_state WHERE id = 1`).Scan(&watermark, &landings)
	}); err != nil {
		t.Fatalf("reading the rolling state: %v", err)
	}
	return watermark, landings
}

// A gate failure whose failing checks are red on the candidate's base and whose reads
// intersect the candidate's changed paths is the trunk's failure: the item is acquitted
// with no failing verdict, held blocked, and one fixer is filed for the red sha.
func TestAGateFailureRedOnTheBaseAcquitsTheItem(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter)).withSeats()
	fixtureAt(t, f.store, itemRecord("item_041", "in-queue"))
	base := git(t, f.root, "rev-parse", "main")
	// Check `unit` reads `candidate.txt` (intersecting committingAdapter's change).
	intersectingGate := strings.ReplaceAll(failingGateBody, `"reads":["src/"]`, `"reads":["candidate.txt"]`)
	gate := stub(t, "gate", intersectingGate)
	verdict := always(t, "verdict", 0)
	steps := &trunkSteps{
		ProcessSteps: f.steps(t, gate, always(t, "land", 0), verdict),
		replays:      map[string]drain.ReplayOutcome{base: {Red: []string{"unit"}, Known: true}},
	}
	result, err := runTrunkLoop(t, f, steps, io.Discard)
	if err != nil {
		t.Fatalf("the loop failed: %v", err)
	}
	if result.TrunkAcquitted != 1 {
		t.Fatalf("the loop acquitted %d candidate(s), want 1 (stop %q: %s)", result.TrunkAcquitted, result.Stop, result.Detail)
	}
	if result.Landed != 0 {
		t.Fatalf("an acquitted item landed %d candidate(s)", result.Landed)
	}
	// The verdict program is what retires a criterion: an acquittal must never reach it.
	if countMatching(lines(t, f.count), "verdict") != 0 {
		t.Fatalf("an acquitted candidate was given a verdict: %v", lines(t, f.count))
	}
	if got := itemStateOf(t, f.store, "item_041"); got != "blocked" {
		t.Fatalf("the acquitted item is %q, want blocked", got)
	}
	fixer := drain.TrunkFixerID(base)
	if !itemExists(t, f.store, fixer) {
		t.Fatalf("no fixer %q was filed for the red trunk", fixer)
	}
	// The fixer is real work: the loop dispatches it, and when its own candidate repeats a
	// refusal it waits on its mover like any other item. Either way it was filed and kept.
	if got := itemStateOf(t, f.store, fixer); got != "in-queue" && got != "blocked" {
		t.Fatalf("the fixer is %q, want in-queue or blocked", got)
	}
	refusal := refusalOf(t, f.store, drain.RefusalTrunkAlreadyRed)
	if refusal == nil {
		t.Fatalf("no trunk-already-red refusal was recorded: %v", kinds(eventsOf(t, f.store)))
	}
	if refusal["red_sha"] != base {
		t.Fatalf("the refusal names red_sha %v, want %s", refusal["red_sha"], base)
	}
	if refusal["fixer_item"] != fixer {
		t.Fatalf("the refusal names fixer_item %v, want %s", refusal["fixer_item"], fixer)
	}
}

// A gate failure red on the candidate's base but green on the trunk tip names a repair that
// already happened: the trunk moved past the base while the candidate waited. No fixer is
// filed for either commit, the lane is released before replay so waiting work does not idle
// behind it, and the ordinary refusal goes back to the worker saying the trunk is repaired
// there and the next run starts from the latest trunk (the owner's ruling of 2026-11-18:
// work is always built against the latest trunk).
func TestAGateFailureRedOnlyOnAnOldBaseFilesNoFixer(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter)).withSeats()
	fixtureAt(t, f.store, itemRecord("item_041", "in-queue"))
	base := git(t, f.root, "rev-parse", "main")
	var tip string
	intersectingGate := strings.ReplaceAll(failingGateBody, `"reads":["src/"]`, `"reads":["candidate.txt"]`)
	steps := &trunkSteps{
		ProcessSteps: f.steps(t, stub(t, "gate", intersectingGate), always(t, "land", 0), always(t, "verdict", 0)),
		replays:      map[string]drain.ReplayOutcome{base: {Red: []string{"unit"}, Known: true}},
		beforeReplay: func() {
			if err := os.WriteFile(filepath.Join(f.root, "repair.txt"), []byte("repaired\n"), 0o644); err != nil {
				t.Error(err)
			}
			git(t, f.root, "add", "repair.txt")
			git(t, f.root, "commit", "-qm", "repair the trunk")
			tip = git(t, f.root, "rev-parse", "main")
		},
	}
	var report strings.Builder
	result, err := runTrunkLoop(t, f, steps, &report)
	if err != nil {
		t.Fatalf("the loop failed: %v", err)
	}
	if result.TrunkAcquitted != 0 {
		t.Fatalf("a base the trunk has repaired acquitted the item: %d", result.TrunkAcquitted)
	}
	for _, sha := range []string{base, tip} {
		if itemExists(t, f.store, drain.TrunkFixerID(sha)) {
			t.Fatalf("a fixer was filed for %s; the trunk is repaired at %s", sha, tip)
		}
	}
	refusal := refusalOf(t, f.store, drain.RefusalGate)
	if refusal == nil {
		t.Fatalf("no gate refusal was recorded: %v", kinds(eventsOf(t, f.store)))
	}
	detail, _ := refusal["detail"].(string)
	if !strings.Contains(detail, "failing checks: unit") {
		t.Fatalf("the refusal does not carry the second gate's evidence: %q\n%s", detail, report.String())
	}
	if !strings.Contains(report.String(), "the trunk is repaired at "+tip[:12]+", so no fixer is filed") {
		t.Fatalf("expected repaired-trunk notice at %s before refusing:\n%s", tip[:12], report.String())
	}
	session, _ := refusal["worker_session"].(map[string]any)
	if session != nil && session["base_sha"] != tip {
		t.Fatalf("the returned session keeps base %v, want the tip %s", session["base_sha"], tip)
	}
}

// D-GP18 (first slice): when every failing check of a gate refusal is absent from
// tools/gate/checks/ on the trunk tip (with tip != base and a readable tip declaration
// directory), the refusal leads with the D-GP18 cause sentence, rebases the lane onto
// the tip via moveLaneOntoTip (or leaves it on base on conflict), attaches the check
// output, and files no fixer and no hold. Doubt keeps the ordinary refusal.
func TestGateRefusalCheckRemovedAtTip(t *testing.T) {
	t.Parallel()
	const gateWhenUnitDeclared = `if [ -f tools/gate/checks/unit.json ]; then
` + failingGateBody + `fi
exit 0
`
	t.Run("clean_rebase_onto_tip", func(t *testing.T) {
		f := newLoopFixture(t, stub(t, "adapter", committingAdapter)).withSeats()
		fixtureAt(t, f.store, itemRecord("item_041", "in-queue"))
		if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(f.root, "tools", "gate", "checks", "unit.json"), `{"id":"unit","kind":"unit"}`)
		writeFile(t, filepath.Join(f.root, "tools", "gate", "checks", "lint.json"), `{"id":"lint","kind":"lint"}`)
		git(t, f.root, "add", "tools/gate/checks/unit.json", "tools/gate/checks/lint.json")
		git(t, f.root, "commit", "-qm", "declare unit and lint checks")
		base := git(t, f.root, "rev-parse", "main")

		// Advance trunk tip by removing unit.json while keeping tools/gate/checks/ readable.
		git(t, f.root, "rm", "-q", "tools/gate/checks/unit.json")
		git(t, f.root, "commit", "-qm", "remove unit check")
		tip := git(t, f.root, "rev-parse", "main")

		// Pin the item's starting base to the earlier commit via a green marker or lane base.
		// Here we use a fresh run whose gate fails when unit.json is present; force item_041
		// to start at base by setting refs/tillr/green to base and policy lane_base=green?
		// Simpler: move main back to base, start the run, and advance main to tip on gate!
		git(t, f.root, "update-ref", "refs/heads/main", base)
		intersectingGate := strings.ReplaceAll(failingGateBody, `"reads":["src/"]`, `"reads":["candidate.txt"]`)
		gateWithTrunkMove := `if [ -f tools/gate/checks/unit.json ]; then
  if [ -z "${TRUNK_MOVED:-}" ]; then
    git -C "` + f.root + `" update-ref refs/heads/main "` + tip + `"
  fi
` + intersectingGate + `fi
exit 0
`
		steps := &trunkSteps{
			ProcessSteps: f.steps(t, stub(t, "gate", gateWithTrunkMove), always(t, "land", 0), always(t, "verdict", 0)),
			replays:      map[string]drain.ReplayOutcome{},
		}
		var report strings.Builder
		result, err := runTrunkLoop(t, f, steps, &report)
		if err != nil {
			t.Fatalf("the loop failed: %v", err)
		}
		if result.Landed != 1 {
			t.Fatalf("item_041 did not land after rebasing onto tip: %+v\n%s", result, report.String())
		}
		for _, sha := range []string{base, tip} {
			if itemExists(t, f.store, drain.TrunkFixerID(sha)) {
				t.Fatalf("a fixer was filed for %s", sha)
			}
		}
		if replayCalls, _ := steps.calls(); len(replayCalls) != 0 {
			t.Fatalf("unexpected base replays when check was removed at tip: base=%v", replayCalls)
		}
		refusal := refusalOf(t, f.store, drain.RefusalGate)
		if refusal == nil {
			t.Fatalf("no gate refusal was recorded: %v", kinds(eventsOf(t, f.store)))
		}
		detail, _ := refusal["detail"].(string)
		wantCause := "Check `unit` failed on this candidate's tree, but the trunk tip " + tip[:12] + " no longer declares it. This run started from " + base[:12] + ", the last proved commit at the time, and the trunk has removed the check since. This is not a defect in the change."
		if !strings.HasPrefix(detail, wantCause) {
			t.Fatalf("refusal detail does not lead with D-GP18 cause:\ngot:  %q\nwant prefix: %q", detail, wantCause)
		}
		wantContinue := "The loop rebased this lane's commits onto " + tip[:12] + ", so the lane's base is now " + tip[:12] + ". Continue on the latest trunk."
		if !strings.Contains(detail, wantContinue) {
			t.Fatalf("refusal detail missing tip-rebase continuation %q:\n%s", wantContinue, detail)
		}
		if !strings.Contains(detail, "failing checks: unit") {
			t.Fatalf("refusal detail missing check output evidence:\n%s", detail)
		}
		session, _ := refusal["worker_session"].(map[string]any)
		if session == nil || session["base_sha"] != tip {
			t.Fatalf("worker_session.base_sha = %v, want %s", session, tip)
		}
	})

	t.Run("rebase_conflict_stays_on_base", func(t *testing.T) {
		t.Parallel()
		// Rebase replays the first commit, which conflicts with the trunk edit.
		// The second restores the first line and changes only the last one, so the
		// squash merges cleanly and the active gate does not enter conflict repair.
		conflictAdapter := `set -e
printf 'worker edit\nunchanged\noriginal\n' > shared.txt
git add shared.txt
git -c user.name=stub -c user.email=stub@example.invalid commit -qm "worker edit shared.txt"
printf 'base\nunchanged\n%s\n' "$TILLR_RUN_ID" > shared.txt
git add shared.txt
git -c user.name=stub -c user.email=stub@example.invalid commit -qm "limit the worker edit to the last line"
printf 'RESULT: done\n'
`
		f := newLoopFixture(t, stub(t, "adapter", conflictAdapter)).withSeats()
		fixtureAt(t, f.store, itemRecord("item_041", "in-queue"))
		if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(f.root, "tools", "gate", "checks", "unit.json"), `{"id":"unit","kind":"unit"}`)
		writeFile(t, filepath.Join(f.root, "tools", "gate", "checks", "lint.json"), `{"id":"lint","kind":"lint"}`)
		writeFile(t, filepath.Join(f.root, "shared.txt"), "base\nunchanged\noriginal\n")
		git(t, f.root, "add", "tools/gate/checks/unit.json", "tools/gate/checks/lint.json", "shared.txt")
		git(t, f.root, "commit", "-qm", "base with unit, lint, shared.txt")
		base := git(t, f.root, "rev-parse", "main")

		git(t, f.root, "rm", "-q", "tools/gate/checks/unit.json")
		writeFile(t, filepath.Join(f.root, "shared.txt"), "trunk edit\nunchanged\noriginal\n")
		git(t, f.root, "add", "shared.txt")
		git(t, f.root, "commit", "-qm", "remove unit and edit shared.txt")
		tip := git(t, f.root, "rev-parse", "main")

		git(t, f.root, "update-ref", "refs/heads/main", base)
		intersectingGate := strings.ReplaceAll(failingGateBody, `"reads":["src/"]`, `"reads":["shared.txt"]`)
		headFile := filepath.Join(scratch(t, "rebase-stays-base"), "head")
		gateWithTrunkMove := `set -e
if [ ! -f "` + headFile + `" ]; then
  git rev-parse HEAD > "` + headFile + `"
  git -C "` + f.root + `" update-ref refs/heads/main "` + tip + `"
fi
` + intersectingGate
		steps := &trunkSteps{
			ProcessSteps: f.steps(t, stub(t, "gate", gateWithTrunkMove), always(t, "land", 0), always(t, "verdict", 0)),
			replays:      map[string]drain.ReplayOutcome{},
		}
		if _, err := runTrunkLoop(t, f, steps, io.Discard); err != nil {
			t.Fatalf("the loop failed: %v", err)
		}
		for _, sha := range []string{base, tip} {
			if itemExists(t, f.store, drain.TrunkFixerID(sha)) {
				t.Fatalf("a fixer was filed for %s", sha)
			}
		}
		refusal := refusalOf(t, f.store, drain.RefusalGate)
		if refusal == nil {
			t.Fatalf("no gate refusal was recorded: %v", kinds(eventsOf(t, f.store)))
		}
		detail, _ := refusal["detail"].(string)
		wantCause := "Check `unit` failed on this candidate's tree, but the trunk tip " + tip[:12] + " no longer declares it. This run started from " + base[:12] + ", the last proved commit at the time, and the trunk has removed the check since. This is not a defect in the change."
		if !strings.HasPrefix(detail, wantCause) {
			t.Fatalf("refusal detail does not lead with D-GP18 cause:\ngot:  %q\nwant prefix: %q", detail, wantCause)
		}
		wantConflict := "The loop could not rebase this lane onto " + tip[:12] + " without a conflict, so the lane stays on " + base[:12] + "."
		if !strings.Contains(detail, wantConflict) {
			t.Fatalf("refusal detail missing rebase conflict note %q:\n%s", wantConflict, detail)
		}
		session, _ := refusal["worker_session"].(map[string]any)
		if session == nil || session["base_sha"] != base {
			t.Fatalf("worker_session.base_sha = %v, want %s (lane should stay on base)", session, base)
		}
		head, err := os.ReadFile(headFile)
		if err != nil {
			t.Fatal(err)
		}
		git(t, f.root, "merge-tree", "--write-tree", "--merge-base="+base, tip, strings.TrimSpace(string(head)))
	})

	t.Run("doubt_unreadable_tip_dir_keeps_ordinary_refusal", func(t *testing.T) {
		f := newLoopFixture(t, stub(t, "adapter", committingAdapter)).withSeats()
		fixtureAt(t, f.store, itemRecord("item_041", "in-queue"))
		if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(f.root, "tools", "gate", "checks", "unit.json"), `{"id":"unit","kind":"unit"}`)
		git(t, f.root, "add", "tools/gate/checks/unit.json")
		git(t, f.root, "commit", "-qm", "declare unit")
		base := git(t, f.root, "rev-parse", "main")

		// Remove the only file in tools/gate/checks/ so the directory tree is absent on tip.
		git(t, f.root, "rm", "-q", "tools/gate/checks/unit.json")
		git(t, f.root, "commit", "-qm", "remove entire checks dir")
		tip := git(t, f.root, "rev-parse", "main")

		git(t, f.root, "update-ref", "refs/heads/main", base)
		intersectingGate := strings.ReplaceAll(failingGateBody, `"reads":["src/"]`, `"reads":["candidate.txt"]`)
		gateWithTrunkMove := `git -C "` + f.root + `" update-ref refs/heads/main "` + tip + `"
` + intersectingGate
		steps := &trunkSteps{
			ProcessSteps: f.steps(t, stub(t, "gate", gateWithTrunkMove), always(t, "land", 0), always(t, "verdict", 0)),
			replays:      map[string]drain.ReplayOutcome{},
		}
		if _, err := runTrunkLoop(t, f, steps, io.Discard); err != nil {
			t.Fatalf("the loop failed: %v", err)
		}
		refusal := refusalOf(t, f.store, drain.RefusalGate)
		if refusal == nil {
			t.Fatalf("no gate refusal was recorded")
		}
		detail, _ := refusal["detail"].(string)
		if strings.Contains(detail, "no longer declares") {
			t.Fatalf("unreadable tip check directory triggered D-GP18 refusal: %q", detail)
		}
		if _, tipCalls := steps.calls(); len(replayCallsLen(steps)) == 0 {
			_ = tipCalls
			t.Fatal("ordinary refusal did not replay failing check on base")
		}
	})

	t.Run("doubt_unmatched_failing_id_keeps_ordinary_refusal", func(t *testing.T) {
		srcAdapter := `mkdir -p src
echo "change" >> src/x.txt
git add src/x.txt
git -c user.name=stub -c user.email=stub@example.invalid commit -qm "edit src/x.txt"
printf 'RESULT: done\n'
`
		f := newLoopFixture(t, stub(t, "adapter", srcAdapter)).withSeats()
		fixtureAt(t, f.store, itemRecord("item_041", "in-queue"))
		if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(f.root, "tools", "gate", "checks", "other.json"), `{"id":"other","kind":"other"}`)
		writeFile(t, filepath.Join(f.root, "tools", "gate", "checks", "lint.json"), `{"id":"lint","kind":"lint"}`)
		git(t, f.root, "add", "tools/gate/checks/other.json", "tools/gate/checks/lint.json")
		git(t, f.root, "commit", "-qm", "declare other and lint (not unit)")
		base := git(t, f.root, "rev-parse", "main")

		git(t, f.root, "rm", "-q", "tools/gate/checks/other.json")
		git(t, f.root, "commit", "-qm", "remove other")
		tip := git(t, f.root, "rev-parse", "main")

		git(t, f.root, "update-ref", "refs/heads/main", base)
		gateWithTrunkMove := `git -C "` + f.root + `" update-ref refs/heads/main "` + tip + `"
` + failingGateBody
		steps := &trunkSteps{
			ProcessSteps: f.steps(t, stub(t, "gate", gateWithTrunkMove), always(t, "land", 0), always(t, "verdict", 0)),
			replays:      map[string]drain.ReplayOutcome{},
		}
		if _, err := runTrunkLoop(t, f, steps, io.Discard); err != nil {
			t.Fatalf("the loop failed: %v", err)
		}
		refusal := refusalOf(t, f.store, drain.RefusalGate)
		if refusal == nil {
			t.Fatalf("no gate refusal was recorded")
		}
		detail, _ := refusal["detail"].(string)
		if strings.Contains(detail, "no longer declares") {
			t.Fatalf("unmatched failing id triggered D-GP18 refusal: %q", detail)
		}
	})

	t.Run("doubt_tip_equal_to_base_keeps_ordinary_refusal", func(t *testing.T) {
		srcAdapter := `mkdir -p src
echo "change" >> src/x.txt
git add src/x.txt
git -c user.name=stub -c user.email=stub@example.invalid commit -qm "edit src/x.txt"
printf 'RESULT: done\n'
`
		f := newLoopFixture(t, stub(t, "adapter", srcAdapter)).withSeats()
		fixtureAt(t, f.store, itemRecord("item_041", "in-queue"))
		if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(f.root, "tools", "gate", "checks", "lint.json"), `{"id":"lint","kind":"lint"}`)
		git(t, f.root, "add", "tools/gate/checks/lint.json")
		git(t, f.root, "commit", "-qm", "declare only lint")
		steps := &trunkSteps{
			ProcessSteps: f.steps(t, stub(t, "gate", failingGateBody), always(t, "land", 0), always(t, "verdict", 0)),
			replays:      map[string]drain.ReplayOutcome{},
		}
		if _, err := runTrunkLoop(t, f, steps, io.Discard); err != nil {
			t.Fatalf("the loop failed: %v", err)
		}
		refusal := refusalOf(t, f.store, drain.RefusalGate)
		if refusal == nil {
			t.Fatalf("no gate refusal was recorded")
		}
		detail, _ := refusal["detail"].(string)
		if strings.Contains(detail, "no longer declares") {
			t.Fatalf("tip equal to base triggered D-GP18 refusal: %q", detail)
		}
	})
	_ = gateWhenUnitDeclared
}

// D-GP18 (second slice): when a gate refusal has both failing checks no longer declared
// at the trunk tip and failing checks still declared at the tip, the refusal names the
// two groups apart (labeling the still-declared checks as "still declared at the trunk
// tip and this change's to fix"), rebases the lane onto the tip via moveLaneOntoTip
// when clean (or stays on base on conflict), and files no fixer for the removed checks.
func TestGateRefusalMixedTipChecks(t *testing.T) {
	const mixedFailingGateBody = `dir=$(dirname "$TILLR_GATE_SPANS_OUT")
mkdir -p "$dir"
base=; head=; prev=
for a in "$@"; do
  if [ "$prev" = "--base" ]; then base=$a; fi
  if [ "$prev" = "--head" ]; then head=$a; fi
  prev=$a
done
tree=$(git rev-parse --verify --quiet "$head^{tree}" 2>/dev/null || true)
printf '%s\n' '{"record_version":1,"kind":"gate.verdict","id":"verdict-1","producer":{"system":"tillr","utility":"gate","version":"0.1.0"},"created_at":"2026-11-13T06:21:56Z","payload":{"plan_id":"plan-1","registry_digest":"d1","base_sha":"'"$base"'","tree_sha":"'"$tree"'","result":"fail","checks":[{"check_id":"unit","result":"fail","duration_ms":1,"log_ref":""},{"check_id":"lint","result":"fail","duration_ms":1,"log_ref":""}]}}' > "$dir/gate.verdict.json"
printf '%s\n' '{"record_version":1,"kind":"gate.plan","id":"plan-1","producer":{"system":"tillr","utility":"gate","version":"0.1.0"},"created_at":"2026-11-13T06:21:56Z","payload":{"plan_id":"plan-1","base_sha":"'"$base"'","tree_sha":"'"$tree"'","registry_digest":"d1","checks":[{"check_id":"unit","kind":"unit","label":"the unit suite","reads":["src/"],"writes":[]},{"check_id":"lint","kind":"lint","label":"the lint suite","reads":["candidate.txt"],"writes":[]}],"in_process":[]}}' > "$dir/gate.plan.json"
exit 1
`
	t.Run("clean_rebase_onto_tip", func(t *testing.T) {
		f := newLoopFixture(t, stub(t, "adapter", committingAdapter)).withSeats()
		fixtureAt(t, f.store, itemRecord("item_041", "in-queue"))
		if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(f.root, "tools", "gate", "checks", "unit.json"), `{"id":"unit","kind":"unit"}`)
		writeFile(t, filepath.Join(f.root, "tools", "gate", "checks", "lint.json"), `{"id":"lint","kind":"lint"}`)
		git(t, f.root, "add", "tools/gate/checks/unit.json", "tools/gate/checks/lint.json")
		git(t, f.root, "commit", "-qm", "declare unit and lint checks")
		base := git(t, f.root, "rev-parse", "main")

		git(t, f.root, "rm", "-q", "tools/gate/checks/unit.json")
		git(t, f.root, "commit", "-qm", "remove unit check")
		tip := git(t, f.root, "rev-parse", "main")

		git(t, f.root, "update-ref", "refs/heads/main", base)
		gateWithTrunkMove := `if [ -f tools/gate/checks/unit.json ]; then
  git -C "` + f.root + `" update-ref refs/heads/main "` + tip + `"
` + mixedFailingGateBody + `fi
exit 0
`
		steps := &trunkSteps{
			ProcessSteps: f.steps(t, stub(t, "gate", gateWithTrunkMove), always(t, "land", 0), always(t, "verdict", 0)),
			replays:      map[string]drain.ReplayOutcome{},
		}
		var report strings.Builder
		if _, err := runTrunkLoop(t, f, steps, &report); err != nil {
			t.Fatalf("the loop failed: %v\n%s", err, report.String())
		}
		for _, sha := range []string{base, tip} {
			if itemExists(t, f.store, drain.TrunkFixerID(sha)) {
				t.Fatalf("a fixer was filed for %s", sha)
			}
		}
		if replayCalls, _ := steps.calls(); len(replayCalls) != 0 {
			t.Fatalf("unexpected base replays when mixed refusal handled undeclared check: %v", replayCalls)
		}
		refusal := refusalOf(t, f.store, drain.RefusalGate)
		if refusal == nil {
			t.Fatalf("no gate refusal was recorded: %v\n%s", kinds(eventsOf(t, f.store)), report.String())
		}
		detail, _ := refusal["detail"].(string)
		wantCause := "Check `unit` failed on this candidate's tree, but the trunk tip " + tip[:12] + " no longer declares it. This run started from " + base[:12] + ", the last proved commit at the time, and the trunk has removed the check since. This is not a defect in the change."
		if !strings.HasPrefix(detail, wantCause) {
			t.Fatalf("refusal detail does not lead with D-GP18 cause for undeclared check:\ngot:  %q\nwant prefix: %q", detail, wantCause)
		}
		wantStill := "Check `lint` is still declared at the trunk tip and this change's to fix."
		if !strings.Contains(detail, wantStill) {
			t.Fatalf("refusal detail missing still-declared group %q:\n%s", wantStill, detail)
		}
		wantContinue := "The loop rebased this lane's commits onto " + tip[:12] + ", so the lane's base is now " + tip[:12] + ". Continue on the latest trunk."
		if !strings.Contains(detail, wantContinue) {
			t.Fatalf("refusal detail missing tip-rebase continuation %q:\n%s", wantContinue, detail)
		}
		if !strings.Contains(detail, "failing checks: lint, unit") {
			t.Fatalf("refusal detail missing check output evidence:\n%s", detail)
		}
		session, _ := refusal["worker_session"].(map[string]any)
		if session == nil || session["base_sha"] != tip {
			t.Fatalf("worker_session.base_sha = %v, want %s", session, tip)
		}
	})

	t.Run("rebase_conflict_stays_on_base", func(t *testing.T) {
		// Rebase replays the first commit, which conflicts with the trunk edit.
		// The second restores the first line and changes only the last one.
		const conflictAdapter = `set -e
` + counting + committingAdapterBody + `printf 'base\nunchanged\n%s\n' "$TILLR_RUN_ID" > candidate.txt
git commit -qam "limit the worker edit to the last line"
printf 'RESULT: done\n'
`
		f := newLoopFixture(t, stub(t, "adapter", conflictAdapter)).withSeats()
		fixtureAt(t, f.store, itemRecord("item_041", "in-queue"))
		if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(f.root, "tools", "gate", "checks", "unit.json"), `{"id":"unit","kind":"unit"}`)
		writeFile(t, filepath.Join(f.root, "tools", "gate", "checks", "lint.json"), `{"id":"lint","kind":"lint"}`)
		writeFile(t, filepath.Join(f.root, "candidate.txt"), "base\nunchanged\noriginal\n")
		git(t, f.root, "add", "tools/gate/checks/unit.json", "tools/gate/checks/lint.json", "candidate.txt")
		git(t, f.root, "commit", "-qm", "base with unit, lint, candidate.txt")
		base := git(t, f.root, "rev-parse", "main")

		git(t, f.root, "rm", "-q", "tools/gate/checks/unit.json")
		writeFile(t, filepath.Join(f.root, "candidate.txt"), "trunk edit\nunchanged\noriginal\n")
		git(t, f.root, "add", "candidate.txt")
		git(t, f.root, "commit", "-qm", "remove unit and edit candidate.txt")
		tip := git(t, f.root, "rev-parse", "main")

		git(t, f.root, "update-ref", "refs/heads/main", base)
		// The active gate checks the squash when it notices the trunk move.
		// A squash conflict would send the item to conflict repair before D-GP18.
		headFile := filepath.Join(scratch(t, "mixed-tip"), "head")
		gateWithTrunkMove := `if [ ! -f "` + headFile + `" ]; then
  git rev-parse HEAD > "` + headFile + `"
  git -C "` + f.root + `" update-ref refs/heads/main "` + tip + `"
fi
` + mixedFailingGateBody
		steps := &trunkSteps{
			ProcessSteps: f.steps(t, stub(t, "gate", gateWithTrunkMove), always(t, "land", 0), always(t, "verdict", 0)),
			replays:      map[string]drain.ReplayOutcome{},
		}
		var report strings.Builder
		if _, err := runTrunkLoop(t, f, steps, &report); err != nil {
			t.Fatalf("the loop failed: %v\n%s", err, report.String())
		}
		for _, sha := range []string{base, tip} {
			if itemExists(t, f.store, drain.TrunkFixerID(sha)) {
				t.Fatalf("a fixer was filed for %s", sha)
			}
		}
		refusal := refusalOf(t, f.store, drain.RefusalGate)
		if refusal == nil {
			t.Fatalf("no gate refusal was recorded: %v\n%s", kinds(eventsOf(t, f.store)), report.String())
		}
		detail, _ := refusal["detail"].(string)
		wantCause := "Check `unit` failed on this candidate's tree, but the trunk tip " + tip[:12] + " no longer declares it. This run started from " + base[:12] + ", the last proved commit at the time, and the trunk has removed the check since. This is not a defect in the change."
		if !strings.HasPrefix(detail, wantCause) {
			t.Fatalf("refusal detail does not lead with D-GP18 cause:\ngot:  %q\nwant prefix: %q", detail, wantCause)
		}
		wantStill := "Check `lint` is still declared at the trunk tip and this change's to fix."
		if !strings.Contains(detail, wantStill) {
			t.Fatalf("refusal detail missing still-declared group %q:\n%s", wantStill, detail)
		}
		wantConflict := "The loop could not rebase this lane onto " + tip[:12] + " without a conflict, so the lane stays on " + base[:12] + "."
		if !strings.Contains(detail, wantConflict) {
			t.Fatalf("refusal detail missing rebase conflict note %q:\n%s", wantConflict, detail)
		}
		session, _ := refusal["worker_session"].(map[string]any)
		if session == nil || session["base_sha"] != base {
			t.Fatalf("worker_session.base_sha = %v, want %s (lane should stay on base)", session, base)
		}
		head, err := os.ReadFile(headFile)
		if err != nil {
			t.Fatal(err)
		}
		git(t, f.root, "merge-tree", "--write-tree", "--merge-base="+base, tip, strings.TrimSpace(string(head)))
	})
}

func replayCallsLen(steps *trunkSteps) []string {
	base, _ := steps.calls()
	return base
}

// A gate failure whose failing checks are green on the base is the candidate's: the
// ordinary gate refusal stands, no fixer is filed, and the item stays in the queue. The
// replay is what makes the difference between the two, so a loop that could not replay
// must land here and never on the acquittal above.
func TestAGateFailureGreenOnTheBaseIsTheCandidatesRefusal(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter)).withSeats()
	fixtureAt(t, f.store, itemRecord("item_041", "in-queue"))
	base := git(t, f.root, "rev-parse", "main")
	intersectingGate := strings.ReplaceAll(failingGateBody, `"reads":["src/"]`, `"reads":["candidate.txt"]`)
	steps := &trunkSteps{
		ProcessSteps: f.steps(t, stub(t, "gate", intersectingGate), always(t, "land", 0), always(t, "verdict", 0)),
		replays:      map[string]drain.ReplayOutcome{},
	}
	result, err := runTrunkLoop(t, f, steps, io.Discard)
	if err != nil {
		t.Fatalf("the loop failed: %v", err)
	}
	if result.TrunkAcquitted != 0 {
		t.Fatalf("a green base acquitted the item: %d", result.TrunkAcquitted)
	}
	// The refusal goes back to the item's worker with the evidence, and the identical
	// second refusal waits on its mover (the owner's ruling of 2026-11-17).
	if result.Rejected != 2 || result.Landed != 0 {
		t.Fatalf("the loop rejected %d and landed %d, want 2 and 0", result.Rejected, result.Landed)
	}
	if !strings.Contains(result.Detail, "item_041 ("+drain.ReasonConflictWhale+")") {
		t.Fatalf("the repeated refusal does not wait on its mover: %s", result.Detail)
	}
	if itemExists(t, f.store, drain.TrunkFixerID(base)) {
		t.Fatal("a green base filed a fixer")
	}
	if refusal := refusalOf(t, f.store, drain.RefusalGate); refusal == nil {
		t.Fatalf("no ordinary gate refusal was recorded: %v", kinds(eventsOf(t, f.store)))
	}
	if _, replayCalls := steps.calls(); len(replayCalls) == 0 {
		t.Fatal("the loop did not replay the failing checks at all")
	}
}

// A fixer must repair the check it names, even when that check is red on its base.
// Only unrelated gate failures are eligible for base replay.
func TestAFixerIsNeverAcquittedByItsOwnBase(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter)).withSeats()
	if err := os.MkdirAll(filepath.Join(f.root, "tools", "gate", "checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f.root, "tools", "gate", "checks", "unit.json"), `{"id":"unit","kind":"unit"}`)
	git(t, f.root, "add", "tools/gate/checks/unit.json")
	git(t, f.root, "commit", "-qm", "add unit check")
	base := git(t, f.root, "rev-parse", "main")
	fixer := drain.TrunkFixerID(base)
	fixtureAt(t, f.store, envelope("item.record", "item-"+fixer, map[string]any{
		"item_id": fixer, "title": "fix unit", "state": "in-queue", "seat": "build",
		"blocked_by": []string{}, "allowed_paths": []string{"candidate.txt"},
		"criteria": []map[string]string{{
			"criterion_id": "trunk-green", "text": "the full gate is green (red: unit)", "state": "not-done",
		}},
	}))
	process := f.steps(t, stub(t, "gate", failingGateBody), always(t, "land", 0), always(t, "verdict", 0))
	process.FixerGateProgram = always(t, "fixer-gate", 1)
	steps := &trunkSteps{
		ProcessSteps: process,
		replays:      map[string]drain.ReplayOutcome{base: {Red: []string{"unit"}, Known: true}},
	}
	result, err := runTrunkLoop(t, f, steps, io.Discard)
	if err != nil {
		t.Fatalf("the loop failed: %v", err)
	}
	if result.Rejected == 0 || result.Landed != 0 || result.TrunkAcquitted != 0 {
		t.Fatalf("the fixer's own red check did not refuse it: %+v", result)
	}
	if replayCalls, _ := steps.calls(); len(replayCalls) != 0 {
		t.Fatalf("a fixer's gate failure was replayed on its base: %v", replayCalls)
	}
}

// Under OQ-GP7, an open fixer does not hold the ordinary queue from starting and
// running: every item may start and run while trunk is red (only landing waits on path
// intersection). The fixer itself is also dispatchable.
func TestAnOpenFixerHoldsTheOrdinaryQueue(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter)).withSeats()
	base := git(t, f.root, "rev-parse", "main")
	fixer := drain.TrunkFixerID(base)
	fixtureAt(t, f.store,
		itemRecordSeated(fixer, "blocked", "build"),
		itemRecord("item_041", "in-queue"),
	)
	steps := &trunkSteps{ProcessSteps: f.steps(t, always(t, "gate", 0), always(t, "land", 0), always(t, "verdict", 0))}
	result, err := runTrunkLoop(t, f, steps, io.Discard)
	if err != nil {
		t.Fatalf("the loop failed: %v", err)
	}
	if result.Stop != drain.StopQueueDrained {
		t.Fatalf("the loop stopped %q, want %q", result.Stop, drain.StopQueueDrained)
	}
	if result.Landed != 1 {
		t.Fatalf("item_041 did not run and land while fixer open: landed=%d", result.Landed)
	}
	if len(lines(t, f.count)) == 0 {
		t.Fatalf("the adapter did not run while fixer was open")
	}
}

// A red rolling run files the same fixer a gate acquittal would, and advances no
// watermark: the watermark is the newest trunk commit the rolling tier has proved, and a
// red range proves nothing.
func TestARedRollingRunFilesTheFixerAndHoldsTheQueue(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter)).withSeats()
	base := git(t, f.root, "rev-parse", "main")
	steps := &trunkSteps{
		ProcessSteps: f.steps(t, stub(t, "gate", failingGateBody), always(t, "land", 0), always(t, "verdict", 0)),
		rolling: []drain.RollingOutcome{{
			Known: false, Green: false, FailingChecks: []string{"unit"}, SuspectPaths: []string{"candidate.txt"},
		}},
	}
	steps.rolling[0].Known = true
	result, err := runTrunkLoop(t, f, steps, io.Discard)
	if err != nil {
		t.Fatalf("the loop failed: %v", err)
	}
	if result.RollingRed != 1 || result.RollingGreen != 0 {
		t.Fatalf("rolling green=%d red=%d, want 0 and 1", result.RollingGreen, result.RollingRed)
	}
	fixer := drain.TrunkFixerID(base)
	if !itemExists(t, f.store, fixer) {
		t.Fatalf("a red rolling run filed no fixer %q", fixer)
	}
	if watermark, _ := rollingStateOf(t, f.store); watermark != "" {
		t.Fatalf("a red rolling run advanced the watermark to %q", watermark)
	}
}

// A single red check creates exactly one fixer; a machine-local inability to
// judge creates none, even if a stale span still names a failing check.
func TestRollingFilesExactlyOneFixerOnlyForAJudgedRedCheck(t *testing.T) {
	for _, tc := range []struct {
		name  string
		known bool
		want  int
	}{
		{"red check", true, 1},
		{"could not run here", false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLoopFixture(t, stub(t, "adapter", committingAdapter)).withSeats()
			steps := &trunkSteps{
				ProcessSteps: f.steps(t, stub(t, "gate", failingGateBody), always(t, "land", 0), always(t, "verdict", 0)),
				rolling:      []drain.RollingOutcome{{Known: tc.known, FailingChecks: []string{"unit"}, SuspectPaths: []string{"candidate.txt"}}},
			}
			result, err := runTrunkLoop(t, f, steps, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			s, err := store.OpenRead(context.Background(), f.store)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var count int
			err = s.ReadTx(context.Background(), func(r *store.Reader) error {
				return r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE ?`, drain.TrunkFixerPrefix+"%").Scan(&count)
			})
			if err != nil || count != tc.want || result.RollingRed != tc.want {
				t.Fatalf("fixers=%d rolling red=%d, want %d; error=%v", count, result.RollingRed, tc.want, err)
			}
		})
	}
}

// A green rolling run advances the watermark to the tip it judged and resets the landing
// count. Nothing else moves it.
func TestAGreenRollingRunAdvancesTheWatermark(t *testing.T) {
	f := newLoopFixture(t, stub(t, "adapter", committingAdapter)).withSeats()
	base := git(t, f.root, "rev-parse", "main")
	steps := &trunkSteps{ProcessSteps: f.steps(t, always(t, "gate", 0), always(t, "land", 0), always(t, "verdict", 0))}
	result, err := runTrunkLoop(t, f, steps, io.Discard)
	if err != nil {
		t.Fatalf("the loop failed: %v", err)
	}
	if result.RollingGreen != 1 || result.RollingRed != 0 {
		t.Fatalf("rolling green=%d red=%d, want 1 and 0", result.RollingGreen, result.RollingRed)
	}
	watermark, landings := rollingStateOf(t, f.store)
	if watermark != base {
		t.Fatalf("the watermark is %q, want the judged tip %q", watermark, base)
	}
	if landings != 0 {
		t.Fatalf("the landing count is %d after a green run, want 0", landings)
	}
}
