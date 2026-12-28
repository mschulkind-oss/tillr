package splitclosing

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr-drain/internal/criterionsupersession"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr-drain/internal/candland"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	StartedKind = "drain.split-closing-started"
	FindingKind = "drain.split-closing-finding"
	RefusedKind = "drain.split-closing-refused"
	HeldKind    = "drain.split-closing-held"
	ClosedKind  = "drain.split-closing-closed"

	RunKindCheck           = "check"
	RunKindExtend          = "extend"
	RunKindDefectiveExtend = "defective-extend"

	briefFile            = "brief.md"
	braceLiteralsFile    = "brace-literals"
	endingCapabilityFile = "ending-capability"
)

type StartedPayload struct {
	ItemID         string                       `json:"item_id"`
	RunID          string                       `json:"run_id"`
	Kind           string                       `json:"kind"`
	StatementHash  string                       `json:"statement_hash"`
	TrunkSHA       string                       `json:"trunk_sha,omitempty"`
	TrunkTree      string                       `json:"trunk_tree,omitempty"`
	AmendmentID    string                       `json:"amendment_id,omitempty"`
	EditRevision   int                          `json:"edit_revision,omitempty"`
	LaneID         string                       `json:"lane_id"`
	OutputPath     string                       `json:"output_path"`
	Route          string                       `json:"route"`
	Seat           string                       `json:"seat"`
	Workflow       string                       `json:"workflow"`
	NodeID         string                       `json:"node_id"`
	Backend        string                       `json:"backend"`
	Landings       []item.SplitPartLanding      `json:"landings,omitempty"`
	DefectiveParts []item.DefectivePartFindings `json:"defective_parts,omitempty"`
}

type FindingPayload struct {
	ItemID        string         `json:"item_id"`
	RunID         string         `json:"run_id"`
	StatementHash string         `json:"statement_hash"`
	TrunkSHA      string         `json:"trunk_sha"`
	Findings      []FindingEntry `json:"findings,omitempty"`
	Reasons       []string       `json:"reasons,omitempty"`
}

type FindingEntry struct {
	CriterionID string               `json:"criterion_id"`
	Reason      string               `json:"reason"`
	Findings    item.VerdictFindings `json:"findings,omitempty"`
}

type RefusedPayload struct {
	ItemID        string `json:"item_id"`
	RunID         string `json:"run_id"`
	StatementHash string `json:"statement_hash"`
	Reason        string `json:"reason"`
}

type HeldPayload struct {
	ItemID        string `json:"item_id"`
	RunID         string `json:"run_id"`
	StatementHash string `json:"statement_hash"`
	Reason        string `json:"reason"`
	Mover         string `json:"mover"`
}

type ClosedPayload struct {
	ItemID             string                  `json:"item_id"`
	RunID              string                  `json:"run_id"`
	StatementHash      string                  `json:"statement_hash"`
	TrunkSHA           string                  `json:"trunk_sha"`
	Outcome            string                  `json:"outcome"`
	Reason             string                  `json:"reason"`
	SupersededCriteria []string                `json:"superseded_criteria"`
	Evidence           []string                `json:"evidence"`
	Parts              []item.SplitPartLanding `json:"parts"`
	Record             string                  `json:"record"`
}

type State struct {
	StatementHash string
	Started       *StartedPayload
	Held          *HeldPayload
	Closed        *ClosedPayload
	Finding       *FindingPayload
	Refused       *RefusedPayload
	// Refusals lists the split-closing-extend refusal reasons for this statement since
	// its latest closing-check finding, oldest first.
	Refusals []string
	// ConsecutiveRefusals counts the Refusals recorded since the latest operator retry
	// of a held run. The circuit breaker holds at candland.SplitExtendRefusalLimit.
	ConsecutiveRefusals int
	RefusalSeq          int64 // Latest refusal across all statements for this parent.
	// HeldSeq is the event sequence of the recorded hold, and HeldTrunkSHA the trunk
	// the held closing check ran against (empty for a run that was not a closing check).
	HeldSeq      int64
	HeldTrunkSHA string
}

type RunState int

const (
	RunStateRunning RunState = iota
	RunStateFinished
)

type RunResult struct {
	Record run.Record
	Err    error
}

type AdvanceResult struct {
	Worked  bool
	Pending bool
}

type Criterion struct {
	ID         string
	Text       string
	ClaimClass string
	Hash       string
	// Replacements is the criterion's replaced-text history, oldest first.
	Replacements []item.CriterionSupersession
}

type Record struct {
	ItemID    string                  `json:"item_id"`
	TrunkSHA  string                  `json:"trunk_sha"`
	TrunkTree string                  `json:"trunk_tree"`
	RunID     string                  `json:"run_id"`
	Reason    string                  `json:"reason"`
	Landed    bool                    `json:"landed"`
	Parts     []item.SplitPartLanding `json:"parts"`
}

type SeatSelection struct {
	Backends  []string
	SeatLines string
	Request   func(itemID, laneID, runID, backend string) run.Request
}

type Env struct {
	NonLanding         bool
	Root               string
	Store              string
	LaneRoot           string
	TrunkRef           string
	Now                func() time.Time
	LaneDir            func(laneID string) string
	BeginLaneStaging   func(laneID string) func()
	RevParse           func(ctx context.Context, dir, rev string) (string, error)
	ContainsCommit     func(ctx context.Context, dir, ancestor, descendant string) (bool, error)
	IsCommitAncestor   func(ctx context.Context, dir, ancestor, descendant string) (bool, error)
	OnClose            func(ctx context.Context, itemID string)
	SelectSeats        func(seat string) (SeatSelection, bool)
	CanStart           func(ctx context.Context) bool
	StartRun           func(ctx context.Context, req run.Request) error
	CheckRun           func(ctx context.Context, runID string) (RunResult, RunState, error)
	ConsumeRun         func(runID string)
	CountSpend         func(rec run.Record)
	SetItemState       func(ctx context.Context, id, runID, state string) error
	RequestWordsSuffix func(words []byte) string
	BraceLiteralCount  func(brief string) int
}

// ErrNoTerminalRecord is the run result of a closing run that ended (no live run face,
// no tracked result) without writing a terminal record: for example when its lane's
// scratch was deleted under it. The loop starts such a check again.
var ErrNoTerminalRecord = errors.New("exited without a terminal record")

// MoverLoop names the loop as what moves a hold: the loop starts the run again by
// itself, with no operator command.
const MoverLoop = "loop"

// IsNoRecordHold reports whether a recorded split-closing hold came from a closing
// run that ended without a terminal record. Such a hold, whatever mover it recorded,
// is cleared so the loop runs the check again; no time limit or retry count applies.
func IsNoRecordHold(h *HeldPayload) bool {
	return h != nil && strings.Contains(h.Reason, ErrNoTerminalRecord.Error())
}

// IsRetriableHold reports whether ReadState clears a recorded hold so the loop
// starts the run again without an operator command.
func IsRetriableHold(h *HeldPayload) bool {
	return IsRetriableLocatorHold(h) || IsNoRecordHold(h)
}

// LaneID names the lane directory a split-closing run is staged in.
func LaneID(runID string) string {
	return "lane_" + runID
}

