package main_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/testbin"
)

func mustAbsGateDir() string {
	abs, err := filepath.Abs(".")
	if err != nil {
		return "."
	}
	return abs
}

var gateBinLazy = testbin.New("tillr-gate", mustAbsGateDir(), ".")

func gateBinary(t testing.TB) string {
	t.Helper()
	return gateBinLazy.Path(t)
}

// Scratch lives under os.TempDir() (per-check /tmp on tmpfs when run under tillr-gate or JudgeHeavy).
func scratchRoot() string {
	return os.TempDir()
}

func scratch(t *testing.T, prefix string) string {
	t.Helper()
	root := scratchRoot()
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("cannot create the scratch root: %v", err)
	}
	dir, err := os.MkdirTemp(root, prefix+"-")
	if err != nil {
		t.Fatalf("cannot create the scratch directory: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestMain(m *testing.M) {
	// A lane worker runs with TILLR_RUN_ID set, which would stop every publish test.
	os.Unsetenv("TILLR_RUN_ID")
	os.Exit(runTests(m))
}

// runTests returns before TestMain exits, so cleanup also runs after setup or test failure.
func runTests(m *testing.M) int {
	defer gateBinLazy.Cleanup()
	return m.Run()
}

// run drives the binary with the state home scrubbed, so a face that derives a store
// path instead of taking --store cannot reach the owner's board.
func run(t *testing.T, args ...string) (int, []byte) {
	t.Helper()
	cmd := exec.Command(gateBinary(t), args...)
	cmd.Env = append(os.Environ(), "BOARD_DB=", "XDG_STATE_HOME="+scratch(t, "state"))
	out, err := cmd.Output()
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), out
	}
	if err != nil {
		t.Fatalf("running %v failed: %v", args, err)
	}
	return 0, out
}

// change is design §5.7's gate.change payload. A case varies changed_paths and leaves
// the rest, so a selection difference is attributable to the paths the case names.
type change struct {
	HeadSHA      string   `json:"head_sha,omitempty"`
	BaseSHA      string   `json:"base_sha"`
	TreeSHA      string   `json:"tree_sha"`
	ChangedPaths []string `json:"changed_paths"`
}

// envelope wraps a payload in design §5.1's envelope. The clock is the caller's, so
// two runs of the same case produce the same bytes.
func envelope(t *testing.T, kind, id string, payload any) string {
	t.Helper()
	raw, err := json.Marshal(map[string]any{
		"record_version": 1,
		"kind":           kind,
		"id":             id,
		"producer":       map[string]string{"system": "tillr", "utility": "gate", "version": "0.1.0"},
		"created_at":     "2026-11-10T00:00:00Z",
		"payload":        payload,
	})
	if err != nil {
		t.Fatalf("building the input record failed: %v", err)
	}
	return string(raw)
}

func write(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(scratch(t, "input"), name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatalf("writing %s failed: %v", name, err)
	}
	return path
}

// planOut is the record the face emits, decoded. The fields live under `payload`:
// design §5.1 says the envelope carries `payload`, and §5.7's list describes a
// payload, not the envelope. The plan's WS4-2 block unmarshalled them at the top
// level; that is the wave-2 defect this brief carries the fix for.
type planOut struct {
	Kind    string `json:"kind"`
	Payload struct {
		PlanID         string `json:"plan_id"`
		BaseSHA        string `json:"base_sha"`
		TreeSHA        string `json:"tree_sha"`
		RegistryDigest string `json:"registry_digest"`
		Checks         []struct {
			CheckID   string            `json:"check_id"`
			Command   []string          `json:"command"`
			TimeoutMS int               `json:"timeout_ms"`
			Reads     []string          `json:"reads"`
			Writes    []string          `json:"writes"`
			DependsOn []string          `json:"depends_on"`
			Kind      string            `json:"kind"`
			Label     string            `json:"label"`
			Env       map[string]string `json:"env"`
			Drop      []string          `json:"drop"`
			Needs     []string          `json:"needs"`
			Tier      string            `json:"tier"`
			Exclusive bool              `json:"exclusive"`
			Forced    string            `json:"forced"`
		} `json:"checks"`
	} `json:"payload"`
}

