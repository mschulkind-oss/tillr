// Architecture and invariants: docs/reference/changed-package-gate-fast-return.md
package gatespans

import (
	"encoding/json"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/remotesync"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/record"
)

const adapterRunResultKind = "gate.adapter.run-result"

// AdapterTestID is the runner-independent test identity recorded by gate test-runner
// adapters on gate.verdict.json and gate.adapter.run-result envelopes (D-TRA1, D-TRA2).
type AdapterTestID struct {
	Adapter string   `json:"adapter"`
	Suite   string   `json:"suite"`
	Case    []string `json:"case"`
	Variant string   `json:"variant,omitempty"`
}

// ChangedPackageAttribution carries the inputs needed to decide whether every failing
// check in a gate outcome failed solely on concrete named tests inside Go packages,
// adapter suites, or explicit check reads touched by the candidate's diff (D-GCFR1, D-GCFR3).
type ChangedPackageAttribution struct {
	Root         string
	Worktree     string
	RunID        string
	Commit       string
	Checks       []string
	ChangedPaths []string
	CheckReads   map[string][]string
	CheckLogs    map[string]string
}

// RepoGoModule maps a Go module import path to its clean slash-separated directory
// relative to the repository root ("." for a root go.mod).
type RepoGoModule struct {
	ModulePath string
	ModRelDir  string
}

type verdictCheckDetail struct {
	CheckID            string            `json:"check_id"`
	Result             string            `json:"result"`
	LogRef             string            `json:"log_ref"`
	TestReportRef      string            `json:"test_report_ref"`
	FailingTests       []AdapterTestID   `json:"failing_tests"`
	UnattributedErrors []json.RawMessage `json:"unattributed_errors"`
}

type adapterReportPayload struct {
	CheckID            string                `json:"check_id"`
	Adapter            string                `json:"adapter"`
	Status             string                `json:"status"`
	Tests              []adapterTestReport   `json:"tests"`
	UnattributedErrors []adapterUnattributed `json:"unattributed_errors"`
}

type adapterTestReport struct {
	ID          AdapterTestID `json:"id"`
	Outcome     string        `json:"outcome"`
	FailureKind string        `json:"failure_kind"`
	Where       string        `json:"where"`
	Message     string        `json:"message"`
	Reproduce   string        `json:"reproduce"`
}

type adapterUnattributed struct {
	Kind    string `json:"kind"`
	Where   string `json:"where"`
	Summary string `json:"summary"`
}

type triageCheckCase struct {
	Name  string
	Where string
}

var (
	goBuildOrSetupFailLine = regexp.MustCompile(`(?m)^[^\n]*\t\S+\s+\[(?:build|setup) failed\]`)
	trailingLineColSuffix  = regexp.MustCompile(`:\d+(?::\d+)?$`)
)

// ChangedPackagesCoverFailingTests reports whether every check in cfg.Checks names a
// complete, non-empty set of concrete failing tests and each failing test belongs to a
// Go package, adapter suite, or explicit check reads path set touched by cfg.ChangedPaths.
func ChangedPackagesCoverFailingTests(cfg ChangedPackageAttribution) bool {
	if len(cfg.Checks) == 0 {
		return false
	}
	changed := normalizeRepoPaths(cfg.ChangedPaths)
	if len(changed) == 0 {
		return false
	}
	modules := indexRepoGoModules(cfg.Worktree, cfg.Root)
	runDir := ""
	if cfg.Root != "" && cfg.RunID != "" {
		runDir = drainmodel.RunDir(cfg.Root, cfg.RunID)
	}
	verdictChecks := readVerdictCheckDetails(runDir)
	declaredReads := readDeclaredCheckReadsFromPlan(cfg.Root, cfg.Worktree, runDir)

	for _, checkID := range cfg.Checks {
		checkID = strings.TrimSpace(checkID)
		if checkID == "" {
			return false
		}
		reads := lookupCheckReads(checkID, cfg.CheckReads, declaredReads)
		scopedReads, hasScoped := isScopedReads(reads)
		vc := verdictChecks[checkID]
		if !checkAttributedToChangedUnits(cfg, runDir, checkID, vc, modules, changed, scopedReads, hasScoped) {
			return false
		}
	}
	return true
}