// RunningLanes answers the lane of every split-closing run that has started and that
// the loop has not yet settled: the lanes Advance still reads a result from. The
// ended-item collector keeps these lanes, since no item of that name exists.
func RunningLanes(r *store.Reader) (map[string]bool, error) {
	rows, err := r.Query(`SELECT DISTINCT object_id FROM events WHERE object_type='item' AND kind=?`, StartedKind)
	if err != nil {
		return nil, err
	}
	var parents []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		parents = append(parents, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	out := map[string]bool{}
	for _, parent := range parents {
		st, err := ReadState(r, parent)
		if err != nil {
			return nil, err
		}
		if st.Started == nil {
			continue
		}
		lane := st.Started.LaneID
		if lane == "" {
			lane = LaneID(st.Started.RunID)
		}
		out[lane] = true
	}
	return out, nil
}

// IsRetriableLocatorHold reports whether a recorded split-closing hold came from
// the pre-fix bare-path locator rejection that parked on the dead "review" mover.
// Post-fix holds record mover "operator" (never "review"), so clearing this hold
// lets the loop re-run the closing check automatically without looping.
func IsRetriableLocatorHold(h *HeldPayload) bool {
	return h != nil && h.Mover == "review" && strings.Contains(h.Reason, "is not a file:<repo-relative-path>[:line] locator")
}

func ReadState(r *store.Reader, parent string) (State, error) {
	var rawStmt []byte
	err := r.QueryRow(`SELECT statement FROM item_splits WHERE parent_id=?`, parent).Scan(&rawStmt)
	if errors.Is(err, sql.ErrNoRows) {
		return State{}, nil
	}
	if err != nil {
		return State{}, err
	}
	stmtHash := item.CriterionHash(string(rawStmt))
	st := State{StatementHash: stmtHash}
	events, err := r.EventsForObjects(0, []string{parent}, StartedKind, FindingKind, RefusedKind, HeldKind, ClosedKind)
	if err != nil {
		return State{}, err
	}
	var latestStarted *StartedPayload
	settledRuns := map[string]bool{}
	startedByRun := map[string]StartedPayload{}
	var heldSeq int64
	var heldTrunk string
	var heldSuperseded bool
	// cut is the sequence of the latest superseded hold; refusals at or before it
	// belong to an earlier cycle.
	var cut int64
	type closingRefusal struct {
		seq    int64
		reason string
	}
	var closing []closingRefusal
	for _, ev := range events {
		if ev.ObjectType != "item" {
			continue
		}
		kind := ev.Kind
		raw := []byte(ev.Payload)
		switch kind {
		case StartedKind:
			var p StartedPayload
			if err := json.Unmarshal(raw, &p); err == nil && p.StatementHash == stmtHash {
				cp := p
				latestStarted = &cp
				startedByRun[p.RunID] = p
				st.Held = nil
				st.Closed = nil
			}
		case FindingKind:
			var p FindingPayload
			if err := json.Unmarshal(raw, &p); err == nil && p.StatementHash == stmtHash {
				cp := p
				st.Finding = &cp
				st.Held = nil
				closing = nil
				if p.RunID != "" {
					settledRuns[p.RunID] = true
				}
			}
		case RefusedKind:
			st.RefusalSeq = ev.Seq
			var p RefusedPayload
			if err := json.Unmarshal(raw, &p); err == nil && p.StatementHash == stmtHash {
				cp := p
				st.Refused = &cp
				// Defective-part repair refusals are not extension refusals.
				if sp, ok := startedByRun[p.RunID]; !ok || sp.Kind != RunKindDefectiveExtend {
					closing = append(closing, closingRefusal{seq: ev.Seq, reason: p.Reason})
				}
				if p.RunID != "" {
					settledRuns[p.RunID] = true
				}
			}
		case ClosedKind:
			var p ClosedPayload
			if err := json.Unmarshal(raw, &p); err == nil && p.StatementHash == stmtHash {
				cp := p
				st.Closed = &cp
				st.Held = nil
				if p.RunID != "" {
					settledRuns[p.RunID] = true
				}
			}
		case HeldKind:
			var p HeldPayload
			if err := json.Unmarshal(raw, &p); err == nil && p.StatementHash == stmtHash {
				cp := p
				st.Held = &cp
				heldSeq, heldTrunk = ev.Seq, startedByRun[p.RunID].TrunkSHA
				if p.RunID != "" {
					settledRuns[p.RunID] = true
				}
				// An operator retry of a held run starts a new cycle for the circuit
				// breaker. Decide it here, at the hold, because the retried run's
				// StartedKind clears st.Held before replay ends.
				superseded, err := retrySupersedesRun(r, parent, p.RunID)
				if err != nil {
					return State{}, err
				}
				heldSuperseded = superseded
				if superseded {
					cut = ev.Seq
				}
			}
		}
	}
	if latestStarted != nil && !settledRuns[latestStarted.RunID] {
		st.Started = latestStarted
	}
	if IsRetriableHold(st.Held) {
		st.Held = nil
	}
	if st.Held != nil {
		st.HeldSeq, st.HeldTrunkSHA = heldSeq, heldTrunk
		// An operator retry that names the held run releases the hold, so the
		// closing check runs again.
		if heldSuperseded {
			st.Held = nil
		}
	}
	for _, c := range closing {
		st.Refusals = append(st.Refusals, c.reason)
		if c.seq > cut {
			st.ConsecutiveRefusals++
		}
	}
	return st, nil
}

func FormatFindingWhy(f *FindingPayload) string {
	if f == nil {
		return ""
	}
	parts := make([]string, 0, len(f.Reasons))
	for _, r := range f.Reasons {
		if trimmed := strings.TrimSpace(r); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	if len(parts) == 0 {
		return "closing check found missing work; waiting on design seat to add a part"
	}
	return "closing check found missing work: " + strings.Join(parts, "; ")
}

func Dirs(root, laneRoot string, laneDirFn func(string) string, runID string) (laneID, laneDir, durableDir string) {
	laneID = LaneID(runID)
	if laneRoot != "" {
		laneDir = laneDirFn(laneID)
		durableDir = run.DurableDir(laneDir, runID)
	} else {
		laneDir = drainmodel.RunDir(root, runID)
		durableDir = drainmodel.RunDir(root, runID)
	}
	return laneID, laneDir, durableDir
}

func StageBriefFiles(root, runID, laneDir, durableDir, brief string, braceLiterals int) error {
	dirs := []string{durableDir}
	if laneDir != durableDir {
		dirs = append(dirs, laneDir)
	}
	if runDir := drainmodel.RunDir(root, runID); runDir != durableDir && runDir != laneDir {
		dirs = append(dirs, runDir)
	}
	braceCount := strconv.Itoa(braceLiterals) + "\n"
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, briefFile), []byte(brief), 0o644); err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, braceLiteralsFile), []byte(braceCount), 0o644); err != nil {
			return err
		}
	}
	session, err := drainmodel.NewSessionID()
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(laneDir, drainmodel.SessionIDFile), []byte(session+"\n"), 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(laneDir, endingCapabilityFile), []byte(run.EndingFooter+"\n"), 0o644)
}

func nextRunID(ctx context.Context, s *store.Store, root, prefix, parent string) (string, error) {
	base := fmt.Sprintf("%s-%s-", prefix, parent)
	var existing int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var runCount, evCount int
		if err := r.QueryRow(`SELECT count(*) FROM runs WHERE item_id=? AND run_id LIKE ?`, parent, base+"%").Scan(&runCount); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM events WHERE object_type='item' AND object_id=? AND kind IN (?,?,?,?,?)`, parent, StartedKind, FindingKind, RefusedKind, HeldKind, ClosedKind).Scan(&evCount); err != nil {
			return err
		}
		if runCount > evCount {
			existing = runCount
		} else {
			existing = evCount
		}
		return nil
	}); err != nil {
		return "", err
	}
	for seq := existing + 1; ; seq++ {
		candidate := fmt.Sprintf("%s%d", base, seq)
		var taken bool
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT EXISTS(SELECT 1 FROM runs WHERE run_id=?)`, candidate).Scan(&taken)
		}); err != nil {
			return "", err
		}
		if !taken {
			if _, statErr := os.Stat(drainmodel.RunDir(root, candidate)); errors.Is(statErr, os.ErrNotExist) {
				return candidate, nil
			}
		}
	}
}

func readInputs(r *store.Reader, parent string) (words []byte, criteria []Criterion, statement *item.SplitStatement, landings []item.SplitPartLanding, err error) {
	words, err = item.RequestWords(r, parent)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	rows, err := r.Query(`SELECT criterion_id, text, claim_class FROM item_criteria WHERE item_id=? ORDER BY `+itemmeta.CriterionOrderSQL("criterion_id"), parent)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	for rows.Next() {
		var c Criterion
		if err := rows.Scan(&c.ID, &c.Text, &c.ClaimClass); err != nil {
			rows.Close()
			return nil, nil, nil, nil, err
		}
		c.Hash = item.CriterionHash(c.Text)
		criteria = append(criteria, c)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, nil, nil, nil, err
	}
	rows.Close()
	history, err := item.CriterionSupersessionsOf(r, parent)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	for i := range criteria {
		criteria[i].Replacements = history[criteria[i].ID]
	}
	statement, _, err = item.ReadSplit(r, parent)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	landings, err = item.ReadSplitPartLandings(r, parent)
	if err != nil {
		return nil, nil, nil, nil, err
	}
	return words, criteria, statement, landings, nil
}

func FormatClosingBrief(parent, runID, target, head, tree, evalOut, seats string, words []byte, wordsSuffix func([]byte) string, criteria []Criterion, statement *item.SplitStatement, landings []item.SplitPartLanding) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Split Closing Check\n\n## Header\nItem: %s; run: %s; seat: review; node: %s; target: %s (read-only)\n\n", parent, runID, item.SplitClosingNode, target)
	fmt.Fprintf(&b, "## Task\nAct as an independent read-only verifier judging the split parent's criteria against the trunk.\n")
	fmt.Fprintf(&b, "Write your JSON verdict to %s.\n", evalOut)
	fmt.Fprintf(&b, "The object must have evaluated_head=%q, evaluated_tree=%q, outcome (\"pass\" or \"fail\"), and verdicts covering every criterion below.\n", head, tree)
	fmt.Fprintf(&b, "Each entry has criterion_id, criterion_hash, verdict (done, not-done, blocked, defective), claim_class, reason, and evidence (non-empty single-token locator strings).\n")
	fmt.Fprintf(&b, "The object has only the keys named here; a top-level key such as verification is refused, so put command results in the entry reason.\n")
	fmt.Fprintf(&b, "Each not-done entry must include a non-empty findings array (kind: gap|regression|unasked-change, case, paths).\n")
	fmt.Fprintf(&b, "Every entry in findings[].paths must be a file:<repo-relative-path> or file:<repo-relative-path>:<line> locator, for example \"file:tools/tillr-drain/drain/pass.go\" or \"file:tools/tillr-drain/drain/pass.go:42\".\n")
	fmt.Fprintf(&b, "A blocked entry also needs waiting_on (waiter: owner|design|plan|item:<id>).\n")
	fmt.Fprintf(&b, "Pass requires every criterion done.\n\n")
	fmt.Fprintf(&b, "## Scope and boundaries\nDo not commit, edit the worktree, modify git refs, or write the store. %s is your only deliverable.\n\n", evalOut)
	fmt.Fprintf(&b, "## Seats\nThese are seats tillr runs as nodes; a worker cannot start one.\n\n%s\n\n", seats)
	fmt.Fprintf(&b, "## Settled decisions\nThe parent item criteria are the bar; do not lower it.\n\n")
	fmt.Fprintf(&b, "## Facts carried\n\n### Parent Criteria\n")
	for _, c := range criteria {
		fmt.Fprintf(&b, "- %s (%s, hash=%s): %s\n", c.ID, c.ClaimClass, c.Hash, c.Text)
	}
	b.WriteString(replacedCriteria(criteria))
	fmt.Fprintf(&b, "\n### Split Coverage Table\n")
	covRaw, _ := json.MarshalIndent(statement.Coverage, "", "  ")
	b.Write(covRaw)
	b.WriteString("\n\n### Split Parts and Landed Commits\n")
	for _, p := range landings {
		fmt.Fprintf(&b, "- %s (%s): required=%t state=%s commit=%s\n", p.Label, p.ItemID, p.Required, p.State, p.Commit)
	}
	fmt.Fprintf(&b, "\n## Method\nJudge every parent criterion against the trunk (evaluated_head=%s, evaluated_tree=%s) and the landed parts' commits.\n", head, tree)
	fmt.Fprintf(&b, "Pass requires every criterion done; each not-done entry must include non-empty findings.\n\n")
	fmt.Fprintf(&b, "## Verification commands\nRun the checks you need yourself against the trunk (%s) using named tests (the specific package and targeted `-run` pattern) that cover the parent criteria. Do not run a whole module suite in a lane or call `go test ./...` on a whole suite directly; leave whole-suite runs to the landing gate. Do not start a test in the background and wait on it. Give your verdict from the commands you ran, and state each command and its result in that criterion's reason. If a parent criterion cites a whole-package command blocked by `tillr-shim (go/whole-suite)`, a landed gate-check receipt covering that package may satisfy it; cite the receipt in the verdict evidence.\n\n", head)
	fmt.Fprintf(&b, "## Report shape\nWrite the verdict JSON to %s, then report RESULT: done.\n\n", evalOut)
	fmt.Fprintf(&b, "## Stop conditions\nDo not edit the repository, commit, or write the store. If a criterion cannot be settled without an owner decision, mark it blocked with waiting_on.waiter = \"owner\".\n")
	if len(words) > 0 && wordsSuffix != nil {
		b.WriteString(wordsSuffix(words))
	}
	return b.String()
}

// extensionRefusalHistoryLimit bounds how many distinct prior refusal reasons a retry brief shows.
const extensionRefusalHistoryLimit = 5

