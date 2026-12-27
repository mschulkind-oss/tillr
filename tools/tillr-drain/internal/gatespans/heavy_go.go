package gatespans

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/goflags"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

const goShardsInventoryOutEnv = "TILLR_GO_SHARDS_INVENTORY_OUT"

type goInventoryRecord struct {
	Kind      string            `json:"kind"`
	Package   string            `json:"package,omitempty"`
	Shard     int               `json:"shard,omitempty"`
	Assigned  []string          `json:"assigned,omitempty"`
	Tests     []goInventoryTest `json:"tests,omitempty"`
	Diagnosis string            `json:"diagnosis,omitempty"`
}

type goInventoryTest struct {
	Name    string `json:"name"`
	Outcome string `json:"outcome"`
}

type goTestJSONEvent struct {
	Action  string `json:"Action"`
	Package string `json:"Package"`
	Test    string `json:"Test"`
}

const (
	GoTestAbsent  = "test not present at this commit"
	GoTestSkipped = "test or enclosing test skipped at this commit"
)

var goTestName = regexp.MustCompile(`^(Test|Example|Fuzz)[\pL\pN_]*(/[^[:space:]]*)*$`)
var goToolModule = regexp.MustCompile(`^tools/[a-z0-9-]+$`)
var goImport = regexp.MustCompile(`^[a-zA-Z0-9._~-]+(/[a-zA-Z0-9._~-]+)*$`)
var goBuildFailLineRe = regexp.MustCompile(`^FAIL\t\S+\s+\[(?:build|setup) failed\]`)

func validGoModuleDir(mod string) bool {
	if mod == "." {
		return true
	}
	return mod != "" && !strings.Contains(mod, ":") && filepath.IsLocal(mod) && filepath.Clean(mod) == mod
}

// GoSuiteProofID is the legacy declaration id for the suite that emitted a
// named test. A passing suite is positive evidence even though it does not
// enumerate tests. A red or unavailable suite provides no such evidence.
func GoSuiteProofID(id string) string {
	test, ok := strings.CutPrefix(id, GoTestPrefix)
	if !ok {
		return ""
	}
	module, _, ok := strings.Cut(test, ":")
	if !ok || !goToolModule.MatchString(module) {
		return ""
	}
	// Match the judging program's declaration id for the go-tool suite label.
	slug := strings.Join(strings.FieldsFunc(module, func(r rune) bool { return r == '/' || r == '-' }), "-")
	return "go-tool/" + slug + "-s-whole-suite-passes"
}

// GoSuiteProofIDs returns both the declaration suite id ("go-test-<slug>") and the
// legacy GoSuiteProofID ("go-tool/tools-<slug>-s-whole-suite-passes") for a named
// go-test:<module>:<pkg>:<TestName> selector.
func GoSuiteProofIDs(id string) []string {
	legacy := GoSuiteProofID(id)
	if legacy == "" {
		return nil
	}
	test, _ := strings.CutPrefix(id, GoTestPrefix)
	module, _, _ := strings.Cut(test, ":")
	decl := "go-test-" + strings.TrimPrefix(module, "tools/")
	return []string{decl, legacy}
}

const goInventoryRef = "Go test inventory artifact: "
const goInventoryReadLimit = 32 << 20

type goInventoryCase struct{ pkg, name, outcome string }

type goInventory struct {
	cases      []goInventoryCase
	incomplete bool
}

