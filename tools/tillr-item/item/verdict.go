package item

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// The actor kinds a verdict may be recorded under, in docs/reference/board-utilities.md's closed
// vocabulary: the item record's own. agent-runtime.md §12 spells the middle one "gate"
// because it is describing a gate's command verdict; the record owner's spelling is the
// one written here, and a mechanical verdict is exactly that gate verdict — its evidence
// carries it, so it needs neither a judge nor a grant.
const (
	// ActorMechanical is the composed pipeline retiring what it landed: the landed
	// attempt and the gate verdict that admitted it, with no agent judging anything.
	ActorMechanical = "mechanical"
	// ActorAgent is a delegated sign-off: an actor other than the one whose work is
	// judged, judging at the selected workflow evaluator.
	ActorAgent = "agent"
	// ActorHuman is a person issuing the verdict explicitly.
	ActorHuman = "human"
)

// The four verdicts an item's criterion can be judged under. Only a verdict retires an
// item, which is why this is the vocabulary a criterion's state is written in.
const (
	VerdictDone      = "done"
	VerdictNotDone   = "not-done"
	VerdictBlocked   = "blocked"
	VerdictDefective = "defective"
)

var (
	actorKinds    = map[string]bool{ActorMechanical: true, ActorAgent: true, ActorHuman: true}
	verdictValues = map[string]bool{VerdictDone: true, VerdictNotDone: true, VerdictBlocked: true, VerdictDefective: true}
)

// VerdictFinding records a verifier's classification and the place it applies.
// The verdict's reason and evidence explain and support the classification.
type VerdictFinding struct {
	Kind  string   `json:"kind"`
	Case  string   `json:"case"`
	Paths []string `json:"paths"`
}

// VerdictFindings is optional on a verdict. Older verdicts and mechanical checks
// need no classification, but supplied findings must describe a kind and place.
type VerdictFindings []VerdictFinding

func (f *VerdictFindings) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return fmt.Errorf("supplied findings must be an array, not null")
	}
	var entries []VerdictFinding
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&entries); err != nil {
		return fmt.Errorf("reading findings: %w", err)
	}
	// An empty array is well-formed here: whether it may stand depends on the verdict,
	// which decodeVerdict and the judge check (a passing verdict may carry none; a refusal
	// must carry some when it supplies the array).
	if entries == nil {
		entries = []VerdictFinding{}
	}
	for i, entry := range entries {
		switch entry.Kind {
		case "gap", "regression", "unasked-change":
		default:
			return fmt.Errorf("finding %d: unknown kind %q", i+1, entry.Kind)
		}
		if strings.TrimSpace(entry.Case) == "" {
			return fmt.Errorf("finding %d: case must not be blank", i+1)
		}
		if len(entry.Paths) == 0 {
			return fmt.Errorf("finding %d: at least one path is required", i+1)
		}
		for j, locator := range entry.Paths {
			norm, ok := normalizeFindingLocator(locator)
			if !ok {
				return fmt.Errorf("finding %d: %q is not a file:<repo-relative-path>[:line] locator", i+1, locator)
			}
			entries[i].Paths[j] = norm
		}
	}
	*f = entries
	return nil
}

// normalizeFindingLocator accepts either the canonical file:<repo-relative-path>[:line]
// form or a bare <repo-relative-path>[:line] and returns the canonical file: form.
// Accepting bare repo-relative paths avoids discarding a complete verdict over a missing
// prefix while still rejecting prose, whitespace, absolute paths, parent traversals,
// non-file schemes, and non-positive line numbers.
func normalizeFindingLocator(locator string) (string, bool) {
	ref, _ := strings.CutPrefix(locator, "file:")
	if strings.ContainsAny(ref, "\x00\\") || strings.Join(strings.Fields(ref), "") != ref {
		return "", false
	}
	name, line, hasLine := strings.Cut(ref, ":")
	name = strings.TrimPrefix(name, "./")
	if name == "" || name == "." || name == ".." || strings.HasPrefix(name, "../") || path.IsAbs(name) || path.Clean(name) != name {
		return "", false
	}
	if !hasLine {
		return "file:" + name, true
	}
	n, err := strconv.ParseUint(line, 10, 64)
	if err != nil || n == 0 {
		return "", false
	}
	return "file:" + name + ":" + line, true
}