func checkAttributedToChangedUnits(
	cfg ChangedPackageAttribution,
	runDir, checkID string,
	vc verdictCheckDetail,
	modules []RepoGoModule,
	changed []string,
	scopedReads []string,
	hasScoped bool,
) bool {
	if vc.TestReportRef != "" || len(vc.FailingTests) > 0 || len(vc.UnattributedErrors) > 0 {
		return adapterCheckAttributed(cfg, runDir, checkID, vc, modules, changed, scopedReads, hasScoped)
	}
	return logCheckAttributed(cfg, runDir, checkID, vc.LogRef, modules, changed, scopedReads, hasScoped)
}

func adapterCheckAttributed(
	cfg ChangedPackageAttribution,
	runDir, checkID string,
	vc verdictCheckDetail,
	modules []RepoGoModule,
	changed []string,
	scopedReads []string,
	hasScoped bool,
) bool {
	if len(vc.UnattributedErrors) > 0 {
		return false
	}
	var failed []AdapterTestID
	if vc.TestReportRef != "" {
		report, ok := readAdapterRunResult(cfg.Root, runDir, vc.TestReportRef)
		if !ok {
			return false
		}
		if report.CheckID != "" && report.CheckID != checkID {
			return false
		}
		if len(report.UnattributedErrors) > 0 {
			return false
		}
		statusClass := drainmodel.ClassifyCheck(checkresult.Observation{
			Check:    checkID,
			Commit:   cfg.Commit,
			Worktree: cfg.Worktree,
			Source:   checkresult.ResultWord,
			Word:     report.Status,
		})
		if statusClass.Outcome != checkresult.Fail {
			return false
		}
		for _, entry := range report.Tests {
			tc := drainmodel.ClassifyCheck(checkresult.Observation{
				Check:    checkID,
				Commit:   cfg.Commit,
				Worktree: cfg.Worktree,
				Source:   checkresult.ResultWord,
				Word:     entry.Outcome,
			})
			switch {
			case tc.Outcome == checkresult.Fail:
				id := entry.ID
				if id.Adapter == "" {
					id.Adapter = report.Adapter
				}
				if !validAdapterTestID(id) {
					return false
				}
				failed = append(failed, id)
			case tc.Outcome == checkresult.Pass, tc.Outcome == checkresult.Disabled, tc.Detail == checkresult.DetailSkipped:
				continue
			default:
				return false
			}
		}
	} else {
		for _, id := range vc.FailingTests {
			if !validAdapterTestID(id) {
				return false
			}
			failed = append(failed, id)
		}
	}
	if len(failed) == 0 {
		return false
	}
	for _, id := range failed {
		if !adapterTestTouched(id, modules, changed, scopedReads, hasScoped) {
			return false
		}
	}
	return true
}

func validAdapterTestID(id AdapterTestID) bool {
	if strings.TrimSpace(id.Adapter) == "" || len(id.Case) == 0 {
		return false
	}
	for _, seg := range id.Case {
		if strings.TrimSpace(seg) != "" {
			return true
		}
	}
	return false
}

