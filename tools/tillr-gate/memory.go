package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-gate/internal/storage"
	"github.com/mschulkind-oss/tillr/checkresult"
)

// treeInput is a Git entry at the judged tree, not the worktree's current bytes.
// Mode participates too: making a program executable can change a check's verdict.
type treeInput struct {
	Path   string
	Object string
	Mode   string
}

func memoryGitOutput(root string, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		if exit, ok := err.(*exec.ExitError); ok {
			return nil, fmt.Errorf("git %v: %s", args, strings.TrimSpace(string(exit.Stderr)))
		}
		return nil, fmt.Errorf("git %v: %w", args, err)
	}
	return out, nil
}

func readTreeInputs(root, tree string) ([]treeInput, error) {
	return readTreeInputsScoped(root, tree, nil)
}

func readTreeInputsScoped(root, tree string, pathspecs []string) ([]treeInput, error) {
	args := []string{"ls-tree", "-r", "-z", tree}
	if len(pathspecs) > 0 {
		args = append(args, "--")
		args = append(args, pathspecs...)
	}
	raw, err := memoryGitOutput(root, args...)
	if err != nil {
		return nil, err
	}
	var inputs []treeInput
	for _, entry := range strings.Split(string(raw), "\x00") {
		if entry == "" {
			continue
		}
		metadata, path, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(metadata)
		if !ok || len(fields) != 3 {
			return nil, fmt.Errorf("malformed ls-tree entry %q", entry)
		}
		inputs = append(inputs, treeInput{Path: path, Object: fields[2], Mode: fields[0]})
	}
	return inputs, nil
}

func parseReadRule(raw string) (pattern string, exclude, isDir bool) {
	if strings.HasPrefix(raw, "!") {
		exclude = true
		raw = raw[1:]
	}
	slashed := filepath.ToSlash(raw)
	isDir = strings.HasSuffix(slashed, "/")
	pattern = strings.TrimPrefix(filepath.ToSlash(filepath.Clean(raw)), "./")
	return pattern, exclude, isDir
}

func validateReadRule(raw string) error {
	if strings.HasPrefix(raw, "!") && strings.TrimSpace(raw[1:]) == "" {
		return fmt.Errorf("exclusion has an empty pattern")
	}
	pattern, _, _ := parseReadRule(raw)
	if strings.ContainsAny(pattern, "*?[") {
		for _, seg := range strings.Split(pattern, "/") {
			if seg == "**" {
				continue
			}
			if _, err := path.Match(seg, ""); err != nil {
				return fmt.Errorf("pattern %q: %w", raw, err)
			}
		}
	}
	return nil
}

func matchGlobSegments(pSegs, nSegs []string) bool {
	if len(pSegs) == 0 {
		return len(nSegs) == 0
	}
	if pSegs[0] == "**" {
		for len(pSegs) > 1 && pSegs[1] == "**" {
			pSegs = pSegs[1:]
		}
		if len(pSegs) == 1 {
			return true
		}
		for i := 0; i <= len(nSegs); i++ {
			if matchGlobSegments(pSegs[1:], nSegs[i:]) {
				return true
			}
		}
		return false
	}
	if len(nSegs) == 0 {
		return false
	}
	ok, err := path.Match(pSegs[0], nSegs[0])
	if err != nil || !ok {
		return false
	}
	return matchGlobSegments(pSegs[1:], nSegs[1:])
}

func matchReadRule(pattern string, isDir bool, target string) bool {
	if pattern == "." {
		return true
	}
	if strings.ContainsAny(pattern, "*?[") {
		pSegs := strings.Split(pattern, "/")
		nSegs := strings.Split(target, "/")
		if matchGlobSegments(pSegs, nSegs) {
			return true
		}
		if isDir {
			return matchGlobSegments(append(pSegs, "**"), nSegs)
		}
		return false
	}
	return target == pattern || strings.HasPrefix(target, pattern+"/")
}

