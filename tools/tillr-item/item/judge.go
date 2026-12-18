package item

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// JudgeOptions is caller-owned provenance. Head and Tree must be resolved from the
// candidate in Git, never copied from the output being checked. For non-landing
// candidates, EvaluatedDigest is supplied instead and is mutually exclusive with Head/Tree.
type JudgeOptions struct {
	EvaluatorBinding
	ItemID, Head, Tree, Actor, JudgedActor, Landed string
	EvaluatedDigest                                string `json:"evaluated_digest,omitempty"`
	// ArtifactLocators and WorkPaths are the caller-resolved valid artifact:<node>/<name>
	// (<node>/<name>) and work:<rel_path> (<rel_path>) targets for non-landing candidates.
	ArtifactLocators []string `json:"artifact_locators,omitempty"`
	WorkPaths        []string `json:"work_paths,omitempty"`
	At               time.Time
	// ChangedPaths are the candidate's changed paths, resolved by the caller from
	// Git. A top-level diff finding must name one of them.
	ChangedPaths []string
	// LandingReview marks the post-gate landing review: a pass then also needs an
	// examined record that leaves no changed path unread.
	LandingReview bool
	// AmendmentID is the item's latest request amendment the verifier judged under, or ""
	// when it has none. A verdict under an earlier amendment is refused as amendment-stale.
	AmendmentID string
	// EditRevision is the item's edit_revision the verifier judged under. A verdict under
	// an earlier revision is refused as edit-stale.
	EditRevision int
	// RecordedShimBypasses are the distinct (tool, rule) shim bypasses the candidate's
	// runs recorded, resolved by the caller. A pass then needs shim_bypass_review to
	// acknowledge each as justified.
	RecordedShimBypasses []RecordedShimBypass `json:"recorded_shim_bypasses,omitempty"`
}

// JudgeOutput is the written verdict file defined by docs/reference/tillr-judge-and-lifecycle.md
// Section 2.1. WaitingOn is retained for the caller's blocked-state routing; intake
// records criteria only and never changes an item's disposition.
type JudgeOutput struct {
	EvaluatedHead       string              `json:"evaluated_head,omitempty"`
	EvaluatedTree       string              `json:"evaluated_tree,omitempty"`
	EvaluatedDigest     string              `json:"evaluated_digest,omitempty"`
	Outcome             string              `json:"outcome"`
	Verdicts            []JudgeEntry        `json:"verdicts"`
	EarlierFindingFates EarlierFindingFates `json:"earlier_finding_fates,omitempty"`
	Examined            *VerdictExamined    `json:"examined,omitempty"`
	SiblingGaps         SiblingGaps         `json:"sibling_gaps,omitempty"`
	DeferredGaps        DeferredGaps        `json:"deferred_gaps,omitempty"`
	// Findings are the landing review's diff findings (tillr-diff-review.md Section 5.2).
	Findings []DiffFinding `json:"findings,omitempty"`
	// ShimBypassReview acknowledges each recorded shim bypass (tillr-lane-shims.md OQ-LS5).
	ShimBypassReview []ShimBypassReview `json:"shim_bypass_review,omitempty"`
}

// The closed set of diff finding categories. A category is half of the evidence key,
// so adding one is a change to tillr-diff-review.md.
const (
	DiffAccidental      = "accidental"
	DiffRemovedCheck    = "removed-check"
	DiffSecret          = "secret"
	DiffBug             = "bug"
	DiffMissingTest     = "missing-test"
	DiffMessageMismatch = "message-mismatch"
	DiffUnrelated       = "unrelated"
)

// DiffFinding is one thing the landing review objects to in the diff.
type DiffFinding struct {
	Category string `json:"category"`
	Path     string `json:"path"`
	Line     int    `json:"line"`
	What     string `json:"what"`
	Why      string `json:"why"`
}

func validDiffCategory(category string) bool {
	switch category {
	case DiffAccidental, DiffRemovedCheck, DiffSecret, DiffBug, DiffMissingTest, DiffMessageMismatch, DiffUnrelated:
		return true
	}
	return false
}

type JudgeEntry struct {
	CriterionID   string          `json:"criterion_id"`
	CriterionHash string          `json:"criterion_hash"`
	Verdict       string          `json:"verdict"`
	ClaimClass    string          `json:"claim_class"`
	Reason        string          `json:"reason"`
	Evidence      []string        `json:"evidence"`
	Findings      VerdictFindings `json:"findings,omitempty"`
	WaitingOn     json.RawMessage `json:"waiting_on,omitempty"`
}