// EarlierFindingFate records whether a finding returned by the previous verdict
// on this item was fixed or remains not-fixed.
type EarlierFindingFate struct {
	CriterionID string   `json:"criterion_id,omitempty"`
	Finding     string   `json:"finding"`
	Paths       []string `json:"paths,omitempty"`
	Fate        string   `json:"fate"`
}

// EarlierFindingFates is optional on a verdict. When supplied, it may be empty
// when no earlier findings exist, and each entry must state a valid fate and
// valid file locators.
type EarlierFindingFates []EarlierFindingFate

func (f *EarlierFindingFates) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return fmt.Errorf("reading earlier_finding_fates: must be an array, not null")
	}
	var entries []EarlierFindingFate
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&entries); err != nil {
		return fmt.Errorf("reading earlier_finding_fates: %w", err)
	}
	for i, entry := range entries {
		switch entry.Fate {
		case "fixed", "not-fixed":
		default:
			return fmt.Errorf("earlier_finding_fates[%d]: unknown fate %q", i, entry.Fate)
		}
		if strings.TrimSpace(entry.Finding) == "" {
			return fmt.Errorf("earlier_finding_fates[%d]: finding must not be blank", i)
		}
		for j, locator := range entry.Paths {
			norm, ok := normalizeFindingLocator(locator)
			if !ok {
				return fmt.Errorf("earlier_finding_fates[%d]: %q is not a file:<repo-relative-path>[:line] locator", i, locator)
			}
			entries[i].Paths[j] = norm
		}
	}
	*f = entries
	return nil
}

// VerdictExamined records whether the verifier examined the whole candidate or
// left specific candidate paths unexamined.
type VerdictExamined struct {
	Whole           bool     `json:"whole"`
	UnexaminedPaths []string `json:"unexamined_paths,omitempty"`
}

func (e *VerdictExamined) UnmarshalJSON(raw []byte) error {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return fmt.Errorf("reading examined: must be an object, not null")
	}
	type verdictExaminedAlias VerdictExamined
	var decoded verdictExaminedAlias
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&decoded); err != nil {
		return fmt.Errorf("reading examined: %w", err)
	}
	if decoded.Whole && len(decoded.UnexaminedPaths) > 0 {
		return fmt.Errorf("examined: whole=true must not include unexamined_paths")
	}
	if !decoded.Whole && len(decoded.UnexaminedPaths) == 0 {
		return fmt.Errorf("examined: whole=false requires at least one path in unexamined_paths")
	}
	for i, locator := range decoded.UnexaminedPaths {
		norm, ok := normalizeFindingLocator(locator)
		if !ok {
			return fmt.Errorf("examined: %q is not a file:<repo-relative-path>[:line] locator", locator)
		}
		decoded.UnexaminedPaths[i] = norm
	}
	*e = VerdictExamined(decoded)
	return nil
}

// VerdictPayload is the exported alias of item.verdict's payload shape.
type VerdictPayload = verdictPayload

// verdictPayload is the item.verdict payload: docs/reference/board-utilities.md's field list —
// item, criterion hash, verdict, reason, the landed refs and evidence pointers it read,
// the evaluated head and its actor kind — plus the two identities the independence rule
// needs, the persisted evaluator binding, and the clock the store sets.
type verdictPayload struct {
	EvaluatorBinding
	EvaluatedTree       string              `json:"evaluated_tree,omitempty"`
	ItemID              string              `json:"item_id"`
	CriterionID         string              `json:"criterion_id"`
	CriterionHash       string              `json:"criterion_hash"`
	Verdict             string              `json:"verdict"`
	ClaimClass          string              `json:"claim_class"`
	Reason              string              `json:"reason"`
	Landed              []string            `json:"landed,omitempty"`
	Evidence            []string            `json:"evidence"`
	Findings            VerdictFindings     `json:"findings,omitempty"`
	EarlierFindingFates EarlierFindingFates `json:"earlier_finding_fates,omitempty"`
	Examined            *VerdictExamined    `json:"examined,omitempty"`
	EvaluatedHead       string              `json:"evaluated_head,omitempty"`
	EvaluatedDigest     string              `json:"evaluated_digest,omitempty"`
	ActorKind           string              `json:"actor_kind"`
	Actor               string              `json:"actor,omitempty"`
	JudgedActor         string              `json:"judged_actor,omitempty"`
	// GrantID is retained solely to decode historical payloads, never for intake authority.
	GrantID    string `json:"grant_id,omitempty"`
	RecordedAt string `json:"recorded_at,omitempty"`
	// AmendmentID is the item's latest request amendment when the verdict was judged; a
	// verdict judged under an earlier one is refused as amendment-stale.
	AmendmentID string `json:"amendment_id,omitempty"`
	// EditRevision is the item's edit_revision when the verdict was judged; a verdict
	// judged under an earlier revision is refused as edit-stale.
	EditRevision int `json:"edit_revision,omitempty"`
}