func adapterTestTouched(
	id AdapterTestID,
	modules []RepoGoModule,
	changed []string,
	scopedReads []string,
	hasScoped bool,
) bool {
	suite := strings.TrimSpace(id.Suite)
	if id.Adapter == "go-test" {
		if fileRel, ok := strings.CutPrefix(suite, "file:"); ok {
			clean := normalizeRepoRel(fileRel)
			if clean != "" && clean != "." && pathTouchedExactOrUnder(clean, changed) {
				return true
			}
			return hasScoped && anyChangedCoveredByReads(scopedReads, changed)
		}
		pkg := suite
		if _, after, hasColon := strings.Cut(suite, ":"); hasColon {
			pkg = strings.TrimSpace(after)
		}
		pkgDir, ok := ResolveGoPackageRepoDir(modules, pkg)
		if !ok {
			return false
		}
		return GoPackageDirTouched(pkgDir, changed)
	}

	if fileRel, ok := strings.CutPrefix(suite, "file:"); ok {
		clean := normalizeRepoRel(fileRel)
		if clean != "" && clean != "." && pathTouchedExactOrUnder(clean, changed) {
			return true
		}
		return hasScoped && anyChangedCoveredByReads(scopedReads, changed)
	}
	if workdir, testFile, hasColon := strings.Cut(suite, ":"); hasColon {
		cleanWorkdir := normalizeRepoRel(workdir)
		if cleanWorkdir != "" && cleanWorkdir != "." {
			return pathTouchedExactOrUnder(cleanWorkdir, changed)
		}
		cleanFile := normalizeRepoRel(testFile)
		if cleanFile != "" && cleanFile != "." && pathTouchedExactOrUnder(cleanFile, changed) {
			return true
		}
		return hasScoped && anyChangedCoveredByReads(scopedReads, changed)
	}
	cleanSuite := normalizeRepoRel(suite)
	if cleanSuite != "" && cleanSuite != "." && pathTouchedExactOrUnder(cleanSuite, changed) {
		return true
	}
	return hasScoped && anyChangedCoveredByReads(scopedReads, changed)
}

func logCheckAttributed(
	cfg ChangedPackageAttribution,
	runDir, checkID, verdictLogRef string,
	modules []RepoGoModule,
	changed []string,
	scopedReads []string,
	hasScoped bool,
) bool {
	specificLogs := checkSpecificLogFiles(cfg, runDir, checkID, verdictLogRef)
	for _, logPath := range specificLogs {
		raw, err := os.ReadFile(logPath)
		if err != nil {
			continue
		}
		text := string(raw)
		if goBuildOrSetupFailLine.MatchString(text) {
			return false
		}
		if checkID == GoAffectedCheckID || checkID == "go-affected" {
			if pkgs, found, concrete := ParseGoAffectedSummary(text); found {
				return concrete && goPackageSetTouched(pkgs, modules, changed)
			}
		}
		if strings.Contains(text, "fork-check: triage -- ") {
			cases, found, concrete := parseCheckTriageCases(text, checkID)
			if found {
				return concrete && triageCasesTouched(cases, modules, changed, scopedReads, hasScoped)
			}
			continue
		}
		if attributed, decided := goLogFailuresTouched(logPath, modules, changed, scopedReads, hasScoped); decided {
			return attributed
		}
	}

	for _, logPath := range sharedGateLogFiles(runDir) {
		raw, err := os.ReadFile(logPath)
		if err != nil {
			continue
		}
		text := string(raw)
		if checkID == GoAffectedCheckID || checkID == "go-affected" {
			if pkgs, found, concrete := ParseGoAffectedSummary(text); found {
				return concrete && goPackageSetTouched(pkgs, modules, changed)
			}
		}
		if cases, found, concrete := parseCheckTriageCases(text, checkID); found {
			return concrete && triageCasesTouched(cases, modules, changed, scopedReads, hasScoped)
		}
	}
	return false
}

func goPackageSetTouched(pkgs map[string][]string, modules []RepoGoModule, changed []string) bool {
	if len(pkgs) == 0 {
		return false
	}
	for pkg, names := range pkgs {
		if len(names) == 0 {
			return false
		}
		for _, name := range names {
			if !goTestName.MatchString(name) {
				return false
			}
		}
		pkgDir, ok := ResolveGoPackageRepoDir(modules, pkg)
		if !ok || !GoPackageDirTouched(pkgDir, changed) {
			return false
		}
	}
	return true
}

func triageCasesTouched(
	cases []triageCheckCase,
	modules []RepoGoModule,
	changed []string,
	scopedReads []string,
	hasScoped bool,
) bool {
	if len(cases) == 0 {
		return false
	}
	for _, tc := range cases {
		if strings.TrimSpace(tc.Name) == "" {
			return false
		}
		where := strings.TrimSpace(tc.Where)
		if i := strings.Index(where, " ("); i >= 0 {
			where = strings.TrimSpace(where[:i])
		}
		if where == "command-line-arguments" {
			if !hasScoped || !anyChangedCoveredByReads(scopedReads, changed) {
				return false
			}
			continue
		}
		if pkgDir, ok := ResolveGoPackageRepoDir(modules, where); ok {
			if !GoPackageDirTouched(pkgDir, changed) {
				return false
			}
			continue
		}
		fileOnly := normalizeRepoRel(trailingLineColSuffix.ReplaceAllString(where, ""))
		if hasScoped && anyChangedCoveredByReads(scopedReads, changed) {
			continue
		}
		if fileOnly != "" && fileOnly != "." && pathTouchedExactOrUnder(fileOnly, changed) {
			continue
		}
		return false
	}
	return true
}

