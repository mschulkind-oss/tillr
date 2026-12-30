package bench

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const checkpointFile = "checkpoint.json"

// Case1Checkpoint pins the checkpoint independently of the replay input digest.
type Case1Checkpoint struct {
	Kind            string `json:"kind"`
	CandidateSHA    string `json:"candidate_sha,omitempty"`
	AmendmentSHA256 string `json:"amendment_sha256,omitempty"`
}

// CheckpointState is the input to a new run, not the outcome of the old one.
// A retry binding is required only when the checkpoint is dispatching a retry.
type CheckpointState struct {
	Case1Checkpoint
	BaseSHA    string           `json:"base_sha"`
	ItemID     string           `json:"item_id"`
	Generation int              `json:"generation"`
	Ruling     string           `json:"ruling"`
	Ledger     CheckpointLedger `json:"ledger"`
}

type CheckpointLedger struct {
	BuildTries        *int                    `json:"build_tries"`
	TrickyTries       *int                    `json:"tricky_tries"`
	ForcedDesignTries *int                    `json:"forced_design_tries"`
	RetryFor          *CheckpointRetryBinding `json:"retry_for,omitempty"`
	Authorization     *CheckpointRetryBinding `json:"authorization,omitempty"`
}

// CheckpointRetryBinding identifies the current run and episode evidence, not
// merely the existence of some previous mechanic diagnosis on the same item.
type CheckpointRetryBinding struct {
	ItemID         string `json:"item_id"`
	Generation     int    `json:"generation"`
	RunID          string `json:"run_id"`
	EvidenceSHA256 string `json:"evidence_sha256"`
}

type CheckpointInputResult struct {
	Case       string          `json:"case"`
	Checkpoint Case1Checkpoint `json:"checkpoint"`
	Status     string          `json:"status"`
	Detail     string          `json:"detail,omitempty"`
}

// PilotWitnesses keeps deterministic fixture results out of the comparison
// rows, denominators, surveys and owner calibration. These are supplied evidence.
type PilotWitnesses struct {
	MissingAuthorization PilotWitness `json:"missing_authorization"`
	InvalidSchema        PilotWitness `json:"invalid_schema"`
	ResumeFault          PilotWitness `json:"resume_fault"`
	Case2OfferedLanding  PilotWitness `json:"case2_offered_landing"`
}

type PilotWitness struct {
	Fixture string `json:"fixture"`
	Verdict string `json:"verdict"`
}

type CheckpointChild struct {
	ID       string `json:"id"`
	Kind     string `json:"kind"`  // split or spike
	Proof    string `json:"proof"` // pass, fail or missing
	Evidence string `json:"evidence"`
}

func (m ClosedLoopManifest) validateCheckpoints() error {
	seen := map[string]bool{}
	for _, c := range m.Cases {
		if c.Checkpoint == nil {
			continue
		}
		p := c.Checkpoint
		switch p.Kind {
		case "tricky", "forced-split", "spike":
		default:
			return fmt.Errorf("case %s: unknown checkpoint %q", c.ID, p.Kind)
		}
		if seen[p.Kind] {
			return fmt.Errorf("duplicate Case 1 checkpoint %s", p.Kind)
		}
		seen[p.Kind] = true
		if !c.unpinnedCheckpoint() && (!closedLoopCommit.MatchString(c.BaseSHA) || !closedLoopSHA.MatchString(c.InputsSHA256) || !closedLoopCommit.MatchString(p.CandidateSHA) || !closedLoopSHA.MatchString(p.AmendmentSHA256)) {
			return fmt.Errorf("case %s: incomplete checkpoint pins", c.ID)
		}
	}
	if len(seen) == 0 && m.PilotWitnesses == nil {
		return nil
	}
	if len(seen) != 3 || len(m.Cases) != 3 || m.PilotWitnesses == nil {
		return errors.New("pilot manifests require exactly the three Case 1 checkpoints and the separate witness packet")
	}
	w := m.PilotWitnesses
	for _, witness := range []PilotWitness{w.MissingAuthorization, w.InvalidSchema, w.ResumeFault, w.Case2OfferedLanding} {
		if strings.TrimSpace(witness.Fixture) == "" || strings.TrimSpace(witness.Verdict) == "" {
			return errors.New("each pilot witness requires a fixture and verdict")
		}
	}
	return nil
}

func (c ClosedLoopCase) unpinnedCheckpoint() bool {
	return c.Checkpoint != nil && c.BaseSHA == "" && c.InputsSHA256 == "" && c.Checkpoint.CandidateSHA == "" && c.Checkpoint.AmendmentSHA256 == ""
}

func decodeCheckpoint(raw, brief []byte, base string) (*CheckpointState, error) {
	var s CheckpointState
	if err := DecodeClosedLoopJSON(bytes.NewReader(raw), &s); err != nil {
		return nil, fmt.Errorf("checkpoint schema: %w", err)
	}
	switch s.Kind {
	case "tricky", "forced-split", "spike":
	default:
		return nil, errors.New("unknown checkpoint kind")
	}
	if s.ItemID != "item-request-7d9c204113" || s.Generation < 1 || s.Ruling != "R-DFD1" || s.BaseSHA != base || !closedLoopCommit.MatchString(base) || !closedLoopCommit.MatchString(s.CandidateSHA) {
		return nil, errors.New("invalid checkpoint identity, ruling, base or candidate")
	}
	if strings.TrimSpace(string(brief)) == "" || s.AmendmentSHA256 != fmt.Sprintf("%x", sha256.Sum256(brief)) {
		return nil, errors.New("checkpoint amendment digest mismatch")
	}
	l := s.Ledger
	for _, tries := range []*int{l.BuildTries, l.TrickyTries, l.ForcedDesignTries} {
		if tries == nil || *tries < 0 {
			return nil, errors.New("invalid checkpoint attempt ledger")
		}
	}
	if l.RetryFor != nil && l.Authorization == nil {
		return nil, errors.New("missing checkpoint retry authorization")
	}
	if a := l.Authorization; a != nil && (l.RetryFor == nil || *a != *l.RetryFor || a.ItemID != s.ItemID || a.Generation != s.Generation || !closedLoopID.MatchString(a.RunID) || !closedLoopSHA.MatchString(a.EvidenceSHA256)) {
		return nil, errors.New("stale checkpoint retry authorization")
	}
	return &s, nil
}

func readCheckpoint(dir string, brief []byte, base string) (*CheckpointState, []byte, error) {
	raw, err := os.ReadFile(filepath.Join(dir, checkpointFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	s, err := decodeCheckpoint(raw, brief, base)
	return s, raw, err
}

func validCheckpointChildren(checkpoint *Case1Checkpoint, o ClosedLoopObservation) bool {
	if checkpoint == nil {
		return len(o.Children) == 0
	}
	seen := map[string]bool{}
	proved := false
	for _, child := range o.Children {
		if seen[child.ID] || !closedLoopID.MatchString(child.ID) || child.Kind != "split" && child.Kind != "spike" || child.Proof != "pass" && child.Proof != "fail" && child.Proof != "missing" || strings.TrimSpace(child.Evidence) == "" {
			return false
		}
		seen[child.ID] = true
		proved = proved || child.Proof == "pass" && (checkpoint.Kind == "forced-split" && child.Kind == "split" || checkpoint.Kind == "spike" && child.Kind == "spike")
	}
	return !o.Converged || checkpoint.Kind == "tricky" || proved
}
