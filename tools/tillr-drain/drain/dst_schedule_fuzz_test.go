package drain

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/dst"
)

const (
	dstScheduleMaxChoices = 16
	dstScheduleMaxFaults  = 2
)

var dstScheduleSeeds = [][]byte{
	{0, 0}, {1, 0}, {2, 0, 1}, {2, 1, 0}, {3, 0, 1},
	{3, 1, 0}, {4, 0, 1}, {4, 1, 0, 1}, {5, 1, 0},
}

type scheduleFixture struct {
	name   string
	fault  bool
	caseFn func() dst.Case
}

func scheduleFixtures(kind byte) []scheduleFixture {
	switch int(kind) % 6 {
	case 0:
		return []scheduleFixture{{name: "receipt-ordinary", caseFn: func() dst.Case { return receiptCase("ordinary") }}}
	case 1:
		return []scheduleFixture{{name: "receipt-resumed", fault: true, caseFn: func() dst.Case { return receiptCase("resume") }}}
	case 2:
		var out []scheduleFixture
		for _, name := range collectionNames {
			name := name
			out = append(out, scheduleFixture{name: "collection-" + name, fault: name != "pending-manual", caseFn: func() dst.Case { return collectionCase(name) }})
		}
		return out
	case 3:
		var out []scheduleFixture
		for _, name := range ownerNames {
			name := name
			out = append(out, scheduleFixture{name: "owner-" + name, fault: !strings.HasPrefix(name, "unblocked"), caseFn: func() dst.Case { return ownerCase(name) }})
		}
		return out
	case 4:
		var out []scheduleFixture
		for _, name := range []string{"scan-before-wake", "wake-before-scan", "fallback", "duplicate-resume", "stale-resume"} {
			name := name
			out = append(out, scheduleFixture{name: "delivery-" + name, fault: name == "fallback" || name == "duplicate-resume" || name == "stale-resume", caseFn: func() dst.Case { return deliveryCase(name) }})
		}
		return out
	case 5:
		return []scheduleFixture{{name: "claim-other-run-successor", fault: true, caseFn: func() dst.Case { return deliveryCase("other-run-successor") }}}
	default:
		panic("unreachable schedule category")
	}
}

func validateCaseVocabulary(c, fixture dst.Case) error {
	if c.Schema != fixture.Schema || c.FixtureVersion != fixture.FixtureVersion || c.Scenario != fixture.Scenario ||
		c.Scope != fixture.Scope || c.MaxSteps != fixture.MaxSteps || c.RecoveryRounds != fixture.RecoveryRounds ||
		!slices.Equal(c.Inputs, fixture.Inputs) || !slices.Equal(c.Actors, fixture.Actors) ||
		!slices.Equal(c.Checks, fixture.Checks) || !slices.Equal(c.Goals, fixture.Goals) {
		return fmt.Errorf("fixture metadata is outside the closed vocabulary")
	}
	for _, fault := range c.Faults {
		if !slices.Contains(fixture.Faults, fault) {
			return fmt.Errorf("unknown fault %q", fault)
		}
	}
	lastRound := 0
	for _, action := range c.Actions {
		legal := slices.ContainsFunc(fixture.Actions, func(candidate dst.Action) bool {
			return candidate.Actor == action.Actor && candidate.Op == action.Op && candidate.Arg == action.Arg
		})
		if !legal {
			return fmt.Errorf("unknown action %s/%s/%s", action.Actor, action.Op, action.Arg)
		}
		if action.Round < lastRound || action.Round > lastRound+1 {
			return fmt.Errorf("non-contiguous action round %d after %d", action.Round, lastRound)
		}
		lastRound = action.Round
	}
	if len(c.Actions) > 0 && len(fixture.Actions) > 0 && c.Actions[len(c.Actions)-1].Op == fixture.Actions[len(fixture.Actions)-1].Op &&
		c.Actions[len(c.Actions)-1].Round != fixture.Actions[len(fixture.Actions)-1].Round {
		return fmt.Errorf("final recovery round changed")
	}
	return nil
}

type scheduleRuntime struct {
	adapter dst.Adapter
	enabled dst.Enabled
	check   dst.Check
	project dst.ProjectFacts
	close   func()
}

