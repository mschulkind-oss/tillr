package loops

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// BriefOption is one structural-impossibility option presented to the owner.
type BriefOption struct {
	Label         string `json:"label"`
	Title         string `json:"title"`
	Summary       string `json:"summary"`
	BlastRadius   string `json:"blast_radius"`
	Cost          string `json:"cost"`
	Reversibility string `json:"reversibility"`
}

// BrainstormBrief is a 1-page Owner Brainstorm Brief emitted for a recurring failure class.
type BrainstormBrief struct {
	BriefID          string        `json:"brief_id"`
	CycleID          string        `json:"cycle_id,omitempty"`
	Fingerprint      string        `json:"fingerprint"`
	FailureShape     string        `json:"failure_shape"`
	Title            string        `json:"title"`
	TriggerReasons   []string      `json:"trigger_reasons"`
	Incidents        []Incident    `json:"incidents"`
	EvidencePointers []string      `json:"evidence_pointers"`
	SharedShape      string        `json:"shared_shape"`
	Options          []BriefOption `json:"options"`
	Recommendation   string        `json:"recommendation"`
	WhatWouldChange  string        `json:"what_would_change"`
	DecisionQuestion string        `json:"decision_question"`
	Markdown         string        `json:"markdown"`
	CreatedAt        int64         `json:"created_at"`
}

// EmitResult summarizes briefs newly persisted and fingerprints deduplicated against open briefs.
type EmitResult struct {
	Emitted      []BrainstormBrief `json:"emitted"`
	Deduplicated []string          `json:"deduplicated"`
}

// AuditRunResult captures a full bug-class-audit cycle execution.
type AuditRunResult struct {
	Cycle      Cycle         `json:"cycle"`
	Report     ClusterReport `json:"report"`
	EmitResult EmitResult    `json:"emit_result"`
	Verify     VerifyResult  `json:"verify"`
}

// ValidateBrief checks that a BrainstormBrief meets the mechanical contract from
// docs/reference/composable-audit-loops.md §4.1 and Authority, not approval.
func ValidateBrief(b BrainstormBrief) error {
	if strings.TrimSpace(b.BriefID) == "" {
		return errors.New("brief_id is required")
	}
	if strings.TrimSpace(b.Fingerprint) == "" {
		return errors.New("fingerprint is required")
	}
	if strings.TrimSpace(b.FailureShape) == "" {
		return errors.New("failure_shape is required")
	}
	if strings.TrimSpace(b.SharedShape) == "" {
		return errors.New("shared_shape is required")
	}
	if len(b.Incidents) == 0 {
		return errors.New("incidents must be non-empty")
	}
	if len(b.EvidencePointers) == 0 {
		return errors.New("evidence_pointers must be non-empty")
	}
	for _, p := range b.EvidencePointers {
		if strings.TrimSpace(p) == "" {
			return errors.New("evidence_pointers contains empty pointer")
		}
		if hasScratchCitation(p) {
			return fmt.Errorf("evidence pointer %q cites durable scratch", p)
		}
	}
	if len(b.Options) < 2 || len(b.Options) > 3 {
		return fmt.Errorf("options must contain 2-3 structural options, got %d", len(b.Options))
	}
	for i, opt := range b.Options {
		if strings.TrimSpace(opt.Label) == "" || strings.TrimSpace(opt.Title) == "" {
			return fmt.Errorf("options[%d] requires label and title", i)
		}
		if strings.TrimSpace(opt.BlastRadius) == "" || strings.TrimSpace(opt.Cost) == "" || strings.TrimSpace(opt.Reversibility) == "" {
			return fmt.Errorf("options[%d] (%s) requires blast_radius, cost, and reversibility", i, opt.Label)
		}
	}
	if strings.TrimSpace(b.Recommendation) == "" {
		return errors.New("recommendation is required")
	}
	q := strings.TrimSpace(b.DecisionQuestion)
	if q == "" {
		return errors.New("decision_question is required")
	}
	if !strings.Contains(q, "?") {
		return errors.New("decision_question must be a question ending with '?'")
	}
	if strings.Count(q, "?") > 1 {
		return errors.New("decision_question must be a single owner decision question")
	}
	lowerQ := strings.ToLower(q)
	for _, forbidden := range []string{"please run ", "can you run ", "could you run "} {
		if strings.Contains(lowerQ, forbidden) {
			return fmt.Errorf("decision_question must not ask the owner to run commands (%q)", forbidden)
		}
	}
	return nil
}

