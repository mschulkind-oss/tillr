package goaffected

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/mschulkind-oss/tillr-gate/internal/landlock"
	"github.com/mschulkind-oss/tillr-gate/internal/linkcache"
	"github.com/mschulkind-oss/tillr-gate/internal/profile"
	"github.com/mschulkind-oss/tillr-gate/internal/scratchclean"
	"github.com/mschulkind-oss/tillr-gate/internal/storage"
	"github.com/mschulkind-oss/tillr-gate/internal/testverdicts"
	"github.com/mschulkind-oss/tillr-gate/internal/userenv"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/goflags"
	"github.com/mschulkind-oss/tillr/testbin"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// ShardThreshold is the minimum number of tests in a package before sharding.
	ShardThreshold = 100
	// MinShards is the minimum shard count when sharding a large package.
	MinShards = 6
	// NarrowedShardDurationThreshold is the estimated-seconds threshold for sharding narrowed test subsets.
	NarrowedShardDurationThreshold = 25.0
	// TriageCases is the maximum number of failing cases rendered in a triage block.
	TriageCases = 10
	// SigquitAssertion is the assertion message recorded for tests interrupted by SIGQUIT.
	SigquitAssertion = "blocked: the test binary was ended by SIGQUIT while this test was running"
)

var (
	sigquitFrameRe = regexp.MustCompile(`^(?P<pkg>(?:[^\s()]+/)?[^\s./()]+)\.(?P<name>Test(?:[^a-z\W]\w*)?)\(`)
	goFailHeaderRe = regexp.MustCompile(`^\s*--- FAIL: (?P<name>\S+) \(`)
	goFailLocRe    = regexp.MustCompile(`^\s+(?P<file>[\w./-]+\.go):(?P<line>\d+):\s*(?P<msg>.*)$`)
	goPkgFailRe    = regexp.MustCompile(`^FAIL\t(?P<package>\S+)`)
)

// TriageCase represents one failing test case in a bounded triage block.
type TriageCase struct {
	Package   string
	Name      string
	Where     string
	Assertion string
	Sigquit   bool
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	return strings.Split(s, "\n")
}

func dedupeStrings(items []string) []string {
	seen := make(map[string]bool, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if !seen[item] {
			seen[item] = true
			out = append(out, item)
		}
	}
	return out
}

func reconstructGoTestOutput(stdout string) string {
	var chunks []string
	for _, line := range strings.SplitAfter(stdout, "\n") {
		if line == "" {
			continue
		}
		stripped := strings.TrimLeft(line, " \t\r\n")
		if !strings.HasPrefix(stripped, "{") {
			chunks = append(chunks, line)
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(stripped), &ev); err != nil || ev == nil {
			chunks = append(chunks, line)
			continue
		}
		if action, _ := ev["Action"].(string); action == goTestActionOutput {
			if outChunk, ok := ev["Output"].(string); ok {
				chunks = append(chunks, outChunk)
			}
		}
	}
	return strings.Join(chunks, "")
}

// ExtractSigquitCases returns one failing case per unique top-level Test* frame in a SIGQUIT goroutine dump.
func ExtractSigquitCases(stdout string, knownPackages map[string]bool) []TriageCase {
	lines := splitLines(reconstructGoTestOutput(stdout))
	sigquitIdx := -1
	for idx, line := range lines {
		if strings.TrimSpace(line) == "SIGQUIT: quit" {
			sigquitIdx = idx
			break
		}
	}
	if sigquitIdx < 0 {
		return nil
	}

	type caseKey struct {
		pkg  string
		name string
	}
	var cases []TriageCase
	seen := make(map[caseKey]bool)
	for idx := sigquitIdx + 1; idx < len(lines); idx++ {
		m := sigquitFrameRe.FindStringSubmatch(lines[idx])
		if m == nil {
			continue
		}
		rawPkg := m[1]
		name := m[2]
		if name == "TestMain" {
			continue
		}
		pkg := rawPkg
		if strings.HasSuffix(rawPkg, "_test") && !knownPackages[rawPkg] {
			pkg = rawPkg[:len(rawPkg)-5]
		}
		key := caseKey{pkg: pkg, name: name}
		if seen[key] {
			continue
		}
		seen[key] = true
		where := ""
		if idx+1 < len(lines) {
			where = strings.TrimSpace(lines[idx+1])
		}
		cases = append(cases, TriageCase{
			Package:   pkg,
			Name:      name,
			Where:     where,
			Assertion: SigquitAssertion,
			Sigquit:   true,
		})
	}
	return cases
}

// ExtractFailCases extracts ordinary failing test cases from `--- FAIL:` blocks in readable `go test` output.
func ExtractFailCases(readable string, parsed map[string]PackageTestResult) []TriageCase {
	type rawCase struct {
		pkg       string
		name      string
		file      string
		line      string
		assertion string
	}
	var rawCases []*rawCase
	var openCases []*rawCase
	var current *rawCase

	for _, line := range splitLines(readable) {
		if m := goFailHeaderRe.FindStringSubmatch(line); m != nil {
			rc := &rawCase{name: m[1]}
			rawCases = append(rawCases, rc)
			openCases = append(openCases, rc)
			current = rc
			continue
		}
		if current != nil && current.file == "" {
			if m := goFailLocRe.FindStringSubmatch(line); m != nil {
				current.file = m[1]
				current.line = m[2]
				current.assertion = strings.TrimSpace(m[3])
				continue
			}
		}
		if m := goPkgFailRe.FindStringSubmatch(line); m != nil {
			pkgName := m[1]
			for _, c := range openCases {
				c.pkg = pkgName
			}
			openCases = nil
			current = nil
		}
	}

	if len(openCases) > 0 && len(parsed) > 0 {
		solePkg := ""
		if len(parsed) == 1 {
			for p := range parsed {
				solePkg = p
			}
		}
		for _, c := range openCases {
			if c.pkg != "" {
				continue
			}
			if solePkg != "" {
				c.pkg = solePkg
				continue
			}
			var matches []string
			for p, rec := range parsed {
				if containsString(rec.FailedTests, c.name) {
					matches = append(matches, p)
				}
			}
			if len(matches) == 1 {
				c.pkg = matches[0]
			}
		}
	}

	namesByPkg := make(map[string][]string)
	for _, c := range rawCases {
		namesByPkg[c.pkg] = append(namesByPkg[c.pkg], c.name)
	}
	leavesByPkg := make(map[string]map[string]bool, len(namesByPkg))
	for pkg, names := range namesByPkg {
		leafSet := make(map[string]bool)
		for _, leaf := range LeafFailedTests(names) {
			leafSet[leaf] = true
		}
		leavesByPkg[pkg] = leafSet
	}

	type caseKey struct {
		pkg  string
		name string
	}
	var cases []TriageCase
	seen := make(map[caseKey]bool)
	for _, c := range rawCases {
		if !leavesByPkg[c.pkg][c.name] {
			continue
		}
		key := caseKey{pkg: c.pkg, name: c.name}
		if seen[key] {
			continue
		}
		seen[key] = true
		loc := ""
		if c.file != "" && c.line != "" {
			loc = c.file + ":" + c.line
		}
		where := ""
		switch {
		case c.pkg != "" && loc != "":
			where = c.pkg + " (" + loc + ")"
		case c.pkg != "":
			where = c.pkg
		case loc != "":
			where = loc
		}
		cases = append(cases, TriageCase{
			Package:   c.pkg,
			Name:      c.name,
			Where:     where,
			Assertion: c.assertion,
			Sigquit:   false,
		})
	}
	return cases
}

// FormatTriageBlock renders a bounded `fork-check: triage --` block for a failing `go-affected` run.
func FormatTriageBlock(cases []TriageCase, pkgLocations map[string][2]string) string {
	var b strings.Builder
	b.WriteString("fork-check: triage -- 1 failed check(s), diagnosed from this run's own output and never re-run:\n")
	b.WriteString("  triage go-affected: Go test packages affected by the change pass\n")
	if len(cases) == 0 {
		b.WriteString("       no case named in the output; reproduce with: python3 tools/gate/go_affected.py\n")
		return b.String()
	}
	kept := cases
	if len(kept) > TriageCases {
		kept = cases[:TriageCases]
	}
	for _, c := range kept {
		where := c.Where
		if where == "" {
			where = "(no file named)"
		}
		fmt.Fprintf(&b, "       case: %s -- %s\n", c.Name, where)
		if c.Assertion != "" {
			firstLine := c.Assertion
			if idx := strings.IndexByte(firstLine, '\n'); idx >= 0 {
				firstLine = firstLine[:idx]
			}
			firstLine = strings.TrimSuffix(firstLine, "\r")
			fmt.Fprintf(&b, "       assertion: %s\n", firstLine)
		}
		if loc, ok := pkgLocations[c.Package]; ok {
			fmt.Fprintf(&b, "       one case: go -C %s test %s -run '^%s$'\n", loc[0], loc[1], c.Name)
		}
	}
	if dropped := len(cases) - len(kept); dropped > 0 {
		fmt.Fprintf(&b, "       (%d more failing case(s) not listed; the packet keeps %d)\n", dropped, len(kept))
	}
	return b.String()
}

// MaxShards returns 2*cpuCount when cpuCount > 0, else 12.
// Pass 0 to default to runtime.NumCPU().
func MaxShards(cpuCount int) int {
	if cpuCount <= 0 {
		cpuCount = runtime.NumCPU()
	}
	if cpuCount > 0 {
		return 2 * cpuCount
	}
	return 12
}

// LeafFailedTests drops parent test names when a subtest of that parent also failed.
func LeafFailedTests(names []string) []string {
	seen := make(map[string]bool, len(names))
	deduped := make([]string, 0, len(names))
	for _, n := range names {
		if !seen[n] {
			seen[n] = true
			deduped = append(deduped, n)
		}
	}
	out := make([]string, 0, len(deduped))
	for _, name := range deduped {
		hasChild := false
		prefix := name + "/"
		for _, other := range deduped {
			if other != name && strings.HasPrefix(other, prefix) {
				hasChild = true
				break
			}
		}
		if !hasChild {
			out = append(out, name)
		}
	}
	return out
}