func scheduleRuntimeFor(t *testing.T, c dst.Case) scheduleRuntime {
	t.Helper()
	switch c.Scenario {
	case "receipt":
		tools, runner := buildRecoveryLandingTools(t), continuationRunBin(t)
		a := &receiptAdapter{t: t, tools: tools, runner: runner, fixture: c}
		return scheduleRuntime{adapter: a, enabled: receiptEnabled, check: checkReceipt, project: projectReceipt, close: func() {
			if a.l != nil {
				a.l.examinations.Wait()
			}
		}}
	case "collection":
		return scheduleRuntime{adapter: &collectionAdapter{t: t, caseSpec: c}, enabled: collectionEnabled, check: checkCollection, project: projectCollection, close: func() {}}
	case "owner-review-claim":
		return scheduleRuntime{adapter: &ownerAdapter{t: t, caseSpec: c, name: c.Inputs[0]}, enabled: ownerEnabled, check: checkOwner, project: projectOwner, close: func() {}}
	case "delivery", "lease-contender":
		tools, runner := "", ""
		if c.Scenario == "delivery" && (slices.Contains(c.Inputs, "duplicate-resume") || slices.Contains(c.Inputs, "stale-resume")) {
			tools, runner = buildRecoveryLandingTools(t), continuationRunBin(t)
		}
		return scheduleRuntime{adapter: &deliveryAdapter{t: t, caseSpec: c, tools: tools, runner: runner}, enabled: deliveryEnabled, check: checkDelivery, project: projectDelivery, close: func() {}}
	default:
		t.Fatalf("unknown DST scenario %q", c.Scenario)
		return scheduleRuntime{}
	}
}

// resolveDSTSchedule selects a fixture, then executes each legal turn through
// the real adapter. Remaining fuzz bytes choose from that adapter's Enabled
// roster; exhausted input runs the adapter's deterministic baseline path.
func resolveDSTSchedule(t *testing.T, input []byte) (dst.Case, error) {
	t.Helper()
	kind := byte(0)
	fixtureBytes := input
	if len(input) > 0 {
		kind, fixtureBytes = input[0], input[1:]
	}
	fixtures := scheduleFixtures(kind)
	selected := 0
	if len(fixtureBytes) > 0 {
		selected = int(fixtureBytes[0]) % len(fixtures)
		fixtureBytes = fixtureBytes[1:]
	}
	fixture := fixtures[selected]
	base := fixture.caseFn()
	generator, err := dst.NewScheduleGenerator(fixtureBytes, dstScheduleMaxChoices, dstScheduleMaxFaults)
	if err != nil {
		return dst.Case{}, err
	}
	working := base
	working.Actions = nil
	runtime := scheduleRuntimeFor(t, base)
	defer runtime.close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	last, err := runtime.adapter.Start(ctx)
	if err != nil {
		return dst.Case{}, fmt.Errorf("schedule start %s: %w", fixture.name, err)
	}
	for len(working.Actions) < base.MaxSteps {
		enabled := runtime.enabled(last)
		if len(enabled) == 0 {
			break
		}
		action, generated, err := generator.Next(enabled, func(action dst.Action) bool {
			return fixture.fault && len(base.Actions) > 0 && action == base.Actions[0]
		})
		if err != nil {
			return dst.Case{}, err
		}
		if !generated {
			action = enabled[0]
		}
		working.Actions = append(working.Actions, action)
		last, err = runtime.adapter.Step(ctx, action)
		if err != nil {
			return dst.Case{}, fmt.Errorf("schedule step %d %+v: %w", len(working.Actions), action, err)
		}
	}
	if len(working.Actions) == 0 {
		return dst.Case{}, fmt.Errorf("fixture %s has no executable schedule", fixture.name)
	}
	return dst.ResolveCase(working)
}

func scheduleManifest(t *testing.T, c dst.Case, input []byte) dst.Manifest {
	t.Helper()
	var m dst.Manifest
	switch c.Scenario {
	case "receipt":
		m = receiptManifest(t)
	case "collection":
		m = collectionManifest(t)
	case "owner-review-claim":
		m = ownerManifest(t)
	case "delivery", "lease-contender":
		m = deliveryManifest(t)
	default:
		t.Fatalf("unknown DST scenario %q", c.Scenario)
	}
	m.GeneratorVersion = dst.ScheduleGeneratorVersion
	m.Input = hex.EncodeToString(input)
	return m
}