// recentDistinctRefusals returns up to limit distinct reasons, newest first when picked
// and then reversed to chronological order. A repeated reason keeps its latest occurrence.
func recentDistinctRefusals(reasons []string, limit int) []string {
	seen := map[string]bool{}
	var picked []string
	for i := len(reasons) - 1; i >= 0 && len(picked) < limit; i-- {
		r := strings.TrimSpace(reasons[i])
		if r == "" || seen[r] {
			continue
		}
		seen[r] = true
		picked = append(picked, r)
	}
	for i, j := 0, len(picked)-1; i < j; i, j = i+1, j-1 {
		picked[i], picked[j] = picked[j], picked[i]
	}
	return picked
}

// extensionSchemaContract restates the rules a SplitExtension must satisfy together,
// so a retry does not reintroduce a rule an earlier refusal already named.
const extensionSchemaContract = `
### Schema Contract (all of these hold together)
- A SplitExtension adds at least one new required part. A new part with takes "nothing" must omit paths and shared_files. Only takes "named" lists repo-relative paths, and it must list at least one.
- coverage is optional and replaces only the criteria it names. Each named criterion either assigns one whole-criterion owner (an active required part or closing_check: true) or quotes and assigns every clause in order to active required parts.
- Never remove or modify an existing part.
- Instead of adding work, emit exactly one outcome: the superseded shape with reason, superseded_criteria, and evidence; or an operator hold using operator_hold: true with reason/summary or owner_decision: true with reason/summary. Each outcome is mutually exclusive with parts, coverage, and replaces.
- outcome must be exactly "superseded". reason must be non-empty. superseded_criteria must be a unique non-empty list naming every criterion from the recorded closing-check findings and only valid parent criterion IDs.
- evidence must be unique typed pointers: commit:<7-to-40-hex-sha>, item:<id>, or doc:<clean-repo-relative-path>. Include at least one landed commit or landed item outside the parent and its own parts. Prefer commit evidence because it survives a store rebuild. Every pointer must resolve on trunk; doc pointers alone cannot prove a landed superseding decision.
`

func FormatExtensionBrief(parent, runID, target, outPath, seats string, words []byte, wordsSuffix func([]byte) string, criteria []Criterion, statement *item.SplitStatement, landings []item.SplitPartLanding, finding *FindingPayload, priorRefusals []string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Split Closing Extension\n\n## Header\nItem: %s; run: %s; seat: design; node: split-closing-extend; target: %s (read-only)\n\n", parent, runID, target)
	fmt.Fprintf(&b, "## Task\nThe closing check on split parent %s found missing work after all required parts landed.\n", parent)
	fmt.Fprintf(&b, "Write JSON to %s: either a SplitExtension adding at least one new required part, or an outcome of \"superseded\" only when every unmet criterion in the recorded findings was superseded by later landed decisions on trunk and adding a part would contradict or regress that landed work.\n\n", outPath)
	fmt.Fprintf(&b, "## Scope and boundaries\nDo not commit, edit the worktree, modify git refs, or write the store. %s is your only deliverable.\n\n", outPath)
	fmt.Fprintf(&b, "## Seats\nThese are seats tillr runs as nodes; a worker cannot start one.\n\n%s\n\n", seats)
	fmt.Fprintf(&b, "## Settled decisions\n- A split statement only grows: NEVER remove or modify any existing part.\n")
	fmt.Fprintf(&b, "- Add at least one new required part (required: true) with a unique label, title, and share.\n")
	fmt.Fprintf(&b, "- Include a coverage map only if an owner changes: it replaces the filed entries of only the criteria it names, and every clause of every criterion must still have one owner, in order, among the active required parts or the closing check. Omit coverage when no owner changes.\n\n")
	fmt.Fprintf(&b, "## Facts carried\n\n### Closing-Check Findings (trunk=%s, run=%s)\n", finding.TrunkSHA, finding.RunID)
	for _, f := range finding.Findings {
		fmt.Fprintf(&b, "- %s: %s\n", f.CriterionID, f.Reason)
	}
	if recent := recentDistinctRefusals(priorRefusals, extensionRefusalHistoryLimit); len(recent) > 0 {
		fmt.Fprintf(&b, "\n### Prior Extension Refusals (oldest first, last %d distinct)\n", extensionRefusalHistoryLimit)
		for _, r := range recent {
			fmt.Fprintf(&b, "- %s\n", r)
		}
		fmt.Fprintf(&b, "Fix the newest reason and keep every earlier reason fixed too.\n")
	}
	b.WriteString(extensionSchemaContract)
	fmt.Fprintf(&b, "\n### Parent Criteria\n")
	for _, c := range criteria {
		fmt.Fprintf(&b, "- %s (%s, hash=%s): %s\n", c.ID, c.ClaimClass, c.Hash, c.Text)
	}
	b.WriteString(replacedCriteria(criteria))
	fmt.Fprintf(&b, "\n### Existing Split Statement\n")
	stmtRaw, _ := json.MarshalIndent(statement, "", "  ")
	b.Write(stmtRaw)
	b.WriteString("\n\n### Landed Part Commits\n")
	for _, p := range landings {
		fmt.Fprintf(&b, "- %s (%s): required=%t state=%s commit=%s\n", p.Label, p.ItemID, p.Required, p.State, p.Commit)
	}
	fmt.Fprintf(&b, "\n## Method\nReview the closing-check findings against the parent's criteria, existing split statement, and landed part commits.\n")
	fmt.Fprintf(&b, "For new work, write a SplitExtension JSON object matching this schema:\n```json\n{\n  \"parts\": [\n    {\n      \"label\": \"new-part-label\",\n      \"title\": \"Short title\",\n      \"share\": \"What this new part implements\",\n      \"leaves\": {},\n      \"criteria\": [\"Criterion text for this part\"],\n      \"follows\": [],\n      \"required\": true\n    }\n  ],\n  \"coverage\": {}\n}\n```\n\n")
	fmt.Fprintf(&b, "When every recorded unmet criterion is superseded, write this mutually exclusive shape instead:\n```json\n{\n  \"outcome\": \"superseded\",\n  \"reason\": \"Why the cited landed decisions supersede every listed criterion\",\n  \"superseded_criteria\": [\"c1\"],\n  \"evidence\": [\"commit:<landed-sha>\"]\n}\n```\n\n")
	fmt.Fprintf(&b, "If a policy contradiction cannot be resolved by adding valid follow-up work, emit this mutually exclusive operator-hold outcome and preserve your diagnosis in reason and summary:\n```json\n{\n  \"operator_hold\": true,\n  \"reason\": \"Why this policy contradiction cannot be resolved by a split extension\",\n  \"summary\": \"The operator action needed\"\n}\n```\nYou may instead use `owner_decision: true` with `reason` and/or `summary` for the same operator hold. Do not omit the output file or retry a policy contradiction as malformed JSON. If a parent criterion cites a whole-package command blocked by `tillr-shim (go/whole-suite)`, a landed gate-check receipt covering that package may satisfy it; cite the receipt rather than creating duplicate work.\n\n")
	fmt.Fprintf(&b, "## Verification commands\nNone required; verify the selected JSON shape, every recorded finding criterion, all cited landed evidence, and preservation of existing parts.\n\n")
	fmt.Fprintf(&b, "## Report shape\nWrite the selected JSON object to %s, then report RESULT: done.\n\n", outPath)
	fmt.Fprintf(&b, "## Stop conditions\nDo not edit the repository, commit, or write the store.\n")
	if len(words) > 0 && wordsSuffix != nil {
		b.WriteString(wordsSuffix(words))
	}
	return b.String()
}

// CheckSplitJSONSurrogates walks escapes before any JSON decoding can discard
// their original spelling. The JSON decoder still checks all syntax.
func CheckSplitJSONSurrogates(raw []byte) error {
	codeUnit := func(b []byte) rune {
		if len(b) < 6 || b[0] != '\\' || b[1] != 'u' {
			return -1
		}
		u, err := strconv.ParseUint(string(b[2:6]), 16, 16)
		if err != nil {
			return -1
		}
		return rune(u)
	}
	for i := 0; i+1 < len(raw); i++ {
		if raw[i] != '\\' {
			continue
		}
		u := codeUnit(raw[i:])
		if !utf16.IsSurrogate(u) {
			i++ // Includes an escaped backslash: its following 'u' is literal.
			continue
		}
		v := codeUnit(raw[i+6:])
		if u >= 0xdc00 || v < 0xdc00 || v > 0xdfff {
			return fmt.Errorf("unpaired surrogate escape at byte %d", i+1)
		}
		i += 11 // Skip both six-byte escapes, including the low surrogate.
	}
	return nil
}

// UniqueJSON checks that no JSON object at any depth has duplicate keys.
func UniqueJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value func() error
	value = func() error {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			keys := map[string]bool{}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok {
					return fmt.Errorf("expected object key")
				}
				if keys[name] {
					return fmt.Errorf("duplicate key %q", name)
				}
				keys[name] = true
				if err := value(); err != nil {
					return err
				}
			}
		case '[':
			for decoder.More() {
				if err := value(); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("unexpected delimiter %s", delim)
		}
		_, err = decoder.Token()
		return err
	}
	if err := value(); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("trailing JSON content")
	}
	return nil
}