// A valid prefix is useful even if a process died before publishing all results.
func readGoInventory(path string) goInventory {
	inventory := goInventory{incomplete: true}
	f, err := openRegularGoEvidence(path)
	if err != nil {
		return inventory
	}
	defer f.Close()
	type shardKey struct {
		pkg   string
		index int
	}
	assignments := map[shardKey]map[string]bool{}
	results := map[shardKey]bool{}
	ended, partial := false, false
	limit := &io.LimitedReader{R: f, N: goInventoryReadLimit}
	scanner := bufio.NewScanner(limit)
	scanner.Buffer(make([]byte, 64<<10), runhistory.TriageScanMax)
	for lines := 0; scanner.Scan(); lines++ {
		if ended || lines >= 100000 {
			return inventory
		}
		var r goInventoryRecord
		if json.Unmarshal(scanner.Bytes(), &r) != nil {
			return inventory
		}
		if r.Kind == "end" {
			ended = true
			continue
		}
		if !goImport.MatchString(r.Package) || r.Shard < 0 {
			return inventory
		}
		key := shardKey{r.Package, r.Shard}
		switch r.Kind {
		case "assignment":
			if assignments[key] != nil {
				return inventory
			}
			names := make(map[string]bool, len(r.Assigned))
			for _, name := range r.Assigned {
				names[name] = true
			}
			assignments[key] = names
		case "result":
			if results[key] {
				return inventory
			}
			results[key] = true
			if assignments[key] == nil || r.Diagnosis != "" {
				partial = true
			}
			seen := make(map[string]bool, len(r.Tests))
			for _, test := range r.Tests {
				if !goTestName.MatchString(test.Name) || seen[test.Name] {
					partial = true
					continue
				}
				seen[test.Name] = true
				switch test.Outcome {
				case "pass", "fail", "skip", "timeout", "unexecuted":
				case "unknown", "interrupted":
					partial = true
				default:
					partial = true
					continue
				}
				inventory.cases = append(inventory.cases, goInventoryCase{r.Package, test.Name, test.Outcome})
			}
			for name := range assignments[key] {
				if !seen[name] {
					partial = true
				}
			}
		default:
			return inventory
		}
	}
	inventory.incomplete = !ended || partial || limit.N == 0 || scanner.Err() != nil || len(assignments) != len(results)
	return inventory
}

// Plain go test -json output can name observed outcomes, but cannot prove
// which tests were assigned and never started.
func saveGoJSONLogInventory(suite HeavyCheck, dest string) {
	f, err := openCheckLogFile(suite.LogRef)
	if err != nil && suite.LogPath != "" && suite.LogPath != suite.LogRef {
		f, err = openCheckLogFile(suite.LogPath)
	}
	if err != nil {
		return
	}
	defer f.Close()
	byPackage := map[string]map[string]string{}
	scanner := bufio.NewScanner(io.LimitReader(f, goInventoryReadLimit))
	scanner.Buffer(make([]byte, 64<<10), runhistory.TriageScanMax)
	for lines := 0; lines < 100000 && scanner.Scan(); lines++ {
		if !strings.HasPrefix(strings.TrimSpace(scanner.Text()), "{") {
			continue
		}
		var event goTestJSONEvent
		if json.Unmarshal(scanner.Bytes(), &event) != nil || !goImport.MatchString(event.Package) || !goTestName.MatchString(event.Test) {
			continue
		}
		tests := byPackage[event.Package]
		if tests == nil {
			tests = map[string]string{}
			byPackage[event.Package] = tests
		}
		switch event.Action {
		case "pass", "fail", "skip", "timeout":
			tests[event.Test] = event.Action
		case "run":
			tests[event.Test] = "interrupted"
		}
	}
	if len(byPackage) == 0 {
		return
	}
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return
	}
	defer out.Close()
	encoder := json.NewEncoder(out)
	for pkg, outcomes := range byPackage {
		r := goInventoryRecord{Kind: "result", Package: pkg, Diagnosis: "shard assignments unavailable"}
		for name, outcome := range outcomes {
			r.Tests = append(r.Tests, goInventoryTest{Name: name, Outcome: outcome})
		}
		sort.Slice(r.Tests, func(i, j int) bool { return r.Tests[i].Name < r.Tests[j].Name })
		if encoder.Encode(r) != nil {
			return
		}
	}
	_ = encoder.Encode(goInventoryRecord{Kind: "end"})
}

func openRegularGoEvidence(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, fmt.Errorf("not a regular Go test artifact")
	}
	return f, nil
}

func appendGoInventoryDetail(suite *HeavyCheck, detail string) {
	if suite.Detail != "" {
		suite.Detail += "\n"
	}
	suite.Detail += detail
}

func describeGoInventory(suite *HeavyCheck, path string, inventory goInventory) {
	if path != "" {
		appendGoInventoryDetail(suite, goInventoryRef+strconv.Quote(path))
	}
	counts := map[string]int{}
	for _, c := range inventory.cases {
		counts[c.outcome]++
	}
	appendGoInventoryDetail(suite, fmt.Sprintf("Go test outcomes: %d pass, %d fail, %d skip, %d timeout, %d unexecuted, %d interrupted, %d unknown",
		counts["pass"], counts["fail"], counts["skip"], counts["timeout"], counts["unexecuted"], counts["interrupted"], counts["unknown"]))
	if inventory.incomplete {
		appendGoInventoryDetail(suite, "Go test inventory incomplete: missing, interrupted, or unattributed test evidence; no pass inferred")
	}
}

