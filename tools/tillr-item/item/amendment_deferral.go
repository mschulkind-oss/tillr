package item

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

const (
	AmendmentGapKind     = "item.amendment-gap"
	DeferredReleasedKind = "item.deferred-released"
)

type deferralTarget struct {
	Label          string
	Title          string
	CaseText       string
	ExistingItemID string
	IsRemaining    bool
}

type deferralPlan struct {
	Targets []deferralTarget
	ByLabel map[string]deferralTarget
}

type movedCriterion struct {
	CriterionID string
	Text        string
	Followup    string
	Reason      string
}

func planDeferrals(r *store.Reader, itemID string, st AmendmentStatement) (deferralPlan, error) {
	plan := deferralPlan{ByLabel: map[string]deferralTarget{}}
	if len(st.DeferredCases) == 0 {
		if st.RemainingFollowup != nil {
			return plan, Rejectionf("remaining-without-deferred", itemID, "remaining_followup is only allowed when deferred_cases is non-empty")
		}
		return plan, nil
	}
	if st.RemainingFollowup == nil {
		return plan, Rejectionf("remaining-followup-required", itemID, "an amendment with deferred_cases must name a remaining_followup for unnamed cases")
	}
	def, err := itemDefinition(r)
	if err != nil {
		return plan, err
	}
	for i, dc := range st.DeferredCases {
		label := strings.TrimSpace(dc.Label)
		if label == "" {
			return plan, Rejectionf("deferred-label", itemID, "deferred_cases[%d].label must be non-empty", i)
		}
		if _, dup := plan.ByLabel[label]; dup {
			return plan, Rejectionf("deferred-label-duplicate", itemID, "duplicate deferred case label %q", label)
		}
		existingID := strings.TrimSpace(dc.ExistingItemID)
		caseText := strings.TrimSpace(dc.CaseText)
		if existingID != "" {
			if existingID == itemID {
				return plan, Rejectionf("deferred-existing-self", itemID, "deferred_cases[%d] cannot link the item to itself", i)
			}
			var state string
			err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, existingID).Scan(&state)
			if errors.Is(err, sql.ErrNoRows) {
				return plan, Rejectionf("deferred-existing-not-found", itemID, "deferred_cases[%d].existing_item_id %q does not exist", i, existingID)
			}
			if err != nil {
				return plan, Internalf("checking existing follow-up %s: %v", existingID, err)
			}
			if !isOpenState(def, state) {
				return plan, Rejectionf("deferred-existing-closed", itemID, "deferred_cases[%d].existing_item_id %q is in state %q and is not open", i, existingID, state)
			}
		} else if caseText == "" {
			return plan, Rejectionf("deferred-case-text", itemID, "deferred_cases[%d].case_text must be non-empty when filing a new follow-up", i)
		}
		t := deferralTarget{
			Label:          label,
			Title:          strings.TrimSpace(dc.Title),
			CaseText:       caseText,
			ExistingItemID: existingID,
		}
		plan.Targets = append(plan.Targets, t)
		plan.ByLabel[label] = t
	}
	rem := st.RemainingFollowup
	remLabel := strings.TrimSpace(rem.Label)
	if remLabel == "" {
		return plan, Rejectionf("remaining-label", itemID, "remaining_followup.label must be non-empty")
	}
	if _, dup := plan.ByLabel[remLabel]; dup {
		return plan, Rejectionf("deferred-label-duplicate", itemID, "remaining_followup.label %q duplicates a deferred case label", remLabel)
	}
	remCase := strings.TrimSpace(rem.CaseText)
	if remCase == "" {
		return plan, Rejectionf("remaining-case-text", itemID, "remaining_followup.case_text must be non-empty")
	}
	remTarget := deferralTarget{
		Label:       remLabel,
		Title:       strings.TrimSpace(rem.Title),
		CaseText:    remCase,
		IsRemaining: true,
	}
	plan.Targets = append(plan.Targets, remTarget)
	plan.ByLabel[remLabel] = remTarget
	return plan, nil
}