func FormatDefectiveBrief(parent, runID, target, outPath, seats string, words []byte, wordsSuffix func([]byte) string, criteria []Criterion, statement *item.SplitStatement, landings []item.SplitPartLanding, defectiveParts []item.DefectivePartFindings, priorRefusal *RefusedPayload) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Split Defective Part Repair\n\n## Header\nItem: %s; run: %s; seat: design; node: split-defective-repair; target: %s (read-only)\n\n", parent, runID, target)
	fmt.Fprintf(&b, "## Task\nOne or more required parts of split parent %s were closed as defective by a verifier.\n", parent)
	fmt.Fprintf(&b, "Write either a replacement SplitExtension JSON object or an owner_decision JSON object to %s.\n\n", outPath)
	fmt.Fprintf(&b, "## Scope and boundaries\nDo not commit, edit the worktree, modify git refs, or write the store. %s is your only deliverable.\n\n", outPath)
	fmt.Fprintf(&b, "## Seats\nThese are seats tillr runs as nodes; a worker cannot start one.\n\n%s\n\n", seats)
	fmt.Fprintf(&b, "## Settled decisions\n- A split statement keeps closed parts in history (marked replaced_by) without deleting them.\n")
	fmt.Fprintf(&b, "- When replacing a defective required part, set \"replaces\" to the defective part label(s), add at least one new required part (required: true) with a unique label, title, and share, and restate in \"coverage\" each criterion whose entries name a replaced part, so none still points to one; a coverage map replaces the filed entries of only the criteria it names, and every clause of every criterion must still have one owner, in order. Omit coverage when no owner changes.\n")
	fmt.Fprintf(&b, "- Only if the verifier's finding exposes a problem in the parent's request or requires dropping/changing what the owner asked for, output {\"owner_decision\": true, \"question\": \"...\"} instead.\n\n")
	fmt.Fprintf(&b, "## Facts carried\n\n### Defective Required Part Findings\n")
	for _, dp := range defectiveParts {
		fmt.Fprintf(&b, "- Part %s: close_reason=%q closed_by=%q\n", dp.PartID, dp.CloseReason, dp.ClosedBy)
		for _, v := range dp.Verdicts {
			fmt.Fprintf(&b, "  - %s (defective): %s\n", v.CriterionID, v.Reason)
			for _, f := range v.Findings {
				fmt.Fprintf(&b, "    - finding [%s]: %s (%s)\n", f.Kind, f.Case, strings.Join(f.Paths, ", "))
			}
		}
	}
	if priorRefusal != nil && strings.TrimSpace(priorRefusal.Reason) != "" {
		fmt.Fprintf(&b, "\n### Prior Extension Refusal\nYour previous extension was refused for: %s\nFix this reason in the new output.\n", priorRefusal.Reason)
	}
	fmt.Fprintf(&b, "\n### Parent Criteria\n")
	for _, c := range criteria {
		fmt.Fprintf(&b, "- %s (%s, hash=%s): %s\n", c.ID, c.ClaimClass, c.Hash, c.Text)
	}
	b.WriteString(replacedCriteria(criteria))
	fmt.Fprintf(&b, "\n### Existing Split Statement\n")
	stmtRaw, _ := json.MarshalIndent(statement, "", "  ")
	b.Write(stmtRaw)
	b.WriteString("\n\n### Split Parts Status\n")
	for _, p := range landings {
		fmt.Fprintf(&b, "- %s (%s): required=%t state=%s commit=%s replaced_by=%v\n", p.Label, p.ItemID, p.Required, p.State, p.Commit, p.ReplacedBy)
	}
	fmt.Fprintf(&b, "\n## Method\nReview the verifier's defective finding against the parent's criteria and existing split statement.\n")
	fmt.Fprintf(&b, "Write a SplitExtension JSON object matching this schema:\n```json\n{\n  \"replaces\": [\"defective-part-label\"],\n  \"parts\": [\n    {\n      \"label\": \"corrected-part-label\",\n      \"title\": \"Short title\",\n      \"share\": \"What this corrected part implements\",\n      \"leaves\": {},\n      \"criteria\": [\"Criterion text for this part\"],\n      \"follows\": [],\n      \"required\": true\n    }\n  ],\n  \"coverage\": {}\n}\n```\nOr, if only the owner can decide:\n```json\n{\n  \"owner_decision\": true,\n  \"question\": \"Specific question for the owner\"\n}\n```\n\n")
	fmt.Fprintf(&b, "## Verification commands\nNone required; verify that your JSON output matches one of the schemas above.\n\n")
	fmt.Fprintf(&b, "## Report shape\nWrite the JSON output to %s, then report RESULT: done.\n\n", outPath)
	fmt.Fprintf(&b, "## Stop conditions\nDo not edit the repository, commit, or write the store.\n")
	if len(words) > 0 && wordsSuffix != nil {
		b.WriteString(wordsSuffix(words))
	}
	return b.String()
}

func checkExtensionJSONKeys(raw []byte) error {
	var shape struct {
		Replaces []json.RawMessage                       `json:"replaces"`
		Parts    []map[string]json.RawMessage            `json:"parts"`
		Coverage map[string][]map[string]json.RawMessage `json:"coverage"`
	}
	if err := json.Unmarshal(raw, &shape); err != nil {
		return err
	}
	keys := func(fields map[string]json.RawMessage, allowed ...string) error {
		for key := range fields {
			found := false
			for _, a := range allowed {
				if key == a {
					found = true
					break
				}
			}
			if !found {
				return fmt.Errorf("unknown field %q", key)
			}
		}
		return nil
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return err
	}
	if err := keys(top, "replaces", "parts", "coverage"); err != nil {
		return err
	}
	for _, part := range shape.Parts {
		if err := keys(part, "label", "title", "share", "leaves", "criteria", "follows", "required", "takes", "paths", "shared_files", "inherited_findings"); err != nil {
			return err
		}
	}
	for _, entries := range shape.Coverage {
		for _, entry := range entries {
			if err := keys(entry, "clause", "part", "closing_check"); err != nil {
				return err
			}
		}
	}
	return nil
}

type ownerDecisionOutput struct {
	OwnerDecision bool   `json:"owner_decision"`
	Question      string `json:"question,omitempty"`
	Reason        string `json:"reason,omitempty"`
	Summary       string `json:"summary,omitempty"`
}

func (o ownerDecisionOutput) detail() string {
	var details []string
	for _, part := range []string{o.Reason, o.Summary, o.Question} {
		if value := strings.TrimSpace(part); value != "" {
			details = append(details, value)
		}
	}
	return strings.Join(details, "; ")
}

type operatorHoldOutput struct {
	OperatorHold bool   `json:"operator_hold"`
	Reason       string `json:"reason"`
	Summary      string `json:"summary,omitempty"`
}

func (o operatorHoldOutput) detail() string {
	var details []string
	for _, part := range []string{o.Reason, o.Summary} {
		if value := strings.TrimSpace(part); value != "" {
			details = append(details, value)
		}
	}
	return strings.Join(details, "; ")
}

type supersededOutcomeOutput struct {
	Outcome            string   `json:"outcome"`
	Reason             string   `json:"reason"`
	SupersededCriteria []string `json:"superseded_criteria"`
	Evidence           []string `json:"evidence"`
}

type extensionOutput struct {
	Extension    *item.SplitExtension
	Owner        *ownerDecisionOutput
	OperatorHold *operatorHoldOutput
	Superseded   *supersededOutcomeOutput
}

var commitEvidencePattern = regexp.MustCompile(`^[0-9a-fA-F]{7,40}$`)

func parseExtensionOutput(raw []byte) (extensionOutput, error) {
	if !utf8.Valid(raw) {
		return extensionOutput{}, fmt.Errorf("invalid split extension: input must be UTF-8")
	}
	if err := CheckSplitJSONSurrogates(raw); err != nil {
		return extensionOutput{}, fmt.Errorf("invalid split extension: %v", err)
	}
	if err := UniqueJSON(raw); err != nil {
		return extensionOutput{}, fmt.Errorf("invalid split extension: %v", err)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil {
		return extensionOutput{}, fmt.Errorf("invalid split extension: %v", err)
	}
	decode := func(v any, label string) error {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(v); err != nil {
			return fmt.Errorf("invalid %s: %v", label, err)
		}
		if _, err := dec.Token(); err != io.EOF {
			return fmt.Errorf("invalid %s: expected a single JSON object", label)
		}
		return nil
	}
	if _, hasOutcome := top["outcome"]; hasOutcome {
		var sup supersededOutcomeOutput
		if err := decode(&sup, "superseded outcome"); err != nil {
			return extensionOutput{}, err
		}
		if sup.Outcome != "superseded" {
			return extensionOutput{}, fmt.Errorf(`invalid superseded outcome: outcome must be "superseded"`)
		}
		if err := validateSupersededSchema(sup); err != nil {
			return extensionOutput{}, err
		}
		sup.Reason = strings.TrimSpace(sup.Reason)
		sup.SupersededCriteria = uniqueTrimmed(sup.SupersededCriteria)
		sup.Evidence = uniqueTrimmed(sup.Evidence)
		return extensionOutput{Superseded: &sup}, nil
	}
	if _, hasHold := top["operator_hold"]; hasHold {
		var hold operatorHoldOutput
		if err := decode(&hold, "operator_hold"); err != nil {
			return extensionOutput{}, err
		}
		if !hold.OperatorHold {
			return extensionOutput{}, fmt.Errorf("invalid operator_hold: operator_hold must be true")
		}
		if hold.detail() == "" {
			return extensionOutput{}, fmt.Errorf("invalid operator_hold: reason or summary must not be empty")
		}
		return extensionOutput{OperatorHold: &hold}, nil
	}
	if _, hasOD := top["owner_decision"]; hasOD {
		var od ownerDecisionOutput
		if err := decode(&od, "owner_decision"); err != nil {
			return extensionOutput{}, err
		}
		if !od.OwnerDecision {
			return extensionOutput{}, fmt.Errorf("invalid owner_decision: owner_decision must be true")
		}
		if od.detail() == "" {
			return extensionOutput{}, fmt.Errorf("invalid owner_decision: reason, summary, or question must not be empty")
		}
		return extensionOutput{Owner: &od}, nil
	}
	ext, err := parseExtensionDirect(raw)
	if err != nil {
		return extensionOutput{}, err
	}
	return extensionOutput{Extension: &ext}, nil
}

func parseExtensionOrOwnerDecision(raw []byte) (item.SplitExtension, *ownerDecisionOutput, error) {
	out, err := parseExtensionOutput(raw)
	if err != nil {
		return item.SplitExtension{}, nil, err
	}
	if out.Superseded != nil {
		return item.SplitExtension{}, nil, fmt.Errorf("outcome %q requires split-closing settlement", out.Superseded.Outcome)
	}
	if out.Extension != nil {
		return *out.Extension, nil, nil
	}
	return item.SplitExtension{}, out.Owner, nil
}

func validateSupersededSchema(sup supersededOutcomeOutput) error {
	if strings.TrimSpace(sup.Reason) == "" {
		return errors.New("invalid superseded outcome: reason must not be empty")
	}
	criteria := uniqueTrimmed(sup.SupersededCriteria)
	if criteria == nil {
		return errors.New("invalid superseded outcome: superseded_criteria must be a non-empty array of unique, non-empty strings")
	}
	evidence := uniqueTrimmed(sup.Evidence)
	if evidence == nil {
		return errors.New("invalid superseded outcome: evidence must be a non-empty array of unique, non-empty strings")
	}
	hasLanded := false
	for _, pointer := range evidence {
		switch {
		case strings.HasPrefix(pointer, "commit:"):
			sha := strings.TrimPrefix(pointer, "commit:")
			if !commitEvidencePattern.MatchString(sha) {
				return fmt.Errorf("invalid superseded evidence %q: commit SHA must contain 7 to 40 hexadecimal characters", pointer)
			}
			hasLanded = true
		case strings.HasPrefix(pointer, "item:"):
			id := strings.TrimPrefix(pointer, "item:")
			if id == "" || strings.IndexFunc(id, unicode.IsSpace) >= 0 {
				return fmt.Errorf("invalid superseded evidence %q: item ID must be a non-empty token", pointer)
			}
			hasLanded = true
		case strings.HasPrefix(pointer, "doc:"):
			if _, err := cleanSupersededDocPath(pointer); err != nil {
				return err
			}
		default:
			return fmt.Errorf("invalid superseded evidence %q: expected commit:<sha>, item:<id>, or doc:<repo-relative-path>", pointer)
		}
	}
	if !hasLanded {
		return errors.New("invalid superseded outcome: evidence requires at least one commit:<sha> or item:<id> landed reference")
	}
	return nil
}

func uniqueTrimmed(values []string) []string {
	if len(values) == 0 {
		return nil
	}
	out := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" || seen[trimmed] {
			return nil
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	return out
}

func cleanSupersededDocPath(pointer string) (string, error) {
	raw := strings.TrimSpace(strings.TrimPrefix(pointer, "doc:"))
	if raw == "" || path.IsAbs(raw) || path.Clean(raw) == "." {
		return "", fmt.Errorf("invalid superseded evidence %q: doc path must be a non-empty clean repo-relative path", pointer)
	}
	for _, part := range strings.Split(raw, "/") {
		if part == ".." {
			return "", fmt.Errorf("invalid superseded evidence %q: doc path must not traverse outside the repository", pointer)
		}
	}
	clean := path.Clean(raw)
	if clean != raw {
		return "", fmt.Errorf("invalid superseded evidence %q: doc path is not clean", pointer)
	}
	return clean, nil
}

func parseExtension(raw []byte) (item.SplitExtension, error) {
	if !utf8.Valid(raw) {
		return item.SplitExtension{}, fmt.Errorf("invalid split extension: input must be UTF-8")
	}
	if err := CheckSplitJSONSurrogates(raw); err != nil {
		return item.SplitExtension{}, fmt.Errorf("invalid split extension: %v", err)
	}
	if err := UniqueJSON(raw); err != nil {
		return item.SplitExtension{}, fmt.Errorf("invalid split extension: %v", err)
	}
	return parseExtensionDirect(raw)
}

func parseExtensionDirect(raw []byte) (item.SplitExtension, error) {
	var ext item.SplitExtension
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ext); err != nil {
		return item.SplitExtension{}, fmt.Errorf("invalid split extension: %v", err)
	}
	if _, err := dec.Token(); err != io.EOF {
		return item.SplitExtension{}, fmt.Errorf("invalid split extension: expected a single JSON object")
	}
	if err := checkExtensionJSONKeys(raw); err != nil {
		return item.SplitExtension{}, fmt.Errorf("invalid split extension: %v", err)
	}
	return ext, nil
}