// FailedPackage pairs a package name with its failing leaf test names.
type FailedPackage struct {
	Package string
	Tests   []string
}

// FormatFailureSummary renders the failing packages and tests block appended to failed check output.
func FormatFailureSummary(failedPackages []FailedPackage) string {
	if len(failedPackages) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("go-affected: failing packages and tests:\n")
	for _, fp := range failedPackages {
		if len(fp.Tests) > 0 {
			fmt.Fprintf(&b, "  %s: %s\n", fp.Package, strings.Join(fp.Tests, ", "))
		} else {
			fmt.Fprintf(&b, "  %s: (no failing test named)\n", fp.Package)
		}
	}
	return b.String()
}

// PackageTestResult holds parsed `go test -json` summary for one package.
type PackageTestResult struct {
	ElapsedMS       int64
	Cached          bool
	Passed          *bool
	FailedTests     []string
	Tests           []profile.TestProfileEntry
	PauseEventsSeen int
}

const (
	goTestActionOutput = "output"
	goTestActionPass   = "pass"
	goTestActionFail   = "fail"
	goTestActionSkip   = "skip"
	goTestActionPause  = "pause"
	goTestActionCont   = "cont"
)

// ParseGoTestJSON parses `go test -json` output into per-package results and readable failure text.
func ParseGoTestJSON(stdout string) (map[string]PackageTestResult, string) {
	type pkgState struct {
		rec    PackageTestResult
		chunks []string
		failed []string
	}
	type testKey struct {
		pkg  string
		test string
	}

	results := make(map[string]*pkgState)
	var pkgOrder []string
	var nonPkgChunks []string
	testHeaders := make(map[testKey]string)
	testBodies := make(map[testKey][]string)
	var testKeyOrder []testKey
	sawParallel := make(map[testKey]bool)
	completedTests := make(map[string]map[string]profile.TestProfileEntry)
	testOrder := make(map[string][]string)

	getOrCreate := func(pkg string) *pkgState {
		st, ok := results[pkg]
		if !ok {
			st = &pkgState{}
			results[pkg] = st
			pkgOrder = append(pkgOrder, pkg)
		}
		return st
	}

	for _, line := range strings.SplitAfter(stdout, "\n") {
		if line == "" {
			continue
		}
		stripped := strings.TrimLeft(line, " \t\r\n")
		if !strings.HasPrefix(stripped, "{") {
			nonPkgChunks = append(nonPkgChunks, line)
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(stripped), &ev); err != nil || ev == nil {
			nonPkgChunks = append(nonPkgChunks, line)
			continue
		}
		outChunk, hasOut := ev["Output"].(string)
		pkg, _ := ev["Package"].(string)
		testName, _ := ev["Test"].(string)
		action, _ := ev["Action"].(string)
		if pkg == "" {
			if hasOut {
				nonPkgChunks = append(nonPkgChunks, outChunk)
			}
			continue
		}
		st := getOrCreate(pkg)
		if testName != "" {
			key := testKey{pkg: pkg, test: testName}
			switch action {
			case "output":
				if hasOut {
					s := strings.TrimLeft(outChunk, " \t\r\n")
					if strings.HasPrefix(s, "--- FAIL:") {
						if _, ok := testHeaders[key]; !ok {
							testKeyOrder = append(testKeyOrder, key)
						}
						testHeaders[key] = outChunk
					} else if !strings.HasPrefix(s, "=== RUN") &&
						!strings.HasPrefix(s, "=== PAUSE") &&
						!strings.HasPrefix(s, "=== CONT") &&
						!strings.HasPrefix(s, "--- PASS:") &&
						!strings.HasPrefix(s, "--- SKIP:") {
						if _, ok := testBodies[key]; !ok {
							testKeyOrder = append(testKeyOrder, key)
						}
						testBodies[key] = append(testBodies[key], outChunk)
					}
				}
			case goTestActionPause:
				st.rec.PauseEventsSeen++
				sawParallel[key] = true
			case goTestActionCont:
				sawParallel[key] = true
			case goTestActionFail:
				st.failed = append(st.failed, testName)
				dur := "0.00s"
				var elapsedMS int64
				if elapsed, ok := ev["Elapsed"].(float64); ok {
					dur = fmt.Sprintf("%.2fs", elapsed)
					elapsedMS = int64(math.Round(elapsed * 1000.0))
				}
				if completedTests[pkg] == nil {
					completedTests[pkg] = make(map[string]profile.TestProfileEntry)
				}
				if _, seen := completedTests[pkg][testName]; !seen {
					testOrder[pkg] = append(testOrder[pkg], testName)
				}
				completedTests[pkg][testName] = profile.TestProfileEntry{
					Package:   pkg,
					Test:      testName,
					ElapsedMS: elapsedMS,
					Parallel:  sawParallel[key],
				}
				header, ok := testHeaders[key]
				if !ok {
					header = fmt.Sprintf("--- FAIL: %s (%s)\n", testName, dur)
				} else {
					delete(testHeaders, key)
				}
				st.chunks = append(st.chunks, header)
				if body, bok := testBodies[key]; bok {
					st.chunks = append(st.chunks, body...)
					delete(testBodies, key)
				}
			case goTestActionPass, goTestActionSkip:
				var elapsedMS int64
				if elapsed, ok := ev["Elapsed"].(float64); ok {
					elapsedMS = int64(math.Round(elapsed * 1000.0))
				}
				if completedTests[pkg] == nil {
					completedTests[pkg] = make(map[string]profile.TestProfileEntry)
				}
				if _, seen := completedTests[pkg][testName]; !seen {
					testOrder[pkg] = append(testOrder[pkg], testName)
				}
				completedTests[pkg][testName] = profile.TestProfileEntry{
					Package:   pkg,
					Test:      testName,
					ElapsedMS: elapsedMS,
					Parallel:  sawParallel[key],
				}
				delete(testHeaders, key)
				delete(testBodies, key)
			}
		} else {
			switch action {
			case "output":
				if hasOut {
					if strings.Contains(outChunk, "(cached)") {
						st.rec.Cached = true
					}
					st.chunks = append(st.chunks, outChunk)
				}
			case goTestActionPass, goTestActionFail, goTestActionSkip:
				if elapsed, ok := ev["Elapsed"].(float64); ok {
					st.rec.ElapsedMS = int64(math.Round(elapsed * 1000.0))
				}
				passed := action != goTestActionFail
				st.rec.Passed = &passed
			}
		}
	}

	knownPkgs := make(map[string]bool, len(results))
	for pkg := range results {
		knownPkgs[pkg] = true
	}
	sigquitByPkg := make(map[string][]string)
	for _, c := range ExtractSigquitCases(stdout, knownPkgs) {
		sigquitByPkg[c.Package] = append(sigquitByPkg[c.Package], c.Name)
	}
	for pkg := range sigquitByPkg {
		st := getOrCreate(pkg)
		if st.rec.Passed == nil || *st.rec.Passed {
			passed := false
			st.rec.Passed = &passed
		}
	}

	outMap := make(map[string]PackageTestResult, len(results))
	var textChunks []string
	textChunks = append(textChunks, nonPkgChunks...)

	seenFlush := make(map[testKey]bool)
	for _, pkg := range pkgOrder {
		st := results[pkg]
		normalFailed := LeafFailedTests(st.failed)
		sqFailed := sigquitByPkg[pkg]
		combined := make([]string, 0, len(sqFailed)+len(normalFailed))
		combined = append(combined, sqFailed...)
		combined = append(combined, normalFailed...)
		st.rec.FailedTests = dedupeStrings(combined)
		if st.rec.Passed != nil && !*st.rec.Passed {
			for _, key := range testKeyOrder {
				if key.pkg != pkg || seenFlush[key] {
					continue
				}
				seenFlush[key] = true
				if header, ok := testHeaders[key]; ok {
					st.chunks = append(st.chunks, header)
					delete(testHeaders, key)
				}
				if body, ok := testBodies[key]; ok {
					st.chunks = append(st.chunks, body...)
					delete(testBodies, key)
				}
			}
		}
		for _, name := range testOrder[pkg] {
			entry := completedTests[pkg][name]
			entry.Cached = st.rec.Cached
			if sawParallel[testKey{pkg: pkg, test: name}] {
				entry.Parallel = true
			}
			st.rec.Tests = append(st.rec.Tests, entry)
		}
		outMap[pkg] = st.rec
		textChunks = append(textChunks, st.chunks...)
	}
	return outMap, strings.Join(textChunks, "")
}

// FormatProgressEvent returns a short progress line for a completed test or package JSON event.
func FormatProgressEvent(line string) (string, bool) {
	stripped := strings.TrimLeft(line, " \t\r\n")
	if !strings.HasPrefix(stripped, "{") {
		return "", false
	}
	var ev map[string]any
	if err := json.Unmarshal([]byte(stripped), &ev); err != nil || ev == nil {
		return "", false
	}
	action, _ := ev["Action"].(string)
	if action != goTestActionPass && action != goTestActionFail && action != goTestActionSkip {
		return "", false
	}
	pkg, _ := ev["Package"].(string)
	if pkg == "" {
		return "", false
	}
	dur := ""
	if elapsed, ok := ev["Elapsed"].(float64); ok {
		dur = fmt.Sprintf(" (%.2fs)", elapsed)
	}
	if testName, ok := ev["Test"].(string); ok && testName != "" {
		return fmt.Sprintf("go-affected: %s %s %s%s\n", action, pkg, testName, dur), true
	}
	return fmt.Sprintf("go-affected: %s %s%s\n", action, pkg, dur), true
}

// EvidencePackage represents one package entry in go-affected evidence JSON.
type EvidencePackage struct {
	ImportPath string `json:"import_path"`
	Module     string `json:"module"`
	Reason     string `json:"reason"`
	ElapsedMS  int64  `json:"elapsed_ms"`
	Cached     bool   `json:"cached"`
	Reused     bool   `json:"reused,omitempty"`
	// Shards and CachedShards count the package's test processes and how many were cache hits.
	Shards       int       `json:"shards,omitempty"`
	CachedShards int       `json:"cached_shards,omitempty"`
	Tests        *[]string `json:"tests,omitempty"`
}

