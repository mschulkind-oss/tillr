package planner

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr/store"
)

// promptBlobMinBytes is the minimum stage prompt length deduplicated into
// workflow_prompt_blobs. Prompts shorter than a SHA-256 hex digest plus key
// overhead stay inline.
const promptBlobMinBytes = 128

// maxInlineDetailBytes bounds oversized inline check-log and refusal-detail
// strings in compacted drain event payloads (drain.started, drain.staged,
// drain.inputs) so multi-hundred-KiB logs never bloat the events table.
const maxInlineDetailBytes = 8 * 1024

// promptBlobCacheMax caps the in-process prompt blob cache so long-lived drains
// do not retain unbounded prompt strings across template revisions.
const promptBlobCacheMax = 512

// promptBlobCache caches content-addressed prompt text by SHA-256 hex digest.
// Entries are immutable because keys are cryptographic hashes of the values.
var (
	promptBlobCache      sync.Map // sha256 hex -> prompt string
	promptBlobCacheCount atomic.Int64
)

func storePromptBlobCache(digest, prompt string) {
	if _, loaded := promptBlobCache.LoadOrStore(digest, prompt); loaded {
		return
	}
	if promptBlobCacheCount.Add(1) > promptBlobCacheMax {
		promptBlobCache.Range(func(k, _ any) bool {
			if k != digest {
				promptBlobCache.Delete(k)
			}
			return true
		})
		promptBlobCacheCount.Store(1)
	}
}

// DehydrateWorkflowPrompts replaces inline stage prompts whose SHA-256 is already
// stored in promptBlobCache (and thus in workflow_prompt_blobs) with PromptSHA256
// references, returning a shallow-copied Workflow when modified so completed works
// do not retain multi-KiB prompt strings in RAM while staying losslessly re-hydratable.
func DehydrateWorkflowPrompts(w *flowgraph.Workflow) *flowgraph.Workflow {
	if w == nil {
		return nil
	}
	changed := false
	for i := range w.Stages {
		if len(w.Stages[i].Prompt) >= promptBlobMinBytes {
			if _, ok := promptBlobCache.Load(promptSHA256Hex(w.Stages[i].Prompt)); ok {
				changed = true
				break
			}
		}
	}
	if !changed {
		for _, g := range w.Groups {
			if len(g.Stage.Prompt) >= promptBlobMinBytes {
				if _, ok := promptBlobCache.Load(promptSHA256Hex(g.Stage.Prompt)); ok {
					changed = true
					break
				}
			}
		}
	}
	if !changed {
		return w
	}
	cp := *w
	cp.Stages = make([]flowgraph.WorkflowStage, len(w.Stages))
	copy(cp.Stages, w.Stages)
	for i := range cp.Stages {
		if len(cp.Stages[i].Prompt) >= promptBlobMinBytes {
			digest := promptSHA256Hex(cp.Stages[i].Prompt)
			if _, ok := promptBlobCache.Load(digest); ok {
				cp.Stages[i].PromptSHA256 = digest
				cp.Stages[i].Prompt = ""
			}
		}
	}
	if len(w.Groups) > 0 {
		cp.Groups = make(map[string]flowgraph.WorkflowGroup, len(w.Groups))
		for k, g := range w.Groups {
			if len(g.Stage.Prompt) >= promptBlobMinBytes {
				digest := promptSHA256Hex(g.Stage.Prompt)
				if _, ok := promptBlobCache.Load(digest); ok {
					g.Stage.PromptSHA256 = digest
					g.Stage.Prompt = ""
				}
			}
			cp.Groups[k] = g
		}
	}
	return &cp
}

func promptSHA256Hex(prompt string) string {
	sum := sha256.Sum256([]byte(prompt))
	return hex.EncodeToString(sum[:])
}

func isMissingPromptBlobsTable(err error) bool {
	return err != nil && strings.Contains(err.Error(), "no such table")
}