func coversPath(reads []string, target string) bool {
	if len(reads) == 0 {
		return true
	}
	if target != "" {
		target = strings.TrimPrefix(filepath.ToSlash(filepath.Clean(target)), "./")
	}
	included := false
	for _, raw := range reads {
		pattern, exclude, isDir := parseReadRule(raw)
		if !exclude && matchReadRule(pattern, isDir, target) {
			included = true
			break
		}
	}
	if !included {
		return false
	}
	for _, raw := range reads {
		pattern, exclude, isDir := parseReadRule(raw)
		if exclude && matchReadRule(pattern, isDir, target) {
			return false
		}
	}
	return true
}

// The declaration digest carries the original declaration's exact bytes through a
// plan. The effective step is hashed as well, so older or hand-written plans cannot
// reuse a result for a different command or execution environment.
func treeFingerprint(check PlanCheck, inputs []treeInput, root string) (string, error) {
	selected := []treeInput{}
	for _, input := range inputs {
		if coversPath(check.Reads, input.Path) {
			selected = append(selected, input)
		}
	}
	versions := []string{}
	for _, tool := range check.Tools {
		if filepath.Base(tool) == "sh" {
			// POSIX sh implementations such as dash have no --version flag.
			// Verify sh runs -c and hash the resolved executable instead.
			cmd := exec.Command(tool, "-c", `command -v "$0"`)
			cmd.Dir = root
			cmd.Env = checkEnv(check)
			raw, err := cmd.CombinedOutput()
			if err != nil {
				return "", fmt.Errorf("version of tool %q: %w: %s", tool, err, strings.TrimSpace(string(raw)))
			}
			resolved := strings.TrimSpace(string(raw))
			if target, err := filepath.EvalSymlinks(resolved); err == nil {
				resolved = target
			}
			body, err := os.ReadFile(resolved)
			if err != nil {
				return "", fmt.Errorf("version of tool %q: %w", tool, err)
			}
			sum := sha256.Sum256(body)
			versions = append(versions, tool, hex.EncodeToString(sum[:]))
			continue
		}
		args := []string{"--version"}
		// Go's documented version command is a subcommand, not a flag.
		// Select it explicitly; a failed identity command is never retried
		// with guesses or treated as a tool-free fingerprint.
		if filepath.Base(tool) == "go" {
			args = []string{"version"}
		}
		cmd := exec.Command(tool, args...)
		cmd.Dir = root
		cmd.Env = checkEnv(check)
		raw, err := cmd.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("version of tool %q: %w: %s", tool, err, strings.TrimSpace(string(raw)))
		}
		versions = append(versions, tool, string(raw))
	}
	if check.CheckID == "go-build" {
		identity, _, err := goBuildIdentity(check, root, inputs)
		if err != nil {
			return "", err
		}
		versions = append(versions, "go build environment", identity)
	}
	refs, missing, err := resolveRefNeeds(check, root)
	if err != nil {
		return "", err
	}
	if len(missing) != 0 {
		return "", fmt.Errorf("ref needs became unavailable while fingerprinting: %v", missing)
	}
	raw, err := json.Marshal(struct {
		Format   int
		Check    PlanCheck
		Inputs   []treeInput
		Versions []string
		Refs     []refInput
	}{2, check, selected, versions, refs})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// bindingState is read before lookup, and again after execution before publication.
// A rename contributes both paths. Git-ignored inputs are deliberately not covered.
type bindingState struct {
	DifferentHEAD bool
	Paths         []string
}