func goLogFailuresTouched(
	logPath string,
	modules []RepoGoModule,
	changed []string,
	scopedReads []string,
	hasScoped bool,
) (attributed bool, decided bool) {
	res := runhistory.ReadGoTestFailures(logPath)
	if !res.SawTestResult && len(res.Failures) == 0 {
		return false, false
	}
	if len(res.Failures) == 0 {
		return false, true
	}
	for _, gf := range res.Failures {
		if gf.Test == "" || !goTestName.MatchString(gf.Test) || gf.Package == "" {
			return false, true
		}
		if gf.Package == "command-line-arguments" {
			if !hasScoped || !anyChangedCoveredByReads(scopedReads, changed) {
				return false, true
			}
			continue
		}
		pkgDir, ok := ResolveGoPackageRepoDir(modules, gf.Package)
		if !ok || !GoPackageDirTouched(pkgDir, changed) {
			return false, true
		}
	}
	return true, true
}

func parseCheckTriageCases(content, check string) ([]triageCheckCase, bool, bool) {
	const header = "fork-check: triage -- "
	idx := strings.LastIndex(content, header)
	if idx < 0 {
		return nil, false, false
	}
	lines := strings.Split(content[idx:], "\n")
	wantDash := strings.ReplaceAll(check, "/", "-")

	inCheck := false
	matched := false
	concrete := true
	var cases []triageCheckCase

	for _, line := range lines[1:] {
		if strings.HasPrefix(line, "  triage ") {
			id, label, _ := strings.Cut(strings.TrimSpace(strings.TrimPrefix(line, "  triage ")), ": ")
			id = strings.TrimSpace(id)
			inCheck = id == check || id == wantDash || remotesync.ForkCheckDeclID(id, label, "") == check
			if inCheck {
				matched = true
			}
			continue
		}
		if !inCheck {
			if line != "" && !strings.HasPrefix(line, " ") {
				break
			}
			continue
		}
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "no case named in the output;") || strings.Contains(trimmed, "more failing case(s) not listed") {
			concrete = false
			continue
		}
		if strings.HasPrefix(trimmed, "case: ") {
			body := strings.TrimPrefix(trimmed, "case: ")
			name, where, hasSep := strings.Cut(body, " -- ")
			name = strings.TrimSpace(name)
			if name == "" {
				concrete = false
				continue
			}
			if !hasSep {
				where = ""
			}
			cases = append(cases, triageCheckCase{
				Name:  name,
				Where: strings.TrimSpace(where),
			})
		}
	}
	if !matched {
		return nil, false, false
	}
	if !concrete || len(cases) == 0 {
		return nil, true, false
	}
	return cases, true, true
}

// IndexGoModulesTree indexes every go.mod under dir (skipping hidden scratch, vendor,
// node_modules, and testdata directories), returning longest module paths first.
func IndexGoModulesTree(dir string) []RepoGoModule {
	if dir == "" {
		return nil
	}
	seen := map[string]struct{}{}
	var modules []RepoGoModule
	addMod := func(modFile, relDir string) {
		modPath := readGoModModulePath(modFile)
		if modPath == "" {
			return
		}
		cleanRel := normalizeRepoRel(relDir)
		if cleanRel == "" {
			cleanRel = "."
		}
		key := modPath + "\x00" + cleanRel
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		modules = append(modules, RepoGoModule{
			ModulePath: modPath,
			ModRelDir:  cleanRel,
		})
	}

	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if p != dir && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules" || name == "testdata") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "go.mod" {
			rel, relErr := filepath.Rel(dir, filepath.Dir(p))
			if relErr == nil {
				addMod(p, filepath.ToSlash(rel))
			}
		}
		return nil
	})

	for _, useRel := range readGoWorkDirs(filepath.Join(dir, "go.work")) {
		addMod(filepath.Join(dir, filepath.FromSlash(useRel), "go.mod"), useRel)
	}

	sort.Slice(modules, func(i, j int) bool {
		if len(modules[i].ModulePath) != len(modules[j].ModulePath) {
			return len(modules[i].ModulePath) > len(modules[j].ModulePath)
		}
		return modules[i].ModRelDir < modules[j].ModRelDir
	})
	return modules
}