// CompactWorkflowForStore returns a shallow copy of w whose stage prompts at or
// above promptBlobMinBytes are stored once in workflow_prompt_blobs and
// replaced by their prompt_sha256 reference. The caller's w is never mutated.
func CompactWorkflowForStore(tx *store.Tx, w *flowgraph.Workflow) (*flowgraph.Workflow, error) {
	if w == nil || tx == nil {
		return w, nil
	}
	needsCompact := false
	for i := range w.Stages {
		if len(w.Stages[i].Prompt) >= promptBlobMinBytes {
			needsCompact = true
			break
		}
	}
	if !needsCompact {
		for _, g := range w.Groups {
			if len(g.Stage.Prompt) >= promptBlobMinBytes {
				needsCompact = true
				break
			}
		}
	}
	if !needsCompact {
		return w, nil
	}

	cp := *w
	if len(w.Stages) > 0 {
		cp.Stages = make([]flowgraph.WorkflowStage, len(w.Stages))
		copy(cp.Stages, w.Stages)
	}
	if len(w.Groups) > 0 {
		cp.Groups = make(map[string]flowgraph.WorkflowGroup, len(w.Groups))
		for k, g := range w.Groups {
			cp.Groups[k] = g
		}
	}

	storePrompt := func(s *flowgraph.WorkflowStage) (bool, error) {
		if len(s.Prompt) < promptBlobMinBytes {
			return true, nil
		}
		digest := promptSHA256Hex(s.Prompt)
		if _, err := tx.Exec(
			`INSERT OR IGNORE INTO workflow_prompt_blobs (sha256, prompt) VALUES (?, ?)`,
			digest, s.Prompt,
		); err != nil {
			if isMissingPromptBlobsTable(err) {
				return false, nil
			}
			return false, err
		}
		storePromptBlobCache(digest, s.Prompt)
		s.PromptSHA256 = digest
		s.Prompt = ""
		return true, nil
	}

	for i := range cp.Stages {
		ok, err := storePrompt(&cp.Stages[i])
		if err != nil {
			return nil, err
		}
		if !ok {
			return w, nil
		}
	}
	for k, g := range cp.Groups {
		ok, err := storePrompt(&g.Stage)
		if err != nil {
			return nil, err
		}
		if !ok {
			return w, nil
		}
		cp.Groups[k] = g
	}
	return &cp, nil
}

// HydrateWorkflow restores deduplicated stage prompts from workflow_prompt_blobs
// (or the in-process immutable cache) in place. Legacy workflows with inline
// prompts are untouched.
func HydrateWorkflow(r *store.Reader, w *flowgraph.Workflow) error {
	if w == nil {
		return nil
	}
	hydrateStage := func(s *flowgraph.WorkflowStage) error {
		if s.Prompt != "" || s.PromptSHA256 == "" {
			return nil
		}
		if cached, ok := promptBlobCache.Load(s.PromptSHA256); ok {
			s.Prompt = cached.(string)
			s.PromptSHA256 = ""
			return nil
		}
		if r == nil {
			return nil
		}
		var prompt string
		err := r.QueryRow(`SELECT prompt FROM workflow_prompt_blobs WHERE sha256 = ?`, s.PromptSHA256).Scan(&prompt)
		if err != nil {
			if errors.Is(err, sql.ErrNoRows) || isMissingPromptBlobsTable(err) {
				return nil
			}
			return err
		}
		storePromptBlobCache(s.PromptSHA256, prompt)
		s.Prompt = prompt
		s.PromptSHA256 = ""
		return nil
	}
	for i := range w.Stages {
		if err := hydrateStage(&w.Stages[i]); err != nil {
			return err
		}
	}
	for k, g := range w.Groups {
		if err := hydrateStage(&g.Stage); err != nil {
			return err
		}
		w.Groups[k] = g
	}
	return nil
}

func workflowsEqualForDedup(a, b *flowgraph.Workflow) bool {
	if a == nil || b == nil {
		return false
	}
	return a == b || reflect.DeepEqual(a, b)
}

func boundInlineText(s string, limit int) string {
	if limit <= 0 || len(s) <= limit {
		return s
	}
	if limit < 64 {
		end := limit
		for end > 0 && !utf8.RuneStart(s[end]) {
			end--
		}
		return s[:end]
	}
	const markerReserve = 48
	headBudget := (limit - markerReserve) / 2
	tailBudget := limit - markerReserve - headBudget
	headEnd := headBudget
	for headEnd > 0 && !utf8.RuneStart(s[headEnd]) {
		headEnd--
	}
	tailStart := len(s) - tailBudget
	for tailStart < len(s) && !utf8.RuneStart(s[tailStart]) {
		tailStart++
	}
	omitted := tailStart - headEnd
	if omitted <= 0 {
		return s
	}
	marker := fmt.Sprintf("\n... [truncated %d bytes] ...\n", omitted)
	return s[:headEnd] + marker + s[tailStart:]
}

