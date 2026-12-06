package graphstore

import (
	"encoding/json"
	"fmt"
	"strings"
)

// Declared trunk-fact kinds stored in gs_facts (D-GP21).
const (
	FactTrunkGreen         = "trunk-green"
	FactTrunkRed           = "trunk-red"
	FactTrunkCheckDisabled = "trunk-check-disabled"
	FactOwnerRelease       = "owner-release"
)

// Trunk-red status, attribution, and remedy values (D-GP21).
const (
	TrunkRedStatusRed     = "red"
	TrunkRedStatusCleared = "cleared"

	AttributionPending    = "pending"
	AttributionAttributed = "attributed"
	AttributionWrongJudge = "wrong-judge"

	RemedyNone     = "none"
	RemedyRevert   = "revert"
	RemedyMechanic = "mechanic"
)

// TrunkGreenFact records the proven green pointer (subject = trunk ref, e.g. "main").
type TrunkGreenFact struct {
	CommitSHA   string `json:"commit_sha"`
	ProofNodeID NodeID `json:"proof_node_id"`
	ProvedSeq   int64  `json:"proved_seq"`
}

// TrunkRedFact records a red check on the trunk (subject = check_id).
type TrunkRedFact struct {
	CheckID             string   `json:"check_id"`
	Status              string   `json:"status"` // "red" | "cleared"
	RedCommitSHA        string   `json:"red_commit_sha"`
	ProofNodeID         NodeID   `json:"proof_node_id"`
	OutputHash          string   `json:"output_hash,omitempty"`
	OutputExcerpt       string   `json:"output_excerpt,omitempty"`
	Reads               []string `json:"reads,omitempty"`
	Attribution         string   `json:"attribution"` // "pending" | "attributed" | "wrong-judge"
	AttributedLandingID string   `json:"attributed_landing_id,omitempty"`
	AttributedItemID    string   `json:"attributed_item_id,omitempty"`
	AttributedCommitSHA string   `json:"attributed_commit_sha,omitempty"`
	RemedyKind          string   `json:"remedy_kind"` // "none" | "revert" | "mechanic"
	RemedyNodeID        NodeID   `json:"remedy_node_id,omitempty"`
	RemedyItemID        string   `json:"remedy_item_id,omitempty"`
	OpenedSeq           int64    `json:"opened_seq"`
	ClearedSeq          int64    `json:"cleared_seq,omitempty"`
}

// TrunkCheckDisabledFact records a check disabled after contradicted flaky bisection (subject = check_id).
type TrunkCheckDisabledFact struct {
	CheckID               string `json:"check_id"`
	Disabled              bool   `json:"disabled"`
	ContradictedCommitSHA string `json:"contradicted_commit_sha"`
	RedProofNodeID        NodeID `json:"red_proof_node_id"`
	GreenProofNodeID      NodeID `json:"green_proof_node_id"`
	DefectItemID          string `json:"defect_item_id,omitempty"`
	Reason                string `json:"reason"` // "contradicted-flaky"
}

// OwnerReleaseFact records an owner's named release of one candidate past a red check (subject = "<item-id>:<check-id>").
type OwnerReleaseFact struct {
	ItemID    string `json:"item_id"`
	CheckID   string `json:"check_id"`
	Reason    string `json:"reason"`
	CommitSHA string `json:"commit_sha"`
}

// NewTrunkGreenFactRequest builds a RecordFactRequest for FactTrunkGreen.
func NewTrunkGreenFactRequest(requestID, trunkRef string, f TrunkGreenFact) (RecordFactRequest, error) {
	if strings.TrimSpace(trunkRef) == "" {
		return RecordFactRequest{}, fmt.Errorf("trunk-green fact requires trunkRef subject")
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return RecordFactRequest{}, err
	}
	return RecordFactRequest{RequestID: requestID, Kind: FactTrunkGreen, Subject: trunkRef, Value: string(raw)}, nil
}