func readGoModModulePath(modFile string) string {
	raw, err := os.ReadFile(modFile)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(raw), "\n") {
		if c := strings.Index(line, "//"); c >= 0 {
			line = line[:c]
		}
		if fields := strings.Fields(line); len(fields) >= 2 && fields[0] == "module" {
			return strings.Trim(fields[1], `"`)
		}
	}
	return ""
}

func indexRepoGoModules(worktree, root string) []RepoGoModule {
	primary := IndexGoModulesTree(worktree)
	if root == "" || filepath.Clean(root) == filepath.Clean(worktree) {
		return primary
	}
	secondary := IndexGoModulesTree(root)
	if len(primary) == 0 {
		return secondary
	}
	seen := make(map[string]struct{}, len(primary))
	for _, m := range primary {
		seen[m.ModulePath+"\x00"+m.ModRelDir] = struct{}{}
	}
	for _, m := range secondary {
		key := m.ModulePath + "\x00" + m.ModRelDir
		if _, ok := seen[key]; !ok {
			seen[key] = struct{}{}
			primary = append(primary, m)
		}
	}
	sort.Slice(primary, func(i, j int) bool {
		if len(primary[i].ModulePath) != len(primary[j].ModulePath) {
			return len(primary[i].ModulePath) > len(primary[j].ModulePath)
		}
		return primary[i].ModRelDir < primary[j].ModRelDir
	})
	return primary
}

func readGoWorkDirs(goWorkPath string) []string {
	raw, err := os.ReadFile(goWorkPath)
	if err != nil {
		return nil
	}
	var dirs []string
	inBlock := false
	for _, line := range strings.Split(string(raw), "\n") {
		if c := strings.Index(line, "//"); c >= 0 {
			line = line[:c]
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "use (") || trimmed == "use(" {
			inBlock = true
			continue
		}
		if inBlock {
			if trimmed == ")" {
				inBlock = false
				continue
			}
			dirs = append(dirs, strings.Trim(trimmed, `"`))
			continue
		}
		if rest, ok := strings.CutPrefix(trimmed, "use "); ok {
			dirs = append(dirs, strings.Trim(strings.TrimSpace(rest), `"`))
		}
	}
	return dirs
}

// ResolveGoPackageRepoDir resolves a Go import path to its slash-separated directory
// relative to the repository root ("." for a package at the repository root).
func ResolveGoPackageRepoDir(modules []RepoGoModule, pkg string) (string, bool) {
	pkg = strings.TrimSpace(pkg)
	if pkg == "" {
		return "", false
	}
	for _, m := range modules {
		if pkg == m.ModulePath {
			return m.ModRelDir, true
		}
		if strings.HasPrefix(pkg, m.ModulePath+"/") {
			sub := strings.TrimPrefix(pkg, m.ModulePath+"/")
			if m.ModRelDir == "." {
				return normalizeRepoRel(sub), true
			}
			return normalizeRepoRel(m.ModRelDir + "/" + sub), true
		}
	}
	return "", false
}

// GoPackageDirTouched reports whether any normalized repo-relative path in changed
// sits directly inside pkgRepoDir (not an unrelated child package) or under
// <pkgRepoDir>/testdata/.
func GoPackageDirTouched(pkgRepoDir string, changed []string) bool {
	pkgRepoDir = normalizeRepoRel(pkgRepoDir)
	if pkgRepoDir == "" {
		return false
	}
	testdataPrefix := pkgRepoDir + "/testdata/"
	if pkgRepoDir == "." {
		testdataPrefix = "testdata/"
	}
	for _, p := range changed {
		if path.Dir(p) == pkgRepoDir {
			return true
		}
		if strings.HasPrefix(p, testdataPrefix) {
			return true
		}
	}
	return false
}