func compactEndingChecks(checks []runhistory.EndingCheck) ([]runhistory.EndingCheck, bool) {
	if len(checks) == 0 {
		return checks, false
	}
	var out []runhistory.EndingCheck
	for i, chk := range checks {
		var outFailing []runhistory.FailingCheck
		for j, fc := range chk.Failing {
			rep := boundInlineText(fc.Reproduce, maxInlineDetailBytes)
			var outCases []runhistory.FailingCase
			for k, cs := range fc.Cases {
				assertion := boundInlineText(cs.Assertion, maxInlineDetailBytes)
				where := boundInlineText(cs.Where, maxInlineDetailBytes)
				caseRep := boundInlineText(cs.Reproduce, maxInlineDetailBytes)
				if assertion != cs.Assertion || where != cs.Where || caseRep != cs.Reproduce {
					if outCases == nil {
						outCases = make([]runhistory.FailingCase, len(fc.Cases))
						copy(outCases, fc.Cases)
					}
					outCases[k].Assertion = assertion
					outCases[k].Where = where
					outCases[k].Reproduce = caseRep
				}
			}
			if rep != fc.Reproduce || outCases != nil {
				if outFailing == nil {
					outFailing = make([]runhistory.FailingCheck, len(chk.Failing))
					copy(outFailing, chk.Failing)
				}
				outFailing[j].Reproduce = rep
				if outCases != nil {
					outFailing[j].Cases = outCases
				}
			}
		}
		if outFailing != nil {
			if out == nil {
				out = make([]runhistory.EndingCheck, len(checks))
				copy(out, checks)
			}
			out[i].Failing = outFailing
		}
	}
	if out == nil {
		return checks, false
	}
	return out, true
}

// CompactDecisionForStore returns a copy of d with workflow prompts deduplicated
// into workflow_prompt_blobs, identical parallel-sibling workflows omitted, and
// oversized inline check-log/refusal-detail text bounded. The caller's d is never
// mutated.
func CompactDecisionForStore(tx *store.Tx, d Decision) (Decision, error) {
	if tx == nil {
		return d, nil
	}
	origWorkflow := d.Workflow
	var err error
	if d.Workflow, err = CompactWorkflowForStore(tx, d.Workflow); err != nil {
		return d, err
	}
	if d.RewriteWorkflow, err = CompactWorkflowForStore(tx, d.RewriteWorkflow); err != nil {
		return d, err
	}
	if d.LeftUndoneWorkflow, err = CompactWorkflowForStore(tx, d.LeftUndoneWorkflow); err != nil {
		return d, err
	}
	if d.Returned != nil {
		retCopy := *d.Returned
		changed := false
		if retCopy.WorkerSession != nil && retCopy.WorkerSession.Workflow != nil {
			wsCopy := *retCopy.WorkerSession
			if wsCopy.Workflow, err = CompactWorkflowForStore(tx, wsCopy.Workflow); err != nil {
				return d, err
			}
			retCopy.WorkerSession = &wsCopy
			changed = true
		}
		if bounded := boundInlineText(retCopy.Detail, maxInlineDetailBytes); bounded != retCopy.Detail {
			retCopy.Detail = bounded
			changed = true
		}
		if compactedChecks, checksChanged := compactEndingChecks(retCopy.Checks); checksChanged {
			retCopy.Checks = compactedChecks
			changed = true
		}
		if changed {
			d.Returned = &retCopy
		}
	}
	if d.RetryCandidate != nil {
		rcCopy := *d.RetryCandidate
		changed := false
		if rcCopy.WorkerSession != nil && rcCopy.WorkerSession.Workflow != nil {
			wsCopy := *rcCopy.WorkerSession
			if wsCopy.Workflow, err = CompactWorkflowForStore(tx, wsCopy.Workflow); err != nil {
				return d, err
			}
			rcCopy.WorkerSession = &wsCopy
			changed = true
		}
		if bounded := boundInlineText(rcCopy.Detail, maxInlineDetailBytes); bounded != rcCopy.Detail {
			rcCopy.Detail = bounded
			changed = true
		}
		if changed {
			d.RetryCandidate = &rcCopy
		}
	}
	if d.RepeatedUnfixed != nil {
		if bounded := boundInlineText(d.RepeatedUnfixed.RepeatedFinding, maxInlineDetailBytes); bounded != d.RepeatedUnfixed.RepeatedFinding {
			ruCopy := *d.RepeatedUnfixed
			ruCopy.RepeatedFinding = bounded
			d.RepeatedUnfixed = &ruCopy
		}
	}
	if d.Cause != nil {
		if bounded := boundInlineText(d.Cause.Error, maxInlineDetailBytes); bounded != d.Cause.Error {
			causeCopy := *d.Cause
			causeCopy.Error = bounded
			d.Cause = &causeCopy
		}
	}
	if d.DiagnosisProbeFailure != nil {
		if bounded := boundInlineText(d.DiagnosisProbeFailure.QuotedEvidence, maxInlineDetailBytes); bounded != d.DiagnosisProbeFailure.QuotedEvidence {
			dpCopy := *d.DiagnosisProbeFailure
			dpCopy.QuotedEvidence = bounded
			d.DiagnosisProbeFailure = &dpCopy
		}
	}
	if len(d.Parallel) > 0 {
		parallel := make([]Decision, len(d.Parallel))
		for i, sib := range d.Parallel {
			if origWorkflow != nil && workflowsEqualForDedup(origWorkflow, sib.Workflow) {
				sib.Workflow = nil
			}
			compacted, err := CompactDecisionForStore(tx, sib)
			if err != nil {
				return d, err
			}
			parallel[i] = compacted
		}
		d.Parallel = parallel
	}
	return d, nil
}

