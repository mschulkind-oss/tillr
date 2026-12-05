package loops

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// ReadAuditOptions filters the read-only AuditSummary projection.
type ReadAuditOptions struct {
	LoopID      string
	State       string
	BriefStatus string
	Limit       int
	Now         time.Time
}

// AuditCounts aggregates top-level cycle and brief counts.
type AuditCounts struct {
	TotalCycles      int `json:"total_cycles"`
	OpenCycles       int `json:"open_cycles"`
	VerifiedCycles   int `json:"verified_cycles"`
	ClosedCycles     int `json:"closed_cycles"`
	EscalatedCycles  int `json:"escalated_cycles"`
	UnverifiedCycles int `json:"unverified_cycles"`
	OpenBriefs       int `json:"open_briefs"`
	TotalBriefs      int `json:"total_briefs"`
}

// LoopHealthSummary summarizes recent cycle health for one loop_id.
type LoopHealthSummary struct {
	LoopID             string `json:"loop_id"`
	TotalCycles        int    `json:"total_cycles"`
	OpenCount          int    `json:"open_count"`
	VerifiedCount      int    `json:"verified_count"`
	ClosedCount        int    `json:"closed_count"`
	EscalatedCount     int    `json:"escalated_count"`
	LatestCycleID      string `json:"latest_cycle_id,omitempty"`
	LatestState        string `json:"latest_state,omitempty"`
	LatestStartedAt    int64  `json:"latest_started_at,omitempty"`
	LatestPassedCount  int    `json:"latest_passed_count"`
	LatestFailureCount int    `json:"latest_failure_count"`
}

// CycleView is a read-only projection of one audit cycle plus its checkpoint evaluation.
type CycleView struct {
	CycleID           string              `json:"cycle_id"`
	LoopID            string              `json:"loop_id"`
	Charter           string              `json:"charter"`
	State             string              `json:"state"`
	StartedAt         int64               `json:"started_at"`
	VerifiedAt        *int64              `json:"verified_at,omitempty"`
	ClosedAt          *int64              `json:"closed_at,omitempty"`
	ClosedBy          string              `json:"closed_by,omitempty"`
	EscalationReason  string              `json:"escalation_reason,omitempty"`
	EvidenceKinds     []string            `json:"evidence_kinds"`
	PassedCheckpoints []string            `json:"passed_checkpoints"`
	FailedCheckpoints []CheckpointFailure `json:"failed_checkpoints"`
	OK                bool                `json:"ok"`
}

// BriefView is a read-only projection of one persisted Owner Brainstorm Brief.
type BriefView struct {
	BriefID          string        `json:"brief_id"`
	CycleID          string        `json:"cycle_id,omitempty"`
	Fingerprint      string        `json:"fingerprint"`
	FailureShape     string        `json:"failure_shape"`
	Title            string        `json:"title"`
	Status           string        `json:"status"`
	IncidentCount    int           `json:"incident_count"`
	SpendShare       float64       `json:"spend_share"`
	AttemptShare     float64       `json:"attempt_share"`
	DecisionItemID   string        `json:"decision_item_id,omitempty"`
	TriggerReasons   []string      `json:"trigger_reasons"`
	EvidencePointers []string      `json:"evidence_pointers"`
	SharedShape      string        `json:"shared_shape"`
	Options          []BriefOption `json:"options"`
	Recommendation   string        `json:"recommendation"`
	WhatWouldChange  string        `json:"what_would_change,omitempty"`
	DecisionQuestion string        `json:"decision_question"`
	CreatedAt        int64         `json:"created_at"`
	UpdatedAt        int64         `json:"updated_at"`
}

// ClusterTrend summarizes recurring failure shapes across persisted briefs.
type ClusterTrend struct {
	FailureShape     string  `json:"failure_shape"`
	OpenBriefs       int     `json:"open_briefs"`
	TotalBriefs      int     `json:"total_briefs"`
	LatestIncidents  int     `json:"latest_incidents"`
	LatestSpendShare float64 `json:"latest_spend_share"`
	LatestUpdatedAt  int64   `json:"latest_updated_at"`
}

// AuditSummary is the complete read-only view consumed by tillr-view audits and Observatory.
type AuditSummary struct {
	Counts        AuditCounts         `json:"counts"`
	LoopSummaries []LoopHealthSummary `json:"loop_summaries"`
	Cycles        []CycleView         `json:"cycles"`
	Briefs        []BriefView         `json:"briefs"`
	ClusterTrends []ClusterTrend      `json:"cluster_trends"`
}