func readBinding(root, tree string, pathspecs []string) (bindingState, error) {
	head, err := memoryGitOutput(root, "rev-parse", "HEAD^{tree}")
	if err != nil {
		return bindingState{}, err
	}
	state := bindingState{DifferentHEAD: strings.TrimSpace(string(head)) != tree}
	if state.DifferentHEAD {
		// unboundPath always reports "HEAD" when HEAD^{tree} != tree, so scanning
		// the working tree for dirty or untracked files cannot change the result.
		return state, nil
	}
	statusArgs := []string{"status", "--porcelain=v1", "-z", "--untracked-files=all"}
	if len(pathspecs) > 0 {
		statusArgs = append(statusArgs, "--")
		statusArgs = append(statusArgs, pathspecs...)
	}
	raw, err := memoryGitOutput(root, statusArgs...)
	if err != nil {
		return bindingState{}, err
	}
	entries := strings.Split(string(raw), "\x00")
	for i := 0; i < len(entries); i++ {
		entry := entries[i]
		if entry == "" {
			continue
		}
		if len(entry) < 4 {
			return bindingState{}, fmt.Errorf("malformed git status entry %q", entry)
		}
		state.Paths = append(state.Paths, entry[3:])
		if strings.ContainsAny(entry[:2], "RC") {
			i++
			if i >= len(entries) || entries[i] == "" {
				return bindingState{}, fmt.Errorf("missing rename source in git status")
			}
			state.Paths = append(state.Paths, entries[i])
		}
	}
	sort.Strings(state.Paths)
	return state, nil
}
func (state bindingState) unboundPath(reads []string) string {
	if state.DifferentHEAD {
		return "HEAD"
	}
	for _, path := range state.Paths {
		if coversPath(reads, path) {
			return path
		}
	}
	return ""
}

// Each verdict has its own filename. Publishing a pass never reads, writes, or
// removes a fail; opposite writers cannot erase each other's evidence.
type storedResult struct {
	CheckID    string `json:"check_id"`
	Result     string `json:"result"`
	DurationMS int64  `json:"duration_ms"`
	Time       string `json:"time"`
	RecordedAt string `json:"recorded_at,omitempty"`
	Tree       string `json:"tree"`
	LogRef     string `json:"log_ref,omitempty"`

	// Format 3 evidence fields.
	Format      int           `json:"format,omitempty"`
	Fingerprint string        `json:"fingerprint,omitempty"`
	Commit      string        `json:"commit,omitempty"`
	Command     []string      `json:"command,omitempty"`
	LogCopy     string        `json:"log_copy,omitempty"`
	LogSHA256   string        `json:"log_sha256,omitempty"`
	Cases       []failingCase `json:"cases,omitempty"`
	Excerpt     string        `json:"excerpt,omitempty"`
}

func canonicalUTCTime(value string) (string, error) {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(value, "Z") {
		return value, nil
	}
	return parsed.UTC().Format(time.RFC3339Nano), nil
}

type resultStore struct {
	dir      string // the results directory: disabled/, enabled/, resolved/ and locks/
	evidence string // the evidence registry; empty derives it from dir
}

func openResultStore(root string) (resultStore, error) {
	common, err := memoryGitOutput(root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return resultStore{}, err
	}
	base := storage.ResolveGateCacheRoot(strings.TrimSpace(string(common)))
	_, _ = storage.MaybePruneGateCache(base)
	return resultStore{dir: filepath.Join(base, "results"), evidence: filepath.Join(base, "evidence")}, nil
}
func (store resultStore) read(key string) (*storedResult, *storedResult, error) {
	read := func(suffix string, want checkresult.Outcome) (*storedResult, error) {
		path := store.keyPath(key, suffix)
		raw, err := os.ReadFile(path)
		if os.IsNotExist(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		var result storedResult
		if err := json.Unmarshal(raw, &result); err != nil {
			return nil, fmt.Errorf("reading %s: %w", path, err)
		}
		if result.Format != 0 && result.Format != evidenceFormat {
			return nil, fmt.Errorf("invalid result file %s: format %d", path, result.Format)
		}
		if result.Time == "" {
			result.Time = result.RecordedAt
		}
		result.RecordedAt = ""
		if result.CheckID == "" || result.Tree == "" || result.Time == "" {
			return nil, fmt.Errorf("invalid result file %s", path)
		}
		classified := classifyCheck(checkresult.Observation{
			Check:  result.CheckID,
			Commit: result.Tree,
			Source: checkresult.CachedRecord,
			Word:   result.Result,
		})
		if classified.Outcome != want {
			return nil, fmt.Errorf("invalid result file %s", path)
		}
		canonical, err := canonicalUTCTime(result.Time)
		if err != nil {
			return nil, fmt.Errorf("invalid time in %s: %w", path, err)
		}
		result.Time = canonical
		// A tombstone retires every record written at or before it.
		if forgot, err := store.readTombstone(key); err != nil {
			return nil, err
		} else if !forgot.IsZero() {
			if written, err := time.Parse(time.RFC3339Nano, canonical); err == nil && !written.After(forgot) {
				return nil, nil
			}
		}
		return &result, nil
	}
	pass, err := read(ResultPass, checkresult.Pass)
	if err != nil {
		return nil, nil, err
	}
	fail, err := read(ResultFail, checkresult.Fail)
	return pass, fail, err
}
func (store resultStore) publish(key string, result storedResult) error {
	classified := classifyCheck(checkresult.Observation{
		Check:  result.CheckID,
		Commit: result.Tree,
		Source: checkresult.CachedRecord,
		Word:   result.Result,
	})
	var suffix string
	switch classified.Outcome {
	case checkresult.Pass:
		suffix = ResultPass
	case checkresult.Fail:
		suffix = ResultFail
	default:
		return fmt.Errorf("cannot store result %q", result.Result)
	}
	result.Format = evidenceFormat
	dir := store.keyDir()
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".result-")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(raw); err != nil {
		file.Close()
		return err
	}
	// Rebuildable cache entry: rely on atomic rename rather than per-file fsync
	// to avoid btrfs tree-log lock storms under concurrent gates.
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), store.keyPath(key, suffix))
}

