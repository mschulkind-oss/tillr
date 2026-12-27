package roll

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

var watchStageRe = regexp.MustCompile(`^` + regexp.QuoteMeta(SchemaStage) + `[a-f0-9]{64}$`)

const (
	// A timeout covers a whole package shard, not one test. Leave room for
	// progressing suites under load; shard progress monitoring detects stalls.
	DefaultVerificationTimeout = "20m"
	DefaultVerificationJobs    = 3
	DefaultRestartTimeout      = 30 * time.Second
)

// scenarioGoTimeout disables Go's suite-wide clock. Scenario cases retain their
// per-case hang guards while the roll runner observes output and process CPU to
// stop a suite only when the whole process has stopped making progress.
const scenarioGoTimeout = "0"

func verificationTimeout(deps *Deps) string {
	if deps != nil && deps.VerificationTimeout != "" {
		return deps.VerificationTimeout
	}
	return DefaultVerificationTimeout
}

func verificationJobs(deps *Deps) int {
	if deps != nil && deps.Jobs > 0 {
		return deps.Jobs
	}
	return DefaultVerificationJobs
}

// Builds reads the latest drain.build-started fact per role through `tillr-drain
// build-facts`, the drain's face for the kind it owns. A drain too old to have the face
// answers the usage exit; that is "no facts yet", not a failed roll, so the first roll
// onto a build that has the face still happens.
func Builds(store string, deps *Deps) (map[string]BuildFact, error) {
	absStore, err := filepath.Abs(store)
	if err != nil {
		return nil, err
	}
	res, err := deps.run([]string{DrainProgram, "build-facts", "--store", absStore}, RunOpts{CaptureOutput: true})
	if err != nil {
		var exitErr *ExitError
		if errors.As(err, &exitErr) && exitErr.ExitCode == ExitUsage {
			fmt.Fprintf(deps.stderr(), "tillr-roll: the running %s has no build-facts face; treating every running build as unknown\n", DrainProgram)
			return map[string]BuildFact{}, nil
		}
		return nil, err
	}
	var rows []BuildFact
	if err := json.Unmarshal([]byte(res.Stdout), &rows); err != nil {
		return nil, fmt.Errorf("decoding %s build-facts: %w", DrainProgram, err)
	}
	facts := make(map[string]BuildFact, len(rows))
	for _, fact := range rows {
		if _, exists := facts[fact.Role]; !exists {
			facts[fact.Role] = fact
		}
	}
	return facts, nil
}