func goInventoryPath(detail string) string {
	for line := range strings.SplitSeq(detail, "\n") {
		if value, ok := strings.CutPrefix(line, goInventoryRef); ok {
			path, _ := strconv.Unquote(value)
			return path
		}
	}
	return ""
}

func (inventory goInventory) redCases() []goInventoryCase {
	type key struct{ pkg, name string }
	red := map[key]goInventoryCase{}
	ancestors := map[key]string{}
	for _, c := range inventory.cases {
		if c.outcome != "fail" && c.outcome != "timeout" {
			continue
		}
		k := key{c.pkg, c.name}
		if red[k].outcome != "timeout" {
			red[k] = c
		}
		for name := c.name; ; {
			i := strings.LastIndexByte(name, '/')
			if i < 0 {
				break
			}
			name = name[:i]
			ancestor := key{c.pkg, name}
			if ancestors[ancestor] != "timeout" {
				ancestors[ancestor] = c.outcome
			}
		}
	}
	var cases []goInventoryCase
	for k, c := range red {
		if descendant := ancestors[k]; descendant == "" || (c.outcome == "timeout" && descendant != "timeout") {
			cases = append(cases, c)
		}
	}
	sort.Slice(cases, func(i, j int) bool { return cases[i].pkg+":"+cases[i].name < cases[j].pkg+":"+cases[j].name })
	return cases
}