func validateMovedCriterion(itemID string, c criterion, ac AmendmentCriterion, plan deferralPlan) (movedCriterion, error) {
	if c.State != "" {
		return movedCriterion{}, Rejectionf("criterion-frozen", itemID, "criterion %s has a recorded verdict (%s) and is frozen: criterion supersession owns that change", c.CriterionID, c.State)
	}
	target := strings.TrimSpace(ac.Followup)
	if target == "" {
		return movedCriterion{}, Rejectionf("criterion-followup", itemID, "moving criterion %s must name a followup label", c.CriterionID)
	}
	if _, ok := plan.ByLabel[target]; !ok {
		return movedCriterion{}, Rejectionf("criterion-followup", itemID, "moving criterion %s names unknown followup %q", c.CriterionID, target)
	}
	reason := strings.TrimSpace(ac.Reason)
	if reason == "" {
		return movedCriterion{}, Rejectionf("criterion-reason", itemID, "moving criterion %s states the reason", c.CriterionID)
	}
	return movedCriterion{
		CriterionID: c.CriterionID,
		Text:        c.Text,
		Followup:    target,
		Reason:      reason,
	}, nil
}

func recordDeferrals(ctx context.Context, tx *store.Tx, itemID, amendmentID string, origWords []byte, plan deferralPlan, moved []movedCriterion, at time.Time) error {
	if len(plan.Targets) == 0 && len(moved) == 0 {
		return nil
	}
	r := tx.Reader()
	var origTitle, origSeat, origWorkflow, origAllowedPaths string
	var origExpress, origExclusive bool
	if err := r.QueryRow(
		`SELECT title, seat, workflow, allowed_paths, express, exclusive FROM items WHERE item_id=?`, itemID,
	).Scan(&origTitle, &origSeat, &origWorkflow, &origAllowedPaths, &origExpress, &origExclusive); err != nil {
		return Internalf("reading original item %s for deferral: %v", itemID, err)
	}
	origPaths, err := decodeAllowedPaths(origAllowedPaths)
	if err != nil {
		return err
	}
	origFiledBy, err := RequestFiler(r, itemID)
	if err != nil {
		return err
	}
	if origSeat == "" {
		origSeat = "build"
	}

	movedByLabel := map[string][]movedCriterion{}
	for _, m := range moved {
		movedByLabel[m.Followup] = append(movedByLabel[m.Followup], m)
	}

	followupIDByLabel := map[string]string{}
	for _, t := range plan.Targets {
		mList := movedByLabel[t.Label]
		movedTexts := make([]string, 0, len(mList))
		for _, m := range mList {
			movedTexts = append(movedTexts, m.Text)
		}
		var followupID string
		existing := 0
		if t.ExistingItemID != "" {
			followupID = t.ExistingItemID
			existing = 1
			if len(movedTexts) > 0 {
				if err := appendMovedCriteriaToExisting(tx, followupID, movedTexts); err != nil {
					return err
				}
			}
		} else {
			sep := "\n\n"
			if bytes.HasSuffix(origWords, []byte("\n")) {
				sep = "\n"
			}
			followupWords := append(append([]byte(nil), origWords...), []byte(sep+t.CaseText)...)
			title := t.Title
			if title == "" {
				title = strings.TrimSpace(origTitle) + " (" + t.Label + ")"
			}
			env, err := FileRequest(ctx, tx, RequestFiling{
				Words:       followupWords,
				Title:       title,
				Seat:        origSeat,
				Workflow:    origWorkflow,
				Paths:       slices.Clone(origPaths),
				Criteria:    movedTexts,
				FiledBy:     origFiledBy,
				Ordinary:    !origExpress && !origExclusive,
				Exclusive:   origExclusive,
				Destination: Destination{To: "last"},
				At:          at,
				By:          "design",
				Via:         "amendment",
			})
			if err != nil {
				return err
			}
			followupID = env.ID
		}
		followupIDByLabel[t.Label] = followupID
		isRem := 0
		if t.IsRemaining {
			isRem = 1
		}
		if _, err := tx.Exec(
			`INSERT INTO request_amendment_deferrals(amendment_id, item_id, label, is_remaining, case_text, followup_id, existing) VALUES(?,?,?,?,?,?,?)`,
			amendmentID, itemID, t.Label, isRem, t.CaseText, followupID, existing,
		); err != nil {
			return Internalf("recording deferred case %s: %v", t.Label, err)
		}
	}

	for _, m := range moved {
		followupID := followupIDByLabel[m.Followup]
		if _, err := tx.Exec(
			`INSERT INTO request_criterion_replacements(amendment_id, item_id, criterion_id, action, old_text, new_text, followup_id, reason) VALUES(?,?,?,?,?,?,?,?)`,
			amendmentID, itemID, m.CriterionID, AmendActionMove, m.Text, "", followupID, m.Reason,
		); err != nil {
			return Internalf("recording moved criterion %s: %v", m.CriterionID, err)
		}
		if _, err := tx.Exec(`DELETE FROM item_criteria WHERE item_id=? AND criterion_id=?`, itemID, m.CriterionID); err != nil {
			return Internalf("removing moved criterion %s from %s: %v", m.CriterionID, itemID, err)
		}
	}
	return nil
}