// BuildBrainstormBrief constructs and validates a 1-page BrainstormBrief for a flagged cluster.
func BuildBrainstormBrief(cycleID string, c Cluster, cfg BugClassAuditConfig, now time.Time) (BrainstormBrief, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	c.Description = sanitizeEvidenceText(c.Description)
	c.FailureShape = sanitizeEvidenceText(c.FailureShape)
	c.ShapeName = sanitizeEvidenceText(c.ShapeName)
	for i := range c.TriggerReasons {
		c.TriggerReasons[i] = sanitizeEvidenceText(c.TriggerReasons[i])
	}
	c.Incidents = append([]Incident(nil), c.Incidents...)
	for i := range c.Incidents {
		c.Incidents[i] = sanitizeIncident(c.Incidents[i])
	}
	eff := effectiveBugClassConfig(cfg)
	var rule *FailureShapeRule
	for i := range eff.FailureShapes {
		if eff.FailureShapes[i].ID == c.FailureShape {
			rule = &eff.FailureShapes[i]
			break
		}
	}

	pointers := make([]string, 0, len(c.Incidents))
	seenPtr := map[string]bool{}
	for _, inc := range c.Incidents {
		ptr := strings.TrimSpace(inc.Pointer)
		if ptr == "" {
			ptr = inc.ID
		}
		if !seenPtr[ptr] {
			seenPtr[ptr] = true
			pointers = append(pointers, ptr)
		}
	}

	var options []BriefOption
	var rec, whatChanges, question string
	if rule != nil && len(rule.DefaultOptions) >= 2 {
		options = append(options, rule.DefaultOptions...)
		rec = rule.DefaultRecommendation
		whatChanges = rule.WhatWouldChange
		question = rule.DecisionQuestion
	} else {
		options = []BriefOption{
			{
				Label:         "Option A",
				Title:         fmt.Sprintf("Make %s structurally impossible at the boundary", c.FailureShape),
				Summary:       "Introduce a single typed constructor or static verifier covering all call sites.",
				BlastRadius:   "Medium",
				Cost:          "Medium",
				Reversibility: "High",
			},
			{
				Label:         "Option B",
				Title:         fmt.Sprintf("Add targeted runtime guard and regression suite for %s", c.FailureShape),
				Summary:       "Keep current structure and fail fast at runtime when the failure shape recurs.",
				BlastRadius:   "Low",
				Cost:          "Low",
				Reversibility: "High",
			},
		}
		rec = "Option A to eliminate the entire failure class rather than patching individual instances."
		whatChanges = "If the subsystem is scheduled for imminent replacement, use Option B as a temporary containment."
		question = fmt.Sprintf("Should we eliminate %s structurally at the boundary (Option A) or add a containment guard for now (Option B)?", c.FailureShape)
	}

	if rec == "" {
		rec = options[0].Label + ": " + options[0].Title
	}
	if whatChanges == "" {
		whatChanges = "A change in rollout urgency or blast-radius constraints."
	}
	if question == "" {
		question = fmt.Sprintf("Which structural option should we adopt to close the %s failure class?", c.FailureShape)
	}

	createdAt := now.UnixMilli()
	brief := BrainstormBrief{
		BriefID:          makeBriefID(c.Fingerprint, createdAt),
		CycleID:          cycleID,
		Fingerprint:      c.Fingerprint,
		FailureShape:     c.FailureShape,
		Title:            fmt.Sprintf("Owner Brainstorm Brief: %s (%d incidents)", c.ShapeName, c.IncidentCount),
		TriggerReasons:   append([]string(nil), c.TriggerReasons...),
		Incidents:        append([]Incident(nil), c.Incidents...),
		EvidencePointers: pointers,
		SharedShape:      c.Description,
		Options:          options,
		Recommendation:   rec,
		WhatWouldChange:  whatChanges,
		DecisionQuestion: question,
		CreatedAt:        createdAt,
	}
	brief.Markdown = RenderBriefMarkdown(brief)
	brief = sanitizeBrainstormBrief(brief)
	if err := ValidateBrief(brief); err != nil {
		return BrainstormBrief{}, fmt.Errorf("loops: built invalid brief for %s: %w", c.FailureShape, err)
	}
	return brief, nil
}