func decode(t *testing.T, out []byte) planOut {
	t.Helper()
	var got planOut
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("the face did not emit a record: %v\n%s", err, out)
	}
	return got
}

// plan runs the face against one change record, the fixture registry, and a root the
// case built. The root is explicit because the documents declaration's pattern carries
// `must_exist`: a plan computed against a root where the changed paths do not exist
// selects nothing, and a test that let that happen would pass for the wrong reason.
func plan(t *testing.T, registry, root, changePath string) (int, []byte) {
	t.Helper()
	return run(t, "plan", "--registry", registry, "--root", root, "--input", changePath)
}

// tree creates a scratch worktree holding the named paths, so a `must_exist` pattern
// has something to find.
func tree(t *testing.T, paths ...string) string {
	t.Helper()
	root := scratch(t, "root")
	for _, path := range paths {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatalf("creating %s failed: %v", path, err)
		}
		if err := os.WriteFile(full, []byte("x\n"), 0o644); err != nil {
			t.Fatalf("writing %s failed: %v", path, err)
		}
	}
	return root
}

// fixtureRegistry is GATE-1's three-check fixture: a go-tool declaration selected by
// `tools/first/`, the documents declaration selected by a Markdown regex, and the
// forced integrity declaration. A plan over it is small enough to assert whole.
func fixtureRegistry(t *testing.T) string {
	t.Helper()
	path, err := filepath.Abs(filepath.Join("testdata", "registry.json"))
	if err != nil {
		t.Fatalf("resolving the fixture registry failed: %v", err)
	}
	return path
}

// The plan is the whole product of the no-store face, so a change under one module
// must select that module's step and nothing else's. This is the selection claim the
// design's G2 rests on, asserted at the record.
func TestPlanSelectsTheChangedModulesStepAndNotAnothers(t *testing.T) {
	reg := fixtureRegistry(t)
	in := write(t, "change.json", envelope(t, "gate.change", "c-1", change{
		BaseSHA: "c0b4c69197", TreeSHA: "c0b4c69197",
		ChangedPaths: []string{"tools/first/main.go"},
	}))
	code, out := plan(t, reg, tree(t, "tools/first/main.go"), in)
	if code != 0 {
		t.Fatalf("plan exited %d: %s", code, out)
	}
	got := decode(t, out)
	if got.Kind != "gate.plan" {
		t.Fatalf("plan emitted kind %q", got.Kind)
	}
	if got.Payload.RegistryDigest == "" {
		t.Fatal("the plan carries no registry digest")
	}
	var sawFirst, sawDocuments bool
	for _, c := range got.Payload.Checks {
		switch c.CheckID {
		case "go-tool/tools-first-s-whole-suite-passes":
			sawFirst = true
		case "documents":
			sawDocuments = true
		}
	}
	if !sawFirst {
		t.Fatalf("a change under tools/first/ did not select its build step: %+v", got.Payload.Checks)
	}
	if sawDocuments {
		t.Fatal("a Go-only change selected the documents check")
	}
}

// The documents check's argv is computed for this change, not replayed from the
// export: two Markdown paths select exactly those two, and a path added after the
// export is selected too. A planner that replayed the export's instance would run the
// checker over every tracked document whatever the change.
func TestPlanComputesTheDocumentsCommandForItsOwnChange(t *testing.T) {
	reg := fixtureRegistry(t)
	in := write(t, "change.json", envelope(t, "gate.change", "c-1", change{
		BaseSHA: "c0b4c69197", TreeSHA: "c0b4c69197",
		ChangedPaths: []string{"docs/a.md", "docs/b.md", "tools/first/main.go"},
	}))
	code, out := plan(t, reg, tree(t, "docs/a.md", "docs/b.md", "tools/first/main.go"), in)
	if code != 0 {
		t.Fatalf("plan exited %d: %s", code, out)
	}
	for _, c := range decode(t, out).Payload.Checks {
		if c.CheckID != "documents" {
			continue
		}
		want := []string{"uvx", "vantage-check", "docs/a.md", "docs/b.md"}
		if len(c.Command) != len(want) {
			t.Fatalf("the documents command is %v, want %v", c.Command, want)
		}
		for i := range want {
			if c.Command[i] != want[i] {
				t.Fatalf("the documents command is %v, want %v", c.Command, want)
			}
		}
		return
	}
	t.Fatal("a change touching two Markdown files did not select the documents check")
}