func replayScheduleCase(t *testing.T, c dst.Case, input []byte, expected *dst.Result) dst.Result {
	t.Helper()
	canonical, err := dst.ResolveCase(withCaseLabel(c, ""))
	if err != nil || canonical.ID != c.ID {
		return dst.Result{Case: c, Outcome: "unverified", Code: "case", Reason: fmt.Sprintf("noncanonical resolved case: %v", err)}
	}
	_ = scheduleManifest(t, c, input)
	runtime := scheduleRuntimeFor(t, c)
	defer runtime.close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	r, err := dst.ReplayAgainst(ctx, c, runtime.adapter, runtime.enabled, runtime.check, nil, expected, runtime.project)
	if err != nil {
		r.Outcome, r.Code, r.Reason = "driver", "replay", err.Error()
	} else if expected != nil && r.Outcome == "pass" &&
		(r.Outcome != expected.Outcome || r.Code != expected.Code || r.Reason != expected.Reason || r.Turn != expected.Turn || len(r.Turns) != len(expected.Turns)) {
		// ReplayAgainst compares each turn online; compare the final verdict too.
		return dst.Compare(*expected, r, runtime.project)
	}
	return r
}

func withCaseLabel(c dst.Case, label string) dst.Case {
	c.ID = label
	return c
}

func exploreDST(t *testing.T, input []byte) dst.Result {
	t.Helper()
	c, err := resolveDSTSchedule(t, input)
	if err != nil {
		return dst.Result{Outcome: "unverified", Code: "schedule", Reason: err.Error()}
	}
	return replayScheduleCase(t, c, input, nil)
}

func loadScheduleCase(path string) (dst.Case, error) {
	f, err := os.Open(path)
	if err != nil {
		return dst.Case{}, err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	var c dst.Case
	if err := dec.Decode(&c); err != nil {
		return dst.Case{}, err
	}
	if err := dec.Decode(new(any)); err == nil {
		return dst.Case{}, fmt.Errorf("trailing JSON value")
	}
	resolved, err := dst.ResolveCase(withCaseLabel(c, ""))
	if err != nil {
		return dst.Case{}, err
	}
	if resolved.ID != c.ID {
		return dst.Case{}, fmt.Errorf("case ID %q is not resolved content ID %q", c.ID, resolved.ID)
	}
	return c, nil
}

func persistScheduleFailure(t *testing.T, input []byte, r dst.Result) {
	t.Helper()
	root := os.Getenv("TILLR_DST_OUT")
	if root == "" || r.Outcome == "pass" {
		return
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatalf("create DST failure root: %v", err)
	}
	dir, err := os.MkdirTemp(root, "dst-failure-")
	if err != nil {
		t.Fatalf("create DST failure archive: %v", err)
	}
	write := func(name string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
			t.Fatalf("write DST failure artifact %s: %v", name, err)
		}
	}
	write("input.bin", slices.Clone(input))
	for name, value := range map[string]any{
		"case.json": r.Case,
		"observations.json": struct {
			Setup dst.Observation
			Turns []dst.Turn
		}{r.Setup, r.Turns},
		"verdict.json": r,
	} {
		b, err := json.MarshalIndent(value, "", "  ")
		if err != nil {
			t.Fatalf("encode DST failure artifact %s: %v", name, err)
		}
		write(name, append(b, '\n'))
	}
}

func TestDSTScheduleFailureArtifactsOnly(t *testing.T) {
	root := t.TempDir()
	t.Setenv("TILLR_DST_OUT", root)
	input := []byte{2, 1, 0}
	persistScheduleFailure(t, input, dst.Result{Outcome: "pass"})
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("passing exploration wrote %d artifacts", len(entries))
	}
	persistScheduleFailure(t, input, dst.Result{Outcome: "safety", Code: "control", Reason: "test failure"})
	entries, err = os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("failing exploration wrote %d archives, want 1", len(entries))
	}
	for _, name := range []string{"input.bin", "case.json", "observations.json", "verdict.json"} {
		if _, err := os.Stat(filepath.Join(root, entries[0].Name(), name)); err != nil {
			t.Fatalf("missing failure artifact %s: %v", name, err)
		}
	}
}