// Evidence is the go-affected evidence JSON payload.
type Evidence struct {
	Mode        string            `json:"mode"`
	SelectionMs int64             `json:"selection_ms"`
	SlotWaitMs  int64             `json:"slot_wait_ms"`
	Packages    []EvidencePackage `json:"packages"`
}

// FormatEvidencePackage builds an EvidencePackage from a SelectedPackage and execution metrics.
func FormatEvidencePackage(item SelectedPackage, elapsedMS int64, cached bool, reused bool) EvidencePackage {
	ep := EvidencePackage{
		ImportPath: item.ImportPath,
		Module:     item.Module,
		Reason:     item.Reason,
		ElapsedMS:  elapsedMS,
		Cached:     cached,
		Reused:     reused,
	}
	if item.SelectedTests != nil {
		cp := make([]string, len(item.SelectedTests))
		copy(cp, item.SelectedTests)
		ep.Tests = &cp
	}
	return ep
}

// WriteEvidenceAtomic writes evidence JSON atomically to evPath, logging errors to stderr.
func WriteEvidenceAtomic(evPath string, evidence *Evidence) {
	if evPath == "" || evidence == nil {
		return
	}
	dir := filepath.Dir(evPath)
	base := filepath.Base(evPath)
	tmpPath := filepath.Join(dir, fmt.Sprintf(".%s.tmp.%d", base, os.Getpid()))
	raw, err := json.Marshal(evidence)
	if err != nil {
		fmt.Fprintf(os.Stderr, "go-affected: could not write evidence: %v\n", err)
		return
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(tmpPath, raw, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "go-affected: could not write evidence: %v\n", err)
		return
	}
	if err := os.Rename(tmpPath, evPath); err != nil {
		_ = os.Remove(tmpPath)
		fmt.Fprintf(os.Stderr, "go-affected: could not write evidence: %v\n", err)
	}
}

// WriteProfileAtomic writes CheckProfile JSON atomically to profilePath, logging errors to stderr.
func WriteProfileAtomic(profilePath string, p profile.CheckProfile) {
	if profilePath == "" {
		return
	}
	dir := filepath.Dir(profilePath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fmt.Fprintf(os.Stderr, "go-affected: could not write profile: %v\n", err)
		return
	}
	base := filepath.Base(profilePath)
	tmpPath := filepath.Join(dir, fmt.Sprintf(".%s.tmp.%d", base, os.Getpid()))
	raw, err := json.Marshal(p)
	if err != nil {
		fmt.Fprintf(os.Stderr, "go-affected: could not write profile: %v\n", err)
		return
	}
	raw = append(raw, '\n')
	if err := os.WriteFile(tmpPath, raw, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "go-affected: could not write profile: %v\n", err)
		return
	}
	if err := os.Rename(tmpPath, profilePath); err != nil {
		_ = os.Remove(tmpPath)
		fmt.Fprintf(os.Stderr, "go-affected: could not write profile: %v\n", err)
	}
}

// RunOptions configures RunSelectedTests.
type RunOptions struct {
	EvidencePath    string
	ProfilePath     string
	ProgressStream  io.Writer
	DisableProgress bool
	Graph           *Graph
	VerdictsIn      string
	VerdictsOut     string
	// Disabled lists tests to exclude from every selected package; nil excludes nothing.
	Disabled *DisabledTests
	// Landlock enables the Linux Landlock `go test -exec` sandbox when available.
	Landlock bool
	// LandlockAvailable overrides landlock.Available in tests; nil uses landlock.Available.
	LandlockAvailable func() bool
	// SharedVerdicts enables consulting and populating <git-common-dir>/tillr-gate/test-verdicts/
	// when Landlock is active (OQ-GC1 Option A). Writes are skipped when TILLR_RUN_ID is set.
	SharedVerdicts bool
	// TestVerdictsDir overrides the shared test-verdicts directory in tests.
	TestVerdictsDir string
	// DisableFailedOut writes contradicted pinned test selectors as JSON when set.
	DisableFailedOut string
	RunCommand       func(cmd []string, cwd string, env []string, onLine func(string)) (int, string, error)
	// InvocationWallTimeout overrides DefaultInvocationWallTimeout when > 0.
	InvocationWallTimeout time.Duration
	// InvocationMaxScratchBytes overrides DefaultInvocationMaxScratchBytes when > 0.
	InvocationMaxScratchBytes int64
	// ScratchPollInterval overrides DefaultScratchPollInterval when > 0.
	ScratchPollInterval time.Duration
	// ExePath overrides os.Executable() for -exec and -toolexec wrappers.
	ExePath string
}