func DeclarationGoSuiteFailures(ctx context.Context, laneRoot, dir, id string, decl HeavyDeclaration, suite HeavyCheck) []HeavyCheck {
	if !strings.HasPrefix(id, "go-test") || suite.Stalls >= 2 {
		return []HeavyCheck{suite}
	}
	candidates := candidateGoModules(dir, decl)
	if modDir, ok := strings.CutPrefix(id, "go-test-"); ok {
		modRel := "tools/" + modDir
		if validGoModuleDir(modRel) {
			seen := false
			for _, c := range candidates {
				if c.dir == modRel {
					seen = true
					break
				}
			}
			if !seen {
				if modPath := readGoModPath(filepath.Join(dir, modRel, "go.mod")); modPath != "" {
					candidates = append(candidates, goModuleCandidate{dir: modRel, modulePath: modPath})
				}
			}
		}
	}

	if path := goInventoryPath(suite.Detail); path != "" {
		var checks []HeavyCheck
		for _, c := range readGoInventory(path).redCases() {
			if mod := resolveGoModuleForPackage(dir, candidates, c.pkg); mod != "" {
				check := suite
				check.CheckID = GoTestPrefix + mod + ":" + c.pkg + ":" + c.name
				check.ParentCheckID = id
				check.Reads, check.Needs, check.Tools, check.Disabled = nil, nil, nil, nil
				check.FailingUnits = []string{c.pkg + ":" + c.name}
				check.GoTimedOut = c.outcome == "timeout"
				if check.GoTimedOut {
					appendGoInventoryDetail(&check, "Go test timed out: "+c.pkg+":"+c.name)
				}
				checks = append(checks, check)
			}
		}
		if len(checks) != 0 {
			return checks
		}
	}
	if !strings.Contains(suite.Detail, "Go test inventory incomplete:") && goInventoryPath(suite.Detail) == "" {
		appendGoInventoryDetail(&suite, "Go test inventory incomplete: shard assignments and terminal verdicts unavailable")
	}
	f, err := openCheckLogFile(suite.LogRef)
	if err != nil && suite.LogPath != "" && suite.LogPath != suite.LogRef {
		f, err = openCheckLogFile(suite.LogPath)
	}
	if err != nil {
		return []HeavyCheck{suite}
	}
	defer f.Close()

	type caseKey struct {
		pkg  string
		test string
	}
	var (
		failingCases       []caseKey
		seenCases          = map[caseKey]bool{}
		pkgHasNamedFailure = map[string]bool{}
		pendingTests       []string
		definedTests       = map[string]bool{}
		pendingSeen        = map[string]bool{}
		pendingOutput      = map[string][]string{}
		pendingTimedOut    = map[string]string{}
		shardPackages      = map[string]map[string]bool{}
		packageFooters     = map[string]bool{}
		caseOutput         = map[caseKey][]string{}
		caseTimedOut       = map[caseKey]string{}
		activeTest         string
	)
	addPending := func(name string) {
		if !pendingSeen[name] {
			pendingSeen[name] = true
			pendingTests = append(pendingTests, name)
		}
	}
	recordCase := func(pkg, name string) {
		key := caseKey{pkg: pkg, test: name}
		if !seenCases[key] {
			seenCases[key] = true
			failingCases = append(failingCases, key)
		}
		pkgHasNamedFailure[pkg] = true
	}

	scanner := bufio.NewScanner(io.LimitReader(f, goInventoryReadLimit))
	scanner.Buffer(make([]byte, 64<<10), runhistory.TriageScanMax)
	for scanner.Scan() {
		line := scanner.Text()
		trimmed := strings.TrimSpace(line)

		if goBuildFailLineRe.MatchString(trimmed) {
			continue
		}
		if strings.Contains(trimmed, "panic: test timed out after ") || strings.Contains(trimmed, "fatal error: all goroutines are asleep - deadlock!") {
			if activeTest != "" && pendingTimedOut[activeTest] == "" {
				pendingTimedOut[activeTest] = trimmed
			}
		}
		if shardLine, shardNames := runhistory.ParseShardFailureLine(trimmed); shardLine != "" {
			if len(shardNames) == 0 {
				continue
			}
			rest := strings.TrimPrefix(shardLine, "go-test-shards: ")
			pkg := ""
			if fields := strings.Fields(rest); len(fields) >= 3 && fields[1] == "shard" {
				pkg = fields[0]
			}
			if pkg == "" {
				continue
			}
			for _, name := range shardNames {
				top, _, _ := strings.Cut(name, "/")
				if !goTestName.MatchString(top) {
					continue
				}
				recordCase(pkg, top)
				if shardPackages[top] == nil {
					shardPackages[top] = map[string]bool{}
				}
				shardPackages[top][pkg] = true
				key := caseKey{pkg: pkg, test: top}
				if len(pendingOutput[top]) > 0 && len(caseOutput[key]) == 0 {
					caseOutput[key] = append(caseOutput[key], pendingOutput[top]...)
				}
				if len(caseOutput[key]) == 0 {
					caseOutput[key] = append(caseOutput[key], line)
				}
				if pendingTimedOut[top] != "" && caseTimedOut[key] == "" {
					caseTimedOut[key] = pendingTimedOut[top]
				}
			}
			continue
		}
		if strings.HasPrefix(trimmed, "=== RUN") {
			fields := strings.Fields(strings.TrimPrefix(trimmed, "=== RUN"))
			if len(fields) > 0 {
				top, _, _ := strings.Cut(fields[0], "/")
				activeTest = top
				pendingOutput[activeTest] = append(pendingOutput[activeTest], line)
			}
			continue
		}
		if strings.HasPrefix(trimmed, "--- FAIL:") {
			fields := strings.Fields(strings.TrimPrefix(trimmed, "--- FAIL:"))
			if len(fields) == 0 {
				continue
			}
			top, _, _ := strings.Cut(fields[0], "/")
			if !goTestName.MatchString(top) {
				continue
			}
			activeTest = top
			pendingOutput[activeTest] = append(pendingOutput[activeTest], line)
			addPending(top)
			continue
		}
		if strings.HasPrefix(trimmed, "--- PASS:") || strings.HasPrefix(trimmed, "--- SKIP:") {
			if activeTest != "" {
				pendingOutput[activeTest] = append(pendingOutput[activeTest], line)
			}
			activeTest = ""
			continue
		}
		if rest, ok := strings.CutPrefix(trimmed, "FAIL"); ok && (rest == "" || rest[0] == '\t' || rest[0] == ' ') {
			if rest == "" {
				activeTest = ""
				continue
			}
			fields := strings.Fields(rest)
			if len(fields) == 0 {
				continue
			}
			pkg := fields[0]
			packageFooters[pkg] = true
			if len(pendingTests) > 0 {
				var remaining []string
				remainingSeen := map[string]bool{}
				for _, t := range pendingTests {
					packages := shardPackages[t]
					if len(packages) > 0 && !packages[pkg] {
						remaining = append(remaining, t)
						remainingSeen[t] = true
						continue
					}
					if len(packages) == 0 && !definesGoTest(dir, candidates, pkg, t, definedTests) {
						// An unattributed name belongs to a package that defines it.
						// A footer for another package must not claim it.
						remaining = append(remaining, t)
						remainingSeen[t] = true
						continue
					}
					recordCase(pkg, t)
					key := caseKey{pkg: pkg, test: t}
					if len(pendingOutput[t]) > 0 {
						caseOutput[key] = append(caseOutput[key], pendingOutput[t]...)
					} else {
						caseOutput[key] = append(caseOutput[key], line)
					}
					if pendingTimedOut[t] != "" {
						caseTimedOut[key] = pendingTimedOut[t]
					}
					for expected := range packages {
						if !packageFooters[expected] && !remainingSeen[t] {
							remaining = append(remaining, t)
							remainingSeen[t] = true
							break
						}
					}
				}
				pendingTests = remaining
				pendingSeen = remainingSeen
				for name := range pendingOutput {
					if !remainingSeen[name] {
						delete(pendingOutput, name)
						delete(pendingTimedOut, name)
					}
				}
			} else if !pkgHasNamedFailure[pkg] {
				continue
			}
			activeTest = ""
			continue
		}
		if strings.HasPrefix(trimmed, "ok\t") || strings.HasPrefix(trimmed, "ok  \t") ||
			strings.HasPrefix(trimmed, "?\t") || strings.HasPrefix(trimmed, "?   \t") {
			pendingTests = nil
			pendingSeen = map[string]bool{}
			pendingOutput = map[string][]string{}
			pendingTimedOut = map[string]string{}
			activeTest = ""
			continue
		}
		if activeTest != "" {
			pendingOutput[activeTest] = append(pendingOutput[activeTest], line)
		}
	}
	if len(failingCases) == 0 {
		return []HeavyCheck{suite}
	}

	checks := make([]HeavyCheck, 0, len(failingCases))
	for _, fc := range failingCases {
		if !goImport.MatchString(fc.pkg) || !goTestName.MatchString(fc.test) {
			continue
		}
		mod := resolveGoModuleForPackage(dir, candidates, fc.pkg)
		if mod == "" {
			continue
		}
		checkID := GoTestPrefix + mod + ":" + fc.pkg + ":" + fc.test
		check := suite
		check.CheckID = checkID
		check.ParentCheckID = id
		check.Reads = nil
		check.Needs = nil
		check.Tools = nil
		check.Disabled = nil
		timeoutLine := caseTimedOut[fc]
		if timeoutLine != "" {
			check.GoTimedOut = true
			check.Detail = timeoutLine + "; not replayed; fixer filed against the tip"
		}
		if laneRoot != "" {
			if logPath := LegacyLogPath(ctx, laneRoot, dir, checkID); logPath != "" {
				body := strings.Join(caseOutput[fc], "\n")
				if body == "" {
					body = fmt.Sprintf("FAIL\t%s (%s)", fc.pkg, fc.test)
				}
				if os.WriteFile(logPath, []byte(body+"\n"), 0o644) == nil {
					check.LogPath = logPath
					check.LogRef = logPath
				}
			}
		}
		checks = append(checks, check)
	}
	if len(checks) == 0 {
		return []HeavyCheck{suite}
	}
	return checks
}