func FuzzDSTSchedule(f *testing.F) {
	for _, seed := range dstScheduleSeeds {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		r := exploreDST(t, input)
		if r.Outcome != "pass" {
			persistScheduleFailure(t, input, r)
			t.Fatalf("input=%x %s turn=%d code=%s reason=%s", input, r.Outcome, r.Turn, r.Code, r.Reason)
		}
	})
}

func TestDSTScheduleEmptyInputDefaultsToOrdinaryReceipt(t *testing.T) {
	c, err := resolveDSTSchedule(t, nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Scenario != "receipt" || len(c.Inputs) == 0 || c.Inputs[0] != "ordinary" {
		t.Fatalf("empty input resolved %s %q", c.Scenario, c.Inputs)
	}
}

func TestDSTScheduleSeedCoverage(t *testing.T) {
	want := []string{
		"receipt-ordinary", "receipt-resumed",
		"collection-claim-first", "collection-remove-first",
		"owner-left-undone", "owner-rewrite", "delivery-scan-before-wake",
		"delivery-wake-before-scan", "claim-other-run-successor",
	}
	for i, seed := range dstScheduleSeeds {
		c, err := resolveDSTSchedule(t, seed)
		if err != nil {
			t.Fatal(err)
		}
		name := c.Scenario + "-" + c.Inputs[0]
		if c.Scenario == "receipt" {
			name = map[string]string{"ordinary": "receipt-ordinary", "resume": "receipt-resumed"}[c.Inputs[0]]
		}
		if c.Scenario == "owner-review-claim" {
			name = "owner-" + c.Inputs[0]
		}
		if c.Scenario == "delivery" && c.Inputs[0] == "other-run-successor" {
			name = "claim-" + c.Inputs[0]
		}
		if name != want[i] {
			t.Fatalf("seed %x reached %s, want %s", seed, name, want[i])
		}
	}
}

func TestDSTResolvedScheduleIgnoresChangedGeneratorOrder(t *testing.T) {
	resolved, err := dst.ResolveCase(deliveryCase("wake-before-scan"))
	if err != nil {
		t.Fatal(err)
	}
	one := replayScheduleCase(t, resolved, []byte{4, 0}, nil)
	two := replayScheduleCase(t, resolved, []byte{4, 1, 0}, &one)
	if one.Outcome != "pass" || two.Outcome != "pass" {
		t.Fatalf("resolved replay changed with generator bytes: %s/%s", one.Outcome, two.Outcome)
	}
	if !reflect.DeepEqual(one.Case.Actions, two.Case.Actions) || !reflect.DeepEqual(one.Case.Actions, resolved.Actions) {
		t.Fatal("resolved actions were regenerated from selector input")
	}
}

func TestDSTScheduleExploresEnabledOrder(t *testing.T) {
	for _, tc := range []struct {
		input []byte
		want  []string
	}{
		{input: []byte{4, 0, 0, 0}, want: []string{"commit", "scan", "wake"}},
		{input: []byte{4, 0, 0, 1}, want: []string{"commit", "wake", "scan"}},
	} {
		c, err := resolveDSTSchedule(t, tc.input)
		if err != nil {
			t.Fatal(err)
		}
		got := make([]string, 0, len(c.Actions))
		for _, action := range c.Actions {
			got = append(got, action.Op)
		}
		if !slices.Equal(got, tc.want) {
			t.Fatalf("input %x resolved operations %v, want %v", tc.input, got, tc.want)
		}
		if r := replayScheduleCase(t, c, tc.input, nil); r.Outcome != "pass" {
			t.Fatalf("input %x did not replay: %s/%s: %s", tc.input, r.Outcome, r.Code, r.Reason)
		}
	}
}

func TestDSTScheduleSelectionRejectsNoAlternative(t *testing.T) {
	for _, seed := range [][]byte{{5, 0}, {5, 1}} {
		c, err := resolveDSTSchedule(t, seed)
		if err != nil {
			t.Fatal(err)
		}
		if got := "claim-" + c.Inputs[0]; got != "claim-other-run-successor" {
			t.Fatalf("selection %x resolved %s", seed, got)
		}
	}
}

func requirePassingScheduleReplay(t *testing.T, c dst.Case, expected *dst.Result) {
	t.Helper()
	if expected == nil {
		first := replayScheduleCase(t, c, nil, nil)
		if first.Outcome != "pass" {
			t.Fatalf("first execution: %s at turn %d: %s: %s", first.Outcome, first.Turn, first.Code, first.Reason)
		}
		expected = &first
	}
	if r := replayScheduleCase(t, c, nil, expected); r.Outcome != "pass" {
		t.Fatalf("replay: %s at turn %d: %s: %s", r.Outcome, r.Turn, r.Code, r.Reason)
	}
}

func TestDSTSavedCases(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("testdata", "dst", "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no saved DST schedules")
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			c, err := loadScheduleCase(path)
			if err != nil {
				t.Fatal(err)
			}
			requirePassingScheduleReplay(t, c, nil)
		})
	}
}