// RunSelectedTests runs the selected Go test packages with sharding, caching,
// slot locking, subreaper guards, and optional cfix verdict reuse/recording.
func RunSelectedTests(root string, selection *Selection, opts RunOptions) (int, string, *Evidence, error) {
	resolvedRoot := resolvePath(root)
	selected := selection.Selected

	initialPackages := make([]EvidencePackage, 0, len(selected))
	for _, item := range selected {
		initialPackages = append(initialPackages, FormatEvidencePackage(item, 0, false, false))
	}
	initialEvidence := &Evidence{
		Mode:        "go-affected",
		SelectionMs: selection.SelectionMs,
		SlotWaitMs:  0,
		Packages:    initialPackages,
	}
	WriteEvidenceAtomic(opts.EvidencePath, initialEvidence)

	if len(selected) == 0 {
		verdictsWritable := opts.VerdictsOut != ""
		if verdictsWritable && opts.Landlock {
			llAvail := opts.LandlockAvailable
			if llAvail == nil {
				llAvail = landlock.Available
			}
			verdictsWritable = llAvail()
		}
		if verdictsWritable {
			_ = SavePackageVerdictsAtomic(opts.VerdictsOut, &PackageVerdicts{
				Schema:   1,
				Packages: map[string]PackageVerdictEntry{},
			})
		}
		if opts.ProfilePath != "" {
			WriteProfileAtomic(opts.ProfilePath, profile.CheckProfile{
				TopTests:    []profile.TestProfileEntry{},
				Parallelism: profile.ParallelismProfile{RunnerParallelLimit: 1},
				Builds:      profile.BuildsProfile{TestSubprocessBuilds: []profile.TestSubprocessBuild{}},
			})
		}
		return 0, "go-affected: no affected tillr Go test packages\n", initialEvidence, nil
	}

	llAvail := opts.LandlockAvailable
	if llAvail == nil {
		llAvail = landlock.Available
	}
	landlockActive := opts.Landlock && llAvail()
	sharedVerdictsActive := opts.SharedVerdicts && landlockActive
	canWriteShared := sharedVerdictsActive && ShouldWriteSharedVerdicts(landlockActive)
	verdictsWritable := opts.VerdictsOut != "" && (!opts.Landlock || landlockActive)

	durations := LoadDurations(resolvedRoot)
	edges, err := LoadEdges(resolvedRoot)
	if err != nil {
		return 1, "", initialEvidence, err
	}

	fallbackGraph := opts.Graph
	needsBuildsGraph := landlockActive && len(selected) > 0
	if (opts.VerdictsIn != "" || opts.VerdictsOut != "" || sharedVerdictsActive || needsBuildsGraph) && fallbackGraph == nil {
		fallbackGraph, err = LoadTillrGraph(resolvedRoot, nil)
		if err != nil {
			return 1, "", initialEvidence, err
		}
	}

	var tvStore *testverdicts.Store
	if sharedVerdictsActive {
		if opts.TestVerdictsDir != "" {
			tvStore = testverdicts.OpenDir(opts.TestVerdictsDir)
		} else if st, serr := testverdicts.Open(resolvedRoot); serr == nil {
			tvStore = st
		}
	}

	var priorVerdicts *PackageVerdicts
	if opts.VerdictsIn != "" {
		priorVerdicts = LoadPackageVerdictsFile(opts.VerdictsIn)
	}
	digestCache := NewVerdictDigestCache()
	digestCache.Disabled = opts.Disabled
	if selection.EdgeCache != nil {
		digestCache.EdgeCache = selection.EdgeCache
	}
	reusedIPs := make(map[string]bool)
	var activeSelected []SelectedPackage
	for _, item := range selected {
		if priorVerdicts != nil && fallbackGraph != nil &&
			PackageVerdictReusable(resolvedRoot, item.ImportPath, fallbackGraph, edges, priorVerdicts, item.SelectedTests, digestCache) {
			reusedIPs[item.ImportPath] = true
			continue
		}
		if tvStore != nil && fallbackGraph != nil {
			dig := ComputePackageVerdictDigest(resolvedRoot, item.ImportPath, fallbackGraph, edges, item.SelectedTests, digestCache)
			if ukey := testverdicts.UnitKey(dig, ""); ukey != "" {
				if ok, _, _ := tvStore.HasReusablePass(ukey); ok {
					reusedIPs[item.ImportPath] = true
					continue
				}
			}
		}
		activeSelected = append(activeSelected, item)
	}

	invocationDigest := func(item SelectedPackage, activeTests []string) *string {
		if !item.HasEdge {
			return nil
		}
		edge, ok := edges[item.ImportPath]
		if !ok {
			return item.EdgeDigest
		}
		rb := item.ResolvedBuilds
		if rb == nil {
			if len(edge.Builds) > 0 {
				if fallbackGraph == nil {
					if g, gerr := LoadTillrGraph(resolvedRoot, nil); gerr == nil {
						fallbackGraph = g
					}
				}
				if fallbackGraph != nil {
					rb = ResolveEdgeBuildsWithCache(resolvedRoot, edge, fallbackGraph.PkgInfo, digestCache.EdgeCache)
				} else {
					rb = &ResolvedBuilds{}
				}
			} else {
				rb = &ResolvedBuilds{}
			}
		}
		dig, derr := ComputeEdgeDigestWithCache(resolvedRoot, edge, nil, activeTests, rb, digestCache.EdgeCache)
		if derr != nil {
			return item.EdgeDigest
		}
		return &dig
	}

	baseEnv := BuildEnv()
	baseEnvMap := envSliceToMap(baseEnv)
	gitValues, err := GlobalGitConfig(baseEnv)
	if err != nil {
		return 1, "", initialEvidence, err
	}
	durable := storage.ResolveEphemeralDir(strings.TrimSpace(os.Getenv("YOLO_DURABLE_DIR")))
	_ = scratchclean.SweepStaleDirs(durable, []string{"go-affected-bincache-", "go-affected-linkcache-", "go-affected-sharded-bin-"}, time.Now(), scratchclean.DefaultStaleGrace)

	type invocation struct {
		module         string
		items          []SelectedPackage
		digest         *string
		runPattern     string
		hasPattern     bool
		skip           string
		scratchKey     string
		shard          *int
		shardTests     []string
		unitKey        string
		compiledBinary string
		binaryDigest   string
		compileErr     error
	}

	var invocations []invocation
	byMod := make(map[string][]SelectedPackage)
	maxShards := MaxShards(0)

	priorityUnitsAll := loadPriorityUnitsEnv()
	for _, item := range activeSelected {
		tests, _ := ScanPackageTests(resolvedRoot, item.DirRel, item.TestFiles)
		listedTop, listedSubs := opts.Disabled.Split(item.Module, item.ImportPath)
		if item.ImportPath == "./..." {
			listedTop, listedSubs = nil, nil
		}
		tests = withoutNames(tests, listedTop)
		hasEdgeTest := containsString(tests, "TestEdgeInputs")
		subSkip := subtestSkip(listedSubs)
		if item.SelectedTests != nil {
			var readerTests []string
			for _, t := range item.SelectedTests {
				if t != "TestEdgeInputs" {
					readerTests = append(readerTests, t)
				}
			}
			if kept := withoutNames(readerTests, listedTop); len(kept) == 0 && len(readerTests) > 0 {
				// Every selected test is listed: nothing is left to run in this package.
				continue
			} else {
				readerTests = kept
			}
			var topLevel []string
			var subtests []string
			for _, t := range readerTests {
				if strings.Contains(t, "/") {
					subtests = append(subtests, t)
				} else {
					topLevel = append(topLevel, t)
				}
			}

			pkgDurations := durations[item.ImportPath]
			subsetDurations := make(map[string]float64, len(topLevel))
			estTotal := 0.0
			for _, t := range topLevel {
				d := 1.0
				if pkgDurations != nil {
					if v, ok := pkgDurations[t]; ok {
						d = v
					} else {
						d = 0.1
					}
				}
				subsetDurations[t] = d
				estTotal += d
			}
			sum := sha256.Sum256([]byte(strings.Join(readerTests, "\x00")))
			subsetSig := hex.EncodeToString(sum[:])[:12]

			if len(topLevel) >= 2 && estTotal >= NarrowedShardDurationThreshold {
				shardCount := int(math.Ceil(estTotal / NarrowedShardDurationThreshold))
				if shardCount < 2 {
					shardCount = 2
				}
				if shardCount > len(topLevel) {
					shardCount = len(topLevel)
				}
				buckets := Assign(topLevel, subsetDurations, shardCount)
				for shardIdx, bucket := range buckets {
					if len(bucket) == 0 {
						continue
					}
					shardNames := make([]string, len(bucket))
					copy(shardNames, bucket)
					if hasEdgeTest {
						shardNames = append(shardNames, "TestEdgeInputs")
					}
					escaped := make([]string, len(shardNames))
					for i, t := range shardNames {
						escaped[i] = regexp.QuoteMeta(t)
					}
					pattern := "^(" + strings.Join(escaped, "|") + ")$"
					bsum := sha256.Sum256([]byte(strings.Join(bucket, "\x00")))
					bucketSig := hex.EncodeToString(bsum[:])[:12]
					var ukey string
					if tvStore != nil && fallbackGraph != nil {
						ukey = testverdicts.UnitKey(ComputePackageVerdictDigest(resolvedRoot, item.ImportPath, fallbackGraph, edges, bucket, digestCache), "")
					}
					invocations = append(invocations, invocation{
						module:     item.Module,
						items:      []SelectedPackage{item},
						digest:     invocationDigest(item, bucket),
						runPattern: pattern,
						hasPattern: true,
						skip:       subSkip,
						scratchKey: fmt.Sprintf("%s#tests-%s-shard-%d-%s", item.ImportPath, subsetSig, shardIdx, bucketSig),
						shardTests: bucket,
						unitKey:    ukey,
					})
				}
			} else if len(topLevel) > 0 {
				runNames := make([]string, len(topLevel))
				copy(runNames, topLevel)
				if hasEdgeTest {
					runNames = append(runNames, "TestEdgeInputs")
				}
				escaped := make([]string, len(runNames))
				for i, t := range runNames {
					escaped[i] = regexp.QuoteMeta(t)
				}
				pattern := "^(" + strings.Join(escaped, "|") + ")$"
				var ukey string
				if tvStore != nil && fallbackGraph != nil {
					ukey = testverdicts.UnitKey(ComputePackageVerdictDigest(resolvedRoot, item.ImportPath, fallbackGraph, edges, topLevel, digestCache), "")
				}
				invocations = append(invocations, invocation{
					module:     item.Module,
					items:      []SelectedPackage{item},
					digest:     invocationDigest(item, topLevel),
					runPattern: pattern,
					hasPattern: true,
					skip:       subSkip,
					scratchKey: fmt.Sprintf("%s#tests-%s", item.ImportPath, subsetSig),
					shardTests: topLevel,
					unitKey:    ukey,
				})
			}

			for subIdx, sub := range subtests {
				parts := strings.Split(sub, "/")
				for pi, part := range parts {
					parts[pi] = "^" + regexp.QuoteMeta(part) + "$"
				}
				subPattern := strings.Join(parts, "/")
				subSlice := []string{sub}
				var ukey string
				if tvStore != nil && fallbackGraph != nil {
					ukey = testverdicts.UnitKey(ComputePackageVerdictDigest(resolvedRoot, item.ImportPath, fallbackGraph, edges, subSlice, digestCache), "")
				}
				ssum := sha256.Sum256([]byte(sub))
				subSig := hex.EncodeToString(ssum[:])[:12]
				invocations = append(invocations, invocation{
					module:     item.Module,
					items:      []SelectedPackage{item},
					digest:     invocationDigest(item, subSlice),
					runPattern: subPattern,
					hasPattern: true,
					skip:       subSkip,
					scratchKey: fmt.Sprintf("%s#sub-%d-%s", item.ImportPath, subIdx, subSig),
					shardTests: subSlice,
					unitKey:    ukey,
				})
			}
		} else if item.ImportPath != "./..." {
			var nonEdge []string
			for _, t := range tests {
				if t != "TestEdgeInputs" {
					nonEdge = append(nonEdge, t)
				}
			}
			pkgDurations := durations[item.ImportPath]
			shardCount := 0
			if len(tests) >= ShardThreshold {
				if pkgDurations != nil {
					estTotal := 0.0
					for _, t := range nonEdge {
						d := 0.1
						if v, ok := pkgDurations[t]; ok {
							d = v
						}
						estTotal += d
					}
					shardCount = int(math.Ceil(estTotal / NarrowedShardDurationThreshold))
					if shardCount < 1 {
						shardCount = 1
					}
					if shardCount > len(nonEdge) {
						shardCount = len(nonEdge)
					}
				} else {
					shardCount = len(nonEdge) / 125
					if shardCount < MinShards {
						shardCount = MinShards
					}
					if shardCount > maxShards {
						shardCount = maxShards
					}
				}
			} else if len(nonEdge) >= 2 {
				estTotal := 0.0
				for _, t := range nonEdge {
					d := 1.0
					if pkgDurations != nil {
						if v, ok := pkgDurations[t]; ok {
							d = v
						} else {
							d = 0.1
						}
					}
					estTotal += d
				}
				if estTotal >= NarrowedShardDurationThreshold {
					shardCount = int(math.Ceil(estTotal / NarrowedShardDurationThreshold))
					if shardCount < 2 {
						shardCount = 2
					}
					if shardCount > len(nonEdge) {
						shardCount = len(nonEdge)
					}
				}
			}
			if shardCount >= 2 {
				buckets := Assign(nonEdge, durations[item.ImportPath], shardCount)
				for shardIdx, bucket := range buckets {
					if len(bucket) == 0 {
						continue
					}
					shardNames := make([]string, len(bucket))
					copy(shardNames, bucket)
					if hasEdgeTest {
						shardNames = append(shardNames, "TestEdgeInputs")
					}
					escaped := make([]string, len(shardNames))
					for i, t := range shardNames {
						escaped[i] = regexp.QuoteMeta(t)
					}
					pattern := "^(" + strings.Join(escaped, "|") + ")$"
					idxCopy := shardIdx
					var ukey string
					if tvStore != nil && fallbackGraph != nil {
						ukey = testverdicts.UnitKey(ComputePackageVerdictDigest(resolvedRoot, item.ImportPath, fallbackGraph, edges, bucket, digestCache), "")
					}
					invocations = append(invocations, invocation{
						module:     item.Module,
						items:      []SelectedPackage{item},
						digest:     invocationDigest(item, bucket),
						runPattern: pattern,
						hasPattern: true,
						skip:       subSkip,
						scratchKey: fmt.Sprintf("%s#shard-%d", item.ImportPath, shardIdx),
						shard:      &idxCopy,
						shardTests: bucket,
						unitKey:    ukey,
					})
				}
			} else {
				if top, wide := priorityTopTests(priorityUnitsAll, item.DirRel, item.ImportPath, nonEdge); len(top) > 0 && !wide {
					// Named priority tests run in a front invocation; the rest of the package
					// runs after it with those tests skipped.
					disabled := opts.Disabled.For(item.Module, item.ImportPath)
					runNames := append([]string(nil), top...)
					pattern := "^("
					for i, t := range runNames {
						if i > 0 {
							pattern += "|"
						}
						pattern += regexp.QuoteMeta(t)
					}
					pattern += ")$"
					invocations = append(invocations, invocation{
						module:     item.Module,
						items:      []SelectedPackage{item},
						digest:     invocationDigest(item, runNames),
						runPattern: pattern,
						hasPattern: true,
						skip:       fullSkip(disabled),
						scratchKey: item.ImportPath + "#priority",
						shardTests: runNames,
					})
					var restNames []string
					for _, t := range tests {
						if !slices.Contains(runNames, t) {
							restNames = append(restNames, t)
						}
					}
					if len(restNames) > 0 {
						invocations = append(invocations, invocation{
							module:     item.Module,
							items:      []SelectedPackage{item},
							digest:     invocationDigest(item, restNames),
							skip:       fullSkip(append(append([]string(nil), disabled...), runNames...)),
							scratchKey: item.ImportPath + "#rest",
							shardTests: restNames,
						})
					}
					continue
				}
				invocations = append(invocations, invocation{
					module:     item.Module,
					items:      []SelectedPackage{item},
					digest:     item.EdgeDigest,
					skip:       fullSkip(opts.Disabled.For(item.Module, item.ImportPath)),
					scratchKey: item.ImportPath,
				})
			}
		} else {
			byMod[item.Module] = append(byMod[item.Module], item)
		}
	}

	modKeys := make([]string, 0, len(byMod))
	for m := range byMod {
		modKeys = append(modKeys, m)
	}
	sort.Strings(modKeys)
	for _, mod := range modKeys {
		invocations = append(invocations, invocation{
			module:     mod,
			items:      byMod[mod],
			scratchKey: "module:" + mod,
		})
	}

	priorityCount := 0
	// TILLR_GATE_PRIORITY_UNITS: invocations covering a priority unit run first. Stable, so
	// the rest keep their order; with the variable unset nothing moves.
	if priorityUnits := loadPriorityUnitsEnv(); len(priorityUnits) > 0 {
		var front, rest []invocation
		for _, inv := range invocations {
			var tests []string
			if len(inv.items) == 1 {
				tests = inv.shardTests
			}
			prioritized := false
			for _, item := range inv.items {
				if invocationHasPriority(priorityUnits, item.DirRel, item.ImportPath, tests) {
					prioritized = true
					break
				}
			}
			if prioritized {
				front = append(front, inv)
			} else {
				rest = append(rest, inv)
			}
		}
		invocations = append(front, rest...)
		priorityCount = len(front)
	}

	stream := opts.ProgressStream
	if stream == nil && !opts.DisableProgress {
		stream = os.Stdout
	}
	var streamMu sync.Mutex
	emitProgress := func(line string) {
		if opts.DisableProgress || stream == nil {
			return
		}
		progress, ok := FormatProgressEvent(line)
		if !ok {
			return
		}
		streamMu.Lock()
		_, _ = io.WriteString(stream, progress)
		streamMu.Unlock()
	}

	type invResult struct {
		rc                   int
		readable             string
		waitMS               int64
		parsed               map[string]PackageTestResult
		sigquitCases         []TriageCase
		failCases            []TriageCase
		contradictedDisabled bool
		contradictionNotes   []string
		err                  error
		cancelled            bool
	}

	runCmd := opts.RunCommand

	var binCacheDir string
	if len(invocations) > 0 {
		if dir, binCacheCleanup, berr := scratchclean.MkdirTempLocked(durable, "go-affected-bincache-*"); berr == nil {
			binCacheDir = dir
			defer binCacheCleanup()
		}
	}

	var goCacheDir, goRootDir, goModCacheDir string
	exePath := opts.ExePath
	if landlockActive {
		goCacheDir, goRootDir, goModCacheDir = resolveGoToolchainEnv(baseEnvMap, resolvedRoot)
		if exePath == "" {
			if exe, eerr := os.Executable(); eerr == nil {
				exePath = exe
			}
		}
	}

	linkCacheExe := opts.ExePath
	if linkCacheExe == "" {
		if exe, eerr := os.Executable(); eerr == nil && !strings.HasSuffix(filepath.Base(exe), ".test") {
			linkCacheExe = exe
		}
	}
	pkgInvCount := make(map[string]int)
	for _, inv := range invocations {
		for _, item := range inv.items {
			if item.ImportPath != "./..." {
				pkgInvCount[item.ImportPath]++
			}
		}
	}
	var linkCacheRoot string
	pkgLinkCacheDirs := make(map[string]string)
	linkRemaining := make(map[string]int)
	if linkCacheExe != "" {
		if rootDir, linkCacheCleanup, lcErr := scratchclean.MkdirTempLocked(durable, "go-affected-linkcache-*"); lcErr == nil {
			linkCacheRoot = rootDir
			defer linkCacheCleanup()
			pkgSeq := 0
			for ip, n := range pkgInvCount {
				if n > 1 {
					dir := filepath.Join(linkCacheRoot, fmt.Sprintf("pkg-%d", pkgSeq))
					pkgSeq++
					if os.MkdirAll(dir, 0o755) == nil {
						pkgLinkCacheDirs[ip] = dir
						linkRemaining[ip] = n
					}
				}
			}
		}
	}
	var linkMu sync.Mutex
	hasLinkCache := len(pkgLinkCacheDirs) > 0
	releasePkgLinkCache := func(inv invocation) {
		if !hasLinkCache {
			return
		}
		linkMu.Lock()
		defer linkMu.Unlock()
		for _, item := range inv.items {
			ip := item.ImportPath
			if dir := pkgLinkCacheDirs[ip]; dir != "" {
				linkRemaining[ip]--
				if linkRemaining[ip] == 0 {
					_ = scratchclean.RemoveAllForce(dir)
					delete(linkRemaining, ip)
				}
			}
		}
	}

	var digestMu sync.Mutex
	unitKeyForItem := func(inv invocation, item SelectedPackage) string {
		if inv.unitKey != "" {
			return inv.unitKey
		}
		if fallbackGraph == nil || item.ImportPath == "./..." {
			return ""
		}
		testsForDigest := item.SelectedTests
		if len(inv.shardTests) > 0 {
			testsForDigest = inv.shardTests
		}
		digestMu.Lock()
		dig := ComputePackageVerdictDigest(resolvedRoot, item.ImportPath, fallbackGraph, edges, testsForDigest, digestCache)
		digestMu.Unlock()
		return testverdicts.UnitKeyWithBinary(dig, inv.binaryDigest, "")
	}

	if tvStore != nil && runCmd == nil {
		type shardedTarget struct {
			ip     string
			module string
		}
		targetSeen := make(map[string]bool)
		var shardedTargets []shardedTarget
		for _, inv := range invocations {
			if len(inv.items) != 1 {
				continue
			}
			ip := inv.items[0].ImportPath
			if ip == "./..." || pkgInvCount[ip] < 2 || targetSeen[ip] {
				continue
			}
			targetSeen[ip] = true
			shardedTargets = append(shardedTargets, shardedTarget{ip: ip, module: inv.module})
		}
		if len(shardedTargets) > 0 {
			type compiledPkg struct {
				binary string
				digest string
				err    error
			}
			compiledMap := make(map[string]compiledPkg, len(shardedTargets))
			binDir, shardedBinCleanup, bdErr := scratchclean.MkdirTempLocked(durable, "go-affected-sharded-bin-*")
			if bdErr == nil {
				defer shardedBinCleanup()
			}
			var compileMu sync.Mutex
			runAffectedJobs(len(shardedTargets), func(idx int) {
				tgt := shardedTargets[idx]
				if bdErr != nil {
					compileMu.Lock()
					compiledMap[tgt.ip] = compiledPkg{err: bdErr}
					compileMu.Unlock()
					return
				}
				binPath := filepath.Join(binDir, fmt.Sprintf("pkg-%d.test", idx))
				modDir := filepath.Join(resolvedRoot, filepath.FromSlash(tgt.module))
				dig, cerr := compileGoAffectedTestBinary(modDir, tgt.ip, binPath, baseEnvMap)
				compileMu.Lock()
				compiledMap[tgt.ip] = compiledPkg{binary: binPath, digest: dig, err: cerr}
				compileMu.Unlock()
			})

			for i := range invocations {
				if len(invocations[i].items) != 1 {
					continue
				}
				ip := invocations[i].items[0].ImportPath
				cp, ok := compiledMap[ip]
				if !ok {
					continue
				}
				if cp.err != nil {
					invocations[i].compileErr = cp.err
					continue
				}
				invocations[i].compiledBinary = cp.binary
				invocations[i].binaryDigest = cp.digest
				if fallbackGraph != nil {
					testsForDigest := invocations[i].items[0].SelectedTests
					if len(invocations[i].shardTests) > 0 {
						testsForDigest = invocations[i].shardTests
					}
					dig := ComputePackageVerdictDigest(resolvedRoot, ip, fallbackGraph, edges, testsForDigest, digestCache)
					invocations[i].unitKey = testverdicts.UnitKeyWithBinary(dig, cp.digest, "")
				}
			}
		}
	}

	type contradictionFailure struct {
		Selector  string `json:"selector"`
		FirstLine string `json:"first_line,omitempty"`
		Output    string `json:"output,omitempty"`
		Key       string `json:"-"`
	}
	var contraMu sync.Mutex
	var contraDisabled []contradictionFailure

	runOne := func(inv invocation) invResult {
		if inv.compileErr != nil {
			return invResult{rc: 1, readable: inv.compileErr.Error() + "\n", err: inv.compileErr}
		}
		if tvStore != nil && inv.unitKey != "" && len(inv.items) == 1 {
			if ok, _, _ := tvStore.HasReusablePass(inv.unitKey); ok {
				passed := true
				return invResult{
					rc: 0,
					parsed: map[string]PackageTestResult{
						inv.items[0].ImportPath: {
							Passed: &passed,
							Cached: true,
						},
					},
				}
			}
		}
		var cmd []string
		useCompiled := inv.compiledBinary != "" && runCmd == nil
		if !useCompiled {
			cmd = []string{"go", "test", "-json", "-ldflags=-s -w", "-vet=off", "-timeout", "0", "-p", "1", "-parallel", "1"}
			if inv.hasPattern {
				cmd = append(cmd, "-run", inv.runPattern)
			}
			if inv.skip != "" {
				cmd = append(cmd, "-skip", inv.skip)
			}
		}

		var waitMS int64
		scratchDir, _, releaseScratch, err := AcquireInvocationScratch(durable, inv.scratchKey)
		if err != nil {
			return invResult{rc: 1, readable: err.Error() + "\n", err: err}
		}
		defer releaseScratch()
		if landlockActive && exePath != "" {
			shortDir, cleanup, err := landlock.AcquireShortScratch(scratchDir)
			if err != nil {
				return invResult{rc: 1, readable: err.Error() + "\n", err: err}
			}
			defer cleanup()
			scratchDir = shortDir
		}

		envMap := BypassGitShimEnv(baseEnvMap, scratchDir)
		envMap["GOMAXPROCS"] = "2"
		userenv.Apply(envMap, scratchDir)
		gitconfig, gerr := WritePrivateGitconfig(scratchDir, gitValues, envMapToSlice(envMap))
		if gerr != nil {
			return invResult{rc: 1, readable: gerr.Error() + "\n", err: gerr}
		}
		envMap["GIT_CONFIG_GLOBAL"] = gitconfig
		if inv.digest != nil {
			envMap["TILLR_GATE_EDGE_INPUTS"] = *inv.digest
		} else {
			delete(envMap, "TILLR_GATE_EDGE_INPUTS")
		}
		if binCacheDir != "" {
			envMap[testbin.CacheDirEnv] = binCacheDir
		} else {
			delete(envMap, testbin.CacheDirEnv)
		}
		if !useCompiled && len(inv.items) == 1 && linkCacheExe != "" {
			if linkDir := pkgLinkCacheDirs[inv.items[0].ImportPath]; linkDir != "" {
				envMap[linkcache.DirEnv] = linkDir
				envMap[linkcache.CopyOnHitEnv] = "1"
				cmd = append(cmd, "-toolexec", linkcache.QuotedCommand(linkCacheExe))
			} else {
				delete(envMap, linkcache.DirEnv)
				delete(envMap, linkcache.CopyOnHitEnv)
			}
		} else {
			delete(envMap, linkcache.DirEnv)
			delete(envMap, linkcache.CopyOnHitEnv)
		}
		if landlockActive && exePath != "" {
			invGoCache := envMap["GOCACHE"]
			if invGoCache == "" {
				invGoCache = goCacheDir
			}
			// Pin GOCACHE before ApplySandboxEnv redirects XDG_CACHE_HOME into
			// the private scratch, otherwise `go test` resolves GOCACHE under
			// the empty scratch XDG_CACHE_HOME and cold-compiles stdlib.
			if envMap["GOCACHE"] == "" && invGoCache != "" {
				envMap["GOCACHE"] = invGoCache
			}
			policyItems := inv.items
			if len(inv.shardTests) > 0 && len(inv.items) == 1 {
				itemCopy := inv.items[0]
				itemCopy.SelectedTests = inv.shardTests
				policyItems = []SelectedPackage{itemCopy}
			}
			notifyDir := strings.TrimSpace(envMap["TILLR_NOTIFY_DIR"])
			pol := buildInvocationLandlockPolicy(
				resolvedRoot, inv.module, policyItems, edges, fallbackGraph,
				scratchDir, notifyDir, binCacheDir, invGoCache, goRootDir, goModCacheDir, landlock.ResolveUVCacheDir(envMap), envMap["PATH"], exePath,
			)
			if notifyDir != "" && slices.Contains(pol.ReadWrite, filepath.Clean(notifyDir)) {
				_ = os.MkdirAll(notifyDir, 0o700)
			}
			if useCompiled {
				pol.ReadOnly = append(pol.ReadOnly, inv.compiledBinary)
				pol.ReadDirOnly = append(pol.ReadDirOnly, filepath.Dir(inv.compiledBinary))
			}
			polPath := filepath.Join(scratchDir, landlock.PolicyFileName)
			if perr := landlock.WritePolicy(polPath, pol); perr != nil {
				return invResult{rc: 1, readable: perr.Error() + "\n", err: perr}
			}
			envMap[landlock.PolicyEnv] = polPath
			landlock.ApplySandboxEnv(envMap, scratchDir)
			if !strings.Contains(envMap["GOFLAGS"], "-buildvcs=") {
				envMap["GOFLAGS"] = strings.TrimSpace(envMap["GOFLAGS"] + " -buildvcs=false")
			}
			if !useCompiled {
				cmd = append(cmd, "-exec", landlock.QuotedExecCommand(exePath))
			}
		}
		if useCompiled {
			pkgPath := inv.items[0].ImportPath
			cmd = []string{"go", "tool", "test2json", "-t", "-p", pkgPath}
			if landlockActive && exePath != "" {
				cmd = append(cmd, exePath, landlock.ExecFace)
			}
			cmd = append(cmd, inv.compiledBinary, "-test.v=test2json", "-test.count=1", "-test.timeout=0", "-test.parallel=1")
			if inv.hasPattern {
				cmd = append(cmd, "-test.run="+inv.runPattern)
			}
			if inv.skip != "" {
				cmd = append(cmd, "-test.skip="+inv.skip)
			}
		} else {
			for _, item := range inv.items {
				cmd = append(cmd, item.ImportPath)
			}
		}
		envSlice := envMapToSlice(envMap)

		var rc int
		var stdout string
		var rerr error
		invCwd := filepath.Join(resolvedRoot, filepath.FromSlash(inv.module))
		if useCompiled && len(inv.items) == 1 && inv.items[0].DirRel != "" {
			invCwd = filepath.Join(resolvedRoot, filepath.FromSlash(inv.items[0].DirRel))
		}
		if runCmd != nil {
			rc, stdout, rerr = runCmd(cmd, invCwd, envSlice, emitProgress)
		} else {
			guardOpts := DefaultGuardOptions(scratchDir)
			if opts.InvocationWallTimeout > 0 {
				guardOpts.WallTimeout = opts.InvocationWallTimeout
			}
			if opts.InvocationMaxScratchBytes > 0 {
				guardOpts.MaxScratchBytes = opts.InvocationMaxScratchBytes
			}
			if opts.ScratchPollInterval > 0 {
				guardOpts.ScratchPollInterval = opts.ScratchPollInterval
			}
			rc, stdout, rerr = RunGuardedCommandBounded(cmd, invCwd, envSlice, emitProgress, guardOpts)
		}
		if rerr != nil && stdout == "" {
			stdout = rerr.Error() + "\n"
		}
		parsed, readable := ParseGoTestJSON(stdout)
		known := make(map[string]bool, len(parsed))
		for p := range parsed {
			known[p] = true
		}
		sigquitCases := ExtractSigquitCases(stdout, known)
		failCases := ExtractFailCases(readable, parsed)
		res := invResult{
			rc:           rc,
			readable:     readable,
			waitMS:       waitMS,
			parsed:       parsed,
			sigquitCases: sigquitCases,
			failCases:    failCases,
		}
		if canWriteShared && tvStore != nil {
			invOutcome := checkresult.Classify(checkresult.Observation{
				Check:    "go-affected",
				Source:   checkresult.BinaryProgram,
				ExitCode: &rc,
			}).Outcome
			allPinnedContradicted := invOutcome != checkresult.Pass && len(inv.items) > 0
			for _, item := range inv.items {
				ukey := unitKeyForItem(inv, item)
				if ukey == "" {
					allPinnedContradicted = false
					continue
				}
				rec, ok := parsed[item.ImportPath]
				if invOutcome == checkresult.Pass && ok && rec.Passed != nil && *rec.Passed && len(rec.FailedTests) == 0 {
					_ = tvStore.RecordPass(ukey, testverdicts.Verdict{
						Context:      "go-affected",
						Module:       item.Module,
						Package:      item.ImportPath,
						BinaryDigest: inv.binaryDigest,
						Tests:        inv.shardTests,
						Disabled:     opts.Disabled.For(item.Module, item.ImportPath),
						Landlock:     true,
					})
					continue
				}
				if invOutcome != checkresult.Pass || !ok || (rec.Passed != nil && !*rec.Passed) || len(rec.FailedTests) > 0 {
					contradicted, _ := tvStore.RecordFail(ukey, testverdicts.Verdict{
						Context:      "go-affected",
						Module:       item.Module,
						Package:      item.ImportPath,
						BinaryDigest: inv.binaryDigest,
						Tests:        inv.shardTests,
						Disabled:     opts.Disabled.For(item.Module, item.ImportPath),
						Landlock:     true,
					})
					if !contradicted || len(rec.FailedTests) == 0 {
						allPinnedContradicted = false
					}
					if contradicted {
						if len(rec.FailedTests) > 0 {
							for _, ft := range rec.FailedTests {
								sel := fmt.Sprintf("go-test:%s:%s:%s", item.Module, item.ImportPath, ft)
								res.contradictionNotes = append(res.contradictionNotes,
									fmt.Sprintf("go-affected: contradiction disabled %s (pass+fail on unit key %s)\n", sel, ukey))
								contraMu.Lock()
								contraDisabled = append(contraDisabled, contradictionFailure{
									Selector: sel,
									Output:   readable,
									Key:      ukey,
								})
								contraMu.Unlock()
							}
						} else {
							res.contradictionNotes = append(res.contradictionNotes,
								fmt.Sprintf("go-affected: contradiction on %s (pass+fail on unit key %s)\n", item.ImportPath, ukey))
						}
					}
				}
			}
			if allPinnedContradicted && len(res.contradictionNotes) > 0 {
				res.contradictedDisabled = true
			}
		}
		return res
	}

	// Incremental flush: write the passing verdicts after each package completes, so a gate
	// cancelled mid-run (SIGTERM) keeps every package that already passed.
	var flushMu sync.Mutex
	incrVerdicts := &PackageVerdicts{Schema: 1, Packages: make(map[string]PackageVerdictEntry)}
	incrEnabled := verdictsWritable && fallbackGraph != nil
	pendingInvs := make(map[string]int)
	pkgBroken := make(map[string]bool)
	itemByIP := make(map[string]SelectedPackage)
	if incrEnabled {
		for _, item := range selected {
			itemByIP[item.ImportPath] = item
		}
		for _, inv := range invocations {
			for _, item := range inv.items {
				if item.ImportPath != "./..." {
					pendingInvs[item.ImportPath]++
				}
			}
		}
		flushMu.Lock()
		for _, item := range selected {
			if reusedIPs[item.ImportPath] && item.ImportPath != "./..." {
				RecordPackageVerdict(resolvedRoot, item.ImportPath, fallbackGraph, edges, incrVerdicts, item.SelectedTests, digestCache)
			}
		}
		_ = SavePackageVerdictsAtomic(opts.VerdictsOut, incrVerdicts)
		flushMu.Unlock()
	}
	flushInvocation := func(inv invocation, res invResult) {
		if !incrEnabled {
			return
		}
		flushMu.Lock()
		defer flushMu.Unlock()
		changed := false
		for _, item := range inv.items {
			ip := item.ImportPath
			if ip == "./..." {
				continue
			}
			rec, ok := res.parsed[ip]
			if res.rc != 0 || !ok || rec.Passed == nil || !*rec.Passed || len(rec.FailedTests) > 0 {
				pkgBroken[ip] = true
			}
			pendingInvs[ip]--
			if pendingInvs[ip] == 0 && !pkgBroken[ip] {
				digestMu.Lock()
				RecordPackageVerdict(resolvedRoot, ip, fallbackGraph, edges, incrVerdicts, itemByIP[ip].SelectedTests, digestCache)
				digestMu.Unlock()
				changed = true
			}
		}
		if changed {
			_ = SavePackageVerdictsAtomic(opts.VerdictsOut, incrVerdicts)
		}
	}

	invocationFailed := func(res invResult) bool {
		if res.contradictedDisabled {
			return false
		}
		if res.err != nil || res.rc != 0 {
			return true
		}
		for _, rec := range res.parsed {
			if (rec.Passed != nil && !*rec.Passed) || len(rec.FailedTests) > 0 {
				return true
			}
		}
		return false
	}

	results := make([]invResult, len(invocations))
	// runInvocation runs one invocation and reports whether it failed.
	runInvocation := func(idx int) bool {
		results[idx] = runOne(invocations[idx])
		releasePkgLinkCache(invocations[idx])
		flushInvocation(invocations[idx], results[idx])
		return invocationFailed(results[idx])
	}
	// The priority invocations (the first priorityCount) form a first round that finishes before
	// the ordinary round starts. Under TILLR_GATE_FAIL_FAST a failure cancels every invocation
	// not yet started, in the same round and in the later one. With both variables unset there
	// is one round, run as before.
	failFast := failFastFromEnv()
	stopped := false
	for _, round := range [][2]int{{0, priorityCount}, {priorityCount, len(invocations)}} {
		lo, hi := round[0], round[1]
		if hi <= lo {
			continue
		}
		if stopped {
			for idx := lo; idx < hi; idx++ {
				results[idx].cancelled = true
			}
			continue
		}
		if !failFast {
			runAffectedJobs(hi-lo, func(i int) { runInvocation(lo + i) })
			continue
		}
		started := runAffectedJobsFailFast(hi-lo, func(i int) bool { return runInvocation(lo + i) })
		for i, ok := range started {
			if !ok {
				results[lo+i].cancelled = true
			} else if invocationFailed(results[lo+i]) {
				stopped = true
			}
		}
	}

	var outputs []string
	pkgShards := make(map[string][]PackageTestResult)
	pkgSigquitTests := make(map[string][]string)
	pkgFailedTests := make(map[string][]string)
	var failedPkgsOrder []string
	failedPkgsSet := make(map[string]bool)
	var allSigquitCases []TriageCase
	var allFailCases []TriageCase
	pkgLocations := make(map[string][2]string)
	for _, item := range selected {
		ip := item.ImportPath
		mod := item.Module
		if ip == "./..." || mod == "" || item.DirRel == "" {
			continue
		}
		rel, err := filepath.Rel(filepath.FromSlash(mod), filepath.FromSlash(item.DirRel))
		if err != nil {
			continue
		}
		rel = filepath.ToSlash(rel)
		pkgRel := "."
		if rel != "." {
			pkgRel = "./" + rel
		}
		pkgLocations[ip] = [2]string{mod, pkgRel}
	}
	var maxSlotWaitMS int64
	rcAll := 0

	recordFailedPkg := func(pkgName string, tests []string, sigquitTests []string) {
		if !failedPkgsSet[pkgName] {
			failedPkgsSet[pkgName] = true
			failedPkgsOrder = append(failedPkgsOrder, pkgName)
		}
		if len(sigquitTests) > 0 {
			sqBucket := pkgSigquitTests[pkgName]
			for _, name := range sigquitTests {
				if !containsString(sqBucket, name) {
					sqBucket = append(sqBucket, name)
				}
			}
			pkgSigquitTests[pkgName] = sqBucket
		}
		bucket := pkgFailedTests[pkgName]
		for _, name := range tests {
			if !containsString(bucket, name) {
				bucket = append(bucket, name)
			}
		}
		pkgFailedTests[pkgName] = bucket
	}

	// incompletePkgs names packages with an invocation that TILLR_GATE_FAIL_FAST cancelled. Such a
	// package never ran every shard, so its reported shards must not record a reusable pass.
	incompletePkgs := map[string]bool{}
	for i, inv := range invocations {
		if results[i].cancelled {
			for _, item := range inv.items {
				incompletePkgs[item.ImportPath] = true
			}
		}
	}

	for i, inv := range invocations {
		res := results[i]
		if res.cancelled {
			// TILLR_GATE_FAIL_FAST cancelled this invocation before it started: it neither passed nor failed.
			continue
		}
		for _, note := range res.contradictionNotes {
			outputs = append(outputs, note)
		}
		if res.waitMS > maxSlotWaitMS {
			maxSlotWaitMS = res.waitMS
		}
		if res.contradictedDisabled {
			continue
		}
		invRecordedFailure := false
		invSigquitByPkg := make(map[string][]string)
		for _, c := range res.sigquitCases {
			invSigquitByPkg[c.Package] = append(invSigquitByPkg[c.Package], c.Name)
		}
		for pkgName, rec := range res.parsed {
			pkgShards[pkgName] = append(pkgShards[pkgName], rec)
			if (rec.Passed != nil && !*rec.Passed) || len(rec.FailedTests) > 0 {
				recordFailedPkg(pkgName, rec.FailedTests, invSigquitByPkg[pkgName])
				invRecordedFailure = true
			}
		}
		if res.rc != 0 {
			rcAll = res.rc
			outputs = append(outputs, res.readable)
			allSigquitCases = append(allSigquitCases, res.sigquitCases...)
			allFailCases = append(allFailCases, res.failCases...)
			if !invRecordedFailure {
				for _, item := range inv.items {
					pkgLabel := item.ImportPath
					if pkgLabel == "./..." {
						pkgLabel = inv.module
					}
					recordFailedPkg(pkgLabel, nil, nil)
				}
			}
		}
	}

	if len(contraDisabled) > 0 {
		if opts.DisableFailedOut != "" {
			// The trunk proof consumes this file directly.
			if raw, merr := json.Marshal(contraDisabled); merr == nil {
				_ = os.WriteFile(opts.DisableFailedOut, append(raw, '\n'), 0o644)
			}
		}
		// Every run that detected the flip also publishes it beside the verdicts so the drain
		// disables and files the repair (D-GR21) even when the run is a landing gate or replay.
		byKey := map[string][]testverdicts.ContradictedTest{}
		for _, c := range contraDisabled {
			byKey[c.Key] = append(byKey[c.Key], testverdicts.ContradictedTest{Selector: c.Selector, FirstLine: c.FirstLine, Output: c.Output})
		}
		for key, tests := range byKey {
			if perr := tvStore.PublishContradiction(key, tests); perr != nil {
				fmt.Fprintf(os.Stderr, "go-affected: cannot publish contradiction: %v\n", perr)
			}
		}
	}

	packagesEvidence := make([]EvidencePackage, 0, len(selected))
	cachedCount := 0
	for _, item := range selected {
		ip := item.ImportPath
		if reusedIPs[ip] {
			packagesEvidence = append(packagesEvidence, FormatEvidencePackage(item, 0, true, true))
			cachedCount++
			continue
		}
		shardsList := pkgShards[ip]
		var maxElapsed int64
		allCached := len(shardsList) > 0
		cachedShards := 0
		for _, s := range shardsList {
			if s.ElapsedMS > maxElapsed {
				maxElapsed = s.ElapsedMS
			}
			if !s.Cached {
				allCached = false
			} else {
				cachedShards++
			}
		}
		if allCached {
			cachedCount++
		}
		ep := FormatEvidencePackage(item, maxElapsed, allCached, false)
		ep.Shards, ep.CachedShards = len(shardsList), cachedShards
		packagesEvidence = append(packagesEvidence, ep)
	}

	if verdictsWritable && fallbackGraph != nil {
		outVerdicts := &PackageVerdicts{
			Schema:   1,
			Packages: make(map[string]PackageVerdictEntry),
		}
		for _, item := range selected {
			ip := item.ImportPath
			if ip == "./..." || failedPkgsSet[ip] || incompletePkgs[ip] {
				continue
			}
			if !reusedIPs[ip] {
				shardsList := pkgShards[ip]
				if len(shardsList) == 0 {
					continue
				}
				allPassed := true
				for _, s := range shardsList {
					if s.Passed == nil || !*s.Passed || len(s.FailedTests) > 0 {
						allPassed = false
						break
					}
				}
				if !allPassed {
					continue
				}
			}
			RecordPackageVerdict(resolvedRoot, ip, fallbackGraph, edges, outVerdicts, item.SelectedTests, digestCache)
		}
		_ = SavePackageVerdictsAtomic(opts.VerdictsOut, outVerdicts)
	}

	evidence := &Evidence{
		Mode:        "go-affected",
		SelectionMs: selection.SelectionMs,
		SlotWaitMs:  maxSlotWaitMS,
		Packages:    packagesEvidence,
	}
	WriteEvidenceAtomic(opts.EvidencePath, evidence)
	if opts.ProfilePath != "" {
		allTests := []profile.TestProfileEntry{}
		pauseEventsSeen := 0
		parallelTests := 0
		for i, inv := range invocations {
			for _, rec := range results[i].parsed {
				pauseEventsSeen += rec.PauseEventsSeen
				for _, t := range rec.Tests {
					if inv.shard != nil {
						s := *inv.shard
						t.Shard = &s
					}
					if t.Parallel {
						parallelTests++
					}
					allTests = append(allTests, t)
				}
			}
		}
		sort.Slice(allTests, func(i, j int) bool {
			if allTests[i].ElapsedMS != allTests[j].ElapsedMS {
				return allTests[i].ElapsedMS > allTests[j].ElapsedMS
			}
			if allTests[i].Package != allTests[j].Package {
				return allTests[i].Package < allTests[j].Package
			}
			return allTests[i].Test < allTests[j].Test
		})
		totalTests := len(allTests)
		serialTests := totalTests - parallelTests
		if serialTests < 0 {
			serialTests = 0
		}
		WriteProfileAtomic(opts.ProfilePath, profile.CheckProfile{
			TopTests: allTests,
			Parallelism: profile.ParallelismProfile{
				TotalTests:          totalTests,
				ParallelTests:       parallelTests,
				SerialTests:         serialTests,
				PauseEventsSeen:     pauseEventsSeen,
				RunnerParallelLimit: 1,
			},
			Builds: profile.BuildsProfile{
				GoBuildInvocations:   len(invocations),
				CachedPackages:       cachedCount,
				UncachedPackages:     len(selected) - cachedCount,
				TestSubprocessBuilds: []profile.TestSubprocessBuild{},
			},
		})
	}

	reusedNote := ""
	if len(reusedIPs) > 0 {
		reusedNote = fmt.Sprintf(", %d reused", len(reusedIPs))
	}
	summary := fmt.Sprintf(
		"go-affected: %d package(s) (%d cached%s, selection %dms, slot_wait %dms)\n",
		len(selected), cachedCount, reusedNote, selection.SelectionMs, maxSlotWaitMS,
	)
	var triageBlock string
	var failureSummary string
	if rcAll != 0 {
		var orderedPkgTests []FailedPackage
		for _, pkgName := range failedPkgsOrder {
			sq := pkgSigquitTests[pkgName]
			ft := pkgFailedTests[pkgName]
			combined := make([]string, 0, len(sq)+len(ft))
			combined = append(combined, sq...)
			combined = append(combined, ft...)
			orderedPkgTests = append(orderedPkgTests, FailedPackage{
				Package: pkgName,
				Tests:   dedupeStrings(combined),
			})
		}

		type caseKey struct {
			pkg  string
			name string
		}
		var triageCases []TriageCase
		seenCases := make(map[caseKey]bool)
		for _, c := range allSigquitCases {
			key := caseKey{pkg: c.Package, name: c.Name}
			if !seenCases[key] {
				seenCases[key] = true
				triageCases = append(triageCases, c)
			}
		}
		for _, c := range allFailCases {
			key := caseKey{pkg: c.Package, name: c.Name}
			if !seenCases[key] {
				seenCases[key] = true
				triageCases = append(triageCases, c)
			}
		}
		for _, fp := range orderedPkgTests {
			for _, name := range fp.Tests {
				key := caseKey{pkg: fp.Package, name: name}
				if !seenCases[key] {
					seenCases[key] = true
					triageCases = append(triageCases, TriageCase{
						Package:   fp.Package,
						Name:      name,
						Where:     fp.Package,
						Assertion: "",
						Sigquit:   false,
					})
				}
			}
		}
		triageBlock = FormatTriageBlock(triageCases, pkgLocations)
		failureSummary = FormatFailureSummary(orderedPkgTests)
	}
	body := strings.Join(outputs, "")
	if body != "" && triageBlock != "" && !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	return rcAll, summary + body + triageBlock + failureSummary, evidence, nil
}