// A forced declaration is planned for every change, including one that selects
// nothing: the integrity set is not a function of the diff.
func TestPlanCarriesTheForcedDeclarationForAnEmptyChange(t *testing.T) {
	reg := fixtureRegistry(t)
	in := write(t, "change.json", envelope(t, "gate.change", "c-1", change{
		BaseSHA: "c0b4c69197", TreeSHA: "c0b4c69197", ChangedPaths: []string{},
	}))
	code, out := plan(t, reg, tree(t), in)
	if code != 0 {
		t.Fatalf("plan exited %d: %s", code, out)
	}
	got := decode(t, out)
	if len(got.Payload.Checks) != 1 {
		t.Fatalf("an empty change planned %d checks, want the one forced declaration", len(got.Payload.Checks))
	}
	if got.Payload.Checks[0].Forced != "always" {
		t.Fatalf("the planned check carries forced %q", got.Payload.Checks[0].Forced)
	}
}

// The plan carries the fields a command list cannot: env, drop, needs, tier and
// exclusivity are what let a runner reproduce the gate it replaces, and a plan that
// drops them attests less than the gate while binding a digest.
func TestPlanCarriesTheFieldsACommandListCannot(t *testing.T) {
	reg := fixtureRegistry(t)
	in := write(t, "change.json", envelope(t, "gate.change", "c-1", change{
		BaseSHA: "c0b4c69197", TreeSHA: "c0b4c69197",
		ChangedPaths: []string{"tools/first/main.go"},
	}))
	code, out := plan(t, reg, tree(t, "tools/first/main.go"), in)
	if code != 0 {
		t.Fatalf("plan exited %d: %s", code, out)
	}
	for _, c := range decode(t, out).Payload.Checks {
		if c.CheckID != "go-tool/tools-first-s-whole-suite-passes" {
			continue
		}
		if c.Kind != "go-tool" || c.Tier != "rolling" || c.TimeoutMS != 60000 {
			t.Fatalf("the planned check carries kind %q, tier %q, timeout %d", c.Kind, c.Tier, c.TimeoutMS)
		}
		if len(c.Drop) != 1 || c.Drop[0] != "LAND_BATCH_LIMIT" {
			t.Fatalf("the planned check carries drop %v", c.Drop)
		}
		if c.Label == "" {
			t.Fatal("the planned check carries no label")
		}
		return
	}
	t.Fatal("the change did not select the go-tool declaration")
}

// A malformed change record is a usage error, not a plan with no checks: exit 2, no
// record, nothing written. A caller that cannot tell the two apart plans nothing and
// reads it as a clean gate.
func TestPlanRefusesAMalformedChange(t *testing.T) {
	reg := fixtureRegistry(t)
	in := write(t, "change.json", `{"kind":"gate.change"}`)
	code, out := plan(t, reg, tree(t), in)
	if code != 2 {
		t.Fatalf("plan exited %d, want 2: %s", code, out)
	}
	if len(out) != 0 {
		t.Fatalf("a usage error emitted a record: %s", out)
	}
}