func appendMovedCriteriaToExisting(tx *store.Tx, existingID string, texts []string) error {
	existing, err := readCriteria(tx.Reader(), existingID)
	if err != nil {
		return err
	}
	if len(existing)+len(texts) > MaxRequestCriteria {
		return Rejectionf("too-many-criteria", existingID, "moving %d criteria to %s exceeds %d criteria", len(texts), existingID, MaxRequestCriteria)
	}
	maxNum := 0
	for _, c := range existing {
		var n int
		if _, err := fmt.Sscanf(c.CriterionID, "c%d", &n); err == nil && n > maxNum {
			maxNum = n
		}
	}
	for i, text := range texts {
		cid := fmt.Sprintf("c%d", maxNum+i+1)
		if _, err := tx.Exec(
			`INSERT INTO item_criteria(item_id, criterion_id, text, state, claim_class) VALUES(?,?,?,?,?)`,
			existingID, cid, text, "", ClaimVerification,
		); err != nil {
			return Internalf("adding moved criterion to %s: %v", existingID, err)
		}
	}
	return nil
}

// DeferredGap is one deferred-case gap reported by the verifier on an amended item.
type DeferredGap struct {
	Followup string   `json:"followup"`
	Case     string   `json:"case"`
	Evidence []string `json:"evidence"`
}

// DeferredGaps is the validated list of deferred_gaps in JudgeOutput.
type DeferredGaps []DeferredGap

func (g *DeferredGaps) UnmarshalJSON(raw []byte) error {
	var entries []DeferredGap
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&entries); err != nil {
		return fmt.Errorf("reading deferred_gaps: %w", err)
	}
	if len(entries) == 0 {
		*g = nil
		return nil
	}
	for i, entry := range entries {
		if strings.TrimSpace(entry.Followup) == "" {
			return fmt.Errorf("deferred_gap %d: followup must not be blank", i+1)
		}
		if strings.TrimSpace(entry.Case) == "" {
			return fmt.Errorf("deferred_gap %d: case must not be blank", i+1)
		}
		if len(entry.Evidence) == 0 {
			return fmt.Errorf("deferred_gap %d: at least one evidence locator is required", i+1)
		}
		for _, ev := range entry.Evidence {
			if strings.TrimSpace(ev) == "" || len(strings.Fields(ev)) != 1 {
				return fmt.Errorf("deferred_gap %d: evidence must contain non-empty locators, not prose", i+1)
			}
		}
	}
	*g = entries
	return nil
}