func pathTouchedExactOrUnder(target string, changed []string) bool {
	target = normalizeRepoRel(target)
	if target == "" || target == "." {
		return false
	}
	prefix := target + "/"
	for _, p := range changed {
		if p == target || strings.HasPrefix(p, prefix) {
			return true
		}
	}
	return false
}

func anyChangedCoveredByReads(scopedReads, changed []string) bool {
	for _, p := range changed {
		if fixer.ReadsCoverPath(scopedReads, p) {
			return true
		}
	}
	return false
}

func isScopedReads(reads []string) ([]string, bool) {
	if len(reads) == 0 {
		return nil, false
	}
	out := make([]string, 0, len(reads))
	for _, r := range reads {
		trimmed := strings.TrimSpace(r)
		clean := strings.TrimPrefix(filepath.ToSlash(trimmed), "./")
		if clean == "" || clean == "." || clean == "/" || strings.HasPrefix(clean, "*") {
			return nil, false
		}
		out = append(out, trimmed)
	}
	return out, len(out) > 0
}

func normalizeRepoPaths(paths []string) []string {
	if len(paths) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(paths))
	out := make([]string, 0, len(paths))
	for _, raw := range paths {
		clean := normalizeRepoRel(raw)
		if clean == "" || clean == "." {
			continue
		}
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}

func normalizeRepoRel(raw string) string {
	s := strings.TrimSpace(filepath.ToSlash(raw))
	s = strings.TrimPrefix(s, "./")
	s = strings.TrimPrefix(s, "/")
	s = strings.TrimSuffix(s, "/")
	if s == "" {
		return ""
	}
	clean := path.Clean(s)
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return ""
	}
	return clean
}

func lookupCheckReads(checkID string, runtimeReads, declaredReads map[string][]string) []string {
	if declared, ok := declaredReads[checkID]; ok {
		return declared
	}
	if base, _, hasSlash := strings.Cut(checkID, "/"); hasSlash {
		if declared, ok := declaredReads[base]; ok {
			return declared
		}
	}
	if runtimeReads != nil {
		if r, ok := runtimeReads[checkID]; ok {
			return r
		}
		if base, _, hasSlash := strings.Cut(checkID, "/"); hasSlash {
			if r, ok := runtimeReads[base]; ok {
				return r
			}
		}
	}
	return nil
}

func readDeclaredCheckReadsFromPlan(root, worktree, runDir string) map[string][]string {
	if runDir == "" {
		return nil
	}
	planRaw, err := os.ReadFile(filepath.Join(runDir, "gate.plan.json"))
	if err != nil {
		return nil
	}
	env, err := record.Decode(planRaw)
	if err != nil {
		return nil
	}
	var plan struct {
		ChecksDir string `json:"checks_dir"`
	}
	if err := json.Unmarshal(env.Payload, &plan); err != nil || plan.ChecksDir == "" {
		return nil
	}
	baseDir := worktree
	if baseDir == "" {
		baseDir = root
	}
	checksDir := plan.ChecksDir
	if !filepath.IsAbs(checksDir) && baseDir != "" {
		checksDir = filepath.Join(baseDir, checksDir)
	}
	entries, err := os.ReadDir(checksDir)
	if err != nil {
		return nil
	}
	out := map[string][]string{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(checksDir, entry.Name()))
		if err != nil {
			continue
		}
		var decl struct {
			ID    string   `json:"id"`
			Reads []string `json:"reads"`
		}
		if err := json.Unmarshal(raw, &decl); err != nil || decl.ID == "" {
			continue
		}
		if len(decl.Reads) > 0 {
			out[decl.ID] = decl.Reads
		}
	}
	return out
}