type treeMemory struct {
	tree      string
	inputs    []treeInput
	pathspecs []string
	mu        sync.Mutex
	binding   bindingState
	store     resultStore
}

func (memory *treeMemory) currentBinding() bindingState {
	memory.mu.Lock()
	defer memory.mu.Unlock()
	return memory.binding
}

func (memory *treeMemory) refreshBinding(root string) (bindingState, error) {
	state, err := readBinding(root, memory.tree, memory.pathspecs)
	if err != nil {
		return bindingState{}, err
	}
	memory.mu.Lock()
	memory.binding = state
	memory.mu.Unlock()
	return state, nil
}

// concreteReadPathspecs returns deduplicated git pathspecs covering every active
// rememberable tree check's declared Reads, or nil when any such check reads the
// whole tree or uses glob patterns.
func concreteReadPathspecs(checks []PlanCheck, disabled map[string]bool) []string {
	seen := map[string]bool{}
	var specs []string
	for _, check := range checks {
		if disabled[check.CheckID] {
			continue
		}
		if check.Scope != "tree" || (check.Remember != nil && !*check.Remember) {
			continue
		}
		if len(check.Reads) == 0 {
			return nil
		}
		for _, raw := range check.Reads {
			pattern, exclude, _ := parseReadRule(raw)
			if exclude {
				continue
			}
			if pattern == "" || pattern == "." || strings.ContainsAny(pattern, "*?[") {
				return nil
			}
			if !seen[pattern] {
				seen[pattern] = true
				specs = append(specs, pattern)
			}
		}
	}
	if len(specs) == 0 {
		return nil
	}
	sort.Strings(specs)
	return specs
}

func prepareTreeMemory(plan PlanPayload, root string, disabled map[string]bool) (*treeMemory, error) {
	needed := false
	for _, check := range plan.Checks {
		if disabled[check.CheckID] {
			continue
		}
		if check.Scope == "tree" && (check.Remember == nil || *check.Remember) {
			needed = true
			break
		}
	}
	if !needed {
		return nil, nil
	}
	// Resolve commit spellings too: the comparison is of trees, never commit ids.
	treeRaw, err := memoryGitOutput(root, "rev-parse", plan.TreeSHA+"^{tree}")
	if err != nil {
		return nil, err
	}
	tree := strings.TrimSpace(string(treeRaw))
	pathspecs := concreteReadPathspecs(plan.Checks, disabled)
	inputs, err := readTreeInputsScoped(root, tree, pathspecs)
	if err != nil {
		return nil, err
	}
	binding, err := readBinding(root, tree, pathspecs)
	if err != nil {
		return nil, err
	}
	store, err := openResultStore(root)
	if err != nil {
		return nil, err
	}
	return &treeMemory{tree: tree, inputs: inputs, pathspecs: pathspecs, binding: binding, store: store}, nil
}