func sanitizeBrainstormBrief(brief BrainstormBrief) BrainstormBrief {
	brief.Fingerprint = sanitizeEvidenceText(brief.Fingerprint)
	brief.CycleID = sanitizeEvidenceText(brief.CycleID)
	brief.FailureShape = sanitizeEvidenceText(brief.FailureShape)
	brief.Title = sanitizeEvidenceText(brief.Title)
	brief.SharedShape = sanitizeEvidenceText(brief.SharedShape)
	brief.Recommendation = sanitizeEvidenceText(brief.Recommendation)
	brief.WhatWouldChange = sanitizeEvidenceText(brief.WhatWouldChange)
	brief.DecisionQuestion = sanitizeEvidenceText(brief.DecisionQuestion)
	brief.Markdown = sanitizeEvidenceText(brief.Markdown)
	for i := range brief.TriggerReasons {
		brief.TriggerReasons[i] = sanitizeEvidenceText(brief.TriggerReasons[i])
	}
	for i := range brief.EvidencePointers {
		brief.EvidencePointers[i] = sanitizeEvidenceText(brief.EvidencePointers[i])
	}
	brief.Incidents = append([]Incident(nil), brief.Incidents...)
	for i := range brief.Incidents {
		brief.Incidents[i] = sanitizeIncident(brief.Incidents[i])
	}
	for i := range brief.Options {
		brief.Options[i].Label = sanitizeEvidenceText(brief.Options[i].Label)
		brief.Options[i].Title = sanitizeEvidenceText(brief.Options[i].Title)
		brief.Options[i].Summary = sanitizeEvidenceText(brief.Options[i].Summary)
		brief.Options[i].BlastRadius = sanitizeEvidenceText(brief.Options[i].BlastRadius)
		brief.Options[i].Cost = sanitizeEvidenceText(brief.Options[i].Cost)
		brief.Options[i].Reversibility = sanitizeEvidenceText(brief.Options[i].Reversibility)
	}
	brief.Markdown = RenderBriefMarkdown(brief)
	return brief
}

// RenderBriefMarkdown formats a BrainstormBrief as a concise 1-page Markdown brief.
func RenderBriefMarkdown(b BrainstormBrief) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "# %s\n\n", b.Title)
	fmt.Fprintf(&sb, "**Brief ID:** `%s`  \n", b.BriefID)
	fmt.Fprintf(&sb, "**Failure shape:** `%s` — %s  \n", b.FailureShape, b.SharedShape)
	if len(b.TriggerReasons) > 0 {
		fmt.Fprintf(&sb, "**Triggered by:** %s\n\n", strings.Join(b.TriggerReasons, "; "))
	} else {
		sb.WriteString("\n")
	}

	sb.WriteString("## Incidents & primary evidence\n\n")
	for _, inc := range b.Incidents {
		ptr := inc.Pointer
		if ptr == "" {
			ptr = inc.ID
		}
		fmt.Fprintf(&sb, "- **`%s`** (%s, `%s`): %s", inc.ID, inc.Source, ptr, inc.Title)
		if inc.Summary != "" {
			fmt.Fprintf(&sb, " — %s", inc.Summary)
		}
		sb.WriteString("\n")
	}
	sb.WriteString("\n")

	sb.WriteString("## Structural options\n\n")
	for _, opt := range b.Options {
		fmt.Fprintf(&sb, "### %s: %s\n\n", opt.Label, opt.Title)
		if opt.Summary != "" {
			fmt.Fprintf(&sb, "%s\n\n", opt.Summary)
		}
		fmt.Fprintf(&sb, "- **Blast radius:** %s\n", opt.BlastRadius)
		fmt.Fprintf(&sb, "- **Cost:** %s\n", opt.Cost)
		fmt.Fprintf(&sb, "- **Reversibility:** %s\n\n", opt.Reversibility)
	}

	sb.WriteString("## Recommendation\n\n")
	fmt.Fprintf(&sb, "%s\n\n", b.Recommendation)
	if b.WhatWouldChange != "" {
		fmt.Fprintf(&sb, "**What would change this:** %s\n\n", b.WhatWouldChange)
	}

	sb.WriteString("## Owner decision question\n\n")
	fmt.Fprintf(&sb, "%s\n", b.DecisionQuestion)
	return sb.String()
}