func readVerdictCheckDetails(runDir string) map[string]verdictCheckDetail {
	if runDir == "" {
		return nil
	}
	out := map[string]verdictCheckDetail{}
	for _, name := range []string{GateFastVerdictFile, "gate.verdict.json"} {
		raw, err := os.ReadFile(filepath.Join(runDir, name))
		if err != nil {
			continue
		}
		env, err := record.Decode(raw)
		if err != nil {
			continue
		}
		var verdict struct {
			Checks []verdictCheckDetail `json:"checks"`
		}
		if err := json.Unmarshal(env.Payload, &verdict); err != nil {
			continue
		}
		for _, c := range verdict.Checks {
			if c.CheckID != "" {
				out[c.CheckID] = c
			}
		}
	}
	return out
}

func readAdapterRunResult(root, runDir, ref string) (adapterReportPayload, bool) {
	resolved := resolveRunArtifactPath(root, runDir, ref)
	if resolved == "" {
		return adapterReportPayload{}, false
	}
	raw, err := os.ReadFile(resolved)
	if err != nil {
		return adapterReportPayload{}, false
	}
	env, err := record.Decode(raw)
	if err != nil || env.Kind != adapterRunResultKind {
		return adapterReportPayload{}, false
	}
	var payload adapterReportPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return adapterReportPayload{}, false
	}
	return payload, true
}

func resolveRunArtifactPath(root, runDir, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	if filepath.IsAbs(ref) {
		if _, err := os.Stat(ref); err == nil {
			return ref
		}
		return ""
	}
	for _, base := range []string{root, runDir} {
		if base == "" {
			continue
		}
		candidate := filepath.Join(base, ref)
		if _, err := os.Stat(candidate); err == nil {
			return candidate
		}
	}
	return ""
}