// RecordedAmendmentGap is a stored deferred-case gap recorded against an amended item
// and its owning follow-up.
type RecordedAmendmentGap struct {
	GapID         string   `json:"gap_id"`
	AmendmentID   string   `json:"amendment_id"`
	ItemID        string   `json:"item_id"`
	FollowupID    string   `json:"followup_id"`
	FollowupLabel string   `json:"followup_label"`
	Case          string   `json:"case"`
	Evidence      []string `json:"evidence"`
	EvaluatedHead string   `json:"evaluated_head"`
	Actor         string   `json:"actor"`
	RecordedAt    int64    `json:"recorded_at"`
}

type deferralTargetRow struct {
	AmendmentID string
	Label       string
	FollowupID  string
}

func resolveDeferralTargets(r *store.Reader, itemID string) (string, map[string]deferralTargetRow, error) {
	amendmentID, err := LatestAmendmentID(r, itemID)
	if err != nil || amendmentID == "" {
		return amendmentID, nil, err
	}
	if ok, err := tableExists(r, "request_amendment_deferrals"); err != nil || !ok {
		return amendmentID, nil, err
	}
	rows, err := r.Query(
		`SELECT label, followup_id FROM request_amendment_deferrals WHERE amendment_id=?`, amendmentID,
	)
	if err != nil {
		return "", nil, Internalf("reading deferrals of %s: %v", amendmentID, err)
	}
	defer rows.Close()
	targets := map[string]deferralTargetRow{}
	for rows.Next() {
		var label, fid string
		if err := rows.Scan(&label, &fid); err != nil {
			return "", nil, Internalf("scanning deferral of %s: %v", amendmentID, err)
		}
		row := deferralTargetRow{AmendmentID: amendmentID, Label: label, FollowupID: fid}
		targets[label] = row
		targets[fid] = row
	}
	return amendmentID, targets, rows.Err()
}

func validateDeferredGaps(r *store.Reader, itemID string, gaps []DeferredGap) error {
	if len(gaps) == 0 {
		return nil
	}
	amendmentID, targets, err := resolveDeferralTargets(r, itemID)
	if err != nil {
		return err
	}
	if amendmentID == "" || len(targets) == 0 {
		return Rejectionf("deferred-gaps-not-amended", itemID, "deferred_gaps is only allowed on an item with an amendment that defers cases")
	}
	for _, g := range gaps {
		if _, ok := targets[strings.TrimSpace(g.Followup)]; !ok {
			return Rejectionf("deferred-gap-unknown", itemID, "unknown followup %q in deferred_gaps", g.Followup)
		}
	}
	return nil
}