func WriteAtomicJSON(path string, v any) error {
	raw, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// RequiredPartSatisfied reports whether a required split part is terminal without a
// defective close. Defective closes require a replacement part; ordinary closes and
// verified no_change closes are settled outcomes and must not strand the split parent.
func RequiredPartSatisfied(state, closeReason string, _ bool) bool {
	return state == drainmodel.StateLanded || (state == "closed" && !item.IsDefectiveClose(state, closeReason))
}

func Advance(ctx context.Context, env Env, mainSHA string) (AdvanceResult, error) {
	if env.NonLanding {
		return AdvanceResult{}, nil
	}
	s, err := store.Open(ctx, env.Store, false)
	if err != nil {
		return AdvanceResult{}, err
	}
	defer s.Close()

	var parents []string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(
			`SELECT item_id FROM items WHERE state=? AND json_valid(waiting_on) AND json_extract(waiting_on, '$.source')=? ORDER BY item_id`,
			drainmodel.StateBlocked, item.SplitWaitSource,
		)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			parents = append(parents, id)
		}
		return rows.Err()
	}); err != nil {
		return AdvanceResult{}, err
	}
	if len(parents) == 0 {
		return AdvanceResult{}, nil
	}

	var out AdvanceResult
	for _, parent := range parents {
		var ready bool
		allLanded := true
		var defectiveParts []item.DefectivePartFindings
		var st State
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			required, err := item.SplitRequiredParts(r, parent)
			if err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return nil
				}
				return err
			}
			for _, partID := range required {
				var partState, closeReason string
				var hasFinding bool
				if err := r.QueryRow(`SELECT state, close_reason, COALESCE(finding, '') != '' FROM items WHERE item_id=?`, partID).Scan(&partState, &closeReason, &hasFinding); err != nil {
					if strings.Contains(err.Error(), "no such column: close_reason") {
						if err := r.QueryRow(`SELECT state, COALESCE(finding, '') != '' FROM items WHERE item_id=?`, partID).Scan(&partState, &hasFinding); err != nil {
							return err
						}
					} else {
						return err
					}
				}
				if item.IsDefectiveClose(partState, closeReason) {
					findings, err := item.ReadDefectivePartFindings(r, partID)
					if err != nil {
						return err
					}
					defectiveParts = append(defectiveParts, findings)
				}
				if !RequiredPartSatisfied(partState, closeReason, hasFinding) {
					allLanded = false
				}
			}
			if len(defectiveParts) == 0 && !allLanded {
				return nil
			}
			st, err = ReadState(r, parent)
			if err != nil {
				return err
			}
			if st.Held != nil {
				released, err := blockerReleased(r, parent, st, mainSHA)
				if err != nil {
					return err
				}
				if released {
					st.Held = nil
				}
			}
			if st.Held == nil {
				ready = true
			}
			return nil
		}); err != nil {
			return out, err
		}
		if !ready {
			continue
		}
		if st.Started != nil {
			res, state, err := env.CheckRun(ctx, st.Started.RunID)
			if err != nil {
				return out, err
			}
			if state == RunStateRunning {
				// No settlement until the run ends. Keep the loop awake.
				out.Pending = true
				continue
			}
			var settled bool
			if st.Started.Kind == RunKindCheck {
				settled, err = settleCheck(ctx, env, s, parent, *st.Started, res)
			} else {
				settled, err = settleExtend(ctx, env, s, parent, st, *st.Started, res)
			}
			if err != nil {
				return out, err
			}
			// Even a stale result keeps the loop awake until removed from its cache.
			if env.ConsumeRun != nil {
				env.ConsumeRun(st.Started.RunID)
			}
			if settled {
				env.CountSpend(res.Record)
				out.Worked = true
			}
			continue
		}
		if env.CanStart != nil && !env.CanStart(ctx) {
			continue
		}
		curSplitState := candland.StateSplitWaitingParts
		if st.Refused != nil {
			curSplitState = candland.StateSplitExtendRefused
		} else if st.Finding != nil {
			curSplitState = candland.StateSplitFindingRecorded
		}
		needsDesign := len(defectiveParts) > 0 || curSplitState != candland.StateSplitWaitingParts
		design, hasDesign := env.SelectSeats("design")
		review, hasReview := env.SelectSeats("review")
		hasDesign = hasDesign && len(design.Backends) > 0
		hasReview = hasReview && len(review.Backends) > 0
		if (needsDesign && !hasDesign) || (!needsDesign && !hasReview) {
			continue
		}
		advStep, err := candland.Step(ctx, curSplitState, candland.EventAdvanceSplitParent, candland.AdvanceSplitParentInput{
			HasDefectiveParts: len(defectiveParts) > 0,
			AllPartsLanded:    allLanded,
			HasFinding:        st.Finding != nil,
			CanStart:          true,
			HasDesignSeat:     hasDesign,
			HasReviewSeat:     hasReview,
		}, candland.DefaultHandlers{})
		if err != nil {
			return out, err
		}
		switch advStep.To {
		case candland.StateSplitDefectiveExtending:
			w, err := startExtendWithDefective(ctx, env, s, parent, st, defectiveParts)
			if w {
				out.Worked = true
				out.Pending = true
			}
			if err != nil {
				return out, err
			}
		case candland.StateSplitChecking:
			w, err := startCheck(ctx, env, s, parent, mainSHA, st.StatementHash)
			if w {
				out.Worked = true
				out.Pending = true
			}
			if err != nil {
				return out, err
			}
		case candland.StateSplitExtending:
			w, err := startExtendWithDefective(ctx, env, s, parent, st, nil)
			if w {
				out.Worked = true
				out.Pending = true
			}
			if err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

func appendStarted(ctx context.Context, storePath, parent string, payload StartedPayload, at time.Time) error {
	ws, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer ws.Close()
	return ws.WriteTx(ctx, func(tx *store.Tx) error {
		return runhistory.AppendEffectOn(tx, StartedKind, "item", parent, payload, at)
	})
}

// currentRun checks the same split wait as Advance, under the settlement write lock.
func currentRun(tx *store.Tx, started StartedPayload) (bool, error) {
	var waiting bool
	if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM items WHERE item_id=? AND state=? AND json_valid(waiting_on) AND json_extract(waiting_on, '$.source')=?)`, started.ItemID, drainmodel.StateBlocked, item.SplitWaitSource).Scan(&waiting); err != nil || !waiting {
		return false, err
	}
	st, err := ReadState(tx.Reader(), started.ItemID)
	if err != nil {
		return false, err
	}
	return st.StatementHash == started.StatementHash && st.Held == nil && st.Started != nil && st.Started.RunID == started.RunID && st.Started.Kind == started.Kind, nil
}

// appendSettlement deduplicates by active run, not by parent. ReadState retires
// the start when it sees a finding, refusal or hold for that run.
func appendSettlement(ctx context.Context, s *store.Store, started StartedPayload, kind string, payload any, at time.Time, validate func(*store.Reader) error) (bool, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return false, err
	}
	var appended bool
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		appended = false
		current, err := currentRun(tx, started)
		if err != nil || !current {
			return err
		}
		if validate != nil {
			if err := validate(tx.Reader()); err != nil {
				return err
			}
		}
		_, err = tx.Append(event.Event{Kind: kind, ObjectType: "item", ObjectID: &started.ItemID, Payload: body, At: at})
		appended = err == nil
		return err
	})
	return appended && err == nil, err
}

func startCheck(ctx context.Context, env Env, s *store.Store, parent, _ string, stmtHash string) (bool, error) {
	sel, ok := env.SelectSeats("review")
	if !ok || len(sel.Backends) == 0 {
		return false, nil
	}

	var words []byte
	var criteria []Criterion
	var statement *item.SplitStatement
	var landings []item.SplitPartLanding
	var amendmentID string
	var editRevision int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		// Bind the judgment to the same snapshot used to build the brief.
		var err error
		words, criteria, statement, landings, err = readInputs(r, parent)
		if err != nil {
			return err
		}
		amendmentID, err = item.LatestAmendmentID(r, parent)
		if err != nil {
			return err
		}
		editRevision, err = item.CurrentEditRevision(r, parent)
		return err
	}); err != nil {
		return false, err
	}

	// The caller's mainSHA may have been captured before the final split part
	// landed. Resolve and pin the live trunk only after the landed-part snapshot
	// is known, then prove that snapshot is contained by the selected head.
	mainSHA, err := env.RevParse(ctx, env.Root, env.TrunkRef)
	if err != nil {
		return false, err
	}
	if env.ContainsCommit == nil {
		return false, errors.New("split closing check requires commit containment check")
	}
	for _, landing := range landings {
		if landing.Commit == "" {
			continue
		}
		contained, err := env.ContainsCommit(ctx, env.Root, landing.Commit, mainSHA)
		if err != nil {
			return false, fmt.Errorf("split closing trunk proof for part %s commit %s: %w", landing.ItemID, landing.Commit, err)
		}
		if !contained {
			return false, fmt.Errorf("live trunk %s does not contain landed split part %s commit %s", mainSHA, landing.ItemID, landing.Commit)
		}
	}
	trunkTree, err := env.RevParse(ctx, env.Root, mainSHA+"^{tree}")
	if err != nil {
		return false, err
	}
	runID, err := nextRunID(ctx, s, env.Root, "closing", parent)
	if err != nil {
		return false, err
	}
	laneID, laneDir, durableDir := Dirs(env.Root, env.LaneRoot, env.LaneDir, runID)
	if env.BeginLaneStaging != nil {
		end := env.BeginLaneStaging(laneID)
		defer end()
	}
	evalOut := filepath.Join(durableDir, "eval.output")

	brief := FormatClosingBrief(parent, runID, env.Root, mainSHA, trunkTree, evalOut, sel.SeatLines, words, env.RequestWordsSuffix, criteria, statement, landings)
	if err := StageBriefFiles(env.Root, runID, laneDir, durableDir, brief, env.BraceLiteralCount(brief)); err != nil {
		return false, err
	}

	req := sel.Request(parent, laneID, runID, sel.Backends[0])
	req.Seat = "review"
	req.Workflow = item.SplitClosingWorkflow
	req.NodeID = item.SplitClosingNode
	req.Node = item.SplitClosingNode

	if err := appendStarted(ctx, env.Store, parent, StartedPayload{
		ItemID:        parent,
		RunID:         runID,
		Kind:          RunKindCheck,
		StatementHash: stmtHash,
		TrunkSHA:      mainSHA,
		TrunkTree:     trunkTree,
		AmendmentID:   amendmentID,
		EditRevision:  editRevision,
		LaneID:        laneID,
		OutputPath:    evalOut,
		Route:         req.Route(),
		Seat:          req.Seat,
		Workflow:      req.Workflow,
		NodeID:        req.NodeID,
		Backend:       req.Backend,
		Landings:      landings,
	}, env.Now().UTC()); err != nil {
		return false, err
	}
	if err := env.StartRun(ctx, req); err != nil {
		return false, err
	}
	return true, nil
}

func appendHold(ctx context.Context, s *store.Store, started StartedPayload, reason, mover string, at time.Time) (bool, error) {
	return appendSettlement(ctx, s, started, HeldKind, HeldPayload{
		ItemID:        started.ItemID,
		RunID:         started.RunID,
		StatementHash: started.StatementHash,
		Reason:        reason,
		Mover:         mover,
	}, at, nil)
}

func settleCheck(ctx context.Context, env Env, s *store.Store, parent string, started StartedPayload, res RunResult) (bool, error) {
	runID := started.RunID
	stmtHash := started.StatementHash
	mainSHA := started.TrunkSHA
	trunkTree := started.TrunkTree
	evalOut := started.OutputPath
	landings := started.Landings
	rec := res.Record
	runErr := res.Err

	hold := func(reason, mover string) (bool, error) {
		return appendHold(ctx, s, started, reason, mover, env.Now().UTC())
	}

	checkHold := func(in candland.SettleSplitCheckInput, reason, moverOverride string) (bool, error) {
		res, stepErr := candland.Step(ctx, candland.StateSplitChecking, candland.EventSettleSplitCheck, in, candland.DefaultHandlers{})
		if stepErr != nil {
			return false, stepErr
		}
		out, _ := res.Output.(candland.SettleSplitCheckOutput)
		mover := out.HeldMover
		if moverOverride != "" {
			mover = moverOverride
		}
		return hold(reason, mover)
	}

	if errors.Is(runErr, ErrNoTerminalRecord) {
		return checkHold(candland.SettleSplitCheckInput{NoTerminalRecord: true}, fmt.Sprintf("closing check run %s failed: %v; the loop runs the check again", runID, runErr), MoverLoop)
	}
	if runErr != nil || rec.State == run.StateTimedOut || rec.EndCause == run.EndTimeLimit || (rec.ExitCode != nil && *rec.ExitCode != 0) {
		reason := fmt.Sprintf("closing check run %s failed", runID)
		if runErr != nil {
			reason = fmt.Sprintf("closing check run %s failed: %v", runID, runErr)
		} else if rec.ExitCode != nil {
			reason = fmt.Sprintf("closing check run %s exited with code %d", runID, *rec.ExitCode)
		}
		return checkHold(candland.SettleSplitCheckInput{RunFailed: true}, reason, "")
	}

	rawEval, err := os.ReadFile(evalOut)
	if err != nil {
		return checkHold(candland.SettleSplitCheckInput{MissingOutput: true}, fmt.Sprintf("closing check %s missing eval.output: %v", runID, err), "")
	}

	invalidVerdict := func(err error) (bool, error) {
		return checkHold(candland.SettleSplitCheckInput{InvalidVerdict: true}, fmt.Sprintf("closing check %s invalid verdict: %v", runID, err), "")
	}
	var checked item.JudgeResult
	var judgeOpts item.JudgeOptions
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		binding, err := item.SplitClosingEvaluatorBinding(r, parent)
		if err != nil {
			return err
		}
		judgeOpts = item.JudgeOptions{
			EvaluatorBinding: binding,
			ItemID:           parent,
			Head:             mainSHA,
			Tree:             trunkTree,
			Actor:            "run=" + runID + ";route=" + started.Route,
			JudgedActor:      "split-parts:" + parent,
			At:               env.Now().UTC(),
			AmendmentID:      started.AmendmentID,
			EditRevision:     started.EditRevision,
		}
		checked, err = item.CheckJudge(ctx, r, rawEval, judgeOpts)
		return err
	}); err != nil {
		return invalidVerdict(err)
	}

	checkRes, stepErr := candland.Step(ctx, candland.StateSplitChecking, candland.EventSettleSplitCheck, candland.SettleSplitCheckInput{
		Outcome: checked.Outcome,
	}, candland.DefaultHandlers{})
	if stepErr != nil {
		return false, stepErr
	}

	switch checkRes.To {
	case candland.StateSplitLanded:
		recordPath := filepath.Join(drainmodel.RunDir(env.Root, runID), "closing-check.json")
		recordBody := Record{
			ItemID:    parent,
			TrunkSHA:  mainSHA,
			TrunkTree: trunkTree,
			RunID:     runID,
			Reason:    "split closing check passed",
			Landed:    false,
			Parts:     landings,
		}
		ws, err := store.Open(ctx, env.Store, true)
		if err != nil {
			return false, err
		}
		defer ws.Close()
		if err := ws.WriteTx(ctx, func(tx *store.Tx) error {
			var settled bool
			if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE kind='drain.graph-completed' AND object_id=?)`, runID).Scan(&settled); err != nil {
				return err
			}
			if settled {
				return nil
			}
			if _, err := item.RecordJudge(ctx, tx, rawEval, judgeOpts); err != nil {
				return err
			}
			if err := WriteAtomicJSON(recordPath, recordBody); err != nil {
				return err
			}
			return runhistory.AppendEffect(tx, "drain.graph-completed", runID, map[string]any{
				"item_id":   parent,
				"landed":    false,
				"reason":    "split closing check passed",
				"trunk_sha": mainSHA,
				"parts":     landings,
				"record":    recordPath,
			}, env.Now().UTC())
		}); err != nil {
			if _, ok := item.RejectionOf(err); ok {
				return invalidVerdict(err)
			}
			return false, err
		}
		if err := env.SetItemState(ctx, parent, runID, drainmodel.StateLanded); err != nil {
			return false, err
		}
		return true, nil

	case candland.StateSplitFindingRecorded:
		var entries []FindingEntry
		var reasons []string
		for _, v := range checked.Output.Verdicts {
			if v.Verdict == item.VerdictNotDone {
				entries = append(entries, FindingEntry{
					CriterionID: v.CriterionID,
					Reason:      v.Reason,
					Findings:    v.Findings,
				})
				reasons = append(reasons, fmt.Sprintf("%s: %s", v.CriterionID, v.Reason))
			}
		}
		settled, err := appendSettlement(ctx, s, started, FindingKind, FindingPayload{
			ItemID:        parent,
			RunID:         runID,
			StatementHash: stmtHash,
			TrunkSHA:      mainSHA,
			Findings:      entries,
			Reasons:       reasons,
		}, env.Now().UTC(), func(r *store.Reader) error {
			// Like RecordJudge on a pass, validate under the settlement write lock.
			_, err := item.CheckJudge(ctx, r, rawEval, judgeOpts)
			return err
		})
		if _, ok := item.RejectionOf(err); ok {
			return invalidVerdict(err)
		}
		return settled, err

	default:
		out, _ := checkRes.Output.(candland.SettleSplitCheckOutput)
		switch checked.Outcome {
		case item.VerdictDefective:
			var reasons []string
			for _, v := range checked.Output.Verdicts {
				if v.Verdict == item.VerdictDefective {
					reasons = append(reasons, fmt.Sprintf("%s: %s", v.CriterionID, v.Reason))
				}
			}
			return hold("closing check defective: "+strings.Join(reasons, "; "), out.HeldMover)
		case item.VerdictBlocked:
			mover := out.HeldMover
			var reasons []string
			for _, v := range checked.Output.Verdicts {
				if v.Verdict == item.VerdictBlocked {
					reasons = append(reasons, fmt.Sprintf("%s: %s", v.CriterionID, v.Reason))
					var w struct {
						Waiter string `json:"waiter"`
					}
					if len(v.WaitingOn) > 0 && json.Unmarshal(v.WaitingOn, &w) == nil {
						if w.Waiter == "owner" {
							mover = "owner"
						} else if strings.HasPrefix(w.Waiter, "item:") && mover != "owner" {
							mover = w.Waiter
						}
					}
				}
			}
			return hold("closing check blocked: "+strings.Join(reasons, "; "), mover)
		default:
			return hold(fmt.Sprintf("closing check %s unexpected outcome %q", runID, checked.Outcome), out.HeldMover)
		}
	}
}