func annotateMemory(outcome *VerdictCheck, pass, fail *storedResult, remembered bool) {
	hasPass := false
	if pass != nil {
		outcome.PassTime = pass.Time
		hasPass = classifyCheck(checkresult.Observation{
			Check:  pass.CheckID,
			Commit: pass.Tree,
			Source: checkresult.CachedRecord,
			Word:   pass.Result,
		}).Outcome == checkresult.Pass
	}
	hasFail := false
	if fail != nil {
		outcome.FailTime = fail.Time
		hasFail = classifyCheck(checkresult.Observation{
			Check:  fail.CheckID,
			Commit: fail.Tree,
			Source: checkresult.CachedRecord,
			Word:   fail.Result,
		}).Outcome == checkresult.Fail
	}
	res := classifyCheck(checkresult.Observation{
		Check:  outcome.CheckID,
		Source: checkresult.ResultWord,
		Word:   outcome.Result,
	})
	switch {
	case res.Outcome == checkresult.Pass && hasPass && hasFail:
		outcome.Memory = "flaky"
	case remembered:
		outcome.Memory = "remembered"
	case res.Outcome == checkresult.Pass:
		outcome.Memory = "passed"
	case res.Outcome == checkresult.Fail:
		outcome.Memory = "failed"
	}
}
func (memory *treeMemory) run(check PlanCheck, root, logs string, index int, options RunOptions) (VerdictCheck, error) {
	_, missing, err := resolveRefNeeds(check, root)
	if err != nil {
		failed := classifyCheck(checkresult.Observation{Check: check.CheckID, Source: checkresult.CheckCommand, ProcessError: true})
		return VerdictCheck{CheckID: check.CheckID, Result: verdictWord(failed)}, err
	}
	if len(missing) > 0 {
		failed := classifyCheck(checkresult.Observation{Check: check.CheckID, Source: checkresult.ResultWord, Word: ResultFail})
		return VerdictCheck{CheckID: check.CheckID, Result: verdictWord(failed), MissingNeeds: missing}, nil
	}
	if check.CheckID == "go-build" && memory != nil {
		_, reason, err := goBuildIdentity(check, root, memory.inputs)
		if err != nil {
			failed := classifyCheck(checkresult.Observation{Check: check.CheckID, Commit: memory.tree, Source: checkresult.CheckCommand, ProcessError: true})
			return VerdictCheck{CheckID: check.CheckID, Result: verdictWord(failed)}, err
		}
		if reason != "" {
			outcome := runCheckWithOptions(check, root, logs, index, options, nil)
			outcome.Memory, outcome.UnboundPath = "not remembered", reason
			_, err := memory.refreshBinding(root)
			return outcome, err
		}
	}
	if check.Scope != "tree" || check.Remember != nil && !*check.Remember {
		outcome := runCheckWithOptions(check, root, logs, index, options, nil)
		if memory != nil {
			if _, err := memory.refreshBinding(root); err != nil {
				return outcome, err
			}
		}
		return outcome, nil
	}
	outcome := VerdictCheck{CheckID: check.CheckID, Result: ResultError}
	if path := memory.currentBinding().unboundPath(check.Reads); path != "" {
		outcome = runCheckWithOptions(check, root, logs, index, options, nil)
		outcome.Memory = "not remembered"
		outcome.UnboundPath = path
		// Subsequent checks see changes made by this command too.
		if _, err := memory.refreshBinding(root); err != nil {
			return outcome, err
		}
		return outcome, nil
	}
	key, err := treeFingerprint(check, memory.inputs, root)
	if err != nil {
		return outcome, err
	}
	outcome.Fingerprint = key
	pass, fail, err := memory.store.read(key)
	if err != nil {
		return outcome, err
	}
	if pass != nil {
		cached := classifyCheck(checkresult.Observation{
			Check:  check.CheckID,
			Commit: memory.tree,
			Source: checkresult.CachedRecord,
			Word:   pass.Result,
		})
		if cached.Outcome == checkresult.Pass {
			outcome.Result = verdictWord(cached)
			if options.measureLanding {
				outcome.Execution = executionReused
			}
			annotateMemory(&outcome, pass, fail, true)
			return outcome, nil
		}
		if cached.Outcome == checkresult.Disabled || cached.Outcome == checkresult.Unavailable {
			outcome.Result = verdictWord(cached)
			return outcome, nil
		}
	}
	outcome = runCheckWithOptions(check, root, logs, index, options, fail)
	outcome.Fingerprint = key
	state, err := memory.refreshBinding(root)
	if err != nil {
		return outcome, err
	}
	if path := state.unboundPath(check.Reads); path != "" {
		outcome.Memory = "not remembered"
		outcome.UnboundPath = path
		return outcome, nil
	}
	fresh := classifyCheck(checkresult.Observation{
		Check:  check.CheckID,
		Commit: memory.tree,
		Source: checkresult.ResultWord,
		Word:   outcome.Result,
	})
	if fresh.Outcome != checkresult.Pass && fresh.Outcome != checkresult.Fail {
		return outcome, nil
	}
	// A ref moving during execution means the command's inputs are no longer
	// bound to its initial key. Do not publish that result under either tip.
	currentKey, err := treeFingerprint(check, memory.inputs, root)
	if err != nil {
		return outcome, err
	}
	if currentKey != key {
		outcome.Memory = "not remembered"
		outcome.UnboundPath = "needed ref or tool identity"
		return outcome, nil
	}
	if info, statErr := os.Stat(os.Getenv("TILLR_GO_SHARDS_DISABLE_FAILED_OUT")); os.Getenv("TILLR_GO_SHARDS_DISABLE_FAILED_OUT") != "" && statErr == nil && info.Size() > 0 && fresh.Outcome == checkresult.Pass {
		// The pass hid failed tests. Remembering it would skip those tests on every
		// later proof of this read set, so they would never be disabled or listed again.
		outcome.Memory = "not remembered"
		outcome.UnboundPath = "disabled failed tests"
		return outcome, nil
	}
	if workerRun() {
		// A worker's own run is never registry evidence (D-ER1, D-ER10).
		outcome.Memory = "not remembered"
		outcome.UnboundPath = "worker run"
		return outcome, nil
	}
	result := storedResult{
		CheckID:     check.CheckID,
		Result:      outcome.Result,
		DurationMS:  outcome.DurationMS,
		Time:        time.Now().UTC().Format(time.RFC3339Nano),
		Tree:        memory.tree,
		LogRef:      outcome.LogRef,
		Fingerprint: key,
		Command:     check.Command,
	}
	if head, err := memoryGitOutput(root, "rev-parse", "HEAD"); err == nil {
		result.Commit = strings.TrimSpace(string(head))
	}
	if outcome.LogRef != "" {
		runID := fmt.Sprintf("gate-%d-%d", time.Now().UnixNano(), os.Getpid())
		if copied, sum, err := memory.store.archiveLog(key, runID, outcome.LogRef); err == nil {
			result.LogCopy, result.LogSHA256 = copied, sum
		}
		if fresh.Outcome == checkresult.Fail {
			result.Cases = parseFailingCases(outcome.LogRef)
			result.Excerpt = logExcerpt(outcome.LogRef)
		}
	}
	if err := memory.store.publish(key, result); err != nil {
		return outcome, err
	}
	if result.Commit != "" {
		if err := memory.store.recordCommit(result.Commit, memory.tree, result, key); err != nil {
			return outcome, err
		}
	}
	// This read is for reporting, not merging. The separate files are what preserve
	// an opposite publication between the earlier read and this writer's rename.
	pass, fail, err = memory.store.read(key)
	if err != nil {
		return outcome, err
	}
	annotateMemory(&outcome, pass, fail, false)
	return outcome, nil
}