// RecordAmendmentGaps stores deferred-case gaps idempotently against the owning follow-up.
func RecordAmendmentGaps(ctx context.Context, tx *store.Tx, itemID string, gaps []DeferredGap, head, actor string, at time.Time) error {
	if len(gaps) == 0 {
		return nil
	}
	amendmentID, targets, err := resolveDeferralTargets(tx.Reader(), itemID)
	if err != nil {
		return err
	}
	if amendmentID == "" || len(targets) == 0 {
		return Rejectionf("deferred-gaps-not-amended", itemID, "deferred_gaps is only allowed on an item with an amendment that defers cases")
	}
	recordedAt := at.UTC().Unix()
	for _, g := range gaps {
		t, ok := targets[strings.TrimSpace(g.Followup)]
		if !ok {
			return Rejectionf("deferred-gap-unknown", itemID, "unknown followup %q in deferred_gaps", g.Followup)
		}
		evJSON, err := json.Marshal(g.Evidence)
		if err != nil {
			return err
		}
		gapID := fmt.Sprintf("agap-%x", sha256.Sum256([]byte(
			itemID+"\x00"+amendmentID+"\x00"+t.FollowupID+"\x00"+head+"\x00"+g.Case,
		)))
		res, err := tx.Exec(
			`INSERT OR IGNORE INTO request_amendment_gaps(gap_id, amendment_id, item_id, followup_id, followup_label, case_text, evidence, evaluated_head, actor, recorded_at) VALUES(?,?,?,?,?,?,?,?,?,?)`,
			gapID, amendmentID, itemID, t.FollowupID, t.Label, g.Case, string(evJSON), head, actor, recordedAt,
		)
		if err != nil {
			return Internalf("recording deferred gap: %v", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			continue
		}
		rec := RecordedAmendmentGap{
			GapID:         gapID,
			AmendmentID:   amendmentID,
			ItemID:        itemID,
			FollowupID:    t.FollowupID,
			FollowupLabel: t.Label,
			Case:          g.Case,
			Evidence:      append([]string(nil), g.Evidence...),
			EvaluatedHead: head,
			Actor:         actor,
			RecordedAt:    recordedAt,
		}
		body, err := json.Marshal(rec)
		if err != nil {
			return err
		}
		fid := t.FollowupID
		if _, err := tx.Append(event.Event{Kind: AmendmentGapKind, ObjectType: "item", ObjectID: &fid, Payload: body, At: at}); err != nil {
			return Internalf("appending %s event: %v", AmendmentGapKind, err)
		}
	}
	return nil
}

// AmendmentGapsForItem returns all recorded deferred-case gaps for an amended item.
func AmendmentGapsForItem(r *store.Reader, itemID string) ([]RecordedAmendmentGap, error) {
	return queryAmendmentGaps(r, `WHERE item_id=?`, itemID)
}

// AmendmentGapsForFollowup returns all recorded deferred-case gaps assigned to a follow-up.
func AmendmentGapsForFollowup(r *store.Reader, followupID string) ([]RecordedAmendmentGap, error) {
	return queryAmendmentGaps(r, `WHERE followup_id=?`, followupID)
}

func queryAmendmentGaps(r *store.Reader, where, id string) ([]RecordedAmendmentGap, error) {
	if ok, err := tableExists(r, "request_amendment_gaps"); err != nil || !ok {
		return nil, err
	}
	rows, err := r.Query(
		`SELECT gap_id, amendment_id, item_id, followup_id, followup_label, case_text, evidence, evaluated_head, actor, recorded_at FROM request_amendment_gaps `+where+` ORDER BY recorded_at, gap_id`,
		id,
	)
	if err != nil {
		return nil, Internalf("reading amendment gaps: %v", err)
	}
	defer rows.Close()
	var out []RecordedAmendmentGap
	for rows.Next() {
		var rec RecordedAmendmentGap
		var evRaw string
		if err := rows.Scan(&rec.GapID, &rec.AmendmentID, &rec.ItemID, &rec.FollowupID, &rec.FollowupLabel, &rec.Case, &evRaw, &rec.EvaluatedHead, &rec.Actor, &rec.RecordedAt); err != nil {
			return nil, Internalf("scanning amendment gap: %v", err)
		}
		if err := json.Unmarshal([]byte(evRaw), &rec.Evidence); err != nil {
			return nil, err
		}
		out = append(out, rec)
	}
	return out, rows.Err()
}

// ReleaseDeferred records the owner's dated verbatim release of a deferred follow-up.
// If the follow-up is still open, it is closed in the same transaction.
func ReleaseDeferred(ctx context.Context, tx *store.Tx, followupID, ownerWords, by string, at time.Time) (record.Envelope, error) {
	followupID = strings.TrimSpace(followupID)
	if followupID == "" {
		return record.Envelope{}, Usagef("release-deferred needs a follow-up item id")
	}
	ownerWords = strings.TrimSpace(ownerWords)
	if ownerWords == "" {
		return record.Envelope{}, Rejectionf("owner-words-required", followupID, "release-deferred needs --owner-words <dated-verbatim-quote>")
	}
	r := tx.Reader()
	var present int
	if ok, err := tableExists(r, "request_amendment_deferrals"); err != nil {
		return record.Envelope{}, err
	} else if ok {
		if err := r.QueryRow(`SELECT count(*) FROM request_amendment_deferrals WHERE followup_id=?`, followupID).Scan(&present); err != nil {
			return record.Envelope{}, Internalf("checking deferred follow-up %s: %v", followupID, err)
		}
	}
	if present == 0 {
		return record.Envelope{}, Rejectionf("not-a-deferred-followup", followupID, "item %q is not a deferred follow-up", followupID)
	}
	if strings.TrimSpace(by) == "" {
		by = "owner"
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	at = at.UTC()
	var state string
	if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, followupID).Scan(&state); err != nil {
		return record.Envelope{}, Internalf("reading state of %s: %v", followupID, err)
	}
	def, err := itemDefinition(r)
	if err != nil {
		return record.Envelope{}, err
	}
	if isOpenState(def, state) {
		if _, err := Close(ctx, tx, followupID, "released by owner: "+ownerWords, by, at); err != nil {
			return record.Envelope{}, err
		}
	}
	if _, err := tx.Exec(
		`INSERT OR REPLACE INTO request_deferred_releases(followup_id, owner_words, released_by, released_at) VALUES(?,?,?,?)`,
		followupID, ownerWords, by, at.Format(time.RFC3339Nano),
	); err != nil {
		return record.Envelope{}, Internalf("recording owner release for %s: %v", followupID, err)
	}
	payload := map[string]any{
		"followup_id": followupID,
		"owner_words": ownerWords,
		"released_by": by,
		"released_at": at.Format(time.RFC3339Nano),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return record.Envelope{}, Internalf("encoding %s event: %v", DeferredReleasedKind, err)
	}
	if _, err := tx.Append(event.Event{Kind: DeferredReleasedKind, ObjectType: "item", ObjectID: &followupID, Payload: body, At: at}); err != nil {
		return record.Envelope{}, Internalf("appending %s event: %v", DeferredReleasedKind, err)
	}
	return envelopeOf(DeferredReleasedKind, followupID, at, payload)
}

// DeferredCaseStatus describes one deferred case on its original item.
type DeferredCaseStatus struct {
	AmendmentID string `json:"amendment_id"`
	Label       string `json:"label"`
	IsRemaining bool   `json:"is_remaining,omitempty"`
	CaseText    string `json:"case_text"`
	FollowupID  string `json:"followup_id"`
	Existing    bool   `json:"existing,omitempty"`
	State       string `json:"state"`
	Landed      bool   `json:"landed,omitempty"`
	Closed      bool   `json:"closed,omitempty"`
	Released    bool   `json:"released,omitempty"`
	OwnerWords  string `json:"owner_words,omitempty"`
	ReleasedBy  string `json:"released_by,omitempty"`
	ReleasedAt  string `json:"released_at,omitempty"`
	NeedsOwner  bool   `json:"needs_owner,omitempty"`
}

// DeferralSummary summarizes all deferred cases on an original item.
type DeferralSummary struct {
	Total      int                  `json:"total"`
	Landed     int                  `json:"landed"`
	Released   int                  `json:"released"`
	NeedsOwner bool                 `json:"needs_owner,omitempty"`
	Summary    string               `json:"summary,omitempty"`
	Cases      []DeferredCaseStatus `json:"cases"`
}

// DeferralOrigin describes the origin request and case of a deferred follow-up.
type DeferralOrigin struct {
	OriginItemID string `json:"origin_item_id"`
	OriginTitle  string `json:"origin_title"`
	AmendmentID  string `json:"amendment_id"`
	Label        string `json:"label"`
	IsRemaining  bool   `json:"is_remaining,omitempty"`
	CaseText     string `json:"case_text"`
	State        string `json:"state"`
	Released     bool   `json:"released,omitempty"`
	OwnerWords   string `json:"owner_words,omitempty"`
	ReleasedBy   string `json:"released_by,omitempty"`
	ReleasedAt   string `json:"released_at,omitempty"`
	NeedsOwner   bool   `json:"needs_owner,omitempty"`
}

// ReadDeferralSummary returns the deferred-case summary for an original item, or nil if it has none.
func ReadDeferralSummary(r *store.Reader, itemID string) (*DeferralSummary, error) {
	if ok, err := tableExists(r, "request_amendment_deferrals"); err != nil || !ok {
		return nil, err
	}
	latestID, err := LatestAmendmentID(r, itemID)
	if err != nil || latestID == "" {
		return nil, err
	}
	var itemState string
	if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, itemID).Scan(&itemState); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, Internalf("reading item %s state: %v", itemID, err)
	}
	hasReleases, err := tableExists(r, "request_deferred_releases")
	if err != nil {
		return nil, err
	}
	rows, err := r.Query(
		`SELECT d.amendment_id, d.label, d.is_remaining, d.case_text, d.followup_id, d.existing, COALESCE(i.state, '')
		 FROM request_amendment_deferrals d
		 LEFT JOIN items i ON i.item_id = d.followup_id
		 WHERE d.amendment_id=?
		 ORDER BY d.is_remaining, d.label`, latestID,
	)
	if err != nil {
		return nil, Internalf("reading deferrals of %s: %v", itemID, err)
	}
	defer rows.Close()
	var cases []DeferredCaseStatus
	for rows.Next() {
		var cs DeferredCaseStatus
		var isRem, ex int
		if err := rows.Scan(&cs.AmendmentID, &cs.Label, &isRem, &cs.CaseText, &cs.FollowupID, &ex, &cs.State); err != nil {
			return nil, Internalf("scanning deferral of %s: %v", itemID, err)
		}
		cs.IsRemaining = isRem != 0
		cs.Existing = ex != 0
		cs.Landed = cs.State == "landed"
		cs.Closed = cs.State == "closed"
		cases = append(cases, cs)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(cases) == 0 {
		return nil, nil
	}
	sum := &DeferralSummary{Total: len(cases)}
	for i := range cases {
		c := &cases[i]
		if hasReleases {
			var ow, rb, ra string
			err := r.QueryRow(`SELECT owner_words, released_by, released_at FROM request_deferred_releases WHERE followup_id=?`, c.FollowupID).Scan(&ow, &rb, &ra)
			if err == nil {
				c.Released = true
				c.OwnerWords = ow
				c.ReleasedBy = rb
				c.ReleasedAt = ra
			} else if !errors.Is(err, sql.ErrNoRows) {
				return nil, Internalf("reading release for %s: %v", c.FollowupID, err)
			}
		}
		if c.Landed {
			sum.Landed++
		} else if c.Closed {
			if c.Released {
				sum.Released++
			} else {
				c.NeedsOwner = true
				sum.NeedsOwner = true
			}
		}
	}
	sum.Cases = cases
	if itemState == "landed" && sum.Total > 0 && sum.Landed+sum.Released < sum.Total {
		sum.Summary = fmt.Sprintf("landed; %d of %d deferred cases landed", sum.Landed, sum.Total)
	}
	return sum, nil
}