type LegacyGoCase struct {
	Package      string `json:"package"`
	Name         string `json:"name"`
	Log          string `json:"log"`
	TimeoutPanic string `json:"timeout_panic"`
}

type LegacyFailure struct {
	Log   string         `json:"log"`
	Cases []LegacyGoCase `json:"cases"`
}

func GoSuiteFailures(label string, evidence LegacyFailure, suite HeavyCheck) []HeavyCheck {
	module, ok := strings.CutSuffix(label, "'s whole suite passes")
	if !ok || !goToolModule.MatchString(module) {
		return []HeavyCheck{suite}
	}
	var checks []HeavyCheck
	hung := false
	unscoped := evidence.Log != ""
	for _, test := range evidence.Cases {
		if !goImport.MatchString(test.Package) || !goTestName.MatchString(test.Name) || test.Log == "" {
			unscoped = true
			continue
		}
		check := suite
		check.CheckID = GoTestPrefix + module + ":" + test.Package + ":" + test.Name
		check.ParentCheckID = suite.CheckID
		// A fixture may read outside its module (such as bin/pi-forks).
		// No declared read set exists at individual test granularity.
		check.Reads = nil
		check.LogPath, check.LogRef = test.Log, test.Log
		if test.TimeoutPanic != "" {
			check.GoTimedOut = true
			check.Detail = test.TimeoutPanic + "; not replayed; fixer filed against the tip"
			hung = true
		}
		checks = append(checks, check)
	}
	// Unnamed failures (e.g. build errors, crashes and timeouts) still
	// belong to the suite. They must not erase any named cases it reported.
	if unscoped || len(checks) == 0 {
		if hung {
			// Replaying the suite would also rerun its named hung test.
			suite.GoTimedOut = true
			suite.Detail = "unnamed failure; not replaying a suite with a named hung Go test"
		}
		checks = append(checks, suite)
	}
	return checks
}

