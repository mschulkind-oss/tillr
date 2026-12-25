---
title: "Per-check fail-fast hints for ordinary gates on a known-red trunk - implementation plan"
status: accepted
stage: BUILT
updated: 2026-12-25
planning-actions: none
depends-on:
  - per-check-targeted-green.md
summary: "Build plan for slice TG-B7 (D-TG8) against 8391ab842b05: s1 routes hints per check in tillr-gate, s2 adds the pure planner and Go adapter in tillr-drain, and s3 collects red-trunk sources, exports the hints, and re-gates in full before a hinted failure can be inherited."
---

# Implementation plan: per-check fail-fast hints for ordinary gates on a known-red trunk

**Status:** 2026-12-25. All three tasks are built, completing `TG-B7`. Tasks s1 and s2 supply per-check gate routing and the pure planner; s3 collects trunk evidence and re-gates hinted failures in full before inheritance. `TG-B1` through `TG-B6` are on `main`.

**Design:** [`per-check-targeted-green.md`](./per-check-targeted-green.md), chiefly [Section 4.3](./per-check-targeted-green.md#43-ordinary-candidate-gates-on-a-known-red-trunk-d-tg8) and [`D-TG8`](./per-check-targeted-green.md#D-TG8)
**Tree surveyed at:** `8391ab842b05312dbe3f1faab90a960640a59a20` (2026-12-25)

**Which source wins.** The design wins on behavior. The tree wins on names and locations that moved since the survey. This plan is advice on how to get there. Stop and report if the tree contradicts a behavior in the design, or if a task cannot meet a criterion inside its listed paths. Adjust and mention it in the report if only a name or line has moved.

**Terms.** A **hint** is one of the four optional environment variables in [Section 4.2](./per-check-targeted-green.md#42-language-agnostic-fail-fast-runner-hint-protocol-d-tg6) that tell a check runner to stop at its first failure or to run named units first. A **recipient** is a check the planner allows to receive hints. A **hinted gate** *(coined here)* is an ordinary candidate gate launched with a non-empty `TILLR_GATE_HINT_CHECKS`. The **hints marker** *(coined here)* is `gate.hints.json` in the run directory: a JSON array of the recipient check IDs of the gate that wrote the current verdict.

## Ground truth at `8391ab842b05`

- `startOrAttachDetachedGate` in [`drain/steps.go`](../../tools/tillr-drain/drain/steps.go) builds the ordinary gate's environment. Its `dropEnv` holds only `TILLR_SQLITE_TRACE` and `PYTHONDONTWRITEBYTECODE`, so a hint in the loop's own environment reaches every ordinary gate today. The first test in task `s3` showed this on 2026-12-25.
- `gateHintEnv` in the same file names two variables. `programWithEnv` and `checkProcessEnv` already strip whatever it lists.
- `checkEnvWithStripped` in [`tillr-gate/run.go`](../../tools/tillr-gate/run.go) copies the gate's environment to every check with no per-check routing. `StrippedOuterEnv` in [`shards/edges.go`](../../tools/tillr-gate/shards/edges.go) lists the two existing hint names and not the two new ones.
- Both runners already understand hints: `matchPriorityTests` in [`shards/env.go`](../../tools/tillr-gate/shards/env.go) and `invocationHasPriority` in [`goaffected/hints.go`](../../tools/tillr-gate/goaffected/hints.go). This plan changes neither.
- `finishDetachedGate` deletes `gate.spec.json` and `gate.done.json` before the loop settles the outcome. Settlement therefore cannot learn from the spec whether the gate was hinted, and a second gate on the same base and head starts fresh instead of attaching to the first.
- `promoteVerdictPassInheritedWith` in [`drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go) is the one function that rewrites a failed verdict to `pass-inherited`. Its callers return its error to `verifyStepOnce` in [`drain/loop.go`](../../tools/tillr-drain/drain/loop.go), which already re-gates once through the sentinel `errGateRebasedRepaired`.

## Map

| Concern | Where | Task |
| --- | --- | --- |
| Per-check routing and stripping | `checkEnvWithStripped` in `tools/tillr-gate/run.go` | `s1` |
| Hint variable names; stripping from nested Go tests | `FailFastEnv`, `PriorityUnitsEnv` in `shards/env.go`; `StrippedOuterEnv` in `shards/edges.go` | `s1` |
| Pure planner and Go test-runner adapter | new `tools/tillr-drain/internal/gatehints/` | `s2` |
| Check declarations with scope, tier and reads | `readCheckDeclarations` in `internal/gatespans/heavy_steps.go` (unexported today) | `s2` |
| Source collection, supersession, export | new `drain/gate_hints.go`, called from `startOrAttachDetachedGate` | `s3` |
| Full re-gate before inheritance | `promoteVerdictPassInheritedWith`, `verifyStep`, `verifyStepOnce`, `tryPreGateFlakeQuarantine` | `s3` |

## Reuse

- Overlap and scope: `heavy.ScopesOverlap`, `heavy.EffectiveCheckReads`, `heavy.ReadCheckWatermarks` ([`tools/tillr/heavy/watermarks.go`](../../tools/tillr/heavy/watermarks.go)).
- Go selectors: `ParseGoTestSelector`, `TargetGoPackage`, `GoSuiteProofIDs`, `FixerRecordedChecks` ([`tools/tillr-drain/fixer/`](../../tools/tillr-drain/fixer/)) and `GoAffectedCheckID` (`internal/gatespans`).
- Disabled tests: `disabledtests.Load` and `List.GoSelectors` ([`tools/tillr/disabledtests/`](../../tools/tillr/disabledtests/)), with the path from `settings.Read(...).DisabledTestsPath()`.
- Reading the latest fixer log and watermarks: copy the shape of `fixerPriorityUnits` in [`drain/fixer_gate.go`](../../tools/tillr-drain/drain/fixer_gate.go).
- Open fixers: the query and `finishedState` test in `openFixerFor` ([`drain/trunk.go`](../../tools/tillr-drain/drain/trunk.go)). Commit ancestry: `resolveCommit` and `containsCommit`.
- Files: `writeJSONAtomic`. Changed paths: `(*ProcessSteps).changedPaths`.

## Traps

- **Units belong to the check that reads them.** Never copy a unit list from one check to another because their `reads` overlap. The two Go runners already want different directory forms.
- **Do not reuse the superseded-fixer helpers as they are.** `fixerSupersededByWatermarks` judges a whole fixer, but the design judges each check. `fixerSupersededByGreenCommit` excludes an equal commit, but the design counts equality as covered. Both read only `TrunkFixerSHA`, but the design reads the latest logged `red_sha` first. Leave their existing callers alone.
- **Check that the watermark file exists before reading it.** `ReadCheckWatermarks` migrates legacy state when the file is absent. A gate launch must not cause that write, so call `os.Stat` first, as `fixerPriorityUnits` does.
- **`TargetGoPackage` is only for directory packages** (`.` or a leading `./`). Applied to an import path it names a package that does not exist.
- **A failed hinted check is incomplete evidence.** Its remaining units were cancelled. See the re-gate rule in task `s3`.
- **Architecture test.** `TestArchitecture` requires a `// tillr-arch` header in each internal package's `doc.go` and an entry in `drainAllowlist` for each new non-test file in `drain/`. Build no subprocess environment from `os.Environ` in `tillr-drain`.
- **Tests that set environment variables cannot call `t.Parallel()`.**

## Tasks

`s1` and `s2` are independent. `s3` needs both: an installed gate without `s1` would pass `TILLR_GATE_FAIL_FAST` to every check.

### Task s1: Route hints to named checks in tillr-gate

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Paths:** `tools/tillr-gate/run.go`, `tools/tillr-gate/hint_routing_test.go`, `tools/tillr-gate/shards/env.go`, `tools/tillr-gate/shards/edges.go`, `tools/tillr-gate/shards/hint_routing_test.go`, `yolo-packs/tillr/`
- **Verify:** `go -C tools/tillr-gate test . -run 'TestCheckEnv' && go -C tools/tillr-gate test ./shards -run 'TestShardsPriorityUnit|TestStrippedOuterEnvCoversGateHints' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** With `TILLR_GATE_HINT_CHECKS` unset, `checkEnvWithStripped` forwards `TILLR_GATE_FAIL_FAST` and `TILLR_GATE_PRIORITY_UNITS` as it does today. Set with no non-empty ID, it strips both from every check.
  - **c2:** With one or more IDs, a named check keeps `TILLR_GATE_FAIL_FAST` and gets only the unit file mapped to its own ID, or none when the map is unset, unreadable, malformed or has no entry. Every other check gets neither variable.
  - **c3:** No check inherits `TILLR_GATE_HINT_CHECKS` or `TILLR_GATE_PRIORITY_UNITS_BY_CHECK`, and `StrippedOuterEnv` lists all four hint names.
  - **c4:** The `shards` runner puts a unit named by module-relative directory, and one named by import path, first in shard 0. `just pack-sync tillr-gate` is included and `pack-sync-check` passes.

**Settled (do not re-open).** The routing table in [Section 4.3](./per-check-targeted-green.md#43-ordinary-candidate-gates-on-a-known-red-trunk-d-tg8), item 4. When the filter names a check and the map is unset, drop the shared `TILLR_GATE_PRIORITY_UNITS`, because a shared file does not say whose IDs it holds.

**Preconditions.** `checkEnvWithStripped` still loops over `os.Environ()` with a `dropped` map, and `shards` still exports `FailFastEnv` and `PriorityUnitsEnv`.

**Tests first.** Add `tools/tillr-gate/hint_routing_test.go`:

```go
package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/shards"
)

func TestCheckEnvRoutesHintsPerCheck(t *testing.T) {
	t.Setenv("GOCACHE", t.TempDir())
	dir := t.TempDir()
	write := func(name string, v any) string {
		t.Helper()
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	unitsA := write("a.json", []string{"pkg/x:TestBroken"})
	unitsB := write("b.json", []string{"tests/x.py::test_broken"})
	shared := write("shared.json", []string{"shared"})
	byCheck := write("by-check.json", map[string]string{"suite-a": unitsA, "suite-b": unitsB})
	malformed := filepath.Join(dir, "malformed.json")
	if err := os.WriteFile(malformed, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}

	const unset = "\x00unset"
	type want struct{ failFast, units string }
	for _, tc := range []struct {
		name            string
		filter, byCheck string
		want            map[string]want
	}{
		{"filter unset passes through", unset, unset, map[string]want{
			"suite-a": {"1", shared}, "suite-d": {"1", shared}}},
		{"empty filter fails closed", "", byCheck, map[string]want{
			"suite-a": {unset, unset}, "suite-d": {unset, unset}}},
		{"separator-only filter fails closed", " , ", byCheck, map[string]want{
			"suite-a": {unset, unset}}},
		{"each recipient gets only its own units", "suite-a, suite-b,suite-c", byCheck, map[string]want{
			"suite-a": {"1", unitsA}, "suite-b": {"1", unitsB}, "suite-c": {"1", unset}, "suite-d": {unset, unset}}},
		{"malformed map keeps fail-fast only", "suite-a", malformed, map[string]want{
			"suite-a": {"1", unset}, "suite-d": {unset, unset}}},
		{"missing map file keeps fail-fast only", "suite-a", filepath.Join(dir, "absent.json"), map[string]want{
			"suite-a": {"1", unset}}},
		{"map unset drops the shared file", "suite-a", unset, map[string]want{
			"suite-a": {"1", unset}, "suite-d": {unset, unset}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("TILLR_GATE_FAIL_FAST", "1")
			t.Setenv("TILLR_GATE_PRIORITY_UNITS", shared)
			for name, value := range map[string]string{
				"TILLR_GATE_HINT_CHECKS":             tc.filter,
				"TILLR_GATE_PRIORITY_UNITS_BY_CHECK": tc.byCheck,
			} {
				t.Setenv(name, "placeholder")
				if value != unset {
					t.Setenv(name, value)
				} else if err := os.Unsetenv(name); err != nil {
					t.Fatal(err)
				}
			}
			for id, w := range tc.want {
				env := shards.EnvSliceToMap(checkEnv(PlanCheck{CheckID: id}))
				got := func(name string) string {
					if v, ok := env[name]; ok {
						return v
					}
					return unset
				}
				if g := (want{got("TILLR_GATE_FAIL_FAST"), got("TILLR_GATE_PRIORITY_UNITS")}); g != w {
					t.Errorf("%s hints = %q, want %q", id, g, w)
				}
				for _, name := range []string{"TILLR_GATE_HINT_CHECKS", "TILLR_GATE_PRIORITY_UNITS_BY_CHECK"} {
					if got(name) != unset {
						t.Errorf("%s inherited %s", id, name)
					}
				}
			}
		})
	}
}
```

Add `tools/tillr-gate/shards/hint_routing_test.go`. `TestShardsPriorityUnitPackageForms` passes before the change; it pins the two forms that `s2` emits for the suite check.

```go
package shards

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

// The suite check's hint names a package by module-relative directory or by import path.
func TestShardsPriorityUnitPackageForms(t *testing.T) {
	mod := writePriorityTestModule(t, map[string]string{
		"internal/cli/cli_test.go": "package cli\nimport \"testing\"\nfunc TestSlow(t *testing.T) {}\nfunc TestBroken(t *testing.T) {}\n",
	})
	durations := map[string]map[string]float64{"example.com/prio/internal/cli": {"TestSlow": 100, "TestBroken": 0.1}}
	for _, unit := range []string{"internal/cli:TestBroken", "example.com/prio/internal/cli:TestBroken"} {
		t.Run(unit, func(t *testing.T) {
			raw, err := json.Marshal([]string{unit})
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "units.json")
			if err := os.WriteFile(path, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv(PriorityUnitsEnv, path)
			var mu sync.Mutex
			var shardZero []string
			if _, err := RunUncached(mod, 2, durations, t.TempDir(), "0", RunOptions{
				runShardFn: func(pkg, cwd, binary string, names []string, index int, scratch, timeout string, gitValues [][2]string, opts RunOptions, progress *ProgressTracker) ([]TestEvent, error) {
					mu.Lock()
					defer mu.Unlock()
					if index == 0 {
						shardZero = slices.Clone(names)
					}
					return []TestEvent{{Action: goTestActionPass, Package: pkg}}, nil
				},
			}); err != nil {
				t.Fatal(err)
			}
			if len(shardZero) == 0 || shardZero[0] != "TestBroken" {
				t.Fatalf("shard 0 = %v, want TestBroken first", shardZero)
			}
		})
	}
}

func TestStrippedOuterEnvCoversGateHints(t *testing.T) {
	for _, name := range []string{FailFastEnv, PriorityUnitsEnv, "TILLR_GATE_HINT_CHECKS", "TILLR_GATE_PRIORITY_UNITS_BY_CHECK"} {
		if !slices.Contains(StrippedOuterEnv, name) {
			t.Errorf("StrippedOuterEnv lacks %s", name)
		}
	}
}
```

Red command: `go -C tools/tillr-gate test . -run 'TestCheckEnvRoutesHintsPerCheck'`. At the surveyed commit every case fails, because each check inherits the shared unit file or a routing variable. `TestStrippedOuterEnvCoversGateHints` also fails, on the two new names.

**Change.**

1. In `shards/env.go`, beside the existing names, add `HintChecksEnv = "TILLR_GATE_HINT_CHECKS"` and `PriorityUnitsByCheckEnv = "TILLR_GATE_PRIORITY_UNITS_BY_CHECK"`. Add both to `StrippedOuterEnv`.
2. In `run.go`, add `hintEnvFor(checkID string) (drop []string, unitsPath string)`. It uses `os.LookupEnv` to tell an unset filter from an empty one, splits on commas, trims, and ignores empty IDs. The map file is a JSON object of check ID to absolute path.
3. In `checkEnvWithStripped`, add the returned names to `dropped` before the environment loop, and set `TILLR_GATE_PRIORITY_UNITS` with `setEnvEntry` when `unitsPath` is not empty.

**Gates.** Run the Verify command, `just format --check`, and `go -C tools/tillr-gate vet . ./shards`.

**Fences.** Do not change either runner's matching, the plan format, check declarations, or fixer Phase 1. Do not name any check ID in non-test code.

**Commit message.** `feat(tillr-gate): route fail-fast hints to named checks only`

**Report.** The red and green output of both test commands, and any name that moved.

### Task s2: Plan ordinary-gate hints in a pure package with a Go adapter

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** none
- **Waits on questions:** none
- **Paths:** `tools/tillr-drain/internal/gatehints/`, `tools/tillr-drain/internal/gatespans/heavy_steps.go`, `tools/tillr-drain/internal/gatespans/heavy_steps_test.go`, `yolo-packs/tillr/`
- **Verify:** `go -C tools/tillr-drain test ./internal/gatehints && go -C tools/tillr-drain test ./internal/gatespans -run 'TestCheckScopeDeclarations' && go -C tools/tillr-drain test . -run 'TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** `PlanOrdinaryCandidateGateHints` gives two overlapping recipients with different ID formats only their own units, gives an overlapping recipient with no entry fail-fast and no units, omits a non-overlapping check, and drops entries for undeclared or unmatched checks.
  - **c2:** A whole-tree source reaches only its own declared check. A fork delivery, empty diff, empty source list, missing declarations or zero recipients gives `Active == false`.
  - **c3:** `GoSelectorSource` emits the module-relative form for the suite check and the repository-relative form for `go-affected` from a directory selector, and the import path for both from an import-path selector. `goaffected.RunSelectedTests` starts the named package first and cancels the rest when it fails.
  - **c4:** `GoSelectorDisabled` matches a directory selector against an import-path entry, treats a disabled parent as covering its subtests, and does not treat a disabled subtest as covering its parent.
  - **c5:** `gatespans.CheckScopeDeclarations` returns the ID, scope, tier and reads of every declaration, both `change` and `tree`. `TestArchitecture` and `pack-sync-check` pass.

**Settled (do not re-open).** Items 1 and 3 of [Section 4.3](./per-check-targeted-green.md#43-ordinary-candidate-gates-on-a-known-red-trunk-d-tg8). The planner treats check IDs and unit IDs as opaque strings. Go syntax appears only in the adapter file.

**Preconditions.** `tools/tillr-drain/go.mod` still requires `tillr-gate`, and `GoSuiteProofIDs(id)[0]` is still `go-test-<module name>`.

**Contracts.** The names below are fixed because `s3` calls them.

```go
type CheckDecl struct {
	ID, Scope, Tier string
	Reads           []string
}

type RedTrunkHintSource struct {
	SourceCheckID        string
	ScopePaths           []string
	PriorityUnitsByCheck map[string][]string
}

type CheckHint struct {
	FailFast      bool
	PriorityUnits []string
}

type OrdinaryCandidateGateHints struct {
	Active     bool
	CheckHints map[string]CheckHint
}

func PlanOrdinaryCandidateGateHints(changedPaths []string, sources []RedTrunkHintSource, checkDecls []CheckDecl, isForkDelivery bool) OrdinaryCandidateGateHints
func GoSelectorSource(checkID string) (RedTrunkHintSource, bool)
func GoSelectorDisabled(checkID, modulePath string, disabled disabledtests.List) bool
```

In `gatespans`: `func CheckScopeDeclarations(dir string) ([]CheckScopeDeclaration, error)`, where `CheckScopeDeclaration` has `ID, Scope, Tier string` and `Reads []string`.

**Tests first.** Add `tools/tillr-drain/internal/gatehints/gatehints_test.go`:

```go
package gatehints

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr-gate/goaffected"
	"github.com/mschulkind-oss/tillr/disabledtests"
)

func TestPlanOrdinaryCandidateGateHints(t *testing.T) {
	change := func(id string, reads ...string) CheckDecl {
		return CheckDecl{ID: id, Scope: "change", Tier: "heavy", Reads: reads}
	}
	tree := func(id string, reads ...string) CheckDecl {
		return CheckDecl{ID: id, Scope: "tree", Tier: "heavy", Reads: reads}
	}
	decls := []CheckDecl{
		tree("suite-a", "pkg/"), change("suite-b", "pkg/", "tests/"),
		change("suite-c", "pkg/x/"), change("suite-d", "docs/"), tree("suite-e", "pkg/"),
	}
	units := map[string][]string{
		"suite-a": {"pkg/x:TestBroken"}, "suite-b": {"tests/x.py::test_broken"},
		"suite-d": {"unmatched"}, "undeclared": {"dropped"},
	}
	narrow := RedTrunkHintSource{SourceCheckID: "suite-a", ScopePaths: []string{"pkg/"}, PriorityUnitsByCheck: units}
	for _, tc := range []struct {
		name    string
		changed []string
		sources []RedTrunkHintSource
		decls   []CheckDecl
		fork    bool
		want    map[string]CheckHint
	}{
		{"each recipient gets only its own format", []string{"pkg/x/a.go"}, []RedTrunkHintSource{narrow}, decls, false, map[string]CheckHint{
			"suite-a": {FailFast: true, PriorityUnits: []string{"pkg/x:TestBroken"}},
			"suite-b": {FailFast: true, PriorityUnits: []string{"tests/x.py::test_broken"}},
			"suite-c": {FailFast: true},
		}},
		{"units union, trim, dedupe and sort", []string{"pkg/y/a.go"}, []RedTrunkHintSource{narrow,
			{SourceCheckID: "suite-a", ScopePaths: []string{"pkg/y/"}, PriorityUnitsByCheck: map[string][]string{"suite-a": {" z ", "", "pkg/x:TestBroken"}}},
		}, decls[:1], false, map[string]CheckHint{"suite-a": {FailFast: true, PriorityUnits: []string{"pkg/x:TestBroken", "z"}}}},
		{"whole-tree source reaches only itself", []string{"pkg/x/a.go"},
			[]RedTrunkHintSource{{SourceCheckID: "suite-e", ScopePaths: []string{"."}, PriorityUnitsByCheck: units}}, decls, false,
			map[string]CheckHint{"suite-e": {FailFast: true}}},
		{"undeclared source with no recipient is dropped", []string{"pkg/x/a.go"},
			[]RedTrunkHintSource{{SourceCheckID: "undeclared", ScopePaths: []string{"pkg/"}, PriorityUnitsByCheck: units}}, decls[4:], false, nil},
		{"disjoint change", []string{"docs/a.md"}, []RedTrunkHintSource{narrow}, decls, false, nil},
		{"empty diff", nil, []RedTrunkHintSource{narrow, {SourceCheckID: "suite-e"}}, decls, false, nil},
		{"green trunk", []string{"pkg/x/a.go"}, nil, decls, false, nil},
		{"no declarations", []string{"pkg/x/a.go"}, []RedTrunkHintSource{narrow}, nil, false, nil},
		{"fork delivery", []string{"pkg/x/a.go"}, []RedTrunkHintSource{narrow}, decls, true, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := PlanOrdinaryCandidateGateHints(tc.changed, tc.sources, tc.decls, tc.fork)
			if got.Active != (len(tc.want) > 0) || len(got.CheckHints) != len(tc.want) {
				t.Fatalf("plan = %+v, want %+v", got, tc.want)
			}
			for id, want := range tc.want {
				hint := got.CheckHints[id]
				if hint.FailFast != want.FailFast || strings.Join(hint.PriorityUnits, "|") != strings.Join(want.PriorityUnits, "|") {
					t.Errorf("%s = %+v, want %+v", id, hint, want)
				}
			}
		})
	}
}

func TestGoSelectorSource(t *testing.T) {
	const importPath = "github.com/mschulkind-oss/tillr/internal/cli"
	for _, tc := range []struct{ selector, suite, affected string }{
		{"go-test:tools/tillr:./internal/cli:TestBroken", "internal/cli:TestBroken", "tools/tillr/internal/cli:TestBroken"},
		{"go-test:tools/tillr:.:TestBroken", ".:TestBroken", "tools/tillr:TestBroken"},
		{"go-test:tools/tillr:" + importPath + ":TestBroken/sub", importPath + ":TestBroken/sub", importPath + ":TestBroken/sub"},
	} {
		got, ok := GoSelectorSource(tc.selector)
		want := RedTrunkHintSource{
			SourceCheckID: "go-test-tillr",
			ScopePaths:    []string{"tools/tillr/"},
			PriorityUnitsByCheck: map[string][]string{
				"go-test-tillr": {tc.suite}, "go-affected": {tc.affected},
			},
		}
		if !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("GoSelectorSource(%q) = %+v, %v; want %+v", tc.selector, got, ok, want)
		}
	}
	for _, id := range []string{"tillr-docs", "go-test-tillr", "go-test:tools/tillr"} {
		if got, ok := GoSelectorSource(id); ok {
			t.Errorf("GoSelectorSource(%q) = %+v, want not recognized", id, got)
		}
	}
}

// The go-affected runner must recognize the IDs the adapter emits for it.
func TestGoAffectedRunsAdapterUnitFirst(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	const importPath = "github.com/mschulkind-oss/tillr/internal/cli"
	for _, pkg := range []string{"./internal/cli", importPath} {
		t.Run(pkg, func(t *testing.T) {
			source, ok := GoSelectorSource("go-test:tools/tillr:" + pkg + ":TestBroken")
			if !ok {
				t.Fatal("selector not recognized")
			}
			raw, err := json.Marshal(source.PriorityUnitsByCheck["go-affected"])
			if err != nil {
				t.Fatal(err)
			}
			unitsPath := filepath.Join(t.TempDir(), "units.json")
			if err := os.WriteFile(unitsPath, raw, 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("YOLO_DURABLE_DIR", t.TempDir())
			t.Setenv(goaffected.FailFastEnv, "1")
			t.Setenv(goaffected.PriorityUnitsEnv, unitsPath)
			repo := t.TempDir()
			module := filepath.Join(repo, "tools", "tillr")
			sel := &goaffected.Selection{}
			for _, dir := range []string{"aaa", "bbb", "internal/cli"} {
				if err := os.MkdirAll(filepath.Join(module, dir), 0o755); err != nil {
					t.Fatal(err)
				}
				sel.Selected = append(sel.Selected, goaffected.SelectedPackage{
					Module: "tools/tillr", ImportPath: "github.com/mschulkind-oss/tillr/" + dir, DirRel: "tools/tillr/" + dir,
				})
			}
			if err := os.WriteFile(filepath.Join(module, "go.mod"), []byte("module github.com/mschulkind-oss/tillr\n\ngo 1.23\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var started []string
			rc, _, _, err := goaffected.RunSelectedTests(repo, sel, goaffected.RunOptions{
				DisableProgress: true,
				RunCommand: func(cmd []string, _ string, _ []string, _ func(string)) (int, string, error) {
					mu.Lock()
					defer mu.Unlock()
					started = append(started, cmd[len(cmd)-1])
					return 1, "{\"Action\":\"fail\",\"Package\":\"" + importPath + "\"}\n", nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if rc == 0 || len(started) != 1 || started[0] != importPath {
				t.Fatalf("rc=%d started=%v, want only %s", rc, started, importPath)
			}
		})
	}
}

func TestGoSelectorDisabled(t *testing.T) {
	const module = "github.com/mschulkind-oss/tillr"
	list := disabledtests.List{Version: disabledtests.Version, Disabled: []disabledtests.Entry{
		{Selector: "go-test:tools/tillr:" + module + "/internal/cli:TestBroken", Source: disabledtests.SourceHand},
		{Selector: "go-test:tools/tillr:" + module + "/internal/cli:TestOther/one", Source: disabledtests.SourceHand},
	}}
	for selector, want := range map[string]bool{
		"go-test:tools/tillr:" + module + "/internal/cli:TestBroken":     true,
		"go-test:tools/tillr:./internal/cli:TestBroken":                  true,
		"go-test:tools/tillr:" + module + "/internal/cli:TestBroken/sub": true,
		"go-test:tools/tillr:" + module + "/internal/cli:TestOther":      false,
		"go-test:tools/tillr:" + module + "/internal/cli:TestOther/one":  true,
		"go-test:tools/tillr:.:TestBroken":                               false,
	} {
		if got := GoSelectorDisabled(selector, module, list); got != want {
			t.Errorf("GoSelectorDisabled(%q) = %v, want %v", selector, got, want)
		}
	}
}
```

Add `TestCheckScopeDeclarations` to the `gatespans` tests:

```go
func TestCheckScopeDeclarations(t *testing.T) {
	dir := t.TempDir()
	checks := filepath.Join(dir, filepath.FromSlash(settings.DefaultChecksDir))
	if err := os.MkdirAll(checks, 0o755); err != nil {
		t.Fatal(err)
	}
	for id, scope := range map[string]string{"suite-a": "tree", "suite-b": "change"} {
		raw := `{"id":"` + id + `","scope":"` + scope + `","tier":"heavy","reads":["pkg/"]}`
		if err := os.WriteFile(filepath.Join(checks, id+".json"), []byte(raw), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := CheckScopeDeclarations(dir)
	want := []CheckScopeDeclaration{
		{ID: "suite-a", Scope: "tree", Tier: "heavy", Reads: []string{"pkg/"}},
		{ID: "suite-b", Scope: "change", Tier: "heavy", Reads: []string{"pkg/"}},
	}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("CheckScopeDeclarations = %+v, %v; want %+v", got, err, want)
	}
}
```

Red command: `go -C tools/tillr-drain test ./internal/gatehints`. It fails to compile until the package exists.

**Change.**

1. Create `doc.go` with `// tillr-arch: layer=3 imports=gatespans`, `planner.go` for the types and the pure planner, and `goadapter.go` for the two Go functions. Only `goadapter.go` imports `fixer`, `gatespans` and `disabledtests`.
2. In the planner, treat empty `ScopePaths`, or any entry equal to `.`, as whole-tree. Get the intersecting paths from `heavy.ScopesOverlap`, and match change-scoped heavy checks against those paths rather than the whole diff. Trim, sort and deduplicate each unit list, and drop empty strings.
3. In `GoSelectorSource`, return `false` when `GoSuiteProofIDs` returns nothing. Set `ScopePaths` to the module directory with one trailing slash.
4. In `GoSelectorDisabled`, expand a directory package with `modulePath` before comparing. When `modulePath` is empty, a directory selector matches nothing.
5. Export `CheckScopeDeclarations` as a thin wrapper over `readCheckDeclarations`.

**Gates.** Run the Verify command, `just format --check`, and `go -C tools/tillr-drain vet ./internal/gatehints ./internal/gatespans`.

**Fences.** No store, Git, file or environment access in `gatehints`. No change to `drain/`. No new field in check declarations.

**Commit message.** `feat(tillr-drain): plan per-check gate hints from red trunk sources`

**Report.** The test output, and the architecture test result.

### Task s3: Hint ordinary gates on a red trunk and re-gate before inheriting

- **Seat:** `build`
- **Workflow:** `planned-build@v1`
- **After:** s1, s2
- **Waits on questions:** none
- **Paths:** `tools/tillr-drain/drain/gate_hints.go`, `tools/tillr-drain/drain/steps.go`, `tools/tillr-drain/drain/trunk.go`, `tools/tillr-drain/drain/flaky_repair.go`, `tools/tillr-drain/drain/loop.go`, `tools/tillr-drain/drain/ordinary_gate_hints_test.go`, `tools/tillr-drain/drain/hinted_gate_inherit_test.go`, `tools/tillr-drain/internal/judgesettle/candidate.go`, `tools/tillr-drain/architecture_test.go`, `docs/design/per-check-targeted-green.md`, `docs/design/per-check-targeted-green-plan.md`, `docs/roadmap.md`, `yolo-packs/tillr/`
- **Verify:** `go -C tools/tillr-drain test ./drain -run 'TestOrdinaryGate|TestHintedFailure|TestDetachedGateRelativeRootAndStore|TestGateStartedNotDuplicatedOnAttach|TestFixerCheckExportsFailFastAndPriorityUnits|TestOQGP7|TestSettleTrunkAlreadyRed|TestPreGateQuarantine' && go -C tools/tillr-drain test . -run 'TestArchitecture$' && go run -C tools/tillr ./cmd/pack-sync-check`
- **Criteria:**
  - **c1:** An ordinary gate whose diff overlaps a red watermark launches with `TILLR_GATE_FAIL_FAST=1`, the sorted recipient IDs, and a map of absolute per-check unit files, and never with a shared `TILLR_GATE_PRIORITY_UNITS`.
  - **c2:** None of the four hint variables is present for a green, unknown or non-overlapping trunk check, a fork delivery, trunk repair work, a full re-gate, or a hint inherited from the loop's environment.
  - **c3:** An open fixer's Go selector hints both `go-affected` and its module suite check. It is dropped when disabled, or when the global green ref or that exact check's green watermark covers the logged red commit. An older green, or a green on another check, does not drop it.
  - **c4:** A verdict in which a hinted check failed is never rewritten to `pass-inherited`. The candidate is gated once more on the same base and head without hints, and that full result may be inherited. A failure outside the hinted checks is inherited as today.
  - **c5:** An unreadable hint source or a failed hint write never fails or refuses a gate. Re-attaching to a running gate rewrites no hint file.
  - **c6:** The design, this plan and the roadmap record `TG-B7` as built, and `TestArchitecture` and `pack-sync-check` pass.

**Settled (do not re-open).** Items 2, 4 and 5 of [Section 4.3](./per-check-targeted-green.md#43-ordinary-candidate-gates-on-a-known-red-trunk-d-tg8), including its rule that a hinted failure is not inherited. "Trunk repair work" means a trunk fixer, a `heavy-repair` item, a revert, a disable item, or an item that `isTrunkRepairItem` accepts.

**Preconditions.** `s1` and `s2` are on `main`. `promoteVerdictPassInheritedWith` is still the only writer of `pass-inherited` to the verdict file: `rg -n 'GatePassedInherited' tools/tillr-drain/drain/trunk.go`.

**Tests first.** Add `tools/tillr-drain/drain/ordinary_gate_hints_test.go`:

```go
package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

// hintedGateEnv starts candidate's detached gate and answers the hint variables in its spec.
func hintedGateEnv(t *testing.T, steps *ProcessSteps, candidate Candidate) map[string]string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	handle, err := steps.startOrAttachDetachedGate(ctx, candidate)
	if err != nil {
		t.Fatal(err)
	}
	defer steps.stopDetachedGate(handle)
	raw, err := os.ReadFile(filepath.Join(handle.dir, gateSpecFile))
	if err != nil {
		t.Fatal(err)
	}
	var spec detachedGateSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		t.Fatal(err)
	}
	hints := map[string]string{}
	for _, entry := range spec.Env {
		name, value, _ := strings.Cut(entry, "=")
		if name == "TILLR_GATE_FAIL_FAST" || strings.HasPrefix(name, "TILLR_GATE_PRIORITY_UNITS") || name == "TILLR_GATE_HINT_CHECKS" {
			hints[name] = value
		}
	}
	return hints
}

func TestOrdinaryGateExportsKnownRedHints(t *testing.T) {
	f, l := passFixture(t, "item-a")
	checks := filepath.Join(f.root, "tools/gate/checks")
	if err := os.MkdirAll(checks, 0o755); err != nil {
		t.Fatal(err)
	}
	for id, scope := range map[string]string{"suite-a": "tree", "suite-b": "change"} {
		writeForkFile(t, filepath.Join(checks, id+".json"), `{"id":"`+id+`","scope":"`+scope+`","tier":"heavy","reads":["pkg/"]}`)
	}
	runGit(t, f.root, "add", "tools")
	runGit(t, f.root, "commit", "-qm", "declare checks")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	lane := l.lanePath("lane-1")
	commit := func(path string) string {
		t.Helper()
		runGit(t, lane, "reset", "-q", "--hard", base)
		if err := os.MkdirAll(filepath.Dir(filepath.Join(lane, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(lane, path), "changed\n")
		runGit(t, lane, "add", path)
		runGit(t, lane, "commit", "-qm", "change "+path)
		return runGit(t, lane, "rev-parse", "HEAD")
	}
	watermark := func(status string) {
		t.Helper()
		dir := filepath.Join(f.root, ".git", "tillr-gate")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := writeJSONAtomic(filepath.Join(dir, heavy.CheckWatermarksFile), heavy.CheckWatermarks{
			Version: heavy.CheckWatermarksVersion,
			Checks: map[string]heavy.CheckWatermark{"suite-a": {
				CheckID: "suite-a", Status: status, Reads: []string{"pkg/"}, FailingUnits: []string{"pkg/x:TestBroken"},
			}},
		}); err != nil {
			t.Fatal(err)
		}
	}
	steps := &ProcessSteps{
		Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, GateProgram: executable(t, "exit 0"), Now: l.cfg.Now,
		// A hint inherited from the loop's own environment must never reach an ordinary gate.
		BaseEnv: []string{
			"PATH=" + os.Getenv("PATH"), "TILLR_GATE_FAIL_FAST=1", "TILLR_GATE_PRIORITY_UNITS=/stale",
			"TILLR_GATE_HINT_CHECKS=stale", "TILLR_GATE_PRIORITY_UNITS_BY_CHECK=/stale",
		},
	}
	candidate := func(run, path string) Candidate {
		return Candidate{ItemID: "item-a", RunID: run, LaneID: "lane-1", Worktree: lane, BaseSHA: base, HeadSHA: commit(path)}
	}

	watermark("red")
	hints := hintedGateEnv(t, steps, candidate("run-red", "pkg/x.go"))
	if hints["TILLR_GATE_FAIL_FAST"] != "1" || hints["TILLR_GATE_HINT_CHECKS"] != "suite-a,suite-b" {
		t.Fatalf("red overlapping trunk hints = %v", hints)
	}
	if shared, ok := hints["TILLR_GATE_PRIORITY_UNITS"]; ok {
		t.Fatalf("shared priority units exported: %q", shared)
	}
	var byCheck map[string]string
	raw, err := os.ReadFile(hints["TILLR_GATE_PRIORITY_UNITS_BY_CHECK"])
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &byCheck); err != nil {
		t.Fatal(err)
	}
	if len(byCheck) != 1 || !filepath.IsAbs(byCheck["suite-a"]) {
		t.Fatalf("units by check = %v, want only suite-a at an absolute path", byCheck)
	}
	var units []string
	if raw, err = os.ReadFile(byCheck["suite-a"]); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &units); err != nil || !slices.Equal(units, []string{"pkg/x:TestBroken"}) {
		t.Fatalf("suite-a units = %v, %v", units, err)
	}

	fork := candidate("run-fork", "pkg/x.go")
	fork.BaseRef = "refs/heads/patch/example"
	repair := candidate("run-repair", "pkg/x.go")
	repair.ItemID = "heavy-repair-suite-a"
	unhinted := candidate("run-unhinted", "pkg/x.go")
	unhinted.SkipGateHints = true
	for name, c := range map[string]Candidate{
		"disjoint change": candidate("run-disjoint", "docs/a.md"),
		"fork delivery":   fork,
		"trunk repair":    repair,
		"full re-gate":    unhinted,
	} {
		if hints := hintedGateEnv(t, steps, c); len(hints) != 0 {
			t.Errorf("%s: hints = %v, want none", name, hints)
		}
	}
	for _, status := range []string{"green", "unknown"} {
		watermark(status)
		if hints := hintedGateEnv(t, steps, candidate("run-"+status, "pkg/x.go")); len(hints) != 0 {
			t.Errorf("%s watermark: hints = %v, want none", status, hints)
		}
	}
}

func TestOrdinaryGateUsesOpenFixerSelectors(t *testing.T) {
	const selector = "go-test:tools/tillr:github.com/mschulkind-oss/tillr/internal/cli:TestBroken"
	const unit = "github.com/mschulkind-oss/tillr/internal/cli:TestBroken"
	f, l := passFixture(t, "item-a")
	before := runGit(t, f.root, "rev-parse", TrunkRef)
	checks := filepath.Join(f.root, "tools/gate/checks")
	if err := os.MkdirAll(checks, 0o755); err != nil {
		t.Fatal(err)
	}
	for id, scope := range map[string]string{"go-test-tillr": "tree", "go-affected": "change"} {
		writeForkFile(t, filepath.Join(checks, id+".json"), `{"id":"`+id+`","scope":"`+scope+`","tier":"heavy","reads":["tools/"]}`)
	}
	runGit(t, f.root, "add", "tools")
	runGit(t, f.root, "commit", "-qm", "declare checks")
	red := runGit(t, f.root, "rev-parse", TrunkRef)
	fixerID := TrunkFixerPrefix + red[:12]
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,state,title,updated_at) VALUES(?,?,'fix trunk',1)`, fixerID, StateInQueue); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state) VALUES(?,'trunk-green',?,'not-done')`,
			fixerID, "trunk is green (red: "+selector+")"); err != nil {
			return err
		}
		return appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{"fixer_item": fixerID, "red_sha": red}, l.cfg.Now())
	})

	lane := l.lanePath("lane-1")
	runGit(t, lane, "reset", "-q", "--hard", red)
	if err := os.MkdirAll(filepath.Join(lane, "tools/tillr"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "tools/tillr/a.go"), "package tillr\n")
	runGit(t, lane, "add", "tools/tillr/a.go")
	runGit(t, lane, "commit", "-qm", "change tillr")
	head := runGit(t, lane, "rev-parse", "HEAD")
	steps := &ProcessSteps{Root: f.root, Store: f.storePath, LaneRoot: f.laneRoot, GateProgram: executable(t, "exit 0"), Now: l.cfg.Now}
	disabled := filepath.Join(lane, "tillr-disabled-tests.json")

	for i, tc := range []struct {
		name     string
		green    map[string]string // check ID -> green commit
		globally bool
		disable  bool
		hinted   bool
	}{
		{name: "open fixer", hinted: true},
		{name: "older green on the same check", green: map[string]string{selector: before}, hinted: true},
		{name: "green on another check", green: map[string]string{"go-test-tillr": red}, hinted: true},
		{name: "same check proved green at the red commit", green: map[string]string{selector: red}},
		{name: "only selector is disabled", disable: true},
		{name: "global green at the red commit", globally: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := filepath.Join(f.root, ".git", "tillr-gate")
			if err := os.MkdirAll(dir, 0o755); err != nil {
				t.Fatal(err)
			}
			wm := heavy.CheckWatermarks{Version: heavy.CheckWatermarksVersion, Checks: map[string]heavy.CheckWatermark{}}
			for id, commit := range tc.green {
				wm.Checks[id] = heavy.CheckWatermark{CheckID: id, Status: "green", GreenCommit: commit}
			}
			if err := writeJSONAtomic(filepath.Join(dir, heavy.CheckWatermarksFile), wm); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(disabled); err != nil {
				t.Fatal(err)
			}
			if tc.disable {
				writeForkFile(t, disabled, `{"version":1,"disabled":[{"selector":"`+selector+`","source":"hand"}]}`)
			}
			if tc.globally {
				runGit(t, f.root, "update-ref", GreenRef, red)
			}
			hints := hintedGateEnv(t, steps, Candidate{
				ItemID: "item-a", RunID: "run-" + string(rune('a'+i)), LaneID: "lane-1", Worktree: lane, BaseSHA: red, HeadSHA: head,
			})
			if !tc.hinted {
				if len(hints) != 0 {
					t.Fatalf("hints = %v, want none", hints)
				}
				return
			}
			if hints["TILLR_GATE_HINT_CHECKS"] != "go-affected,go-test-tillr" {
				t.Fatalf("hints = %v, want both Go checks", hints)
			}
			raw, err := os.ReadFile(hints["TILLR_GATE_PRIORITY_UNITS_BY_CHECK"])
			if err != nil {
				t.Fatal(err)
			}
			var byCheck map[string]string
			if err := json.Unmarshal(raw, &byCheck); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"go-affected", "go-test-tillr"} {
				units, err := os.ReadFile(byCheck[id])
				if err != nil || !strings.Contains(string(units), unit) {
					t.Fatalf("%s units = %q, %v", id, units, err)
				}
			}
		})
	}
}
```

Add `tools/tillr-drain/drain/hinted_gate_inherit_test.go`:

```go
package drain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestHintedFailureIsNotPromotedToPassInherited(t *testing.T) {
	f, l := passFixture(t, "item-a")
	c := Candidate{ItemID: "item-a", RunID: "run-a", Worktree: f.root, HeadSHA: "1234abcd"}
	verdictPath := filepath.Join(RunDir(f.root, c.RunID), GateVerdictRecord)
	for _, tc := range []struct {
		name    string
		hinted  []string
		refused bool
	}{
		{"hinted check failed", []string{"suite-a"}, true},
		{"hinted check passed in full", []string{"suite-b"}, false},
		{"gate ran without hints", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeVerdictRecord(t, verdictPath, map[string]any{"result": "fail", "checks": []map[string]any{
				{"check_id": "suite-a", "result": "fail"}, {"check_id": "suite-b", "result": "pass"},
			}})
			marker := filepath.Join(RunDir(f.root, c.RunID), gateHintsFile)
			if err := os.RemoveAll(marker); err != nil {
				t.Fatal(err)
			}
			if tc.hinted != nil {
				if err := writeJSONAtomic(marker, tc.hinted); err != nil {
					t.Fatal(err)
				}
			}
			err := l.promoteVerdictPassInherited(context.Background(), c, "deadbeef9999", []string{"suite-a"})
			if errors.Is(err, errHintedGateNeedsFullRun) != tc.refused || (err != nil) != tc.refused {
				t.Fatalf("promote error = %v, want refused=%v", err, tc.refused)
			}
			payload, ok := readRecordPayload(verdictPath)
			if !ok {
				t.Fatal("verdict record missing")
			}
			var verdict struct {
				Result string `json:"result"`
			}
			if err := json.Unmarshal(payload, &verdict); err != nil {
				t.Fatal(err)
			}
			want := GatePassedInherited
			if tc.refused {
				want = "fail"
			}
			if verdict.Result != want {
				t.Fatalf("verdict = %q, want %q", verdict.Result, want)
			}
		})
	}
}

func TestHintedFailureIsRegatedInFullBeforeInheriting(t *testing.T) {
	ctx := context.Background()
	f, l := oqgp7Fixture(t, "item-a")
	if err := os.MkdirAll(filepath.Join(f.root, "tools/gate/checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(f.root, "tools/gate/checks/suite-a.json"), `{"id":"suite-a","scope":"tree","tier":"fast","reads":["packs/"]}`)
	runGit(t, f.root, "add", "tools")
	runGit(t, f.root, "commit", "-qm", "declare suite-a")
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	lane := l.lanePath("lane-1")
	runGit(t, lane, "reset", "-q", "--hard", base)
	if err := os.MkdirAll(filepath.Join(lane, "docs"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, filepath.Join(lane, "docs/a.md"), "# A\n")
	runGit(t, lane, "add", "docs")
	runGit(t, lane, "commit", "-qm", "add a doc")
	head := runGit(t, lane, "rev-parse", "HEAD")
	for name, body := range map[string]string{FenceFile: "docs/\n", ItemFenceFile: "docs/\n", BaseSHAFile: base + "\n"} {
		if err := os.WriteFile(filepath.Join(l.laneDirPath("lane-1"), name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	cand := Candidate{ItemID: "item-a", RunID: "run-a-1", LaneID: "lane-1", Worktree: lane, BaseSHA: base, HeadSHA: head}
	runDir := RunDir(f.root, cand.RunID)
	var skipped []bool
	steps := &oqgp7ReplaySteps{
		recordingSteps: &recordingSteps{},
		storePath:      f.storePath,
		replays:        map[string]ReplayOutcome{base: {Rev: base, Red: []string{"suite-a"}, Known: true}},
		// The first gate is hinted and stops at its first failure; the second runs in full.
		gateFn: func(c Candidate) (GateOutcome, error) {
			skipped = append(skipped, c.SkipGateHints)
			writeVerdictRecord(t, filepath.Join(runDir, GateVerdictRecord), map[string]any{
				"result": "fail", "checks": []map[string]any{{"check_id": "suite-a", "result": "fail"}},
			})
			marker := filepath.Join(runDir, gateHintsFile)
			if c.SkipGateHints {
				if err := os.Remove(marker); err != nil {
					t.Error(err)
				}
			} else if err := writeJSONAtomic(marker, []string{"suite-a"}); err != nil {
				t.Error(err)
			}
			return GateOutcome{
				Outcome: GateFailed, FailingChecks: []string{"suite-a"},
				SuspectPaths: []string{"docs/a.md"}, CheckWatches: map[string][]string{"suite-a": {"packs/"}},
			}, nil
		},
		landFn: func(Candidate) (LandOutcome, error) {
			return LandOutcome{Result: LandLanded, TrunkAfter: head}, nil
		},
	}
	l.cfg.Steps = steps
	seedRunRecordFiles(t, f.root, l.laneDirPath("lane-1"), cand.RunID, "", base)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`UPDATE item_criteria SET state='done' WHERE item_id='item-a'`); err != nil {
			return err
		}
		return appendEffect(tx, dispatchStartedKind, cand.RunID, pendingWork{
			Decision: Decision{ItemID: cand.ItemID, LaneID: cand.LaneID, RunRequest: &run.Request{RunID: cand.RunID, ItemID: cand.ItemID, LaneID: cand.LaneID, Backend: "fixture"}},
			BaseSHA:  base,
		}, l.cfg.Now())
	})
	_, landed, err := l.verify(ctx, &cand, &LoopResult{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(skipped) != 2 || skipped[0] || !skipped[1] {
		t.Fatalf("SkipGateHints per gate = %v, want [false true]", skipped)
	}
	if !landed || steps.landed != 1 {
		t.Fatalf("landed = %v, steps.landed = %d", landed, steps.landed)
	}
}
```

Add three more cases using the same helpers:

- `TestOrdinaryGateHintsUseLoggedRedCommit`: the fixer's ID names one commit and its latest `drain.fixer-logs` event names a later one. A green watermark that covers only the first does not suppress the hint.
- `TestOrdinaryGateHintsIgnoreUnreadableSources`: a corrupt `check-watermarks.json` and a store path that cannot be opened still start the gate, with no hints. A corrupt watermark file beside an open fixer still yields the fixer's hints.
- `TestOrdinaryGateAttachKeepsHintFiles`: start a gate that sleeps, record the unit file's modification time and the spec's environment, change the watermark, and call `startOrAttachDetachedGate` again. Neither has changed.

Red command: `go -C tools/tillr-drain test ./drain -run 'TestOrdinaryGate|TestHintedFailure'`. It fails to compile until `SkipGateHints`, `gateHintsFile` and `errHintedGateNeedsFullRun` exist. With only those names added, the first test fails with the stale inherited values, `TILLR_GATE_HINT_CHECKS:stale` among them.

**Change.**

1. **Environment.** Extend `gateHintEnv` to the four names. Append it to `dropEnv` in `startOrAttachDetachedGate`, so both the hook and command branches strip it.
2. **Collection.** In new `gate_hints.go`, add `(s *ProcessSteps) ordinaryGateHintEnv(ctx context.Context, root, gateDir string, candidate Candidate) []string`. Call it after `gateDir` is created and stale gate files are removed, and append its result to `env`. It returns nil when `SkipGateHints` is set, `root` is empty, the item is trunk repair work, or the changed paths or declarations cannot be read. If the store cannot say whether an item is trunk repair work, treat it as ordinary; the inheritance rule below still protects it.
3. **Sources.** Read declarations and the disabled-test list from the candidate's worktree, because that is the tree the gate runs. Read watermarks and the green ref from `root`, and fixers from the store. For a Go selector, read the module path from the `module` line of `<worktree>/<module>/go.mod`. If the disabled-test list cannot be read, skip Go selector sources. For any other check, follow the unit and `ScopePaths` fallback order in item 1 of the design section.
4. **Supersession.** Add a helper that answers whether a green commit covers a red commit: true when they are equal or the red commit is an ancestor, false when either cannot be resolved. Apply it to the global green ref for the whole fixer, then to each check's own watermark.
5. **Files.** Write `candidate-priority-units-<sanitized-id>.json` for each recipient that has units, then `candidate-priority-units-by-check.json`, in `gateDir`. Sanitize with `sanitizeLogComponent` from `stager_bridge.go`. If two IDs sanitize to the same name, omit the second from the map.
6. **Marker.** Before returning hints, write the sorted recipient IDs to `gateHintsFile = "gate.hints.json"` in `gateDir`. If that write fails, return nil so that the gate runs in full. Add the name to the list of preceding measurements that a fresh gate removes, beside `GateVerdictRecord`, so the marker and the verdict always describe the same gate.
7. **Inheritance rule.** In `promoteVerdictPassInheritedWith`, once the verdict is known to be a failure or an allowed pass and before any row changes, read the marker. Return `errHintedGateNeedsFullRun` when a check it names has a failing row, or when the marker exists and cannot be decoded. Classify rows with `classifyCheckFromContext`, as the function already does.
8. **Quarantine.** `tryPreGateFlakeQuarantine` disables a test before it promotes. Make the same marker check just before `quarantineJudgedFlakes`, so the item re-gates before anything is quarantined. The flake judge may then run twice for one candidate, which is acceptable.
9. **Re-gate.** Add `SkipGateHints bool` with the tag `json:"-"` to `judgesettle.Candidate`. In `verifyStepOnce`, on this error from settlement, call `gate.FinishJudgment()`, clear `RefusalDetail` and `ReplayCheckLogs`, call `clearGatedBinding`, and return the error. In `verifyStep`, set `prepared.SkipGateHints` and loop once. Track it separately from `rebasedRepaired`, because one candidate can need both. If the loop restarts in between, the flag is lost and the candidate takes at most one more hinted gate.
10. **Records.** Mark `TG-B7` built in the design's status, `next`, [Section 1.2](./per-check-targeted-green.md#12-what-exists-in-the-tree-today-3537bed9b836) item 4, slice list and ledger. Set this plan's stage to `BUILT`, and update the roadmap entry.

**Gates.** Run the Verify command, `just format --check`, `go -C tools/tillr-drain vet ./drain`, and `uvx vantage-check` on the changed documents. Run the repository's landing gate once before offering the candidate.

**Fences.** Do not change fixer Phase 1, landing policy, `red_cap`, or which failures are inherited after a full gate. Add no producer for `failing_units` or `observed_reads`. Never read hints from a candidate's own failure logs.

**Commit message.** `feat(tillr-drain): stop ordinary gates early on a known-red trunk`

**Report.** The red and green output, one example of the exported environment from the test, and any promotion path that does not go through `promoteVerdictPassInheritedWith`.

## How the tests were checked

On 2026-12-25 the Go tests given in full above, except `TestCheckScopeDeclarations`, were run in this tree at the surveyed commit:

- **`s1`:** the routing and stripped-name tests fail as described. The two-form `shards` test passes. The tests were not run against an implementation.
- **`s2`:** all pass against a throwaway implementation of the contracts, and `TestArchitecture` passes with the new package.
- **`s3`:** all pass against a throwaway implementation, together with the existing `TestOQGP7`, `TestSettleTrunkAlreadyRed` and `TestDetachedGateRelativeRootAndStore` tests. That includes the second full gate on an unchanged base and head. The quarantine check in step 8 and the three cases described only in words were not tried.

The throwaway code was removed and is not part of this commit.

## Ships with

- Each task's `just pack-sync <module>` output, in the same commit as the code.
- `s3` carries the document updates. No reference page or skill needs a change: outside the design set, `rg -l 'TILLR_GATE_(FAIL_FAST|PRIORITY_UNITS)' docs AGENTS.md yolo-packs/tillr/skills` named none on 2026-12-25.

## Do not

- Do not name `go-affected` or any other check ID outside the Go adapter and tests.
- Do not export `TILLR_GATE_PRIORITY_UNITS` from an ordinary gate.
- Do not split `pack-sync` or test-only work into its own task.

## Blockers

None. Every question the design raised is settled or withdrawn, and all three tasks are built.
