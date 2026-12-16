package gate

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/record"
)

// AdapterRecordVersion is the record_version every gate.adapter.* record carries.
const AdapterRecordVersion = 1

// Record kinds of the test-runner adapter wire contract (test-runner-adapters.md D-TRA1).
const (
	AdapterListRequestKind   = "gate.adapter.list-request"
	AdapterListResultKind    = "gate.adapter.list-result"
	AdapterSelectRequestKind = "gate.adapter.select-request"
	AdapterSelectResultKind  = "gate.adapter.select-result"
	AdapterRunRequestKind    = "gate.adapter.run-request"
	AdapterRunResultKind     = "gate.adapter.run-result"
	AdapterEventKind         = "gate.adapter.event"
)

// Exit codes an adapter or the gate answers with. They are the record package's
// names so no caller keeps a copy of the numbers.
const (
	ExitOK           = record.ExitOK
	ExitNegative     = record.ExitNegative
	ExitUsage        = record.ExitUsage
	ExitIncompatible = record.ExitIncompatible
	ExitExternal     = record.ExitExternal
	ExitInternal     = record.ExitInternal
	ExitStalled      = record.ExitStalled
)

// TestID identifies one test across runs, worktrees and commits (D-TRA2). Suite is
// repository-relative; Case is the ordered hierarchy from the top-level test down.
type TestID struct {
	Adapter string   `json:"adapter"`
	Suite   string   `json:"suite"`
	Case    []string `json:"case"`
	Variant string   `json:"variant,omitempty"`
}

// goTestKeyPrefix and testKeyPrefix are the two spellings of a canonical test key.
const (
	goTestKeyPrefix = "go-test:"
	testKeyPrefix   = "test:"
)

// goTestKeyable reports whether id has the plain go-test shape that FormatTestKey
// spells as go-test:<suite>:<case joined by "/">: no variant, and no case segment
// that is empty or contains ':' or '/'.
func goTestKeyable(id TestID) bool {
	if id.Adapter != "go-test" || id.Variant != "" || id.Suite == "" || len(id.Case) == 0 {
		return false
	}
	for _, seg := range id.Case {
		if seg == "" || strings.ContainsAny(seg, ":/") {
			return false
		}
	}
	return true
}

// FormatTestKey returns the canonical string key of id (D-TRA2). A plain go-test
// identity is go-test:<suite>:<case joined by "/">, byte-identical to the spelling
// JudgeHeavyGo and D-TPF1 use. Every other identity is "test:" followed by its
// compact canonical JSON in the order adapter, suite, case, variant.
func FormatTestKey(id TestID) string {
	if goTestKeyable(id) {
		return goTestKeyPrefix + id.Suite + ":" + strings.Join(id.Case, "/")
	}
	raw, err := json.Marshal(id)
	if err != nil {
		// A TestID holds only strings; marshalling cannot fail.
		panic(fmt.Sprintf("gate: marshalling TestID: %v", err))
	}
	return testKeyPrefix + string(raw)
}

// ParseTestKey is the inverse of FormatTestKey. It refuses any key that is not the
// canonical spelling of the identity it names, so two spellings never name one test.
// Suites may contain ':' (Go import paths do); the case part follows the last ':'
// because a go-test case segment never contains one.
func ParseTestKey(key string) (TestID, error) {
	if rest, ok := strings.CutPrefix(key, goTestKeyPrefix); ok {
		idx := strings.LastIndex(rest, ":")
		if idx <= 0 || idx == len(rest)-1 {
			return TestID{}, fmt.Errorf("test key %q: expected go-test:<suite>:<case>", key)
		}
		id := TestID{Adapter: "go-test", Suite: rest[:idx], Case: strings.Split(rest[idx+1:], "/")}
		if !goTestKeyable(id) || FormatTestKey(id) != key {
			return TestID{}, fmt.Errorf("test key %q: not canonical", key)
		}
		return id, nil
	}
	if rest, ok := strings.CutPrefix(key, testKeyPrefix); ok {
		var id TestID
		if err := json.Unmarshal([]byte(rest), &id); err != nil {
			return TestID{}, fmt.Errorf("test key %q: %w", key, err)
		}
		if id.Adapter == "" || id.Suite == "" || len(id.Case) == 0 {
			return TestID{}, fmt.Errorf("test key %q: adapter, suite and case are required", key)
		}
		if FormatTestKey(id) != key {
			return TestID{}, fmt.Errorf("test key %q: not canonical", key)
		}
		return id, nil
	}
	return TestID{}, fmt.Errorf("test key %q: unknown prefix", key)
}

// FailureKinds is the closed set of failure_kind values an adapter may report.
var FailureKinds = []string{"assertion", "deadlock", "panic", "setup", "sigquit", "timeout"}

// ValidFailureKind reports whether kind is in the closed FailureKinds set.
func ValidFailureKind(kind string) bool {
	i := sort.SearchStrings(FailureKinds, kind)
	return i < len(FailureKinds) && FailureKinds[i] == kind
}