// EmitBrainstormBriefs persists a 1-page Brainstorm Brief for every cluster in report
// that crossed the threshold, deduplicating against already-open briefs for the same
// cluster fingerprint.
func EmitBrainstormBriefs(
	ctx context.Context,
	s *store.Store,
	cycleID string,
	report ClusterReport,
	cfg BugClassAuditConfig,
	now time.Time,
) (EmitResult, error) {
	if s == nil {
		return EmitResult{}, errors.New("loops: store is required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	res := EmitResult{
		Emitted:      []BrainstormBrief{},
		Deduplicated: []string{},
	}

	err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, c := range report.Clusters {
			if !c.ThresholdMet {
				continue
			}
			var existing int
			if err := tx.QueryRow(
				`SELECT count(*) FROM brainstorm_briefs WHERE fingerprint = ? AND status = ?`,
				c.Fingerprint, BriefStateOpen,
			).Scan(&existing); err != nil {
				return fmt.Errorf("loops: checking open briefs for %s: %w", c.Fingerprint, err)
			}
			if existing > 0 {
				res.Deduplicated = append(res.Deduplicated, c.Fingerprint)
				continue
			}

			brief, err := BuildBrainstormBrief(cycleID, c, cfg, now)
			if err != nil {
				return err
			}
			brief = sanitizeBrainstormBrief(brief)
			briefBytes, err := json.Marshal(brief)
			if err != nil {
				return fmt.Errorf("loops: encoding brief %s: %w", brief.BriefID, err)
			}

			if _, err := tx.Exec(
				`INSERT INTO brainstorm_briefs
				 (brief_id, cycle_id, fingerprint, failure_shape, title, status, incident_count, spend_share, attempt_share, brief_json, brief_markdown, decision_item_id, created_at, updated_at)
				 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?)`,
				brief.BriefID, cycleID, brief.Fingerprint, brief.FailureShape, brief.Title,
				BriefStateOpen, c.IncidentCount, c.SpendShare, c.AttemptShare,
				string(briefBytes), brief.Markdown, brief.CreatedAt, brief.CreatedAt,
			); err != nil {
				return fmt.Errorf("loops: inserting brainstorm brief: %w", err)
			}

			evPayload, _ := json.Marshal(map[string]any{
				"brief_id":       brief.BriefID,
				"cycle_id":       cycleID,
				"fingerprint":    brief.Fingerprint,
				"failure_shape":  brief.FailureShape,
				"incident_count": c.IncidentCount,
			})
			briefID := brief.BriefID
			if _, err := tx.Append(event.Event{
				At:         now,
				Kind:       EventBriefEmitted,
				ObjectType: "brainstorm_brief",
				ObjectID:   &briefID,
				Payload:    evPayload,
			}); err != nil {
				return fmt.Errorf("loops: appending brief event: %w", err)
			}
			readyPayload, _ := json.Marshal(map[string]any{
				"brief_id":          brief.BriefID,
				"cycle_id":          cycleID,
				"fingerprint":       brief.Fingerprint,
				"failure_shape":     brief.FailureShape,
				"title":             brief.Title,
				"incident_count":    c.IncidentCount,
				"spend_share":       c.SpendShare,
				"attempt_share":     c.AttemptShare,
				"decision_question": brief.DecisionQuestion,
			})
			if _, err := tx.Append(event.Event{
				At:         now,
				Kind:       EventBriefReady,
				ObjectType: "brainstorm_brief",
				ObjectID:   &briefID,
				Payload:    readyPayload,
			}); err != nil {
				return fmt.Errorf("loops: appending brief-ready event: %w", err)
			}
			res.Emitted = append(res.Emitted, brief)
		}
		return nil
	})
	if err != nil {
		return EmitResult{}, err
	}
	return res, nil
}