// ReadDeferralOrigin returns the origin request and case when itemID is a deferred follow-up.
func ReadDeferralOrigin(r *store.Reader, followupID string) (*DeferralOrigin, error) {
	if ok, err := tableExists(r, "request_amendment_deferrals"); err != nil || !ok {
		return nil, err
	}
	var o DeferralOrigin
	var isRem int
	err := r.QueryRow(
		`SELECT d.item_id, COALESCE(orig.title, ''), d.amendment_id, d.label, d.is_remaining, d.case_text, COALESCE(f.state, '')
		 FROM request_amendment_deferrals d
		 LEFT JOIN items orig ON orig.item_id = d.item_id
		 LEFT JOIN items f ON f.item_id = d.followup_id
		 WHERE d.followup_id=?
		 ORDER BY d.amendment_id DESC LIMIT 1`, followupID,
	).Scan(&o.OriginItemID, &o.OriginTitle, &o.AmendmentID, &o.Label, &isRem, &o.CaseText, &o.State)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, Internalf("reading deferral origin of %s: %v", followupID, err)
	}
	o.IsRemaining = isRem != 0
	if hasRel, err := tableExists(r, "request_deferred_releases"); err != nil {
		return nil, err
	} else if hasRel {
		var ow, rb, ra string
		err := r.QueryRow(`SELECT owner_words, released_by, released_at FROM request_deferred_releases WHERE followup_id=?`, followupID).Scan(&ow, &rb, &ra)
		if err == nil {
			o.Released = true
			o.OwnerWords = ow
			o.ReleasedBy = rb
			o.ReleasedAt = ra
		} else if !errors.Is(err, sql.ErrNoRows) {
			return nil, Internalf("reading release for %s: %v", followupID, err)
		}
	}
	if o.State == "closed" && !o.Released {
		o.NeedsOwner = true
	}
	return &o, nil
}