// NewTrunkRedFactRequest builds a RecordFactRequest for FactTrunkRed.
func NewTrunkRedFactRequest(requestID string, f TrunkRedFact) (RecordFactRequest, error) {
	if strings.TrimSpace(f.CheckID) == "" {
		return RecordFactRequest{}, fmt.Errorf("trunk-red fact requires check_id")
	}
	if f.Status == "" {
		f.Status = TrunkRedStatusRed
	}
	if f.Attribution == "" {
		f.Attribution = AttributionPending
	}
	if f.RemedyKind == "" {
		f.RemedyKind = RemedyNone
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return RecordFactRequest{}, err
	}
	return RecordFactRequest{RequestID: requestID, Kind: FactTrunkRed, Subject: f.CheckID, Value: string(raw)}, nil
}

// NewTrunkCheckDisabledFactRequest builds a RecordFactRequest for FactTrunkCheckDisabled.
func NewTrunkCheckDisabledFactRequest(requestID string, f TrunkCheckDisabledFact) (RecordFactRequest, error) {
	if strings.TrimSpace(f.CheckID) == "" {
		return RecordFactRequest{}, fmt.Errorf("trunk-check-disabled fact requires check_id")
	}
	if f.Reason == "" {
		f.Reason = "contradicted-flaky"
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return RecordFactRequest{}, err
	}
	return RecordFactRequest{RequestID: requestID, Kind: FactTrunkCheckDisabled, Subject: f.CheckID, Value: string(raw)}, nil
}

// NewOwnerReleaseFactRequest builds a RecordFactRequest for FactOwnerRelease.
func NewOwnerReleaseFactRequest(requestID string, f OwnerReleaseFact) (RecordFactRequest, error) {
	if strings.TrimSpace(f.ItemID) == "" || strings.TrimSpace(f.CheckID) == "" {
		return RecordFactRequest{}, fmt.Errorf("owner-release fact requires item_id and check_id")
	}
	raw, err := json.Marshal(f)
	if err != nil {
		return RecordFactRequest{}, err
	}
	return RecordFactRequest{RequestID: requestID, Kind: FactOwnerRelease, Subject: f.ItemID + ":" + f.CheckID, Value: string(raw)}, nil
}

// ValidateTrunkFact checks that known trunk-fact kinds carry valid JSON and required fields.
func ValidateTrunkFact(kind, subject, value string) *Refusal {
	switch kind {
	case FactTrunkGreen:
		if strings.TrimSpace(subject) == "" {
			return refuse(ReasonMalformed, "trunk-green fact requires subject")
		}
		var f TrunkGreenFact
		if err := json.Unmarshal([]byte(value), &f); err != nil {
			return refuse(ReasonMalformed, "invalid trunk-green fact json: %v", err)
		}
		if strings.TrimSpace(f.CommitSHA) == "" || f.ProofNodeID == "" {
			return refuse(ReasonMalformed, "trunk-green fact requires commit_sha and proof_node_id")
		}
	case FactTrunkRed:
		var f TrunkRedFact
		if err := json.Unmarshal([]byte(value), &f); err != nil {
			return refuse(ReasonMalformed, "invalid trunk-red fact json: %v", err)
		}
		if strings.TrimSpace(f.CheckID) == "" || strings.TrimSpace(f.RedCommitSHA) == "" {
			return refuse(ReasonMalformed, "trunk-red fact requires check_id and red_commit_sha")
		}
		switch f.Status {
		case TrunkRedStatusRed, TrunkRedStatusCleared:
		default:
			return refuse(ReasonMalformed, "trunk-red fact has invalid status %q", f.Status)
		}
		switch f.Attribution {
		case AttributionPending, AttributionAttributed, AttributionWrongJudge:
		default:
			return refuse(ReasonMalformed, "trunk-red fact has invalid attribution %q", f.Attribution)
		}
		switch f.RemedyKind {
		case RemedyNone, RemedyRevert, RemedyMechanic:
		default:
			return refuse(ReasonMalformed, "trunk-red fact has invalid remedy_kind %q", f.RemedyKind)
		}
	case FactTrunkCheckDisabled:
		var f TrunkCheckDisabledFact
		if err := json.Unmarshal([]byte(value), &f); err != nil {
			return refuse(ReasonMalformed, "invalid trunk-check-disabled fact json: %v", err)
		}
		if strings.TrimSpace(f.CheckID) == "" || strings.TrimSpace(f.ContradictedCommitSHA) == "" {
			return refuse(ReasonMalformed, "trunk-check-disabled fact requires check_id and contradicted_commit_sha")
		}
	case FactOwnerRelease:
		var f OwnerReleaseFact
		if err := json.Unmarshal([]byte(value), &f); err != nil {
			return refuse(ReasonMalformed, "invalid owner-release fact json: %v", err)
		}
		if strings.TrimSpace(f.ItemID) == "" || strings.TrimSpace(f.CheckID) == "" || strings.TrimSpace(f.Reason) == "" {
			return refuse(ReasonMalformed, "owner-release fact requires item_id, check_id, and reason")
		}
	}
	return nil
}