// ReadAuditSummary builds a read-only AuditSummary directly from a store.Reader.
// Older stores that have not yet run the loops DDL return an empty summary without error.
func ReadAuditSummary(r *store.Reader, opts ReadAuditOptions) (AuditSummary, error) {
	if r == nil {
		return AuditSummary{}, fmt.Errorf("loops: reader is required")
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now().UTC()
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	}

	out := AuditSummary{
		LoopSummaries: []LoopHealthSummary{},
		Cycles:        []CycleView{},
		Briefs:        []BriefView{},
		ClusterTrends: []ClusterTrend{},
	}

	if tableExists(r, "audit_cycles") {
		if err := readCyclesSummary(r, opts, limit, now, &out); err != nil {
			return AuditSummary{}, err
		}
	}

	if tableExists(r, "brainstorm_briefs") {
		if err := readBriefsSummary(r, opts, limit, &out); err != nil {
			return AuditSummary{}, err
		}
	}

	return out, nil
}

func readCyclesSummary(r *store.Reader, opts ReadAuditOptions, limit int, now time.Time, out *AuditSummary) error {
	var (
		clauses []string
		args    []any
	)
	if opts.LoopID != "" {
		clauses = append(clauses, "loop_id = ?")
		args = append(args, opts.LoopID)
	}
	if opts.State != "" {
		clauses = append(clauses, "state = ?")
		args = append(args, opts.State)
	}
	query := `SELECT cycle_id, loop_id, charter, state, trigger_payload, config_json, started_at, verified_at, closed_at, closed_by, escalation_reason FROM audit_cycles`
	if len(clauses) > 0 {
		query += " WHERE " + strings.Join(clauses, " AND ")
	}
	query += " ORDER BY started_at DESC, cycle_id DESC LIMIT ?"
	args = append(args, limit)

	rows, err := r.Query(query, args...)
	if err != nil {
		return fmt.Errorf("loops: querying audit_cycles: %w", err)
	}
	defer rows.Close()

	var cycles []Cycle
	for rows.Next() {
		c, err := scanCycle(rows)
		if err != nil {
			return err
		}
		cycles = append(cycles, c)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	loopMap := map[string]*LoopHealthSummary{}
	for _, c := range cycles {
		evList, err := loadEvidenceTx(r, c.CycleID)
		if err != nil {
			return err
		}
		kindSet := map[string]bool{}
		kinds := make([]string, 0, len(evList))
		for _, ev := range evList {
			if !kindSet[ev.Kind] {
				kindSet[ev.Kind] = true
				kinds = append(kinds, ev.Kind)
			}
		}
		sort.Strings(kinds)

		verifyRes, err := verifyCycleTx(r, c.CycleID, now)
		if err != nil {
			return err
		}
		passed := verifyRes.Passed
		if passed == nil {
			passed = []string{}
		}
		failed := verifyRes.Failures
		if failed == nil {
			failed = []CheckpointFailure{}
		}

		cv := CycleView{
			CycleID:           c.CycleID,
			LoopID:            c.LoopID,
			Charter:           c.Charter,
			State:             c.State,
			StartedAt:         c.StartedAt,
			VerifiedAt:        c.VerifiedAt,
			ClosedAt:          c.ClosedAt,
			ClosedBy:          c.ClosedBy,
			EscalationReason:  c.EscalationReason,
			EvidenceKinds:     kinds,
			PassedCheckpoints: passed,
			FailedCheckpoints: failed,
			OK:                verifyRes.OK,
		}
		out.Cycles = append(out.Cycles, cv)

		out.Counts.TotalCycles++
		switch c.State {
		case CycleStateOpen:
			out.Counts.OpenCycles++
			if !verifyRes.OK {
				out.Counts.UnverifiedCycles++
			}
		case CycleStateVerified:
			out.Counts.VerifiedCycles++
		case CycleStateClosed:
			out.Counts.ClosedCycles++
		case CycleStateEscalated:
			out.Counts.EscalatedCycles++
		}

		ls, ok := loopMap[c.LoopID]
		if !ok {
			ls = &LoopHealthSummary{
				LoopID:             c.LoopID,
				LatestCycleID:      c.CycleID,
				LatestState:        c.State,
				LatestStartedAt:    c.StartedAt,
				LatestPassedCount:  len(passed),
				LatestFailureCount: len(failed),
			}
			loopMap[c.LoopID] = ls
		}
		ls.TotalCycles++
		switch c.State {
		case CycleStateOpen:
			ls.OpenCount++
		case CycleStateVerified:
			ls.VerifiedCount++
		case CycleStateClosed:
			ls.ClosedCount++
		case CycleStateEscalated:
			ls.EscalatedCount++
		}
	}

	loopIDs := make([]string, 0, len(loopMap))
	for id := range loopMap {
		loopIDs = append(loopIDs, id)
	}
	sort.Strings(loopIDs)
	for _, id := range loopIDs {
		out.LoopSummaries = append(out.LoopSummaries, *loopMap[id])
	}
	return nil
}

func readBriefsSummary(r *store.Reader, opts ReadAuditOptions, limit int, out *AuditSummary) error {
	var (
		rows *sql.Rows
		err  error
	)
	if opts.BriefStatus != "" {
		rows, err = r.Query(
			`SELECT brief_id, cycle_id, fingerprint, failure_shape, title, status, incident_count, spend_share, attempt_share, brief_json, decision_item_id, created_at, updated_at
			 FROM brainstorm_briefs WHERE status = ?
			 ORDER BY CASE status WHEN 'open' THEN 0 ELSE 1 END, created_at DESC, brief_id DESC LIMIT ?`,
			opts.BriefStatus, limit,
		)
	} else {
		rows, err = r.Query(
			`SELECT brief_id, cycle_id, fingerprint, failure_shape, title, status, incident_count, spend_share, attempt_share, brief_json, decision_item_id, created_at, updated_at
			 FROM brainstorm_briefs
			 ORDER BY CASE status WHEN 'open' THEN 0 ELSE 1 END, created_at DESC, brief_id DESC LIMIT ?`,
			limit,
		)
	}
	if err != nil {
		return fmt.Errorf("loops: querying brainstorm_briefs: %w", err)
	}
	defer rows.Close()

	trendMap := map[string]*ClusterTrend{}
	for rows.Next() {
		var (
			bv       BriefView
			rawBrief string
		)
		if err := rows.Scan(
			&bv.BriefID, &bv.CycleID, &bv.Fingerprint, &bv.FailureShape, &bv.Title, &bv.Status,
			&bv.IncidentCount, &bv.SpendShare, &bv.AttemptShare, &rawBrief, &bv.DecisionItemID,
			&bv.CreatedAt, &bv.UpdatedAt,
		); err != nil {
			return err
		}
		var decoded BrainstormBrief
		if err := json.Unmarshal([]byte(rawBrief), &decoded); err == nil {
			bv.TriggerReasons = decoded.TriggerReasons
			bv.EvidencePointers = decoded.EvidencePointers
			bv.SharedShape = decoded.SharedShape
			bv.Options = decoded.Options
			bv.Recommendation = decoded.Recommendation
			bv.WhatWouldChange = decoded.WhatWouldChange
			bv.DecisionQuestion = decoded.DecisionQuestion
		}
		if bv.TriggerReasons == nil {
			bv.TriggerReasons = []string{}
		}
		if bv.EvidencePointers == nil {
			bv.EvidencePointers = []string{}
		}
		if bv.Options == nil {
			bv.Options = []BriefOption{}
		}

		out.Briefs = append(out.Briefs, bv)
		out.Counts.TotalBriefs++
		if bv.Status == BriefStateOpen {
			out.Counts.OpenBriefs++
		}

		tr, ok := trendMap[bv.FailureShape]
		if !ok {
			tr = &ClusterTrend{
				FailureShape:     bv.FailureShape,
				LatestIncidents:  bv.IncidentCount,
				LatestSpendShare: bv.SpendShare,
				LatestUpdatedAt:  bv.UpdatedAt,
			}
			trendMap[bv.FailureShape] = tr
		}
		tr.TotalBriefs++
		if bv.Status == BriefStateOpen {
			tr.OpenBriefs++
		}
		if bv.UpdatedAt > tr.LatestUpdatedAt {
			tr.LatestUpdatedAt = bv.UpdatedAt
			tr.LatestIncidents = bv.IncidentCount
			tr.LatestSpendShare = bv.SpendShare
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	shapes := make([]string, 0, len(trendMap))
	for shape := range trendMap {
		shapes = append(shapes, shape)
	}
	sort.Strings(shapes)
	for _, shape := range shapes {
		out.ClusterTrends = append(out.ClusterTrends, *trendMap[shape])
	}
	return nil
}