// JudgeResult is a checked intake, including the aggregate outcome and envelopes
// ready for RecordVerdict. Validation and recording share the same transaction
// when writing; dry-run calls CheckJudge with a read-only transaction instead.
type JudgeResult struct {
	Outcome string
	Output  JudgeOutput
	Records []record.Envelope
}

// CheckJudge validates without writing. Every stored criterion must occur exactly
// once; provenance is supplied only by the caller. RecordVerdict remains the writer
// of each criterion, and its binding and authority checks are also applied here.
func CheckJudge(ctx context.Context, r *store.Reader, raw []byte, o JudgeOptions) (JudgeResult, error) {
	reject := func(rule, reason string) (JudgeResult, error) {
		return JudgeResult{}, Rejectionf(rule, o.ItemID, "%s", reason)
	}
	hasGit := o.Head != "" || o.Tree != ""
	hasDigest := o.EvaluatedDigest != ""
	if strings.TrimSpace(o.ItemID) == "" || strings.TrimSpace(o.Actor) == "" || strings.TrimSpace(o.JudgedActor) == "" || o.At.IsZero() ||
		(hasGit && hasDigest) || (!hasGit && !hasDigest) ||
		(hasGit && (o.Head == "" || o.Tree == "")) ||
		(hasDigest && !evaluatedDigestPattern.MatchString(o.EvaluatedDigest)) {
		return JudgeResult{}, Usagef("judge needs an item, resolved head and tree (or evaluated_digest), actor, judged actor and clock")
	}
	// Scan keys before decoding typed fields: even null/empty provenance is forbidden,
	// including a field nested in an entry. Duplicate keys cannot overwrite a refusal.
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := judgeJSON(dec, o.ItemID); err != nil {
		return JudgeResult{}, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return reject("judge-output", "expected exactly one JSON object")
	}
	var output JudgeOutput
	dec = json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&output); err != nil {
		return reject("judge-output", "reading verdict file: "+err.Error())
	}
	if hasDigest {
		if output.EvaluatedHead != "" {
			return reject("evaluated-head", "evaluated_head must be empty when evaluated_digest is used")
		}
		if output.EvaluatedTree != "" {
			return reject("evaluated-tree", "evaluated_tree must be empty when evaluated_digest is used")
		}
		if output.EvaluatedDigest != o.EvaluatedDigest {
			return reject("evaluated-digest", "evaluated_digest differs from the candidate digest")
		}
	} else {
		if output.EvaluatedHead != o.Head {
			return reject("evaluated-head", "evaluated_head differs from the candidate head")
		}
		if output.EvaluatedTree != o.Tree {
			return reject("evaluated-tree", "evaluated_tree differs from the candidate tree")
		}
		if output.EvaluatedDigest != "" {
			return reject("evaluated-digest", "evaluated_digest must be empty for a Git candidate")
		}
	}
	if output.Outcome != "pass" && output.Outcome != "fail" {
		return reject("judge-outcome", "outcome must be pass or fail")
	}
	changed := make(map[string]bool, len(o.ChangedPaths))
	for _, p := range o.ChangedPaths {
		changed[p] = true
	}
	for i, f := range output.Findings {
		switch {
		case !validDiffCategory(f.Category):
			return reject("finding-category", fmt.Sprintf("finding %d: category %q is not one of the closed set", i+1, f.Category))
		case strings.TrimSpace(f.Path) == "" || strings.TrimSpace(f.What) == "" || strings.TrimSpace(f.Why) == "":
			return reject("finding-field", fmt.Sprintf("finding %d: path, what and why must be non-empty", i+1))
		case f.Line <= 0:
			return reject("finding-field", fmt.Sprintf("finding %d: line must be a positive number", i+1))
		case !changed[f.Path]:
			return reject("finding-path", fmt.Sprintf("finding %d: path %q is not a changed path of the candidate", i+1, f.Path))
		}
	}
	if output.Outcome == "pass" {
		if len(output.Findings) > 0 {
			return reject("outcome-pass", "pass requires no diff finding")
		}
		if output.Examined != nil && (!output.Examined.Whole || len(output.Examined.UnexaminedPaths) > 0) {
			return reject("outcome-pass", "pass requires every changed path examined")
		}
		if o.LandingReview && output.Examined == nil {
			return reject("outcome-pass", "a landing review pass needs examined to state that every changed path was read")
		}
		if rule, reason := checkShimBypassReview(o.RecordedShimBypasses, output.ShimBypassReview); rule != "" {
			return reject(rule, reason)
		}
	}
	exists, err := itemExists(ctx, r, o.ItemID)
	if err != nil {
		return JudgeResult{}, err
	}
	if !exists {
		return reject("not-found", "no such item in the store")
	}
	criteria, err := readCriteria(r, o.ItemID)
	if err != nil {
		return JudgeResult{}, err
	}
	held := map[string]criterion{}
	for _, c := range criteria {
		held[c.CriterionID] = c
	}
	checkArtifacts := hasDigest || o.ArtifactLocators != nil
	allowedArtifacts := make(map[string]bool, len(o.ArtifactLocators))
	for _, a := range o.ArtifactLocators {
		allowedArtifacts[a] = true
	}
	checkWork := hasDigest || o.WorkPaths != nil
	allowedWork := make(map[string]bool, len(o.WorkPaths))
	for _, w := range o.WorkPaths {
		allowedWork[strings.TrimPrefix(w, "./")] = true
	}
	result := JudgeResult{Outcome: "pass", Output: output}
	seen := map[string]bool{}
	for _, entry := range output.Verdicts {
		c, ok := held[entry.CriterionID]
		if !ok {
			return reject("criterion-unknown", "unknown criterion "+entry.CriterionID)
		}
		if seen[entry.CriterionID] {
			return reject("criterion-duplicate", "duplicate criterion "+entry.CriterionID)
		}
		seen[entry.CriterionID] = true
		if entry.CriterionHash != CriterionHash(c.Text) {
			return reject("criterion-hash", "criterion hash differs for "+entry.CriterionID)
		}
		if entry.ClaimClass != c.ClaimClass {
			return reject("claim-class-mismatch", "claim class differs for "+entry.CriterionID)
		}
		if !verdictValues[entry.Verdict] {
			return reject("verdict-value", "unknown verdict for "+entry.CriterionID)
		}
		if strings.TrimSpace(entry.Reason) == "" {
			return reject("verdict-reason", "empty reason for "+entry.CriterionID)
		}
		if len(entry.Evidence) == 0 {
			return reject("verdict-evidence", "no evidence for "+entry.CriterionID)
		}
		for _, pointer := range entry.Evidence {
			if strings.TrimSpace(pointer) == "" || len(strings.Fields(pointer)) != 1 {
				return reject("verdict-evidence", "evidence must contain non-empty locators, not prose, for "+entry.CriterionID)
			}
			if checkArtifacts && strings.HasPrefix(pointer, "artifact:") {
				ref := strings.TrimPrefix(pointer, "artifact:")
				if !allowedArtifacts[ref] {
					return reject("verdict-evidence", fmt.Sprintf("dangling artifact locator %q for %s", pointer, entry.CriterionID))
				}
			}
			if checkWork && strings.HasPrefix(pointer, "work:") {
				ref := strings.TrimPrefix(strings.TrimPrefix(pointer, "work:"), "./")
				if !allowedWork[ref] {
					return reject("verdict-evidence", fmt.Sprintf("dangling work locator %q for %s", pointer, entry.CriterionID))
				}
			}
		}
		if output.Outcome == "pass" && entry.Verdict != VerdictDone {
			return reject("outcome-pass", "pass requires every criterion to be done")
		}
		// A supplied empty findings array means "zero defects", which only a passing verdict may
		// say; an omitted array is the historical shape and stays accepted.
		if entry.Verdict != VerdictDone && entry.Findings != nil && len(entry.Findings) == 0 {
			return reject("judge-output", "supplied findings must be a non-empty array for "+entry.CriterionID)
		}
		switch entry.Verdict {
		case VerdictDefective:
			result.Outcome = VerdictDefective
		case VerdictBlocked:
			if result.Outcome != VerdictDefective {
				result.Outcome = VerdictBlocked
			}
		case VerdictNotDone:
			if result.Outcome == "pass" {
				result.Outcome = VerdictNotDone
			}
		}
		v := verdictPayload{ItemID: o.ItemID, CriterionID: entry.CriterionID, CriterionHash: entry.CriterionHash, Verdict: entry.Verdict, ClaimClass: entry.ClaimClass, Reason: entry.Reason, Evidence: append([]string(nil), entry.Evidence...), Findings: entry.Findings, EarlierFindingFates: output.EarlierFindingFates, Examined: output.Examined, EvaluatedHead: o.Head, ActorKind: ActorAgent, Actor: o.Actor, JudgedActor: o.JudgedActor, EvaluatedTree: o.Tree, EvaluatedDigest: o.EvaluatedDigest, EvaluatorBinding: o.EvaluatorBinding, AmendmentID: o.AmendmentID, EditRevision: o.EditRevision}
		if entry.Verdict == VerdictDone && o.Landed != "" {
			v.Landed = []string{o.Landed}
			v.Evidence = append(v.Evidence, "commit:"+o.Landed)
		}
		env, err := envelopeOf(VerdictRecordKind, "verdict-"+o.ItemID+"-"+entry.CriterionID, o.At, v)
		if err != nil {
			return JudgeResult{}, err
		}
		if _, err := decodeVerdict(env); err != nil {
			return JudgeResult{}, err
		}
		if v.ClaimClass == ClaimOwnerOnly {
			return reject("claim-class-actor", "an agent cannot judge owner-only criteria")
		}
		if err := checkIndependence(v); err != nil {
			return JudgeResult{}, err
		}
		if err := checkEvaluator(ctx, r, v); err != nil {
			return JudgeResult{}, err
		}
		if err := checkAmendmentBinding(r, v); err != nil {
			return JudgeResult{}, err
		}
		if err := checkEditRevisionBinding(r, v); err != nil {
			return JudgeResult{}, err
		}
		result.Records = append(result.Records, env)
	}
	for _, c := range criteria {
		if !seen[c.CriterionID] {
			return reject("criterion-missing", "missing criterion "+c.CriterionID)
		}
	}
	if len(output.Findings) > 0 && result.Outcome == "pass" {
		result.Outcome = VerdictNotDone
	}
	if output.Outcome == "fail" && result.Outcome == "pass" {
		return reject("judge-outcome", "fail requires a non-done verdict")
	}
	if len(output.SiblingGaps) > 0 {
		info, err := SplitPartContext(r, o.ItemID)
		if err != nil {
			return JudgeResult{}, err
		}
		if info == nil {
			return reject("sibling-gaps-not-part", "sibling_gaps is only allowed on a split part")
		}
		for _, g := range output.SiblingGaps {
			if g.Sibling == info.Part.Label {
				return reject("sibling-gap-self", "sibling_gaps cannot target this part itself ("+g.Sibling+")")
			}
			if _, ok := info.Siblings[g.Sibling]; !ok {
				return reject("sibling-gap-unknown", "unknown sibling "+g.Sibling+" in sibling_gaps")
			}
		}
	}
	if len(output.DeferredGaps) > 0 {
		if err := validateDeferredGaps(r, o.ItemID, output.DeferredGaps); err != nil {
			return JudgeResult{}, err
		}
	}
	return result, nil
}