// CriterionHash is the binding a verdict names: the SHA-256 of the criterion text the
// store froze, in lowercase hex. The store owns the spelling because the store owns the
// freeze — a verdict naming any other value is a verdict about a criterion this store
// does not hold.
func CriterionHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// RecordVerdict is the one writer of a criterion's state. It binds the verdict to the
// criterion text the store froze, refuses a verdict no evidence or no independent actor
// stands behind, checks an agent verdict against the persisted workflow evaluator, and only then moves the criterion's state and appends the event that records
// why — all in the caller's transaction, so a refused verdict moves nothing.
func RecordVerdict(ctx context.Context, tx *store.Tx, env record.Envelope) (record.Envelope, error) {
	payload, err := decodeVerdict(env)
	if err != nil {
		return record.Envelope{}, err
	}
	text, class, err := frozenCriterion(ctx, tx.Reader(), payload.ItemID, payload.CriterionID)
	if err != nil {
		return record.Envelope{}, err
	}
	if payload.ClaimClass != class {
		return record.Envelope{}, Rejectionf("claim-class-mismatch", payload.ItemID,
			"criterion %q is stored as %q, but this verdict claims %q", payload.CriterionID, class, payload.ClaimClass)
	}
	mechanicalAllowed := class == ClaimVerification ||
		class == ClaimLiveRun && (payload.Verdict == VerdictDone || payload.Verdict == VerdictNotDone)
	if payload.ActorKind == ActorMechanical && !mechanicalAllowed || payload.ActorKind == ActorAgent && class == ClaimOwnerOnly {
		return record.Envelope{}, Rejectionf("claim-class-actor", payload.ItemID,
			"actor kind %q cannot judge criterion %q with stored class %q", payload.ActorKind, payload.CriterionID, class)
	}
	if hash := CriterionHash(text); payload.CriterionHash != hash {
		return record.Envelope{}, Rejectionf("criterion-hash", payload.ItemID,
			"criterion %q of item %q is frozen as %q, which hashes to %s: this verdict names %s",
			payload.CriterionID, payload.ItemID, text, hash, payload.CriterionHash)
	}
	if len(payload.Evidence) == 0 {
		return record.Envelope{}, Rejectionf("verdict-evidence", payload.ItemID,
			"a verdict records the evidence it read as pointers to records: this %s verdict names none",
			payload.ActorKind)
	}
	if err := checkIndependence(payload); err != nil {
		return record.Envelope{}, err
	}
	if class == ClaimLiveRun {
		if err := checkLiveRunProvenance(tx.Reader(), payload); err != nil {
			return record.Envelope{}, err
		}
	}
	if err := checkEvaluator(ctx, tx.Reader(), payload); err != nil {
		return record.Envelope{}, err
	}
	if err := checkAmendmentBinding(tx.Reader(), payload); err != nil {
		return record.Envelope{}, err
	}
	if err := checkEditRevisionBinding(tx.Reader(), payload); err != nil {
		return record.Envelope{}, err
	}
	if _, err := tx.Exec(
		`UPDATE item_criteria SET state = ? WHERE item_id = ? AND criterion_id = ?`,
		payload.Verdict, payload.ItemID, payload.CriterionID,
	); err != nil {
		return record.Envelope{}, Internalf("recording the verdict on criterion %q: %v", payload.CriterionID, err)
	}
	payload.RecordedAt = env.CreatedAt.UTC().Format(time.RFC3339)
	if err := appendVerdictEvent(ctx, tx, payload, env.CreatedAt); err != nil {
		return record.Envelope{}, err
	}
	id := env.ID
	if id == "" {
		id = "verdict-" + payload.ItemID + "-" + payload.CriterionID
	}
	return envelopeOf(VerdictRecordKind, id, env.CreatedAt, payload)
}