func startExtendWithDefective(ctx context.Context, env Env, s *store.Store, parent string, st State, defectiveParts []item.DefectivePartFindings) (bool, error) {
	sel, ok := env.SelectSeats("design")
	if !ok || len(sel.Backends) == 0 {
		return false, nil
	}
	prefix := "closing-extend"
	nodeID := "split-closing-extend"
	kind := RunKindExtend
	if len(defectiveParts) > 0 {
		prefix = "defective-extend"
		nodeID = "split-defective-repair"
		kind = RunKindDefectiveExtend
	}
	runID, err := nextRunID(ctx, s, env.Root, prefix, parent)
	if err != nil {
		return false, err
	}
	laneID, laneDir, durableDir := Dirs(env.Root, env.LaneRoot, env.LaneDir, runID)
	if env.BeginLaneStaging != nil {
		end := env.BeginLaneStaging(laneID)
		defer end()
	}
	extOut := filepath.Join(durableDir, "split-extension.json")

	var words []byte
	var criteria []Criterion
	var statement *item.SplitStatement
	var landings []item.SplitPartLanding
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var readErr error
		words, criteria, statement, landings, readErr = readInputs(r, parent)
		return readErr
	}); err != nil {
		return false, err
	}

	var brief string
	if len(defectiveParts) > 0 {
		brief = FormatDefectiveBrief(parent, runID, env.Root, extOut, sel.SeatLines, words, env.RequestWordsSuffix, criteria, statement, landings, defectiveParts, st.Refused)
	} else {
		brief = FormatExtensionBrief(parent, runID, env.Root, extOut, sel.SeatLines, words, env.RequestWordsSuffix, criteria, statement, landings, st.Finding, st.Refusals)
	}
	if err := StageBriefFiles(env.Root, runID, laneDir, durableDir, brief, env.BraceLiteralCount(brief)); err != nil {
		return false, err
	}

	req := sel.Request(parent, laneID, runID, sel.Backends[0])
	req.Seat = "design"
	req.Workflow = item.SplitClosingWorkflow
	req.NodeID = nodeID
	req.Node = nodeID

	if err := appendStarted(ctx, env.Store, parent, StartedPayload{
		ItemID:         parent,
		RunID:          runID,
		Kind:           kind,
		StatementHash:  st.StatementHash,
		LaneID:         laneID,
		OutputPath:     extOut,
		Route:          req.Route(),
		Seat:           req.Seat,
		Workflow:       req.Workflow,
		NodeID:         req.NodeID,
		Backend:        req.Backend,
		DefectiveParts: defectiveParts,
	}, env.Now().UTC()); err != nil {
		return false, err
	}
	if err := env.StartRun(ctx, req); err != nil {
		return false, err
	}
	return true, nil
}