// withoutNames returns names less every name in drop, keeping the order; names itself when
// drop is empty.
func withoutNames(names, drop []string) []string {
	if len(drop) == 0 {
		return names
	}
	out := make([]string, 0, len(names))
	for _, n := range names {
		if !containsString(drop, n) {
			out = append(out, n)
		}
	}
	return out
}

func resolveGoToolchainEnv(baseEnvMap map[string]string, cwd string) (gocache, goroot, gomodcache string) {
	gocache = baseEnvMap["GOCACHE"]
	goroot = baseEnvMap["GOROOT"]
	gomodcache = baseEnvMap["GOMODCACHE"]
	if gocache != "" && goroot != "" && gomodcache != "" {
		return gocache, goroot, gomodcache
	}
	cmd := exec.Command("go", "env", "-json", "GOCACHE", "GOROOT", "GOMODCACHE")
	cmd.Dir = cwd
	cmd.Env = envMapToSlice(baseEnvMap)
	out, err := cmd.Output()
	if err == nil {
		var parsed struct {
			GOCACHE    string `json:"GOCACHE"`
			GOROOT     string `json:"GOROOT"`
			GOMODCACHE string `json:"GOMODCACHE"`
		}
		if jerr := json.Unmarshal(out, &parsed); jerr == nil {
			if gocache == "" {
				gocache = parsed.GOCACHE
			}
			if goroot == "" {
				goroot = parsed.GOROOT
			}
			if gomodcache == "" {
				gomodcache = parsed.GOMODCACHE
			}
		}
	}
	if goroot == "" {
		goroot = runtime.GOROOT()
	}
	return gocache, goroot, gomodcache
}