func addDeferralFields(r *store.Reader, id string, fields map[string]json.RawMessage) error {
	if sum, err := ReadDeferralSummary(r, id); err != nil {
		return err
	} else if sum != nil {
		if fields["deferral_summary"], err = json.Marshal(sum); err != nil {
			return err
		}
	}
	if origin, err := ReadDeferralOrigin(r, id); err != nil {
		return err
	} else if origin != nil {
		if fields["deferred_from"], err = json.Marshal(origin); err != nil {
			return err
		}
	}
	if gaps, err := AmendmentGapsForFollowup(r, id); err != nil {
		return err
	} else if len(gaps) > 0 {
		if fields["amendment_gaps"], err = json.Marshal(gaps); err != nil {
			return err
		}
	}
	return nil
}

func init() {
	for _, kind := range []string{AmendmentGapKind, DeferredReleasedKind} {
		if err := event.Register(kind, Utility); err != nil {
			panic(err)
		}
	}
	if err := store.RegisterDDL("request-amendment-deferrals", `CREATE TABLE IF NOT EXISTS request_amendment_deferrals (
 amendment_id TEXT NOT NULL, item_id TEXT NOT NULL, label TEXT NOT NULL,
 is_remaining INTEGER NOT NULL DEFAULT 0, case_text TEXT NOT NULL, followup_id TEXT NOT NULL,
 existing INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY (amendment_id, label)
 );
 CREATE INDEX IF NOT EXISTS request_amendment_deferrals_item ON request_amendment_deferrals(item_id);
 CREATE INDEX IF NOT EXISTS request_amendment_deferrals_followup ON request_amendment_deferrals(followup_id);`); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("request-amendment-gaps", `CREATE TABLE IF NOT EXISTS request_amendment_gaps (
 gap_id TEXT PRIMARY KEY, amendment_id TEXT NOT NULL, item_id TEXT NOT NULL,
 followup_id TEXT NOT NULL, followup_label TEXT NOT NULL, case_text TEXT NOT NULL,
 evidence TEXT NOT NULL, evaluated_head TEXT NOT NULL, actor TEXT NOT NULL, recorded_at INTEGER NOT NULL
 );
 CREATE INDEX IF NOT EXISTS request_amendment_gaps_item ON request_amendment_gaps(item_id);
 CREATE INDEX IF NOT EXISTS request_amendment_gaps_followup ON request_amendment_gaps(followup_id);`); err != nil {
		panic(err)
	}
	if err := store.RegisterDDL("request-deferred-releases", `CREATE TABLE IF NOT EXISTS request_deferred_releases (
 followup_id TEXT PRIMARY KEY, owner_words TEXT NOT NULL, released_by TEXT NOT NULL, released_at TEXT NOT NULL
 );`); err != nil {
		panic(err)
	}
}