// RecordJudge checks and records the entire file in the caller's transaction. The
// caller must roll back on error, just as with RecordVerdict; no partial file counts.
func RecordJudge(ctx context.Context, tx *store.Tx, raw []byte, o JudgeOptions) (JudgeResult, error) {
	result, err := CheckJudge(ctx, tx.Reader(), raw, o)
	if err != nil {
		return JudgeResult{}, err
	}
	for i, env := range result.Records {
		stored, err := RecordVerdict(ctx, tx, env)
		if err != nil {
			return JudgeResult{}, err
		}
		result.Records[i] = stored
	}
	if len(result.Output.SiblingGaps) > 0 {
		if err := RecordSplitGaps(ctx, tx, o.ItemID, result.Output.SiblingGaps, o.Head, o.Actor, o.At); err != nil {
			return JudgeResult{}, err
		}
	}
	if len(result.Output.DeferredGaps) > 0 {
		if err := RecordAmendmentGaps(ctx, tx, o.ItemID, result.Output.DeferredGaps, o.Head, o.Actor, o.At); err != nil {
			return JudgeResult{}, err
		}
	}
	return result, nil
}

func judgeJSON(dec *json.Decoder, id string) error {
	token, err := dec.Token()
	if err != nil {
		return Rejectionf("judge-output", id, "reading JSON: %v", err)
	}
	delim, ok := token.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		seen := map[string]bool{}
		for dec.More() {
			key, err := dec.Token()
			if err != nil {
				return Rejectionf("judge-output", id, "reading JSON key: %v", err)
			}
			name, ok := key.(string)
			if !ok {
				return Rejectionf("judge-output", id, "expected a JSON key")
			}
			if name == "actor" || name == "judged_actor" {
				return Rejectionf("actor-in-output", id, "%s is caller-owned and must not appear in judge output", name)
			}
			if seen[name] {
				return Rejectionf("judge-output", id, "duplicate JSON key %q", name)
			}
			seen[name] = true
			if err := judgeJSON(dec, id); err != nil {
				return err
			}
		}
	case '[':
		for dec.More() {
			if err := judgeJSON(dec, id); err != nil {
				return err
			}
		}
	default:
		return Rejectionf("judge-output", id, "unexpected JSON delimiter")
	}
	if _, err := dec.Token(); err != nil {
		return Rejectionf("judge-output", id, "reading JSON end: %v", err)
	}
	return nil
}