// A registry whose digest does not match its declarations is an incompatible input,
// not a usage error: exit 3. The digest is what a verdict binds, so a registry edited
// without regenerating it would bind a verdict to a registry that never produced the
// plan.
func TestPlanRefusesARegistryWhoseDigestDoesNotMatch(t *testing.T) {
	raw, err := os.ReadFile(fixtureRegistry(t))
	if err != nil {
		t.Fatalf("reading the fixture registry failed: %v", err)
	}
	var file map[string]any
	if err := json.Unmarshal(raw, &file); err != nil {
		t.Fatalf("decoding the fixture registry failed: %v", err)
	}
	file["digest"] = "0000000000000000000000000000000000000000000000000000000000000000"
	edited, err := json.Marshal(file)
	if err != nil {
		t.Fatalf("re-encoding the fixture registry failed: %v", err)
	}
	reg := write(t, "registry.json", string(edited))
	in := write(t, "change.json", envelope(t, "gate.change", "c-1", change{
		BaseSHA: "c0b4c69197", TreeSHA: "c0b4c69197",
		ChangedPaths: []string{"tools/first/main.go"},
	}))
	code, out := plan(t, reg, tree(t, "tools/first/main.go"), in)
	if code != 3 {
		t.Fatalf("plan exited %d, want 3: %s", code, out)
	}
	if len(out) != 0 {
		t.Fatalf("an incompatible registry emitted a record: %s", out)
	}
}

// The plan is a function of the change and the registry and nothing else: two runs
// produce the same bytes, so a plan can be compared and a digest can bind it.
func TestPlanIsReproducible(t *testing.T) {
	reg := fixtureRegistry(t)
	in := write(t, "change.json", envelope(t, "gate.change", "c-1", change{
		BaseSHA: "c0b4c69197", TreeSHA: "c0b4c69197",
		ChangedPaths: []string{"docs/a.md", "tools/first/main.go"},
	}))
	root := tree(t, "docs/a.md", "tools/first/main.go")
	firstCode, first := plan(t, reg, root, in)
	secondCode, second := plan(t, reg, root, in)
	if firstCode != 0 || secondCode != 0 {
		t.Fatalf("plan exited %d then %d", firstCode, secondCode)
	}
	if string(first) != string(second) {
		t.Fatalf("two plans of one change differ:\n%s\n%s", first, second)
	}
}

// TestHelpIsTheFaceSurface pins the layer-1 surface (docs/reference/tillr-distribution.md,
// "Documentation split"): `--help` names the faces and a face's `--help` names that face's flags, both
// on stdout and both exit 0.
func TestHelpIsTheFaceSurface(t *testing.T) {
	code, out := run(t, "--help")
	if code != 0 {
		t.Fatalf("--help exited %d, want 0: %s", code, out)
	}
	for _, face := range []string{"change", "plan", "run", "shadow"} {
		if !strings.Contains(string(out), face) {
			t.Errorf("--help does not name the face %q: %s", face, out)
		}
	}
	code, out = run(t, "plan", "--help")
	if code != 0 {
		t.Fatalf("plan --help exited %d, want 0: %s", code, out)
	}
	if !strings.Contains(string(out), "Usage of plan") {
		t.Errorf("plan --help does not name the face's flags: %s", out)
	}
	if code, out = run(t, "bogus", "--help"); code != 2 {
		t.Errorf("a face that does not exist exited %d, want 2: %s", code, out)
	}
}