// Digest returns the lowercase hex SHA-256 digest of the file at path.
func Digest(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// Report prints per-role restart status and flushes stdout before returning.
// Returns 1 if any role had a digest mismatch or answered refused/error.
func Report(old, newFacts map[string]BuildFact, answers map[string]string, roles []string, live string, stdout io.Writer) (int, error) {
	if stdout == nil {
		stdout = os.Stdout
	}
	failed := false
	for _, role := range roles {
		answer, ok := answers[role]
		if !ok {
			continue
		}
		before := old[role].Revision
		if before == "" {
			before = "unknown"
		}
		after := newFacts[role].Revision
		if after == "" {
			after = "unknown"
		}
		mismatch := false
		if answer != "refused" && answer != "not-requested" && answer != "error" {
			d, err := Digest(filepath.Join(live, "tillr-"+role))
			if err != nil {
				return 1, err
			}
			mismatch = newFacts[role].Digest != d
		}
		detail := ""
		if mismatch {
			detail = "; part does not run from the live directory"
		}
		if _, err := fmt.Fprintf(stdout, "%s: old=%s new=%s answer=%s%s\n", role, before, after, answer, detail); err != nil {
			return 1, err
		}
		if mismatch || answer == "refused" || answer == "error" {
			failed = true
		}
	}
	if err := flushWriter(stdout); err != nil {
		return 1, err
	}
	if failed {
		return 1, nil
	}
	return 0, nil
}

// Evidence returns nil when refs/tillr/green^{commit} is an ancestor of tip (all modules proved),
// or an empty map otherwise.
func Evidence(root, tip string, deps *Deps) map[string]bool {
	green, err := deps.git(root, "rev-parse", "--verify", "--quiet", "refs/tillr/green^{commit}")
	if err != nil || green == "" {
		fmt.Fprintf(deps.stderr(), "tillr-roll: green ref %s unreadable (%v); checking modules individually\n", "refs/tillr/green^{commit}", err)
		return map[string]bool{}
	}
	if _, err := deps.run([]string{"git", "merge-base", "--is-ancestor", tip, green}, RunOpts{Dir: root, CaptureOutput: true}); err == nil {
		return nil
	} else {
		fmt.Fprintf(deps.stderr(), "tillr-roll: tip %s is not proved by green %s (%v); checking modules individually\n", tip, green, err)
	}
	return map[string]bool{}
}

// GatedModules returns the set of module names under tools/ that tip changed and
// that were gated at the exact landed tree.
func GatedModules(root, tip, store string, deps *Deps) map[string]bool {
	absStore, err := filepath.Abs(store)
	if err != nil {
		fmt.Fprintf(deps.stderr(), "tillr-roll: store path %s unusable (%v); skipping gated-module proof credit\n", store, err)
		return map[string]bool{}
	}
	res, err := deps.run([]string{LandProgram, "landing-proof", "--store", absStore, "--trunk-after", tip}, RunOpts{CaptureOutput: true})
	if err != nil {
		fmt.Fprintf(deps.stderr(), "tillr-roll: landing proof for %s unreadable (%v); skipping gated-module proof credit\n", tip, err)
		return map[string]bool{}
	}
	var proof struct {
		GatedTree  string `json:"gated_tree"`
		LandedTree string `json:"landed_tree"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &proof); err != nil {
		fmt.Fprintf(deps.stderr(), "tillr-roll: landing proof for %s undecodable (%v); skipping gated-module proof credit\n", tip, err)
		return map[string]bool{}
	}
	if proof.GatedTree == "" || proof.GatedTree != proof.LandedTree {
		fmt.Fprintf(deps.stderr(), "tillr-roll: landing proof for %s has mismatched gated/landed tree; skipping gated-module proof credit\n", tip)
		return map[string]bool{}
	}
	tipTree, err := deps.git(root, "rev-parse", tip+"^{tree}")
	if err != nil {
		fmt.Fprintf(deps.stderr(), "tillr-roll: tree for %s unreadable (%v); skipping gated-module proof credit\n", tip, err)
		return map[string]bool{}
	}
	if proof.LandedTree != tipTree {
		fmt.Fprintf(deps.stderr(), "tillr-roll: landed tree %s differs from tip tree %s; skipping gated-module proof credit\n", proof.LandedTree, tipTree)
		return map[string]bool{}
	}
	changed, err := deps.git(root, "diff", "--name-only", "-z", "--no-renames", tip+"^", tip, "--", "tools")
	if err != nil {
		fmt.Fprintf(deps.stderr(), "tillr-roll: diff for %s failed (%v); skipping gated-module proof credit\n", tip, err)
		return map[string]bool{}
	}
	modules := make(map[string]bool)
	for _, p := range strings.Split(changed, "\x00") {
		if strings.HasPrefix(p, "tools/") {
			parts := strings.SplitN(p, "/", 3)
			if len(parts) >= 2 && parts[1] != "" {
				modules[parts[1]] = true
			}
		}
	}
	return modules
}

// CleanCheckout clones root into dest at tip and copies untracked web/dist if present.
func CleanCheckout(root, tip, dest, shared string, deps *Deps) error {
	if _, err := deps.run([]string{"git", "clone", "-q", "--shared", "--no-checkout", root, dest}, RunOpts{}); err != nil {
		return err
	}
	if _, err := deps.run([]string{"git", "-c", "advice.detachedHead=false", "checkout", "-q", "--detach", tip}, RunOpts{Dir: dest}); err != nil {
		return err
	}
	dist := filepath.Join(shared, "tools/tillr-view/web/dist")
	destDist := filepath.Join(dest, "tools/tillr-view/web/dist")
	if isDir(dist) && !pathExists(destDist) {
		if err := copyDir(dist, destDist); err != nil {
			return err
		}
		stamp := filepath.Join(shared, WebDir, webDigestStamp)
		if data, err := os.ReadFile(stamp); err == nil {
			if err := os.WriteFile(filepath.Join(dest, WebDir, webDigestStamp), data, 0o644); err != nil {
				return err
			}
		}
	}
	return nil
}

// TestCommit runs tests for modules changed since the running drain/view revisions
// unless already proved by green or gated_tree. It stops at the first failing module.
func TestCommit(root, source, work, tip, store string, old map[string]BuildFact, buildEnv []string, deps *Deps) error {
	_, err := scoreCommit(root, source, work, tip, store, "", old, buildEnv, deps)
	return err
}

// ScoreCommit scores every module for tip instead of stopping at the first failure. A module
// passes when green or the landing gate proves it, when its dependency-closed content hash is in
// the proof cache beside live, when it is unchanged and passed in the rolled proof, or when its
// tests run clean. The returned proof lists passed and failed modules; failures are not an error.
func ScoreCommit(root, source, work, tip, store, live string, old map[string]BuildFact, buildEnv []string, deps *Deps) (RollProof, error) {
	return scoreCommit(root, source, work, tip, store, live, old, buildEnv, deps)
}

func scoreCommit(root, source, work, tip, store, live string, old map[string]BuildFact, buildEnv []string, deps *Deps) (RollProof, error) {
	ratchet := live != ""
	proof := RollProof{Revision: tip, PassedModules: []string{}, FailedModules: []string{}, TestsByModule: map[string]int{}}
	changed := make(map[string]bool)
	changedAll := false
	for _, role := range []string{"drain", "view"} {
		fact, ok := old[role]
		if !ok || fact.Revision == "" || fact.Modified {
			fmt.Fprintf(deps.stderr(), "tillr-roll: running %s revision unknown or modified; testing all unproved modules\n", role)
			changedAll = true
			break
		}
		out, err := deps.git(root, "diff", "--name-only", "-z", "--no-renames", fact.Revision, tip, "--", "tools")
		if err != nil {
			fmt.Fprintf(deps.stderr(), "tillr-roll: diff %s..%s failed (%v); testing all unproved modules\n", fact.Revision, tip, err)
			changedAll = true
			break
		}
		for _, p := range strings.Split(out, "\x00") {
			if p != "" {
				changed[p] = true
			}
		}
	}

	var proved map[string]bool
	if err := deps.stepped("evidence", func() error {
		proved = Evidence(root, tip, deps)
		return nil
	}); err != nil {
		return proof, err
	}
	allProved := proved == nil
	if allProved && !ratchet {
		return proof, nil
	}

	var gated map[string]bool
	if !allProved {
		if err := deps.stepped("evidence", func() error {
			gated = GatedModules(root, tip, store, deps)
			return nil
		}); err != nil {
			return proof, err
		}
	}
	accepted := make(map[string]bool, len(proved)+len(gated))
	for k, v := range proved {
		if v {
			accepted[k] = true
		}
	}
	for k, v := range gated {
		if v {
			accepted[k] = true
		}
	}

	entries, err := filepath.Glob(filepath.Join(source, "tools", "*"))
	if err != nil {
		return proof, err
	}
	sort.Strings(entries)
	var prior *RollProof
	var cache ProofCache
	if ratchet {
		prior = LoadRollProof(live)
		cache = LoadProofCache(live)
	}
	priorFailed := map[string]bool{}
	if prior != nil {
		for _, m := range prior.FailedModules {
			priorFailed[m] = true
		}
	}
	cacheDirty := false
	pass := func(name string, tests int) {
		proof.PassedModules = append(proof.PassedModules, name)
		proof.TestsByModule[name] = tests
		proof.TotalPassedTests += tests
	}
	record := func(name, hash string, tests int) {
		if !ratchet || hash == "" {
			return
		}
		cache[name] = CachedModuleProof{TreeHash: hash, PassedTests: tests, Revision: tip, Timestamp: time.Now().Unix()}
		cacheDirty = true
	}
	var jobs []moduleVerification
	for _, module := range entries {
		if !isFile(filepath.Join(module, "go.mod")) {
			continue
		}
		name := filepath.Base(module)
		hash := ""
		if ratchet {
			hash = ModuleHash(root, source, tip, name, deps)
		}
		if allProved || accepted[name] {
			tests := CountDeclaredTests(module)
			if cached, ok := cache[name]; ok && name != sharedTillrModule && hash != "" && cached.TreeHash == hash {
				tests = cached.PassedTests
			}
			pass(name, tests)
			record(name, hash, tests)
			continue
		}
		if cached, ok := cache[name]; ok && hash != "" && cached.TreeHash == hash {
			tests := cached.PassedTests
			if name == sharedTillrModule {
				tests = CountDeclaredTests(module)
			}
			fmt.Fprintf(deps.stderr(), "tillr-roll: %s: cached pass (%d tests, hash %s)\n", name, tests, shortHex(hash))
			pass(name, tests)
			continue
		}
		prefix := "tools/" + name + "/"
		moduleChanged := changedAll
		if !moduleChanged {
			for p := range changed {
				if strings.HasPrefix(p, prefix) {
					moduleChanged = true
					break
				}
			}
		}
		if !moduleChanged {
			if !ratchet {
				continue
			}
			if !priorFailed[name] {
				// Unchanged since the running revision, which was verified when it rolled.
				tests, ok := prior.testsFor(name)
				if !ok || name == sharedTillrModule {
					tests = CountDeclaredTests(module)
				}
				pass(name, tests)
				continue
			}
		}
		jobs = append(jobs, moduleVerification{name: name, dir: module, relative: "tools/" + name, hash: hash})
	}

	if len(jobs) > 0 {
		gatePath := filepath.Join(work, "tillr-gate")
		sharedGatePath := filepath.Join(work, "tillr-gate-roll-units")
		var needGate, needSharedGate bool
		for _, job := range jobs {
			needGate = needGate || (job.name != sharedTillrModule && isSharded(job.relative))
			needSharedGate = needSharedGate || job.name == sharedTillrModule
		}
		buildGate := func(checkout, path string) error {
			return deps.stepped("build tillr-gate", func() error {
				_, err := deps.run([]string{"go", "build", "-buildvcs=true", "-o", path, "."}, RunOpts{
					Dir: filepath.Join(checkout, "tools/tillr-gate"), Env: buildEnv,
				})
				return err
			})
		}
		if needGate {
			if err := buildGate(source, gatePath); err != nil {
				return proof, err
			}
		}
		if needSharedGate {
			// An older roll target may predate --exclude-package. Use the roller's
			// gate to test the candidate's shared module with that option.
			if err := buildGate(root, sharedGatePath); err != nil {
				return proof, err
			}
		}

		results := make([]moduleVerificationResult, len(jobs))
		workCh := make(chan int)
		var wg sync.WaitGroup
		workers := verificationJobs(deps)
		if workers > len(jobs) {
			workers = len(jobs)
		}
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for index := range workCh {
					job := jobs[index]
					runner := gatePath
					if job.name == sharedTillrModule {
						runner = sharedGatePath
					}
					results[index] = verifyModule(job, runner, work, cache[job.name], buildEnv, deps)
				}
			}()
		}
		for i := range jobs {
			workCh <- i
		}
		close(workCh)
		wg.Wait()

		for index, result := range results {
			name := jobs[index].name
			if result.err != nil {
				if ratchet {
					cached := cache[name]
					cached.FailedTests = result.failedTests
					cached.Revision = tip
					cached.Timestamp = time.Now().Unix()
					cache[name] = cached
					cacheDirty = true
				}
				if !ratchet {
					return proof, result.err
				}
				fmt.Fprintf(deps.stderr(), "tillr-roll: %s: tests failed (%v); scoring the remaining modules\n", name, result.err)
				proof.FailedModules = append(proof.FailedModules, name)
				continue
			}
			tests := CountDeclaredTests(jobs[index].dir)
			pass(name, tests)
			record(name, jobs[index].hash, tests)
		}
	}
	if cacheDirty {
		if err := SaveProofCache(live, cache); err != nil {
			fmt.Fprintf(deps.stderr(), "tillr-roll: proof cache not saved: %v\n", err)
		}
	}
	return proof, nil
}

type moduleVerification struct {
	name     string
	dir      string
	relative string
	hash     string
}

const sharedTillrModule = "tillr"

type moduleVerificationResult struct {
	err         error
	failedTests []FailedTest
}

func verifyModule(job moduleVerification, gatePath, work string, prior CachedModuleProof, buildEnv []string, deps *Deps) moduleVerificationResult {
	// Older roll caches may contain scenario failures. For the shared module,
	// verify with the exclusion below instead of retrying historical selectors.
	if job.name != sharedTillrModule && len(prior.FailedTests) > 0 {
		if err := verifyPreviouslyFailed(job, prior.FailedTests, buildEnv, deps); err != nil {
			return moduleVerificationResult{err: err, failedTests: prior.FailedTests}
		}
	}

	scratch := filepath.Join(work, "module-scratch", job.name)
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return moduleVerificationResult{err: err}
	}
	timeout := verificationTimeout(deps)
	if isSharded(job.relative) {
		eventsPath := filepath.Join(scratch, "events.jsonl")
		err := deps.stepped("test "+job.name, func() error {
			args := []string{
				gatePath, "shards", job.relative, "-k", "6", "--timeout", timeout,
				"--scratch", scratch, "--events", eventsPath,
			}
			if job.name == sharedTillrModule {
				args = append(args, "--exclude-package", "github.com/mschulkind-oss/tillr/scenario")
			}
			_, err := deps.run(args, RunOpts{Dir: filepath.Dir(filepath.Dir(job.dir)), Env: buildEnv, CaptureOutput: true})
			return err
		})
		return moduleVerificationResult{err: err, failedTests: readFailedTests(eventsPath, err)}
	}

	result, err := deps.run([]string{"go", "test", "-count=1", "-timeout", timeout, "-json", "./..."}, RunOpts{
		Dir: job.dir, Env: buildEnv, CaptureOutput: true,
	})
	if err != nil {
		return moduleVerificationResult{err: deps.stepped("test "+job.name, func() error { return err }), failedTests: failedTestsFromJSON(result.Stdout + "\n" + result.Stderr)}
	}
	return moduleVerificationResult{}
}

func verifyPreviouslyFailed(job moduleVerification, failed []FailedTest, buildEnv []string, deps *Deps) error {
	failed = append([]FailedTest(nil), failed...)
	sort.Slice(failed, func(i, j int) bool {
		if failed[i].Package == failed[j].Package {
			return failed[i].Test < failed[j].Test
		}
		return failed[i].Package < failed[j].Package
	})
	for _, ft := range failed {
		segments := strings.Split(ft.Test, "/")
		for i, segment := range segments {
			segments[i] = "^" + regexp.QuoteMeta(segment) + "$"
		}
		pattern := strings.Join(segments, "/")
		target := ft.Package
		if target == "" {
			target = "./..."
		}
		if err := deps.stepped("failed tests "+job.name, func() error {
			_, err := deps.run([]string{"go", "test", "-count=1", "-timeout", verificationTimeout(deps), "-run", pattern, target}, RunOpts{
				Dir: job.dir, Env: buildEnv, CaptureOutput: true,
			})
			return err
		}); err != nil {
			return err
		}
	}
	return nil
}

func readFailedTests(path string, cause error) []FailedTest {
	data, _ := os.ReadFile(path)
	failed := failedTestsFromJSON(string(data))
	if len(failed) != 0 {
		return failed
	}
	var exitErr *ExitError
	if errors.As(cause, &exitErr) {
		return failedTestsFromJSON(exitErr.Stdout + "\n" + exitErr.Stderr)
	}
	return failed
}

func failedTestsFromJSON(text string) []FailedTest {
	seen := make(map[FailedTest]bool)
	var failed []FailedTest
	for _, line := range strings.Split(text, "\n") {
		var event struct {
			Action  string `json:"Action"`
			Package string `json:"Package"`
			Test    string `json:"Test"`
		}
		if json.Unmarshal([]byte(line), &event) != nil || event.Action != "fail" || event.Test == "" {
			continue
		}
		ft := FailedTest{Package: event.Package, Test: event.Test}
		if !seen[ft] {
			seen[ft] = true
			failed = append(failed, ft)
		}
	}
	sort.Slice(failed, func(i, j int) bool {
		if failed[i].Package == failed[j].Package {
			return failed[i].Test < failed[j].Test
		}
		return failed[i].Package < failed[j].Package
	})
	leaf := failed[:0]
	for _, candidate := range failed {
		isLeaf := true
		for _, other := range failed {
			if other.Package == candidate.Package && strings.HasPrefix(other.Test, candidate.Test+"/") {
				isLeaf = false
				break
			}
		}
		if isLeaf {
			leaf = append(leaf, candidate)
		}
	}
	return leaf
}

// StageSchemaRoll stages sibling binaries in live/.tillr-schema-roll-<digest>
// and atomically replaces live/tillr-drain.
func StageSchemaRoll(stage, live, tip, store string) (string, error) {
	drain := filepath.Join(stage, "tillr-drain")
	d, err := Digest(drain)
	if err != nil {
		return "", err
	}
	pending := filepath.Join(live, SchemaStage+d)
	absStore, err := resolvePath(store)
	if err != nil {
		return "", err
	}
	rollMeta, err := json.Marshal(struct {
		Commit string `json:"commit"`
		Store  string `json:"store"`
	}{
		Commit: tip,
		Store:  absStore,
	})
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(filepath.Join(stage, "roll.json"), rollMeta, 0o644); err != nil {
		return "", err
	}
	if !pathExists(pending) {
		if err := os.Rename(stage, pending); err != nil {
			return "", err
		}
		if err := os.Rename(filepath.Join(pending, "tillr-drain"), filepath.Join(live, "tillr-drain")); err != nil {
			return "", err
		}
	} else {
		if err := os.Rename(drain, filepath.Join(live, "tillr-drain")); err != nil {
			return "", err
		}
	}
	return pending, nil
}

// WatchRetirement hides the installed tillr-watch binary while keeping it recoverable until Commit.
type WatchRetirement struct {
	watch  string
	backup string
	remove func(string) error
}

// NewWatchRetirement creates a WatchRetirement for the given live bin directory.
func NewWatchRetirement(live string, deps *Deps) *WatchRetirement {
	remove := os.Remove
	if deps != nil && deps.Remove != nil {
		remove = deps.Remove
	}
	return &WatchRetirement{
		watch:  filepath.Join(live, "tillr-watch"),
		remove: remove,
	}
}

// MoveAside moves live/tillr-watch to a temporary backup file if present.
func (w *WatchRetirement) MoveAside() error {
	_, err := os.Lstat(w.watch)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(w.watch), ".tillr-watch-")
	if err != nil {
		return err
	}
	backup := tmp.Name()
	_ = tmp.Close()
	if err := os.Rename(w.watch, backup); err != nil {
		_ = w.remove(backup)
		return err
	}
	w.backup = backup
	return nil
}

// Commit removes the backup, finalizing retirement of tillr-watch.
func (w *WatchRetirement) Commit() error {
	if w.backup != "" {
		if err := w.remove(w.backup); err != nil {
			return err
		}
		w.backup = ""
	}
	return nil
}

// Close restores the backup if Commit was not called.
func (w *WatchRetirement) Close() {
	if w.backup != "" {
		_ = os.Rename(w.backup, w.watch)
		w.backup = ""
	}
}

// StampedCommit reads the commit SHA from tillr-roll.commit beside live, or "" if absent.
func StampedCommit(live string) string {
	b, err := os.ReadFile(filepath.Join(filepath.Dir(live), Rolled))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

// PublishWatchRetirement atomically writes the watch retirement marker.
func PublishWatchRetirement(marker, tip, stage string) error {
	tmp, err := os.CreateTemp(filepath.Dir(marker), "."+filepath.Base(marker)+"-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	payload, err := json.Marshal(struct {
		Commit string `json:"commit"`
		Stage  string `json:"stage"`
	}{
		Commit: tip,
		Stage:  filepath.Base(stage),
	})
	if err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, marker); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// SettleWatchRetirement completes or discards any pending tillr-watch.retire marker.
func SettleWatchRetirement(live string, deps *Deps) error {
	marker := filepath.Join(filepath.Dir(live), WatchRetire)
	record, err := os.ReadFile(marker)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var pending struct {
		Stage  *string `json:"stage"`
		Commit *string `json:"commit"`
	}
	if err := json.Unmarshal(record, &pending); err == nil &&
		pending.Stage != nil && watchStageRe.MatchString(*pending.Stage) &&
		pending.Commit != nil {
		if pathExists(filepath.Join(live, *pending.Stage)) {
			return nil
		}
		if StampedCommit(live) == *pending.Commit {
			retirement := NewWatchRetirement(live, deps)
			defer retirement.Close()
			if err := retirement.MoveAside(); err != nil {
				return err
			}
			if err := removeIgnoringNotExist(deps, marker); err != nil {
				return err
			}
			if err := retirement.Commit(); err != nil {
				_ = os.WriteFile(marker, record, 0o644)
				return err
			}
			return nil
		}
	}
	return removeIgnoringNotExist(deps, marker)
}

// RollCommit builds, smokes, and installs tip from a clean checkout.
func RollCommit(root, live, tip string, noRequest bool, store string, deps *Deps) (int, error) {
	retirement := NewWatchRetirement(live, deps)
	defer retirement.Close()
	status, err := InstallCommit(root, live, tip, noRequest, store, retirement, deps)
	if err != nil {
		return 1, err
	}
	if status == 0 {
		if err := deps.stepped("install", retirement.Commit); err != nil {
			return 1, err
		}
	}
	return status, nil
}

// InstallCommit performs the checkout, optional module verification, build, smoke, loop check, install, and restart sequence.
func InstallCommit(root, live, tip string, noRequest bool, store string, retirement *WatchRetirement, deps *Deps) (int, error) {
	session, err := newRollSession(root, live, tip, noRequest, store, retirement, deps)
	if err != nil {
		return 1, err
	}
	defer session.close()
	return session.run(context.Background())
}

func shortHex(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// RunScenarios runs the scenario suite in source against the staged binaries in stage
// and returns the admitting scenario run ID on success.
func RunScenarios(root, source, stage, work, tip, store string, buildEnv []string, deps *Deps) (string, error) {
	scenarioDir := filepath.Join(source, "tools/tillr/scenario")
	if !isDir(scenarioDir) {
		return "", nil
	}
	drainDigest, err := Digest(filepath.Join(stage, DrainProgram))
	if err != nil {
		return "", &RollFailedError{Step: "scenario suite", Cause: err, Detail: err.Error()}
	}
	scenarioRun := fmt.Sprintf("scenario-%s-%s", shortHex(tip), shortHex(drainDigest))
	scenarioEnv := withEnvVar(buildEnv, "TILLR_SCENARIO_BIN_DIR", stage)
	args := []string{"go", "test", "-v", "-timeout", scenarioGoTimeout, "./scenario"}
	opts := RunOpts{Dir: filepath.Join(source, "tools/tillr"), Env: scenarioEnv}
	var result CmdResult
	var stalled bool
	if err := deps.stepped("scenario suite", func() error {
		// Keep injected command runners available to roll lifecycle fixtures. The
		// production path below owns the process and supervises its progress.
		if deps != nil && deps.Run != nil {
			var err error
			result, err = deps.run(args, opts)
			return err
		}
		var err error
		var state scenarioWatchState
		result, state, err = runScenarioCommand(args, opts, work, nil, deps)
		stalled = state.Stalled()
		return err
	}); err != nil {
		detail := scenarioFailureDetail(result.Stdout+"\n"+result.Stderr, FailureDetail(err), stalled)
		return "", &RollFailedError{Step: "scenario suite", Cause: err, Detail: detail}
	}
	return scenarioRun, nil
}

// Keep named running cases and the watchdog diagnosis ahead of the flattened
// failure: the roll-failed face carries only this diagnostic, not the raw log.
func scenarioFailureDetail(output, failure string, stalled bool) string {
	detail := []string{"scenario timeout: disabled; guarded by 15-minute progress watchdog"}
	if stalled {
		detail = append(detail, "scenario stalled: no output or process CPU progress for 15m")
	}
	var running []string
	alarm, inRunning := false, false
	active := make(map[string]bool)
	var order []string
	for _, line := range strings.Split(output, "\n") {
		text := strings.TrimSpace(line)
		if strings.HasPrefix(text, "=== RUN   ") {
			name := strings.TrimSpace(strings.TrimPrefix(text, "=== RUN   "))
			if name != "" && !active[name] {
				active[name] = true
				order = append(order, name)
			}
		}
		for _, prefix := range []string{"--- PASS: ", "--- FAIL: ", "--- SKIP: "} {
			if strings.HasPrefix(text, prefix) {
				fields := strings.Fields(strings.TrimPrefix(text, prefix))
				if len(fields) > 0 && strings.HasPrefix(fields[0], "Test") {
					delete(active, fields[0])
				}
			}
		}
		switch {
		case strings.HasPrefix(line, "panic: test timed out after "):
			detail = append(detail, text)
			alarm = true
		case alarm && text == "running tests:":
			inRunning = true
		case inRunning && strings.HasPrefix(text, "Test") && text != line:
			running = append(running, text)
		case inRunning:
			inRunning = false
		}
	}
	for _, name := range order {
		if active[name] {
			running = append(running, name)
		}
	}
	if len(running) > 0 {
		detail = append(detail, "running tests: "+strings.Join(uniqueStrings(running), " "))
	}
	detail = append(detail, failure)
	if trimmed := strings.TrimSpace(output); trimmed != "" {
		detail = append(detail, "scenario output:\n"+trimmed)
	}
	return strings.Join(detail, "\n")
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

// Roll rolls one commit: the named commit, or HEAD at the moment the lock is acquired.
func Roll(root, live string, noRequest bool, commit string, deps *Deps) (int, error) {
	store := filepath.Join(root, ".tillr/state.db")
	if err := os.MkdirAll(filepath.Dir(live), 0o755); err != nil {
		return 1, err
	}
	lockPath := filepath.Join(filepath.Dir(live), "tillr-roll.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return 1, err
	}
	defer lockFile.Close()

	waited := false
	err = unix.Flock(int(lockFile.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		waited = true
		deps.onWait()
		err = unix.Flock(int(lockFile.Fd()), unix.LOCK_EX)
	}
	if err != nil {
		return 1, err
	}
	defer func() { _ = unix.Flock(int(lockFile.Fd()), unix.LOCK_UN) }()

	if err := SettleWatchRetirement(live, deps); err != nil {
		return 1, err
	}
	rev := commit
	if rev == "" {
		rev = "HEAD"
	}
	tip, err := deps.git(root, "rev-parse", "--verify", rev+"^{commit}")
	if err != nil {
		return 1, err
	}
	rolled := filepath.Join(filepath.Dir(live), Rolled)
	// A completed default roll does not guarantee module verification ran.
	if waited && commit == "" && !deps.shouldVerifyModules() {
		if b, err := os.ReadFile(rolled); err == nil && strings.TrimSpace(string(b)) == tip {
			short := tip
			if len(short) > 12 {
				short = short[:12]
			}
			_, _ = fmt.Fprintf(deps.stdout(), "tillr-roll: %s was rolled while this request waited\n", short)
			_ = flushWriter(deps.stdout())
			return 0, nil
		}
	}

	status, err := deps.rollCommit(root, live, tip, noRequest, store)
	if err != nil {
		var rf *RollFailedError
		if errors.As(err, &rf) {
			deps.recordFailure(store, tip, rf.Step, rf.Detail)
		}
		return 1, err
	}
	if err := deps.prebuildLaunchers(root); err != nil {
		_, _ = fmt.Fprintf(deps.stderr(), "tillr-roll: launcher prebuild skipped: %v\n", err)
	}
	return status, nil
}

// defaultRestart asks one role's installed program to restart and wait, and reads the
// answer from the JSON record the face prints with --json. A refusal exits nonzero with its
// record; any other nonzero exit, or output that is not a record, is "error".
func defaultRestart(live, root, role string, parent ...context.Context) string {
	ctx := context.Background()
	if len(parent) > 0 && parent[0] != nil {
		ctx = parent[0]
	}
	ctx, cancel := context.WithTimeout(ctx, DefaultRestartTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, filepath.Join(live, "tillr-"+role), "restart", "--root", root, "--wait", "--json")
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, os.Stderr
	milestone := "restart command not started"
	err := cmd.Start()
	if err == nil {
		milestone = "restart command started; no acknowledgment received"
		err = cmd.Wait()
	}
	var answer struct {
		Answer string `json:"answer"`
	}
	received := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &answer) == nil && answer.Answer != ""
	if ctx.Err() != nil {
		if received {
			milestone = fmt.Sprintf("received %q acknowledgment", answer.Answer)
		}
		stopped := "canceled"
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			stopped = "timed out"
		}
		_, _ = fmt.Fprintf(os.Stderr, "tillr-roll: restart %s %s: %v (last confirmed milestone: %s)\n", role, stopped, ctx.Err(), milestone)
		return "error"
	}
	if !received {
		return "error"
	}
	if err == nil || answer.Answer == "refused" {
		return answer.Answer
	}
	return "error"
}

// schemaRollRequired reads the record `loop --check --json` prints. Output that is not a
// record (a program that prints nothing) means no schema roll.
func schemaRollRequired(stdout string) bool {
	var rec struct {
		Required bool `json:"schema_migration_required"`
	}
	return json.Unmarshal([]byte(strings.TrimSpace(stdout)), &rec) == nil && rec.Required
}

func isSharded(rel string) bool {
	for _, s := range Sharded {
		if s == rel {
			return true
		}
	}
	return false
}

func pathExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func isDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func isFile(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular()
}

func resolvePath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved, nil
	}
	return abs, nil
}

func removeIgnoringNotExist(deps *Deps, path string) error {
	err := deps.remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func filteredEnv(env []string, drop ...string) []string {
	dropSet := make(map[string]struct{}, len(drop))
	for _, k := range drop {
		dropSet[k] = struct{}{}
	}
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		if _, skip := dropSet[key]; !skip {
			out = append(out, entry)
		}
	}
	return out
}

func withEnvVar(env []string, key, val string) []string {
	out := filteredEnv(env, key)
	return append(out, key+"="+val)
}

func splitLines(s string) []string {
	s = strings.TrimSuffix(s, "\n")
	if s == "" {
		return nil
	}
	raw := strings.Split(s, "\n")
	for i := range raw {
		raw[i] = strings.TrimSuffix(raw[i], "\r")
	}
	return raw
}

func shellJoin(args []string) string {
	quoted := make([]string, len(args))
	for i, arg := range args {
		quoted[i] = shellQuote(arg)
	}
	return strings.Join(quoted, " ")
}

func shellQuote(s string) string {
	if s == "" {
		return "''"
	}
	safe := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '_' || c == '@' || c == '%' || c == '+' || c == '=' || c == ':' || c == ',' ||
			c == '.' || c == '/' || c == '-') {
			safe = false
			break
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func copyDir(src, dst string) error {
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
			info, err := d.Info()
			if err != nil {
				return err
			}
			return os.MkdirAll(target, info.Mode().Perm())
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		in, err := os.Open(path)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, info.Mode().Perm())
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		return out.Close()
	})
}

// LoopArgsEnv names the environment variable in which the running loop hands the roll the
// policy, profile and lane arguments it was started with, as a JSON array of strings. The
// loop check of the replacement is given them, so it resolves the same policy the running
// loop uses rather than walking the policy rungs to a tracked example. The drain's
// rollargs package writes the same name.
const LoopArgsEnv = "TILLR_ROLL_LOOP_ARGS"

func loopArgsFromEnv(value string) []string {
	if value == "" {
		return nil
	}
	var args []string
	if err := json.Unmarshal([]byte(value), &args); err != nil {
		return nil
	}
	return args
}