func checkSpecificLogFiles(cfg ChangedPackageAttribution, runDir, checkID, verdictLogRef string) []string {
	var candidates []string
	addPath := func(p string) {
		if p == "" {
			return
		}
		if strings.HasSuffix(p, ".triage.log") {
			candidates = append(candidates, strings.TrimSuffix(p, ".triage.log")+".log")
		}
		candidates = append(candidates, p)
	}
	if cfg.CheckLogs != nil {
		addPath(cfg.CheckLogs[checkID])
	}
	if resolved := resolveRunArtifactPath(cfg.Root, runDir, verdictLogRef); resolved != "" {
		addPath(resolved)
	}
	if runDir != "" {
		logDir := filepath.Join(runDir, "logs")
		sanitized := strings.ReplaceAll(checkID, "/", "_")
		dash := strings.ReplaceAll(checkID, "/", "-")
		entries, err := os.ReadDir(logDir)
		if err == nil {
			for _, e := range entries {
				if e.IsDir() {
					continue
				}
				name := e.Name()
				if name == sanitized+".log" ||
					name == dash+".log" ||
					(strings.HasPrefix(name, "fork-check-") &&
						(strings.HasSuffix(name, "-"+sanitized+".log") || strings.HasSuffix(name, "-"+dash+".log"))) {
					candidates = append(candidates, filepath.Join(logDir, name))
				}
			}
		}
	}
	seen := make(map[string]struct{}, len(candidates))
	out := make([]string, 0, len(candidates))
	for _, p := range candidates {
		if _, dup := seen[p]; dup {
			continue
		}
		if _, err := os.Stat(p); err != nil {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}

func sharedGateLogFiles(runDir string) []string {
	if runDir == "" {
		return nil
	}
	logDir := filepath.Join(runDir, "logs")
	entries, err := os.ReadDir(logDir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && strings.Contains(e.Name(), "gate") && strings.HasSuffix(e.Name(), ".log") {
			out = append(out, filepath.Join(logDir, e.Name()))
		}
	}
	return out
}

// AdapterEndingCases converts an adapter run-result envelope (or inline failing_tests on
// gate.verdict.json) into remotesync.FailingCheck entries so returned gate briefs carry
// concrete failing cases and single-case reproduction hints without log scraping (D-GCFR3).
func AdapterEndingCases(runDir, checkID, testReportRef string, failingTests []AdapterTestID) []remotesync.FailingCheck {
	root := ""
	if runDir != "" {
		root = filepath.Dir(filepath.Dir(filepath.Dir(runDir)))
	}
	if report, ok := readAdapterRunResult(root, runDir, testReportRef); ok {
		var cases []remotesync.FailingCase
		for _, entry := range report.Tests {
			tc := drainmodel.ClassifyCheck(checkresult.Observation{
				Check:  checkID,
				Source: checkresult.ResultWord,
				Word:   entry.Outcome,
			})
			if tc.Outcome != checkresult.Fail {
				continue
			}
			name := formatAdapterCaseName(entry.ID)
			if name == "" {
				continue
			}
			where := strings.TrimSpace(entry.Where)
			if where == "" {
				where = strings.TrimSpace(entry.ID.Suite)
			}
			cases = append(cases, remotesync.FailingCase{
				Name:      name,
				Where:     where,
				Assertion: firstNonEmptyLine(entry.Message),
				Reproduce: strings.TrimSpace(entry.Reproduce),
			})
		}
		if len(cases) > 0 {
			return []remotesync.FailingCheck{{ID: checkID, Cases: cases}}
		}
	}
	if len(failingTests) == 0 {
		return nil
	}
	var cases []remotesync.FailingCase
	for _, id := range failingTests {
		name := formatAdapterCaseName(id)
		if name == "" {
			continue
		}
		cases = append(cases, remotesync.FailingCase{
			Name:  name,
			Where: strings.TrimSpace(id.Suite),
		})
	}
	if len(cases) == 0 {
		return nil
	}
	return []remotesync.FailingCheck{{ID: checkID, Cases: cases}}
}

// AdapterSingleFailingTests extracts unique failing leaf test names for checks backed by
// gate.adapter.run-result or inline failing_tests on gate.verdict.json, returning false
// when any check lacks concrete adapter test failures or has unattributed errors.
func AdapterSingleFailingTests(root, runID string, checks []string) ([]string, bool) {
	if root == "" || runID == "" || len(checks) == 0 {
		return nil, false
	}
	runDir := drainmodel.RunDir(root, runID)
	details := readVerdictCheckDetails(runDir)
	seen := map[string]struct{}{}
	var out []string
	addName := func(id AdapterTestID) bool {
		if !validAdapterTestID(id) {
			return false
		}
		full := formatAdapterCaseName(id)
		if full == "" {
			return false
		}
		if _, dup := seen[full]; !dup {
			seen[full] = struct{}{}
			out = append(out, full)
		}
		return true
	}

	for _, checkID := range checks {
		vc, ok := details[checkID]
		if !ok || len(vc.UnattributedErrors) > 0 {
			return nil, false
		}
		if vc.TestReportRef != "" {
			report, ok := readAdapterRunResult(root, runDir, vc.TestReportRef)
			if !ok || len(report.UnattributedErrors) > 0 {
				return nil, false
			}
			foundFail := false
			for _, entry := range report.Tests {
				tc := drainmodel.ClassifyCheck(checkresult.Observation{
					Check:  checkID,
					Source: checkresult.ResultWord,
					Word:   entry.Outcome,
				})
				switch {
				case tc.Outcome == checkresult.Fail:
					id := entry.ID
					if id.Adapter == "" {
						id.Adapter = report.Adapter
					}
					if !addName(id) {
						return nil, false
					}
					foundFail = true
				case tc.Outcome == checkresult.Pass, tc.Outcome == checkresult.Disabled, tc.Detail == checkresult.DetailSkipped:
					continue
				default:
					return nil, false
				}
			}
			if !foundFail {
				return nil, false
			}
			continue
		}
		if len(vc.FailingTests) == 0 {
			return nil, false
		}
		for _, id := range vc.FailingTests {
			if !addName(id) {
				return nil, false
			}
		}
	}
	return out, len(out) > 0
}

func formatAdapterCaseName(id AdapterTestID) string {
	var parts []string
	for _, seg := range id.Case {
		if s := strings.TrimSpace(seg); s != "" {
			parts = append(parts, s)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	sep := " > "
	if id.Adapter == "go-test" {
		sep = "/"
	}
	name := strings.Join(parts, sep)
	if v := strings.TrimSpace(id.Variant); v != "" {
		name += "[" + v + "]"
	}
	return name
}

func firstNonEmptyLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
