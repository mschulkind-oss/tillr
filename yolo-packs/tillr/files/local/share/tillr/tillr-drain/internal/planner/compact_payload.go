package planner

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"reflect"
	"strings"
	"sync"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr/store"
	"time"
)

// promptBlobMinBytes is the minimum stage prompt length deduplicated into
// workflow_prompt_blobs. Prompts shorter than a SHA-256 hex digest plus key
// overhead stay inline.
const promptBlobMinBytes = 128

// promptBlobCache caches content-addressed prompt text by SHA-256 hex digest.
// Entries are immutable because keys are cryptographic hashes of the values.
var promptBlobCache sync.Map // sha256 hex -> prompt string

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
		promptBlobCache.Store(digest, s.Prompt)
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
		promptBlobCache.Store(s.PromptSHA256, prompt)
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

// CompactDecisionForStore returns a copy of d with workflow prompts deduplicated
// into workflow_prompt_blobs and identical parallel-sibling workflows omitted.
// The caller's d is never mutated.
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
	if d.Returned != nil && d.Returned.WorkerSession != nil && d.Returned.WorkerSession.Workflow != nil {
		retCopy := *d.Returned
		wsCopy := *d.Returned.WorkerSession
		if wsCopy.Workflow, err = CompactWorkflowForStore(tx, wsCopy.Workflow); err != nil {
			return d, err
		}
		retCopy.WorkerSession = &wsCopy
		d.Returned = &retCopy
	}
	if d.RetryCandidate != nil && d.RetryCandidate.WorkerSession != nil && d.RetryCandidate.WorkerSession.Workflow != nil {
		rcCopy := *d.RetryCandidate
		wsCopy := *d.RetryCandidate.WorkerSession
		if wsCopy.Workflow, err = CompactWorkflowForStore(tx, wsCopy.Workflow); err != nil {
			return d, err
		}
		rcCopy.WorkerSession = &wsCopy
		d.RetryCandidate = &rcCopy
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