func TestModuleSuiteSelectionInLaneGatePlan(t *testing.T) {
	regDir, err := filepath.Abs(filepath.Join("..", "gate", "checks"))
	if err != nil {
		t.Fatal(err)
	}
	repoRoot, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}

	planFor := func(changed ...string) map[string]bool {
		t.Helper()
		in := write(t, "change.json", envelope(t, "gate.change", "c-mod", change{
			HeadSHA: "c0b4c69197", BaseSHA: "c0b4c69197", TreeSHA: "c0b4c69197",
			ChangedPaths: changed,
		}))
		code, out := plan(t, regDir, repoRoot, in)
		if code != 0 {
			t.Fatalf("plan(%v) exited %d: %s", changed, code, out)
		}
		got := map[string]bool{}
		for _, c := range decode(t, out).Payload.Checks {
			got[c.CheckID] = true
		}
		return got
	}

	// Every Go module under tools/tillr* whose cpu_budget_ms <= pre_gate_budget_ms must select
	// its own whole suite and not an unrelated module's; over-budget suites (such as
	// go-test-tillr, go-test-tillr-drain, go-test-tillr-gate, and go-test-tillr-item >
	// pre_gate_budget_ms=120000ms) must be excluded from pre-merge lane gate plans.
	entries, err := os.ReadDir(filepath.Join(repoRoot, "tools"))
	if err != nil {
		t.Fatal(err)
	}
	checkedModules := 0
	overBudgetSuites := map[string]bool{
		"go-test-tillr":       true,
		"go-test-tillr-drain": true,
		"go-test-tillr-gate":  true,
		"go-test-tillr-item":  true,
	}
	excludedOverBudget := map[string]bool{}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "tillr") {
			continue
		}
		modPath := filepath.Join(repoRoot, "tools", entry.Name(), "go.mod")
		if _, err := os.Stat(modPath); err != nil {
			continue
		}
		checkedModules++
		wantID := "go-test-" + entry.Name()
		otherID := "go-test-tillr-cli"
		if wantID == otherID {
			otherID = "go-test-tillr-land"
		}
		got := planFor("tools/" + entry.Name() + "/main.go")
		if overBudgetSuites[wantID] {
			excludedOverBudget[wantID] = true
			if got[wantID] {
				t.Errorf("changing tools/%s/main.go unexpectedly included over-budget %s in lane gate plan", entry.Name(), wantID)
			}
		} else if !got[wantID] {
			t.Errorf("changing tools/%s/main.go did not include %s in lane gate plan", entry.Name(), wantID)
		}
		if got[otherID] {
			t.Errorf("changing tools/%s/main.go unexpectedly included %s in lane gate plan", entry.Name(), otherID)
		}
	}
	if checkedModules == 0 {
		t.Fatal("found no Go modules under tools/tillr*")
	}
	for wantExcluded := range overBudgetSuites {
		if !excludedOverBudget[wantExcluded] {
			t.Fatalf("expected %s to be checked as over-budget", wantExcluded)
		}
	}

	// Changing tools/gate/ includes the gate's self-tests without adding tools/tillr* module suites.
	gatePlan := planFor("tools/gate/format.go")
	if !gatePlan["go-test-gate"] {
		t.Errorf("changing tools/gate/format.go did not include go-test-gate in lane gate plan")
	}
	if gatePlan["go-test-tillr-drain"] || gatePlan["go-test-tillr"] {
		t.Errorf("changing tools/gate/format.go unexpectedly included tillr module suites: %+v", gatePlan)
	}

	// Changes outside tools/tillr* and tools/gate/ keep the short lane gate without adding module suites.
	for _, outside := range []string{"docs/README.md", ".justfile", "config/tillr/backend-policy.json"} {
		got := planFor(outside)
		for id := range got {
			if strings.HasPrefix(id, "go-test-") {
				t.Errorf("changing %s unexpectedly included module suite %s in lane gate plan", outside, id)
			}
		}
	}
}