// refuseExtend records a split-closing-extend refusal and atomically records any
// hold chosen for it, including the repeat guard and the circuit breaker. A refusal
// never lands without its routing, so settlement cannot leave the run to loop.
func refuseExtend(ctx context.Context, env Env, s *store.Store, started StartedPayload, st State, extendState candland.State, in candland.SettleSplitExtendInput, reason string) (bool, error) {
	at := env.Now().UTC()
	var appended bool
	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		appended = false
		current, err := currentRun(tx, started)
		if err != nil || !current {
			return err
		}
		body, err := json.Marshal(RefusedPayload{ItemID: started.ItemID, RunID: started.RunID, StatementHash: st.StatementHash, Reason: reason})
		if err != nil {
			return err
		}
		seq, err := tx.Append(event.Event{Kind: RefusedKind, ObjectType: "item", ObjectID: &started.ItemID, Payload: body, At: at})
		if err != nil {
			return err
		}
		in.PreviousRefusalSeq, in.RefusalSeq = st.RefusalSeq, seq
		res, err := candland.Step(ctx, extendState, candland.EventSettleSplitExtend, in, candland.DefaultHandlers{})
		if err != nil {
			return err
		}
		switch res.To {
		case candland.StateSplitExtendRefused:
		case candland.StateSplitHeld:
			out, _ := res.Output.(candland.SettleSplitExtendOutput)
			if out.HeldMover != "operator" || (res.Guard != "SplitExtendCircuitBreaker" && res.Guard != "SplitExtendRepeatRefusal") {
				return fmt.Errorf("refusal for %s held by %s, want an operator extension hold", started.RunID, res.Guard)
			}
			holdReason := reason
			if res.Guard == "SplitExtendCircuitBreaker" {
				holdReason = fmt.Sprintf("design extension refused %d consecutive times (limit %d); the operator must decide. Latest refusal: %s",
					in.ConsecutiveRefusals, candland.SplitExtendRefusalLimit, reason)
			}
			holdBody, err := json.Marshal(HeldPayload{
				ItemID:        started.ItemID,
				RunID:         started.RunID,
				StatementHash: st.StatementHash,
				Reason:        holdReason,
				Mover:         out.HeldMover,
			})
			if err != nil {
				return err
			}
			_, err = tx.Append(event.Event{Kind: HeldKind, ObjectType: "item", ObjectID: &started.ItemID, Payload: holdBody, At: at})
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("refusal for %s routed to %s", started.RunID, res.To)
		}
		appended = true
		return nil
	})
	return appended && err == nil, err
}

func verifySupersededEvidence(ctx context.Context, env Env, sup *supersededOutcomeOutput) (string, []string, error) {
	if env.RevParse == nil {
		return "", nil, errors.New("split superseded settlement requires RevParse")
	}
	trunkSHA, err := env.RevParse(ctx, env.Root, env.TrunkRef)
	if err != nil {
		return "", nil, err
	}
	trunkSHA = strings.TrimSpace(trunkSHA)
	if trunkSHA == "" {
		return "", nil, errors.New("split superseded settlement resolved an empty trunk SHA")
	}
	if env.IsCommitAncestor == nil {
		return "", nil, errors.New("split superseded settlement requires IsCommitAncestor")
	}
	canonical := make([]string, 0, len(sup.Evidence))
	seen := map[string]bool{}
	add := func(pointer string) error {
		if seen[pointer] {
			return fmt.Errorf("invalid superseded evidence: duplicate pointer %q after canonicalization", pointer)
		}
		seen[pointer] = true
		canonical = append(canonical, pointer)
		return nil
	}
	for _, raw := range sup.Evidence {
		pointer := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(pointer, "commit:"):
			sha := strings.TrimPrefix(pointer, "commit:")
			full, resolveErr := env.RevParse(ctx, env.Root, sha+"^{commit}")
			if resolveErr != nil {
				if ctx.Err() != nil {
					return "", nil, ctx.Err()
				}
				return "", nil, fmt.Errorf("invalid superseded evidence: cannot resolve commit %s", sha)
			}
			full = strings.ToLower(strings.TrimSpace(full))
			if len(full) != 40 || !commitEvidencePattern.MatchString(full) {
				return "", nil, fmt.Errorf("invalid superseded evidence: resolved commit %s is not a full commit SHA", sha)
			}
			ancestor, ancestorErr := env.IsCommitAncestor(ctx, env.Root, full, trunkSHA)
			if ancestorErr != nil {
				return "", nil, ancestorErr
			}
			if !ancestor {
				return "", nil, fmt.Errorf("invalid superseded evidence: commit %s is not an ancestor of trunk %s", full, trunkSHA)
			}
			if err := add("commit:" + full); err != nil {
				return "", nil, err
			}
		case strings.HasPrefix(pointer, "doc:"):
			clean, cleanErr := cleanSupersededDocPath(pointer)
			if cleanErr != nil {
				return "", nil, cleanErr
			}
			resolved, resolveErr := env.RevParse(ctx, env.Root, trunkSHA+":"+clean)
			if resolveErr != nil || strings.TrimSpace(resolved) == "" {
				if ctx.Err() != nil {
					return "", nil, ctx.Err()
				}
				return "", nil, fmt.Errorf("invalid superseded evidence: doc %s does not exist at trunk %s", clean, trunkSHA)
			}
			if err := add("doc:" + clean); err != nil {
				return "", nil, err
			}
		default:
			if err := add(pointer); err != nil {
				return "", nil, err
			}
		}
	}
	return trunkSHA, canonical, nil
}

func validateSupersededStore(r *store.Reader, parent string, st State, sup *supersededOutcomeOutput, evidence []string) ([]item.SplitPartLanding, error) {
	if st.Finding == nil || len(st.Finding.Findings) == 0 {
		return nil, errors.New(`outcome "superseded" requires recorded unmet closing-check findings`)
	}
	_, criteria, statement, landings, err := readInputs(r, parent)
	if err != nil {
		return nil, err
	}
	validCriteria := map[string]bool{}
	for _, criterion := range criteria {
		validCriteria[criterion.ID] = true
	}
	named := map[string]bool{}
	for _, id := range sup.SupersededCriteria {
		trimmed := strings.TrimSpace(id)
		if !validCriteria[trimmed] {
			return nil, fmt.Errorf("outcome %q names unknown parent criterion %s", sup.Outcome, trimmed)
		}
		named[trimmed] = true
	}
	for _, finding := range st.Finding.Findings {
		if !named[finding.CriterionID] {
			return nil, fmt.Errorf("outcome %q omits closing-check finding criterion %s", sup.Outcome, finding.CriterionID)
		}
	}
	ownCommits := map[string]bool{}
	for _, landing := range landings {
		ownCommits[strings.ToLower(strings.TrimSpace(landing.Commit))] = true
	}
	ownItems := map[string]bool{parent: true}
	if statement != nil {
		for _, part := range statement.Parts {
			ownItems[item.StoredSplitPartID(parent, part)] = true
		}
	}
	for _, pointer := range evidence {
		switch {
		case strings.HasPrefix(pointer, "commit:"):
			sha := strings.TrimPrefix(pointer, "commit:")
			if ownCommits[sha] {
				return nil, fmt.Errorf("invalid superseded evidence: commit %s is a landing of this split parent's own part", sha)
			}
		case strings.HasPrefix(pointer, "item:"):
			id := strings.TrimPrefix(pointer, "item:")
			if ownItems[id] {
				return nil, fmt.Errorf("invalid superseded evidence: item %s is this split parent or one of its own parts", id)
			}
			var state string
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&state); err != nil {
				if errors.Is(err, sql.ErrNoRows) {
					return nil, fmt.Errorf("invalid superseded evidence: item %s does not exist in the store", id)
				}
				return nil, err
			}
			if state != drainmodel.StateLanded {
				return nil, fmt.Errorf("invalid superseded evidence: item %s is %s, not landed", id, state)
			}
		}
	}
	return landings, nil
}