func TestDSTReplaySchedule(t *testing.T) {
	path := os.Getenv("TILLR_DST_CASE")
	if path == "" {
		t.Skip("set TILLR_DST_CASE to a resolved schedule case.json; optionally set TILLR_DST_EXPECTED_RESULT to a prior verdict.json")
	}
	c, err := loadScheduleCase(path)
	if err != nil {
		t.Fatal(err)
	}
	var expected *dst.Result
	if resultPath := os.Getenv("TILLR_DST_EXPECTED_RESULT"); resultPath != "" {
		data, err := os.ReadFile(resultPath)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &expected); err != nil {
			t.Fatal(err)
		}
		if expected == nil || !reflect.DeepEqual(expected.Case, c) {
			t.Fatal("expected result does not describe the resolved schedule")
		}
	}
	requirePassingScheduleReplay(t, c, expected)
}

func TestDSTScheduleReplayStopsAtFirstProjectedDivergence(t *testing.T) {
	c, err := dst.ResolveCase(deliveryCase("wake-before-scan"))
	if err != nil {
		t.Fatal(err)
	}
	first := replayScheduleCase(t, c, nil, nil)
	if first.Outcome != "pass" || len(first.Turns) < 3 {
		t.Fatalf("first execution: %s at turn %d: %s: %s", first.Outcome, first.Turn, first.Code, first.Reason)
	}
	// Change only the recorded delivery path. The adapter's durable effects and
	// safety findings are unchanged, but the projected observation must differ.
	const turn = 2
	first.Turns[turn-1].Delivery = "fallback"
	for _, finding := range checkDelivery(c, first.Turns[:turn]) {
		if finding.Outcome != "pass" {
			t.Fatalf("changed observation violates %s: %s", finding.Code, finding.Reason)
		}
	}
	got := replayScheduleCase(t, c, nil, &first)
	if got.Outcome != "unverified" || got.Code != "divergence" || got.Turn != turn || len(got.Turns) != turn || !strings.Contains(got.Reason, "Delivery") {
		t.Fatalf("replay = %s/%s at turn %d with %d recorded turns: %s; want delivery divergence at turn %d", got.Outcome, got.Code, got.Turn, len(got.Turns), got.Reason, turn)
	}
}

func TestDSTReduce(t *testing.T) {
	path := os.Getenv("TILLR_DST_REDUCE_CASE")
	if path == "" {
		t.Skip("set TILLR_DST_REDUCE_CASE to a resolved failing schedule case.json")
	}
	out := os.Getenv("TILLR_DST_REDUCE_OUT")
	if out == "" {
		t.Fatal("TILLR_DST_REDUCE_OUT is required")
	}
	original, err := loadScheduleCase(path)
	if err != nil {
		t.Fatal(err)
	}
	project := projectReceipt
	switch original.Scenario {
	case "collection":
		project = projectCollection
	case "owner-review-claim":
		project = projectOwner
	case "delivery", "lease-contender":
		project = projectDelivery
	}
	reduced, ok := dst.ReduceCase(original, func(c dst.Case) dst.Result {
		return replayScheduleCase(t, c, nil, nil)
	}, project)
	if !ok {
		t.Fatal("failure did not replay as a stable product violation")
	}
	if err := os.MkdirAll(out, 0700); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]dst.Case{"original": original, "reduced": reduced} {
		b, err := json.MarshalIndent(c, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, name+".json"), append(b, '\n'), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if reflect.DeepEqual(original, reduced) {
		t.Log("reduction retained the original case")
	}
}