// ListBrainstormBriefs returns persisted Brainstorm Briefs, optionally filtered by status.
func ListBrainstormBriefs(ctx context.Context, s *store.Store, status string, limit int) ([]BrainstormBrief, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []BrainstormBrief
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		var (
			rows *sql.Rows
			err  error
		)
		if status != "" {
			rows, err = r.Query(
				`SELECT brief_json FROM brainstorm_briefs WHERE status = ? ORDER BY created_at DESC, brief_id DESC LIMIT ?`,
				status, limit,
			)
		} else {
			rows, err = r.Query(
				`SELECT brief_json FROM brainstorm_briefs ORDER BY created_at DESC, brief_id DESC LIMIT ?`,
				limit,
			)
		}
		if err != nil {
			return fmt.Errorf("loops: listing brainstorm briefs: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var b BrainstormBrief
			if err := json.Unmarshal([]byte(raw), &b); err != nil {
				return fmt.Errorf("loops: decoding brainstorm brief: %w", err)
			}
			out = append(out, b)
		}
		return rows.Err()
	})
	return out, err
}

// RunBugClassAudit executes a complete bug-class-audit cycle: start -> scan/cluster ->
// emit briefs -> record evidence -> verify -> close.
func RunBugClassAudit(
	ctx context.Context,
	s *store.Store,
	cfg Config,
	input *ScanInput,
	actor string,
	now time.Time,
) (AuditRunResult, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if actor == "" {
		actor = "tillr-audit"
	}
	var bugCfg BugClassAuditConfig
	if cfg.BugClassAudit != nil {
		bugCfg = *cfg.BugClassAudit
	}
	eff := effectiveBugClassConfig(bugCfg)

	var scanIn ScanInput
	if input != nil {
		scanIn = *input
	} else {
		winDur, err := time.ParseDuration(eff.Window)
		if err != nil || winDur <= 0 {
			winDur = DefaultAuditWindow
		}
		scanIn, err = ScanStoreIncidents(ctx, s, now.Add(-winDur), now)
		if err != nil {
			return AuditRunResult{}, err
		}
	}

	cycle, err := startOrResumeCycle(ctx, s, cfg, json.RawMessage(`{}`), now)
	if err != nil {
		return AuditRunResult{}, err
	}

	report := ClusterIncidents(scanIn, eff)
	emitRes, err := EmitBrainstormBriefs(ctx, s, cycle.CycleID, report, eff, now)
	if err != nil {
		return AuditRunResult{}, err
	}

	scanPayload, err := json.Marshal(report)
	if err != nil {
		return AuditRunResult{}, err
	}
	scanPayload, err = sanitizeEvidencePayload(scanPayload)
	if err != nil {
		return AuditRunResult{}, err
	}
	if _, err := RecordEvidence(ctx, s, cycle.CycleID, "cluster_scan", scanPayload, now); err != nil {
		return AuditRunResult{}, err
	}

	for _, b := range emitRes.Emitted {
		bp, err := json.Marshal(b)
		if err != nil {
			return AuditRunResult{}, err
		}
		bp, err = sanitizeEvidencePayload(bp)
		if err != nil {
			return AuditRunResult{}, err
		}
		if _, err := RecordEvidence(ctx, s, cycle.CycleID, "brainstorm_brief", bp, now); err != nil {
			return AuditRunResult{}, err
		}
	}

	verifyRes, err := CloseCycle(ctx, s, cycle.CycleID, actor, now)
	if err != nil {
		return AuditRunResult{Cycle: cycle, Report: report, EmitResult: emitRes, Verify: verifyRes}, err
	}
	cycle.State = verifyRes.State
	return AuditRunResult{
		Cycle:      cycle,
		Report:     report,
		EmitResult: emitRes,
		Verify:     verifyRes,
	}, nil
}

func makeBriefID(fingerprint string, createdAt int64) string {
	h := sha256.New()
	h.Write([]byte(fingerprint))
	h.Write([]byte(fmt.Sprintf(":%d", createdAt)))
	return "brief-" + hex.EncodeToString(h.Sum(nil))[:10]
}