// JudgeHeavyGo replays a single package-qualified case, including in the required
// gate of a previously reverted item. Its ID is self-contained across restarts.
func JudgeHeavyGo(ctx context.Context, cfg HeavyJudgeConfig, dir, id string) ([]HeavyCheck, error) {
	parts := strings.SplitN(strings.TrimPrefix(id, GoTestPrefix), ":", 3)
	if len(parts) != 3 || !validGoModuleDir(parts[0]) || !goImport.MatchString(parts[1]) || !goTestName.MatchString(parts[2]) {
		return nil, drainmodel.Externalf("invalid Go test selector %q", id)
	}
	module, pkg, name := parts[0], parts[1], parts[2]
	root := filepath.Join(dir, module)
	mod, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return nil, err
	}
	var modulePath string
	for _, line := range strings.Split(string(mod), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "module" {
			modulePath = strings.Trim(fields[1], `"`)
			break
		}
	}
	rel := "."
	if pkg != modulePath {
		suffix, ok := strings.CutPrefix(pkg, modulePath+"/")
		if modulePath == "" || !ok || !filepath.IsLocal(suffix) || filepath.Clean(suffix) != suffix || suffix == "." {
			return nil, drainmodel.Externalf("Go package %q is not in module %q", pkg, modulePath)
		}
		rel = "./" + suffix
	}
	if _, err := os.Stat(filepath.Join(root, rel)); os.IsNotExist(err) {
		classified := drainmodel.ClassifyCheckFromContext(ctx, checkresult.Observation{Check: id, Source: checkresult.FocusedGoTest, PackageAbsent: true})
		switch classified.Outcome {
		case checkresult.Pass:
			return []HeavyCheck{{CheckID: id, Result: "pass", Detail: classified.Detail}}, nil
		case checkresult.Fail:
			return []HeavyCheck{{CheckID: id, Result: "fail", Detail: classified.Detail}}, nil
		default:
			return nil, drainmodel.Externalf("focused Go test %s gave no verdict: %s", name, classified.Detail)
		}
	} else if err != nil {
		return nil, err
	}
	patterns := strings.Split(name, "/")
	for i, part := range patterns {
		patterns[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	// Focused replays consume the same capacity as declaration suites. Acquire
	// before allocating scratch so queued or cancelled replays cannot fill tmpfs.
	// Standalone module directories need not be Git worktrees, so no revision
	// is required to share the slot; cancellation follows the caller's context.
	runCtx, releaseSlot, err := acquireRollingGateSlot(ctx, cfg.LaneRoot, dir, id, "", false)
	if err != nil {
		return nil, err
	}
	defer releaseSlot()
	ctx = runCtx
	// Like a proof shard, isolate the test and TestMain's scratch and global Git
	// config. A historical fixture must not be able to change the owner's config.
	parent := cfg.LaneRoot
	if parent == "" {
		parent = filepath.Dir(dir)
	}
	scratch, err := os.MkdirTemp(parent, "go-replay-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(scratch)
	config := filepath.Join(scratch, "gitconfig")
	if err := privateGoReplayGitConfig(ctx, cfg.BaseEnv, root, config); err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, "go", "test", "-json", "-count=1", "-run", strings.Join(patterns, "/"), rel)
	cmd.Dir = root
	extraGoEnv := append([]string{"CGO_ENABLED=0", "YOLO_DURABLE_DIR=" + scratch, "GIT_CONFIG_GLOBAL=" + config}, FixerExtraEnv(ctx)...)
	var goEnv []string
	stepTmp, stepLock, cleanupTmp := makeHeavyStepTmp(scratch)
	if stepTmp != "" {
		defer cleanupTmp()
		goEnv = withHeavyStepTmp(cfg.env(cfg.baseEnv(), extraGoEnv...), stepTmp)
	} else {
		goEnv = cfg.env(cfg.baseEnv(), append([]string{"TMPDIR=" + scratch}, extraGoEnv...)...)
	}
	subprocenv.WorkerIsolated(goflags.EnsureTrimpathSlice(goEnv)).Apply(cmd)
	if err := cfg.applyPriority(ctx, cmd); err != nil {
		return nil, err
	}
	var stdout strings.Builder
	var stderr drainmodel.StderrTail
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := RunOwnedHeavy(ctx, cmd, "declaration", stepLock)
	if CleanupLost(runErr) {
		return nil, runErr
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	failed, passed, skipped := false, false, false
	for _, line := range strings.Split(stdout.String(), "\n") {
		var event struct{ Package, Test, Action string }
		if json.Unmarshal([]byte(line), &event) != nil || event.Package != pkg {
			continue
		}
		if event.Action == "skip" && event.Test != "" && (event.Test == name || strings.HasPrefix(name, event.Test+"/")) {
			skipped = true
		}
		if event.Test == name {
			failed = failed || event.Action == "fail"
			passed = passed || event.Action == "pass"
		}
	}
	var exitPtr *int
	if cmd.ProcessState != nil {
		v := cmd.ProcessState.ExitCode()
		exitPtr = &v
	}
	processErr := cmd.ProcessState == nil || (exitPtr != nil && *exitPtr == 0 && runErr != nil)
	classified := drainmodel.ClassifyCheckFromContext(ctx, checkresult.Observation{
		Check:        id,
		Source:       checkresult.FocusedGoTest,
		ExitCode:     exitPtr,
		ProcessError: processErr,
		Passed:       passed,
		Failed:       failed,
		Skipped:      skipped,
	})
	switch classified.Outcome {
	case checkresult.Pass:
		detail := classified.Detail
		if detail == checkresult.DetailPassed {
			detail = ""
		}
		return []HeavyCheck{{CheckID: id, Result: "pass", Detail: detail}}, nil
	case checkresult.Fail:
		check := HeavyCheck{CheckID: id, Result: "fail", Detail: stdout.String() + stderr.String()}
		if cfg.LaneRoot != "" && ctx.Value(HeavyInverseKey{}) == nil {
			logPath := LegacyLogPath(ctx, cfg.LaneRoot, dir, id)
			if logPath != "" && os.WriteFile(logPath, []byte(check.Detail), 0644) == nil {
				check.LogPath = logPath
			}
		}
		return []HeavyCheck{check}, nil
	default:
		return nil, drainmodel.Externalf("focused Go test %s gave no verdict: %v: %s%s", name, runErr, stderr.String(), stdout.String())
	}
}

// PrivateGoReplayGitConfig flattens global includes so their values are visible
// but their files stay untouched.
func PrivateGoReplayGitConfig(ctx context.Context, dir, dest string) error {
	return privateGoReplayGitConfig(ctx, nil, dir, dest)
}

// privateGoReplayGitConfig reads the global Git config as env (nil is this process's own
// environment) states it.
func privateGoReplayGitConfig(ctx context.Context, env []string, dir, dest string) error {
	if err := os.WriteFile(dest, nil, 0600); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, "git", "config", "--list", "--includes", "--show-scope", "--null")
	cmd.Dir = dir
	subprocenv.Git(env, "").Apply(cmd)
	raw, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("read Git config for focused replay: %w", err)
	}
	fields := strings.Split(string(raw), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		if fields[i] != "global" {
			continue
		}
		key, value, explicit := strings.Cut(fields[i+1], "\n")
		lower := strings.ToLower(key)
		if lower == "include.path" || strings.HasPrefix(lower, "includeif.") {
			continue
		}
		if !explicit {
			value = "true"
		}
		add := exec.CommandContext(ctx, "git", "config", "--file", dest, "--add", key, value)
		subprocenv.Git(nil, "").Apply(add)
		if out, err := add.CombinedOutput(); err != nil {
			return fmt.Errorf("prepare private Git config for focused replay: %w: %s", err, out)
		}
	}
	return nil
}