func buildInvocationLandlockPolicy(
	repoRoot, module string,
	items []SelectedPackage,
	edges map[string]EdgeSpec,
	graph *Graph,
	scratchDir, notifyDir, binCacheDir, goCacheDir, goRootDir, goModCacheDir, uvCacheDir, pathEnv, exePath string,
) landlock.Policy {
	var pkgDirs, modRoots, readPaths, buildDirs []string
	if module != "" {
		modRoots = append(modRoots, module)
	}
	for _, item := range items {
		if item.ImportPath == "./..." {
			if item.Module != "" {
				pkgDirs = append(pkgDirs, item.Module)
				modRoots = append(modRoots, item.Module)
			}
			continue
		}
		if item.DirRel != "" {
			pkgDirs = append(pkgDirs, item.DirRel)
		}
		if item.Module != "" {
			modRoots = append(modRoots, item.Module)
		}
		// A test that rebuilds its own package (`go build .`) reads the same
		// repository sources its test binary was compiled from: the package's own
		// dependency closure, already part of its content key.
		if graph != nil {
			if self, ok := graph.PkgInfo[item.ImportPath]; ok {
				for dep := range self.Deps {
					if dinfo, dok := graph.PkgInfo[dep]; dok {
						if dinfo.DirRel != "" {
							buildDirs = append(buildDirs, dinfo.DirRel)
						}
						if dinfo.Module != "" {
							modRoots = append(modRoots, dinfo.Module)
						}
					}
				}
			}
		}
		edge, ok := edges[item.ImportPath]
		if !ok {
			continue
		}
		var activeSet map[string]bool
		if len(item.SelectedTests) > 0 {
			activeSet = make(map[string]bool, len(item.SelectedTests)*2)
			for _, t := range item.SelectedTests {
				activeSet[t] = true
				if top, _, ok := strings.Cut(t, "/"); ok && top != "" {
					activeSet[top] = true
				}
			}
		}
		for _, r := range edge.Reads {
			if activeSet != nil && edge.ReadTests != nil {
				if tests, scoped := edge.ReadTests[r]; scoped {
					if !anySelected(tests, activeSet) {
						continue
					}
				}
			}
			readPaths = append(readPaths, r)
		}
		for _, target := range edge.Builds {
			if activeSet != nil && edge.BuildTests != nil {
				if tests, scoped := edge.BuildTests[target]; scoped {
					if !anySelected(tests, activeSet) {
						continue
					}
				}
			}
			if graph == nil {
				continue
			}
			info, ok := graph.PkgInfo[target]
			if !ok {
				continue
			}
			if info.DirRel != "" {
				buildDirs = append(buildDirs, info.DirRel)
			}
			if info.Module != "" {
				modRoots = append(modRoots, info.Module)
			}
			visited := map[string]bool{target: true}
			queue := make([]string, 0, len(info.Deps))
			for dep := range info.Deps {
				queue = append(queue, dep)
			}
			for len(queue) > 0 {
				dep := queue[0]
				queue = queue[1:]
				if visited[dep] {
					continue
				}
				visited[dep] = true
				dinfo, dok := graph.PkgInfo[dep]
				if !dok {
					continue
				}
				if dinfo.DirRel != "" {
					buildDirs = append(buildDirs, dinfo.DirRel)
				}
				if dinfo.Module != "" {
					modRoots = append(modRoots, dinfo.Module)
				}
				for subDep := range dinfo.Deps {
					if !visited[subDep] {
						queue = append(queue, subDep)
					}
				}
			}
		}
	}
	return landlock.BuildPolicy(landlock.PolicyOptions{
		RepoRoot:         repoRoot,
		PackageDirs:      pkgDirs,
		ModuleRoots:      modRoots,
		ReadPaths:        readPaths,
		BuildDirs:        buildDirs,
		ScratchDir:       scratchDir,
		NotifyDir:        notifyDir,
		BinCacheDir:      binCacheDir,
		GoCacheDir:       goCacheDir,
		GoRoot:           goRootDir,
		GoModCache:       goModCacheDir,
		UVCacheDir:       uvCacheDir,
		PathEnv:          pathEnv,
		ExePath:          exePath,
		AllowLoopbackTCP: true,
	})
}

func anySelected(tests []string, active map[string]bool) bool {
	for _, t := range tests {
		if active[t] {
			return true
		}
	}
	return false
}

func compileGoAffectedTestBinary(modDir, pkg, outPath string, baseEnvMap map[string]string) (string, error) {
	env := make(map[string]string, len(baseEnvMap)+2)
	for k, v := range baseEnvMap {
		env[k] = v
	}
	env["CGO_ENABLED"] = "0"
	goflags.EnsureTrimpathMap(env)
	args := []string{"test", "-c"}
	if goflags.TrimpathEnabled(env) {
		args = append(args, "-trimpath")
	}
	args = append(args, "-buildvcs=false", "-ldflags=-s -w", "-o", outPath, pkg)
	cmd := exec.Command("go", args...)
	cmd.Dir = modDir
	cmd.Env = envMapToSlice(env)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("go test -c %s: %w: %s", pkg, err, strings.TrimSpace(string(out)))
	}
	f, err := os.Open(outPath)
	if err != nil {
		return "", fmt.Errorf("open compiled binary %s: %w", outPath, err)
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", fmt.Errorf("hash compiled binary %s: %w", outPath, err)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