// ListRequest is the gate.adapter.list-request payload (D-TRA1 §2.4).
type ListRequest struct {
	CheckID  string          `json:"check_id"`
	Worktree string          `json:"worktree"`
	Workdir  string          `json:"workdir"`
	Config   json.RawMessage `json:"config,omitempty"`
	Suites   []string        `json:"suites,omitempty"`
}

// ListedTest is one enumerated test.
type ListedTest struct {
	ID   TestID `json:"id"`
	File string `json:"file,omitempty"`
}

// ListResult is the gate.adapter.list-result payload. Tests are sorted by (suite, case).
type ListResult struct {
	CheckID string       `json:"check_id"`
	Adapter string       `json:"adapter"`
	Tests   []ListedTest `json:"tests"`
}

// SelectRequest is the gate.adapter.select-request payload.
type SelectRequest struct {
	CheckID      string          `json:"check_id"`
	Worktree     string          `json:"worktree"`
	Workdir      string          `json:"workdir"`
	Config       json.RawMessage `json:"config,omitempty"`
	BaseSHA      string          `json:"base_sha"`
	HeadSHA      string          `json:"head_sha"`
	ChangedPaths []string        `json:"changed_paths"`
}

// SelectResult is the gate.adapter.select-result payload. When None is true the gate
// records pass with zero affected tests and does not spawn the runner.
type SelectResult struct {
	CheckID        string   `json:"check_id"`
	Adapter        string   `json:"adapter"`
	SelectionMS    int64    `json:"selection_ms"`
	None           bool     `json:"none"`
	SelectedSuites []string `json:"selected_suites"`
	SelectedTests  []TestID `json:"selected_tests,omitempty"`
	DeferredSuites []string `json:"deferred_suites,omitempty"`
}

// RunRequest is the gate.adapter.run-request payload. Mode is "all" or "include"; with
// "include" only Tests run, and RequirePresent refuses a named test the runner cannot
// find (it reports absent).
type RunRequest struct {
	CheckID        string          `json:"check_id"`
	Worktree       string          `json:"worktree"`
	Workdir        string          `json:"workdir"`
	ScratchDir     string          `json:"scratch_dir"`
	Config         json.RawMessage `json:"config,omitempty"`
	Mode           string          `json:"mode"`
	Tests          []TestID        `json:"tests,omitempty"`
	ExcludeTests   []TestID        `json:"exclude_tests,omitempty"`
	PriorFailed    []TestID        `json:"prior_failed,omitempty"`
	RequirePresent bool            `json:"require_present"`
	Cache          bool            `json:"cache"`
	Race           bool            `json:"race"`
	Repeat         int             `json:"repeat"`
	MaxWorkers     int             `json:"max_workers,omitempty"`
}

// Outcome values an adapter reports per test.
const (
	OutcomePass    = "pass"
	OutcomeFail    = "fail"
	OutcomeSkipped = "skipped"
	OutcomeAbsent  = "absent"
)

// TestOutcome is one test's observed result.
type TestOutcome struct {
	ID          TestID `json:"id"`
	Outcome     string `json:"outcome"`
	FailureKind string `json:"failure_kind,omitempty"`
	DurationMS  int64  `json:"duration_ms,omitempty"`
	Cached      bool   `json:"cached"`
	Where       string `json:"where,omitempty"`
	Assertion   string `json:"assertion,omitempty"`
	Output      string `json:"output,omitempty"`
	InputDigest string `json:"input_digest,omitempty"`
}

// Unattributed error kinds: a failure that cannot be pinned on one test.
const (
	UnattributedCompile    = "compile"
	UnattributedSuiteSetup = "suite_setup"
	UnattributedCrash      = "crash"
)

// UnattributedError is a failure outside any single test (D-TRA1 §2.4).
type UnattributedError struct {
	Suite   string `json:"suite"`
	Kind    string `json:"kind"`
	Where   string `json:"where,omitempty"`
	Summary string `json:"summary"`
	Output  string `json:"output"`
}

// RunResult is the gate.adapter.run-result payload: one shape for every runner.
type RunResult struct {
	CheckID            string              `json:"check_id"`
	Adapter            string              `json:"adapter"`
	Status             string              `json:"status"`
	DurationMS         int64               `json:"duration_ms"`
	Tests              []TestOutcome       `json:"tests"`
	UnattributedErrors []UnattributedError `json:"unattributed_errors"`
}

// AdapterEvent is one line of the --events JSONL stream an adapter writes while it runs.
type AdapterEvent struct {
	Adapter   string  `json:"adapter"`
	Seq       int     `json:"seq"`
	Event     string  `json:"event"`
	ID        *TestID `json:"id,omitempty"`
	Outcome   string  `json:"outcome,omitempty"`
	Completed int     `json:"completed,omitempty"`
	Total     int     `json:"total,omitempty"`
}

// Event kinds an adapter streams (D-TRA1 §2.3).
const (
	EventTestStarted  = "test-started"
	EventTestFinished = "test-finished"
	EventProgress     = "progress"
)