// decodeVerdict reads and validates a new item.verdict payload. Unknown values and
// missing fields are malformed input (exit 2); retired AutoQA values are negative
// decisions (exit 1) with replacements. Existing events are never decoded here.
// The binding, evidence, independence and evaluator checks need the store to answer them.
func decodeVerdict(env record.Envelope) (verdictPayload, error) {
	var payload verdictPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return verdictPayload{}, Usagef("reading the verdict payload: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(env.Payload, &fields); err != nil {
		return verdictPayload{}, Usagef("reading verdict fields: %v", err)
	}
	if _, cited := fields["grant_id"]; cited {
		return verdictPayload{}, Rejectionf("grant-retired", payload.ItemID, "new verdicts cannot cite grant_id; use the selected workflow evaluator")
	}
	if payload.ItemID == "" {
		return verdictPayload{}, Usagef("an item.verdict needs an item_id")
	}
	if payload.CriterionID == "" {
		return verdictPayload{}, Usagef("a verdict on item %q needs a criterion_id", payload.ItemID)
	}
	if !verdictValues[payload.Verdict] {
		return verdictPayload{}, Usagef("%q is not a verdict: want one of done, not-done, blocked, defective", payload.Verdict)
	}
	if payload.Findings != nil && len(payload.Findings) == 0 && payload.Verdict != VerdictDone {
		return verdictPayload{}, Usagef("supplied findings must be a non-empty array for a %s verdict on criterion %q", payload.Verdict, payload.CriterionID)
	}
	if payload.ActorKind == "autoqa" {
		return verdictPayload{}, Rejectionf("actor-retired", payload.ItemID,
			"actor kind %q is retired: write %q for a runner or %q at a selected workflow evaluator for a reviewer, with the AutoQA identity in actor",
			payload.ActorKind, ActorMechanical, ActorAgent)
	}
	if err := validateClaimClass(payload.ClaimClass, payload.ItemID); err != nil {
		return verdictPayload{}, err
	}
	if !actorKinds[payload.ActorKind] {
		return verdictPayload{}, Usagef("%q is not an actor kind: want one of %s, %s, %s",
			payload.ActorKind, ActorMechanical, ActorAgent, ActorHuman)
	}
	if payload.ActorKind == ActorAgent {
		if payload.Actor == "" {
			return verdictPayload{}, Usagef("an agent-issued verdict needs an actor: a verdict with no author is not auditable")
		}
		if payload.JudgedActor == "" {
			return verdictPayload{}, Usagef("an agent-issued verdict needs a judged_actor: it records whose work the criterion judges")
		}
	}
	return payload, nil
}

// LookupCriterion returns the frozen criterion text and stored claim class for one
// item criterion, returning the standard not-found or criterion-missing rejection when
// absent.
func LookupCriterion(ctx context.Context, r *store.Reader, itemID, criterionID string) (string, string, error) {
	return frozenCriterion(ctx, r, itemID, criterionID)
}

// frozenCriterion answers the criterion text the store froze, refusing an item or a
// criterion the store does not hold: a verdict is about a criterion that exists, and a
// store that invented one to answer against would bind nothing.
func frozenCriterion(ctx context.Context, r *store.Reader, itemID, criterionID string) (string, string, error) {
	exists, err := itemExists(ctx, r, itemID)
	if err != nil {
		return "", "", err
	}
	if !exists {
		return "", "", Rejectionf("not-found", itemID, "no item %q in this store", itemID)
	}
	var text, class string
	err = r.QueryRow(
		`SELECT text, claim_class FROM item_criteria WHERE item_id = ? AND criterion_id = ?`, itemID, criterionID,
	).Scan(&text, &class)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", Rejectionf("criterion-missing", itemID,
			"item %q carries no criterion %q: a verdict names the criterion the store froze", itemID, criterionID)
	}
	if err != nil {
		return "", "", Internalf("reading criterion %q of item %q: %v", criterionID, itemID, err)
	}
	return text, class, nil
}