// ParseTrunkGreenFact decodes f when f.Kind == FactTrunkGreen.
func ParseTrunkGreenFact(f Fact) (TrunkGreenFact, bool, error) {
	if f.Kind != FactTrunkGreen {
		return TrunkGreenFact{}, false, nil
	}
	var out TrunkGreenFact
	if err := json.Unmarshal([]byte(f.Value), &out); err != nil {
		return out, true, err
	}
	return out, true, nil
}

// ParseTrunkRedFact decodes f when f.Kind == FactTrunkRed.
func ParseTrunkRedFact(f Fact) (TrunkRedFact, bool, error) {
	if f.Kind != FactTrunkRed {
		return TrunkRedFact{}, false, nil
	}
	var out TrunkRedFact
	if err := json.Unmarshal([]byte(f.Value), &out); err != nil {
		return out, true, err
	}
	return out, true, nil
}

// ParseTrunkCheckDisabledFact decodes f when f.Kind == FactTrunkCheckDisabled.
func ParseTrunkCheckDisabledFact(f Fact) (TrunkCheckDisabledFact, bool, error) {
	if f.Kind != FactTrunkCheckDisabled {
		return TrunkCheckDisabledFact{}, false, nil
	}
	var out TrunkCheckDisabledFact
	if err := json.Unmarshal([]byte(f.Value), &out); err != nil {
		return out, true, err
	}
	return out, true, nil
}

// ParseOwnerReleaseFact decodes f when f.Kind == FactOwnerRelease.
func ParseOwnerReleaseFact(f Fact) (OwnerReleaseFact, bool, error) {
	if f.Kind != FactOwnerRelease {
		return OwnerReleaseFact{}, false, nil
	}
	var out OwnerReleaseFact
	if err := json.Unmarshal([]byte(f.Value), &out); err != nil {
		return out, true, err
	}
	return out, true, nil
}

// TrunkGreenFacts extracts all FactTrunkGreen records keyed by subject (trunk ref).
func TrunkGreenFacts(facts []Fact) (map[string]TrunkGreenFact, error) {
	out := map[string]TrunkGreenFact{}
	for _, f := range facts {
		v, ok, err := ParseTrunkGreenFact(f)
		if !ok {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[f.Subject] = v
	}
	return out, nil
}

// TrunkRedFacts extracts all FactTrunkRed records.
func TrunkRedFacts(facts []Fact) ([]TrunkRedFact, error) {
	var out []TrunkRedFact
	for _, f := range facts {
		v, ok, err := ParseTrunkRedFact(f)
		if !ok {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// TrunkCheckDisabledFacts extracts all FactTrunkCheckDisabled records keyed by check_id.
func TrunkCheckDisabledFacts(facts []Fact) (map[string]TrunkCheckDisabledFact, error) {
	out := map[string]TrunkCheckDisabledFact{}
	for _, f := range facts {
		v, ok, err := ParseTrunkCheckDisabledFact(f)
		if !ok {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[v.CheckID] = v
	}
	return out, nil
}

// OwnerReleaseFacts extracts all FactOwnerRelease records.
func OwnerReleaseFacts(facts []Fact) ([]OwnerReleaseFact, error) {
	var out []OwnerReleaseFact
	for _, f := range facts {
		v, ok, err := ParseOwnerReleaseFact(f)
		if !ok {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}