func openCheckLogFile(logRef string) (*os.File, error) {
	whole := strings.TrimSuffix(logRef, ".triage.log")
	if whole != logRef {
		whole += ".log"
	}
	f, err := openRegularGoEvidence(whole)
	if err != nil && whole != logRef {
		f, err = openRegularGoEvidence(logRef)
	}
	return f, err
}

func logHasUnnamedGoFailure(logRef string) bool {
	f, err := openCheckLogFile(logRef)
	if err != nil {
		return true
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64<<10), runhistory.TriageScanMax)
	for scanner.Scan() {
		trimmed := strings.TrimSpace(scanner.Text())
		if goBuildFailLineRe.MatchString(trimmed) {
			return true
		}
		if shardLine, shardNames := runhistory.ParseShardFailureLine(trimmed); shardLine != "" && len(shardNames) == 0 {
			return true
		}
	}
	return scanner.Err() != nil
}

type goModuleCandidate struct {
	dir        string
	modulePath string
}

func candidateGoModules(dir string, decl HeavyDeclaration) []goModuleCandidate {
	seen := map[string]bool{}
	var dirs []string
	add := func(cand string) {
		cand = strings.TrimSpace(strings.Trim(cand, `"'`))
		cand = strings.TrimSuffix(cand, "/")
		if cand == "" {
			return
		}
		cand = filepath.Clean(cand)
		if !validGoModuleDir(cand) || seen[cand] {
			return
		}
		seen[cand] = true
		dirs = append(dirs, cand)
	}
	for _, suffix := range []string{"'s whole Go suite passes", "'s whole suite passes"} {
		if mod, ok := strings.CutSuffix(decl.Label, suffix); ok {
			add(mod)
		}
	}
	cmdText := strings.Join(decl.Command, " ")
	fields := strings.Fields(cmdText)
	for i := 0; i < len(fields); i++ {
		tok := fields[i]
		if (tok == "shards" || tok == "cd") && i+1 < len(fields) {
			add(fields[i+1])
		}
		if tok == "-C" && i+1 < len(fields) && i >= 2 && fields[i-2] == "go" && fields[i-1] == "test" {
			add(fields[i+1])
		}
	}
	add(".")
	var out []goModuleCandidate
	for _, d := range dirs {
		modPath := readGoModPath(filepath.Join(dir, d, "go.mod"))
		if modPath != "" {
			out = append(out, goModuleCandidate{dir: d, modulePath: modPath})
		}
	}
	return out
}