func TestGatePlanChecksFaceIncludesModuleSuiteAndKeepsShortGate(t *testing.T) {
	root := scratch(t, "lane-gate-checks")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	writeFile := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	git("init", "-q")
	writeFile("tools/tillr-sample/main.go", "package main\n")
	writeFile("tools/gate/check.go", "package main\n")
	writeFile("docs/README.md", "# Base\n")
	writeFile(".justfile", "default:\n\t@true\n")

	decls := []map[string]any{
		{
			"id":        "fast-ok",
			"label":     "fast ok",
			"scope":     "tree",
			"tier":      "fast",
			"budget_ms": 5000,
			"reads":     []string{"."},
			"remember":  false,
			"command":   []string{"true"},
		},
		{
			"id":                "go-test-tillr-sample",
			"label":             "sample suite",
			"scope":             "tree",
			"tier":              "heavy",
			"timeout_ms":        5000,
			"reads":             []string{"tools/tillr-sample/", ".justfile"},
			"lane_gate_selects": []string{"tools/tillr-sample/"},
			"remember":          false,
			"command":           []string{"true"},
		},
		{
			"id":                "go-test-gate",
			"label":             "gate self-tests",
			"scope":             "tree",
			"tier":              "heavy",
			"timeout_ms":        5000,
			"reads":             []string{"tools/gate/"},
			"lane_gate_selects": []string{"tools/gate/"},
			"remember":          false,
			"command":           []string{"true"},
		},
		{
			"id":         "other-heavy",
			"label":      "other heavy",
			"scope":      "tree",
			"tier":       "heavy",
			"timeout_ms": 5000,
			"reads":      []string{"."},
			"remember":   false,
			"command":    []string{"false"},
		},
	}
	for _, decl := range decls {
		raw, err := json.Marshal(decl)
		if err != nil {
			t.Fatal(err)
		}
		writeFile("checks/"+decl["id"].(string)+".json", string(raw))
	}
	git("add", ".")
	git("commit", "-qm", "base")

	runChecks := func(base string, mode string) map[string]string {
		t.Helper()
		code, out := run(t, "checks", mode, "--scope-to-change", "--base", base, "--head", "HEAD", "--worktree", root, "--checks", "checks", "--logs", scratch(t, "logs"))
		if code != 0 {
			t.Fatalf("checks %s exited %d: %s", mode, code, out)
		}
		var verdict struct {
			Payload struct {
				Checks []struct {
					CheckID string `json:"check_id"`
					Result  string `json:"result"`
				} `json:"checks"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(out, &verdict); err != nil {
			t.Fatalf("decode verdict: %v\n%s", err, out)
		}
		got := map[string]string{}
		for _, c := range verdict.Payload.Checks {
			got[c.CheckID] = c.Result
		}
		return got
	}

	// 1. Change outside tools/tillr* and tools/gate/ (even .justfile which is in go-test-tillr-sample's reads) keeps the short gate.
	writeFile(".justfile", "default:\n\t@echo hi\n")
	git("commit", "-qam", "justfile change")
	got := runChecks("HEAD^", "--fast-tree")
	if got["fast-ok"] != "pass" {
		t.Fatalf("fast-ok = %q, want pass", got["fast-ok"])
	}
	for _, heavy := range []string{"go-test-tillr-sample", "go-test-gate", "other-heavy"} {
		if _, ok := got[heavy]; ok {
			t.Fatalf("outside change included heavy check %s: %v", heavy, got)
		}
	}

	// 2. Change inside tools/tillr-sample/ includes go-test-tillr-sample in --fast-tree, but not in --offer.
	writeFile("tools/tillr-sample/main.go", "package main\nfunc f() {}\n")
	git("commit", "-qam", "tillr-sample change")
	got = runChecks("HEAD^", "--fast-tree")
	if got["go-test-tillr-sample"] != "pass" {
		t.Fatalf("go-test-tillr-sample = %q, want pass (%v)", got["go-test-tillr-sample"], got)
	}
	if _, ok := got["go-test-gate"]; ok {
		t.Fatalf("tillr-sample change unexpectedly included go-test-gate: %v", got)
	}
	if _, ok := got["other-heavy"]; ok {
		t.Fatalf("tillr-sample change unexpectedly included other-heavy: %v", got)
	}
	offerGot := runChecks("HEAD^", "--offer")
	if _, ok := offerGot["go-test-tillr-sample"]; ok {
		t.Fatalf("--offer unexpectedly included heavy module suite: %v", offerGot)
	}
	if offerGot["fast-ok"] != "pass" {
		t.Fatalf("fast-ok = %q in --offer, want pass (%v)", offerGot["fast-ok"], offerGot)
	}

	// 3. Change inside tools/gate/ includes go-test-gate in --fast-tree.
	writeFile("tools/gate/check.go", "package main\nfunc g() {}\n")
	git("commit", "-qam", "gate change")
	got = runChecks("HEAD^", "--fast-tree")
	if got["go-test-gate"] != "pass" {
		t.Fatalf("go-test-gate = %q, want pass (%v)", got["go-test-gate"], got)
	}
	if _, ok := got["go-test-tillr-sample"]; ok {
		t.Fatalf("gate change unexpectedly included go-test-tillr-sample: %v", got)
	}

	// 4. With pre_gate_budget_ms configured, over-budget lane_gate_selects checks are excluded
	// from --fast-tree while under-budget checks remain included and --heavy-tree still runs all heavy checks.
	writeFile("config/tillr/gate-policy.json", `{
  "test_budgets": {
    "pre_gate_budget_ms": 120000,
    "checks": {
      "go-test-tillr-sample": { "cpu_budget_ms": 30000 },
      "go-test-gate": { "cpu_budget_ms": 4500000 }
    }
  }
}`)
	git("add", "config/tillr/gate-policy.json")
	git("commit", "-qm", "add gate-policy")

	writeFile("tools/gate/check.go", "package main\nfunc g2() {}\n")
	git("commit", "-qam", "over-budget gate change")
	got = runChecks("HEAD^", "--fast-tree")
	if _, ok := got["go-test-gate"]; ok {
		t.Fatalf("over-budget go-test-gate unexpectedly included in --fast-tree: %v", got)
	}
	heavyCode, heavyOut := run(t, "checks", "--heavy-tree", "--only", "go-test-gate", "--base", "HEAD^", "--head", "HEAD", "--worktree", root, "--checks", "checks", "--logs", scratch(t, "logs"))
	if heavyCode != 0 {
		t.Fatalf("checks --heavy-tree --only go-test-gate exited %d: %s", heavyCode, heavyOut)
	}
	var heavyVerdict struct {
		Payload struct {
			Checks []struct {
				CheckID string `json:"check_id"`
				Result  string `json:"result"`
			} `json:"checks"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(heavyOut, &heavyVerdict); err != nil {
		t.Fatalf("decode heavy verdict: %v\n%s", err, heavyOut)
	}
	heavyGot := map[string]string{}
	for _, c := range heavyVerdict.Payload.Checks {
		heavyGot[c.CheckID] = c.Result
	}
	if heavyGot["go-test-gate"] != "pass" {
		t.Fatalf("over-budget go-test-gate = %q in --heavy-tree, want pass (%v)", heavyGot["go-test-gate"], heavyGot)
	}

	writeFile("tools/tillr-sample/main.go", "package main\nfunc f2() {}\n")
	git("commit", "-qam", "under-budget sample change")
	got = runChecks("HEAD^", "--fast-tree")
	if got["go-test-tillr-sample"] != "pass" {
		t.Fatalf("under-budget go-test-tillr-sample = %q in --fast-tree, want pass (%v)", got["go-test-tillr-sample"], got)
	}
}

func TestForkGateAndRebasePackageSelection(t *testing.T) {
	repo := scratch(t, "fork-gate-repo")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", repo, "-c", "user.name=Test", "-c", "user.email=test@example.invalid"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	writeRepoFile := func(rel, body string) {
		t.Helper()
		p := filepath.Join(repo, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	git("init", "-q")
	writeRepoFile("packages/a/index.ts", "export const a = 1;\n")
	writeRepoFile("packages/b/index.ts", "export const b = 1;\n")
	writeRepoFile("packages/c/index.ts", "export const c = 1;\n")
	git("add", ".")
	git("commit", "-qm", "upstream v1")
	v1 := git("rev-parse", "HEAD")

	// Old fork branch off v1 touches packages/a.
	git("checkout", "-qb", "fork-old", v1)
	writeRepoFile("packages/a/index.ts", "export const a = 2;\n")
	git("add", ".")
	git("commit", "-qm", "fork patch on a")
	oldForkTip := git("rev-parse", "HEAD")

	// Upstream advances to v2, changing packages/b and packages/c.
	git("checkout", "-qb", "upstream-v2", v1)
	writeRepoFile("packages/b/index.ts", "export const b = 2;\n")
	writeRepoFile("packages/c/index.ts", "export const c = 2;\n")
	git("add", ".")
	git("commit", "-qm", "upstream v2")
	v2 := git("rev-parse", "HEAD")

	// Rebased fork head onto v2: only packages/a differs from v2.
	git("checkout", "-qb", "fork-rebased", v2)
	writeRepoFile("packages/a/index.ts", "export const a = 2;\n")
	git("add", ".")
	git("commit", "-qm", "rebased fork patch on a")
	rebasedHead := git("rev-parse", "HEAD")

	changePath := filepath.Join(scratch(t, "fork-change"), "change.json")
	code, out := run(t, "change",
		"--run", "fork-rebase-1",
		"--worktree", repo,
		"--base", oldForkTip,
		"--upstream-base", v2,
		"--head", rebasedHead,
		"--output", changePath,
	)
	if code != 0 {
		t.Fatalf("change exited %d: %s", code, out)
	}

	decls := `[` +
		`{"id":"pkg-a","kind":"pkg","label":"packages/a","selects":[{"path":"packages/a/"}],"command":["npm","test"],"watches":[{"path":"packages/a/"}],"writes":[],"after":[],"timeout_ms":5000,"forced":"","env":{},"drop":[],"needs":[],"tier":"heavy","exclusive":false,"exclusive_reason":""},` +
		`{"id":"pkg-b","kind":"pkg","label":"packages/b","selects":[{"path":"packages/b/"}],"command":["npm","test"],"watches":[{"path":"packages/b/"}],"writes":[],"after":[],"timeout_ms":5000,"forced":"","env":{},"drop":[],"needs":[],"tier":"heavy","exclusive":false,"exclusive_reason":""},` +
		`{"id":"pkg-c","kind":"pkg","label":"packages/c","selects":[{"path":"packages/c/"}],"command":["npm","test"],"watches":[{"path":"packages/c/"}],"writes":[],"after":[],"timeout_ms":5000,"forced":"","env":{},"drop":[],"needs":[],"tier":"heavy","exclusive":false,"exclusive_reason":""},` +
		`{"id":"fork-quality","kind":"fork-quality","label":"fork-quality","selects":[{"regex":"."}],"command":["run-packages","{packages}"],"watches":[{"paths":true}],"writes":[],"after":[],"timeout_ms":5000,"forced":"","env":{},"drop":[],"needs":[],"tier":"heavy","exclusive":false,"exclusive_reason":""}` +
		`]`
	inProcess := `[]`
	sum := sha256.Sum256([]byte(decls + inProcess))
	digest := hex.EncodeToString(sum[:])
	regPath := write(t, "fork-registry.json", `{"digest":"`+digest+`","declarations":`+decls+`,"in_process":`+inProcess+`}`)

	code, planOut := plan(t, regPath, repo, changePath)
	if code != 0 {
		t.Fatalf("plan exited %d: %s", code, planOut)
	}
	var env struct {
		Payload struct {
			UpstreamBaseSHA string   `json:"upstream_base_sha"`
			ForkPackages    []string `json:"fork_packages"`
			Checks          []struct {
				CheckID string   `json:"check_id"`
				Command []string `json:"command"`
			} `json:"checks"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(planOut, &env); err != nil {
		t.Fatalf("decode plan: %v\n%s", err, planOut)
	}
	if env.Payload.UpstreamBaseSHA != v2 {
		t.Fatalf("upstream_base_sha = %q, want %q", env.Payload.UpstreamBaseSHA, v2)
	}
	if !reflect.DeepEqual(env.Payload.ForkPackages, []string{"packages/a"}) {
		t.Fatalf("fork_packages = %v, want [packages/a]", env.Payload.ForkPackages)
	}
	var plannedIDs []string
	var forkQualityCmd []string
	for _, c := range env.Payload.Checks {
		plannedIDs = append(plannedIDs, c.CheckID)
		if c.CheckID == "fork-quality" {
			forkQualityCmd = c.Command
		}
	}
	if !reflect.DeepEqual(plannedIDs, []string{"pkg-a", "fork-quality"}) {
		t.Fatalf("planned check IDs = %v, want [pkg-a fork-quality]", plannedIDs)
	}
	if !reflect.DeepEqual(forkQualityCmd, []string{"run-packages", "packages/a"}) {
		t.Fatalf("fork-quality command = %v, want [run-packages packages/a]", forkQualityCmd)
	}
}