// HydrateDecision restores deduplicated workflow prompts and parallel-sibling
// workflows in d in place.
func HydrateDecision(r *store.Reader, d *Decision) error {
	if d == nil {
		return nil
	}
	if err := HydrateWorkflow(r, d.Workflow); err != nil {
		return err
	}
	if err := HydrateWorkflow(r, d.RewriteWorkflow); err != nil {
		return err
	}
	if err := HydrateWorkflow(r, d.LeftUndoneWorkflow); err != nil {
		return err
	}
	if d.Returned != nil && d.Returned.WorkerSession != nil {
		if err := HydrateWorkflow(r, d.Returned.WorkerSession.Workflow); err != nil {
			return err
		}
	}
	if d.RetryCandidate != nil && d.RetryCandidate.WorkerSession != nil {
		if err := HydrateWorkflow(r, d.RetryCandidate.WorkerSession.Workflow); err != nil {
			return err
		}
	}
	for i := range d.Parallel {
		if d.Parallel[i].Workflow == nil && d.Workflow != nil {
			d.Parallel[i].Workflow = d.Workflow
		}
		if err := HydrateDecision(r, &d.Parallel[i]); err != nil {
			return err
		}
	}
	return nil
}

// CompactEventPayloadForStore compacts drain.started, drain.staged,
// drain.inputs, drain.node-advanced, and drain.graph-changed payloads without
// mutating the caller's structs.
func CompactEventPayloadForStore(tx *store.Tx, value any) (any, error) {
	if tx == nil || value == nil {
		return value, nil
	}
	switch v := value.(type) {
	case PendingWork:
		var err error
		if v.Decision, err = CompactDecisionForStore(tx, v.Decision); err != nil {
			return nil, err
		}
		return v, nil
	case *PendingWork:
		if v == nil {
			return nil, nil
		}
		cp := *v
		var err error
		if cp.Decision, err = CompactDecisionForStore(tx, cp.Decision); err != nil {
			return nil, err
		}
		return &cp, nil
	case DispatchStaged:
		var err error
		if v.Decision, err = CompactDecisionForStore(tx, v.Decision); err != nil {
			return nil, err
		}
		return v, nil
	case *DispatchStaged:
		if v == nil {
			return nil, nil
		}
		cp := *v
		var err error
		if cp.Decision, err = CompactDecisionForStore(tx, cp.Decision); err != nil {
			return nil, err
		}
		return &cp, nil
	case Decision:
		return CompactDecisionForStore(tx, v)
	case *Decision:
		if v == nil {
			return nil, nil
		}
		cp, err := CompactDecisionForStore(tx, *v)
		if err != nil {
			return nil, err
		}
		return &cp, nil
	default:
		return value, nil
	}
}

// AppendEffect appends one run-scoped drain event, compacting drain.started,
// drain.staged, drain.inputs, drain.node-advanced, and drain.graph-changed
// payloads before serialization.
func AppendEffect(tx *store.Tx, kind, id string, value any, at time.Time) error {
	switch kind {
	case runhistory.DispatchStartedKind, runhistory.DispatchStagedKind, runhistory.InputRecordedKind, flowgraph.NodeAdvancedKind, flowgraph.GraphChangedKind:
		var err error
		value, err = CompactEventPayloadForStore(tx, value)
		if err != nil {
			return err
		}
	}
	return runhistory.AppendEffect(tx, kind, id, value, at)
}