func readGoModPath(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "module" {
			return strings.Trim(fields[1], `"`)
		}
	}
	return ""
}

func resolveGoModuleForPackage(dir string, candidates []goModuleCandidate, pkg string) string {
	for _, c := range candidates {
		if pkg == c.modulePath {
			if info, err := os.Stat(filepath.Join(dir, c.dir)); err == nil && info.IsDir() {
				return c.dir
			}
			continue
		}
		if suffix, ok := strings.CutPrefix(pkg, c.modulePath+"/"); ok && filepath.IsLocal(suffix) && filepath.Clean(suffix) == suffix {
			if info, err := os.Stat(filepath.Join(dir, c.dir, suffix)); err == nil && info.IsDir() {
				return c.dir
			}
		}
	}
	return ""
}

// definesGoTest reports whether the package's directory declares a top-level
// test function named test. Unknown packages answer true, keeping the
// footer-order attribution for them.
func definesGoTest(dir string, candidates []goModuleCandidate, pkg, test string, cache map[string]bool) bool {
	mod := resolveGoModuleForPackage(dir, candidates, pkg)
	if mod == "" {
		return true
	}
	key := pkg + "\x00" + test
	if v, ok := cache[key]; ok {
		return v
	}
	var modPath string
	for _, c := range candidates {
		if c.dir == mod {
			modPath = c.modulePath
			break
		}
	}
	suffix := strings.TrimPrefix(strings.TrimPrefix(pkg, modPath), "/")
	pkgDir := filepath.Join(dir, mod, suffix)
	decl := regexp.MustCompile(`(?m)^func ` + regexp.QuoteMeta(test) + `\(`)
	found := false
	entries, _ := os.ReadDir(pkgDir)
	for _, e := range entries {
		if found || e.IsDir() || !strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(pkgDir, e.Name()))
		if err == nil && decl.Match(raw) {
			found = true
		}
	}
	cache[key] = found
	return found
}