func settleExtend(ctx context.Context, env Env, s *store.Store, parent string, st State, started StartedPayload, res RunResult) (bool, error) {
	if started.ItemID != parent || started.StatementHash != st.StatementHash || started.RunID == "" {
		return false, fmt.Errorf("split extension start does not match parent %s", parent)
	}
	runID := started.RunID
	extOut := started.OutputPath
	defectiveParts := started.DefectiveParts
	rec := res.Record
	runErr := res.Err

	extendState := candland.StateSplitExtending
	if len(defectiveParts) > 0 {
		extendState = candland.StateSplitDefectiveExtending
	}

	stepHold := func(in candland.SettleSplitExtendInput, reason, moverOverride string) (bool, error) {
		// A repeated schema refusal still needs its own durable refusal event. The
		// repeat guard may hold immediately, but omission of the event makes the
		// refusal history understate the attempts and loses the cycle's witness.
		closingRefusal := extendState == candland.StateSplitExtending && (in.InvalidExtension || in.OwnerDecision)
		if in.NeedsRefusal(extendState) || closingRefusal {
			in.ConsecutiveRefusals = st.ConsecutiveRefusals + 1
			return refuseExtend(ctx, env, s, started, st, extendState, in, reason)
		}
		stepRes, stepErr := candland.Step(ctx, extendState, candland.EventSettleSplitExtend, in, candland.DefaultHandlers{})
		if stepErr != nil {
			return false, stepErr
		}
		out, _ := stepRes.Output.(candland.SettleSplitExtendOutput)
		mover := out.HeldMover
		if moverOverride != "" {
			mover = moverOverride
		}
		return appendHold(ctx, s, started, reason, mover, env.Now().UTC())
	}

	if errors.Is(runErr, ErrNoTerminalRecord) {
		return stepHold(candland.SettleSplitExtendInput{NoTerminalRecord: true}, fmt.Sprintf("design extension run %s failed: %v; the loop runs the extension again", runID, runErr), MoverLoop)
	}
	if runErr != nil || rec.State == run.StateTimedOut || rec.EndCause == run.EndTimeLimit || (rec.ExitCode != nil && *rec.ExitCode != 0) {
		reason := fmt.Sprintf("design extension run %s failed", runID)
		if runErr != nil {
			reason = fmt.Sprintf("design extension run %s failed: %v", runID, runErr)
		} else if rec.ExitCode != nil {
			reason = fmt.Sprintf("design extension run %s exited with code %d", runID, *rec.ExitCode)
		}
		return stepHold(candland.SettleSplitExtendInput{RunFailed: true}, reason, "")
	}

	rawExt, err := os.ReadFile(extOut)
	if err != nil {
		return stepHold(candland.SettleSplitExtendInput{MissingOutput: true}, fmt.Sprintf("design extension run %s missing split-extension.json: %v", runID, err), "")
	}

	repeatReason := func(reason string) bool {
		return st.Refused != nil && st.Refused.Reason == reason
	}

	out, err := parseExtensionOutput(rawExt)
	if err != nil {
		return stepHold(candland.SettleSplitExtendInput{
			InvalidExtension:  true,
			RepeatSameRefusal: repeatReason(err.Error()),
		}, err.Error(), "")
	}
	if out.Superseded != nil {
		if len(defectiveParts) > 0 {
			reason := `outcome "superseded" is only valid on split-closing-extend, not defective-part repair; emit a replacement SplitExtension or owner_decision`
			return stepHold(candland.SettleSplitExtendInput{Superseded: true, RepeatSameRefusal: repeatReason(reason)}, reason, "")
		}
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			_, err := validateSupersededStore(r, parent, st, out.Superseded, out.Superseded.Evidence)
			return err
		}); err != nil {
			if strings.HasPrefix(err.Error(), `outcome "superseded"`) || strings.HasPrefix(err.Error(), "invalid superseded evidence") {
				return stepHold(candland.SettleSplitExtendInput{InvalidExtension: true, RepeatSameRefusal: repeatReason(err.Error())}, err.Error(), "")
			}
			return false, err
		}
		trunkSHA, evidence, verifyErr := verifySupersededEvidence(ctx, env, out.Superseded)
		if verifyErr != nil {
			if strings.HasPrefix(verifyErr.Error(), "invalid superseded") {
				return stepHold(candland.SettleSplitExtendInput{InvalidExtension: true, RepeatSameRefusal: repeatReason(verifyErr.Error())}, verifyErr.Error(), "")
			}
			return false, verifyErr
		}
		recordPath := filepath.Join(drainmodel.RunDir(env.Root, runID), "closing-superseded.json")
		closedAt := env.Now().UTC()
		closedBy := "run=" + runID
		if started.Route != "" {
			closedBy += ";route=" + started.Route
		}
		var closed bool
		var wroteReceipt bool
		writeErr := s.WriteTx(ctx, func(tx *store.Tx) error {
			current, err := currentRun(tx, started)
			if err != nil || !current {
				return err
			}
			landings, err := validateSupersededStore(tx.Reader(), parent, st, out.Superseded, evidence)
			if err != nil {
				return err
			}
			stepRes, err := candland.Step(ctx, candland.StateSplitExtending, candland.EventSettleSplitExtend, candland.SettleSplitExtendInput{Superseded: true}, candland.DefaultHandlers{})
			if err != nil {
				return err
			}
			if stepRes.To != candland.StateSplitClosed {
				return fmt.Errorf("superseded extension for %s routed to %s", runID, stepRes.To)
			}
			payload := ClosedPayload{
				ItemID: parent, RunID: runID, StatementHash: st.StatementHash, TrunkSHA: trunkSHA,
				Outcome: "superseded", Reason: strings.TrimSpace(out.Superseded.Reason),
				SupersededCriteria: append([]string(nil), out.Superseded.SupersededCriteria...),
				Evidence:           append([]string(nil), evidence...), Parts: landings, Record: recordPath,
			}
			if err := item.RecordFinding(ctx, tx, parent, item.Finding{
				Cause: "superseded", Evidence: strings.Join(evidence, "; "), WhyNoChange: payload.Reason,
				EvaluatedHead: trunkSHA, WorkerRun: runID,
			}); err != nil {
				return err
			}
			if _, err := item.Close(ctx, tx, parent, "superseded: "+payload.Reason, closedBy, closedAt); err != nil {
				return err
			}
			body, err := json.Marshal(payload)
			if err != nil {
				return err
			}
			if _, err := tx.Append(event.Event{Kind: ClosedKind, ObjectType: "item", ObjectID: &started.ItemID, Payload: body, At: closedAt}); err != nil {
				return err
			}
			if err := WriteAtomicJSON(recordPath, payload); err != nil {
				return err
			}
			wroteReceipt = true
			closed = true
			return nil
		})
		if writeErr != nil {
			if wroteReceipt {
				_ = os.Remove(recordPath)
			}
			message := writeErr.Error()
			if strings.HasPrefix(message, `outcome "superseded"`) || strings.HasPrefix(message, "invalid superseded evidence") {
				return stepHold(candland.SettleSplitExtendInput{InvalidExtension: true, RepeatSameRefusal: repeatReason(message)}, message, "")
			}
			return false, writeErr
		}
		if closed && env.OnClose != nil {
			env.OnClose(context.WithoutCancel(ctx), parent)
		}
		return closed, nil
	}
	od := out.Owner
	ext := item.SplitExtension{}
	if out.OperatorHold != nil {
		if len(defectiveParts) > 0 {
			reason := `outcome "operator_hold" is only valid on split-closing-extend, not defective-part repair`
			return stepHold(candland.SettleSplitExtendInput{InvalidExtension: true, RepeatSameRefusal: repeatReason(reason)}, reason, "")
		}
		return stepHold(candland.SettleSplitExtendInput{OperatorHold: true}, out.OperatorHold.detail(), "")
	}
	if out.Extension != nil {
		ext = *out.Extension
	}
	if od != nil {
		reason := od.detail()
		if len(defectiveParts) > 0 {
			return stepHold(candland.SettleSplitExtendInput{OwnerDecision: true}, reason, "")
		}
		return stepHold(candland.SettleSplitExtendInput{OperatorHold: true}, reason, "")
	}
	if len(defectiveParts) > 0 && len(ext.Replaces) == 0 {
		reason := "defective-part repair must specify replaces naming the defective part label(s)"
		return stepHold(candland.SettleSplitExtendInput{
			MissingReplaces:   true,
			RepeatSameRefusal: repeatReason(reason),
		}, reason, "")
	}

	// ExtendSplit accepts an exact replay. Only a larger filed statement
	// completes the transition; a stale start never gets to apply its output.
	var applied bool
	var invalid error
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		applied, invalid = false, nil
		current, err := currentRun(tx, started)
		if err != nil || !current {
			return err
		}
		before, err := splitPartCount(tx, parent)
		if err != nil {
			return err
		}
		if _, err := item.ExtendSplit(ctx, tx, parent, ext, env.Now().UTC()); err != nil {
			invalid = err
			return err
		}
		after, err := splitPartCount(tx, parent)
		if err != nil {
			return err
		}
		if after == before {
			invalid = errors.New("extension added no new split parts")
			return invalid
		}
		res, err := candland.Step(ctx, extendState, candland.EventSettleSplitExtend, candland.SettleSplitExtendInput{
			PreviousPartCount: before, PartCount: after,
		}, candland.DefaultHandlers{})
		if err == nil && res.To != candland.StateSplitWaitingParts {
			return fmt.Errorf("extension for %s routed to %s", runID, res.To)
		}
		applied = err == nil
		return err
	})
	if invalid != nil && errors.Is(err, invalid) {
		return stepHold(candland.SettleSplitExtendInput{InvalidExtension: true, RepeatSameRefusal: repeatReason(invalid.Error())}, invalid.Error(), "")
	}
	return applied && err == nil, err
}

func splitPartCount(tx *store.Tx, parent string) (int, error) {
	statement, ok, err := item.ReadSplitStatement(tx.Reader(), parent)
	if err != nil {
		return 0, err
	}
	if !ok {
		return 0, fmt.Errorf("missing split statement for %s", parent)
	}
	return len(statement.Parts), nil
}

// replacedCriteria renders the parent criteria's replaced-text history for a brief.
func replacedCriteria(criteria []Criterion) string {
	history := map[string][]item.CriterionSupersession{}
	for _, c := range criteria {
		history[c.ID] = c.Replacements
	}
	return criterionsupersession.Format(history)
}