// checkIndependence is the independence rule for a delegated verdict: the judge is never
// the actor whose work is judged
// (docs/reference/authority-not-approval.md#a-judge-never-judges-its-own-work). A
// mechanical verdict is exempt
// because its evidence, not its actor, is what carries it, and a human verdict is exempt
// because the rule is about delegation — a person signing off does not need a judge.
func checkIndependence(v verdictPayload) error {
	if v.ActorKind != ActorAgent {
		return nil
	}
	left, err := actorHandles(v.ItemID, v.Actor)
	if err != nil {
		return err
	}
	right, err := actorHandles(v.ItemID, v.JudgedActor)
	if err != nil {
		return err
	}
	shared := v.Actor == v.JudgedActor
	for handle := range left {
		shared = shared || right[handle]
	}
	if shared {
		return Rejectionf("self-judging", v.ItemID,
			"actor %q issued this verdict on its own work: a delegated verdict needs an actor other than the one whose work criterion %q judges",
			v.Actor, v.CriterionID)
	}
	return nil
}

// actorHandles reads caller-owned run and session provenance, never route names.
// The compact forms from the judge contract are node:run_ids:route and
// run_ids:routes. A fourth field is allowed only for a named or UUID session:
// node:run_ids:session:route. Tagged run=<id>;session=<id>;route=<route> removes
// ambiguity when an opaque id or route needs colons. A bare identity is retained
// for the existing verdict API as one opaque run (or a named/UUID session).
var actorUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func actorHandles(itemID, identity string) (map[string]bool, error) {
	found := map[string]bool{}
	bad := func() (map[string]bool, error) {
		return nil, Rejectionf("actor-provenance", itemID, "ambiguous identity %q: use run=<id>;session=<id>;route=<route>", identity)
	}
	add := func(kind, list string) bool {
		for _, value := range strings.Split(list, ",") {
			value = strings.TrimSpace(value)
			if value == "" {
				return false
			}
			if actorUUID.MatchString(value) {
				value = strings.ToLower(value)
			}
			found[kind+"="+value] = true
		}
		return true
	}
	if strings.Contains(identity, "=") {
		for _, part := range strings.Split(identity, ";") {
			key, value, ok := strings.Cut(strings.TrimSpace(part), "=")
			if !ok || strings.TrimSpace(value) == "" {
				return bad()
			}
			switch key {
			case "run", "session":
				if !add(key, value) {
					return bad()
				}
			case "node", "route": // Route equality is not a store-level refusal.
			default:
				return bad()
			}
		}
		if len(found) == 0 {
			return bad()
		}
		return found, nil
	}
	fields := strings.Split(identity, ":")
	var runs string
	switch len(fields) {
	case 1:
		value := strings.TrimSpace(fields[0])
		if strings.HasPrefix(value, "session-") || actorUUID.MatchString(value) {
			if !add("session", value) {
				return bad()
			}
			return found, nil
		}
		runs = value
	case 2:
		runs = fields[0]
	case 3:
		runs = fields[1]
	case 4:
		session := strings.TrimSpace(fields[2])
		if !strings.HasPrefix(session, "session-") && !actorUUID.MatchString(session) {
			return bad()
		}
		if !add("session", session) {
			return bad()
		}
		runs = fields[1]
	default:
		return bad()
	}
	for _, field := range fields {
		if strings.TrimSpace(field) == "" {
			return bad()
		}
	}
	if !add("run", runs) {
		return bad()
	}
	// Historical stamped identities put a UUID/session handle in the middle.
	// Compare that session too, while preserving the opaque run binding.
	for _, value := range strings.Split(runs, ",") {
		value = strings.TrimSpace(value)
		if strings.HasPrefix(value, "session-") || actorUUID.MatchString(value) {
			add("session", value)
		}
	}
	return found, nil
}

// appendVerdictEvent appends the verdict's event inside the caller's transaction. The
// event is the verdict's record: the criterion row holds the state it moved, and the log
// holds who moved it, on what evidence and at which workflow evaluator.
func appendVerdictEvent(ctx context.Context, tx *store.Tx, payload verdictPayload, at time.Time) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return Internalf("encoding the %s event: %v", VerdictRecordKind, err)
	}
	id := payload.ItemID
	if _, err := tx.Append(event.Event{
		Kind:       VerdictRecordKind,
		ObjectType: "item",
		ObjectID:   &id,
		Payload:    body,
		At:         at,
	}); err != nil {
		return Internalf("appending the %s event: %v", VerdictRecordKind, err)
	}
	return nil
}
