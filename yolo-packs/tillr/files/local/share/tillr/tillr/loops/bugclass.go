package loops

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// Default thresholds for bug-class-audit (D-CAL3).
const (
	DefaultAuditWindow     = 7 * 24 * time.Hour
	DefaultMinIncidents    = 3
	DefaultMinSpendShare   = 0.15
	DefaultMinAttemptShare = 0.15
)

// Incident is one defect, alert, direct fix commit, or handoff evaluated by bug-class-audit.
type Incident struct {
	ID           string   `json:"id"`
	Source       string   `json:"source"` // "item", "alert", "commit", "handoff"
	Title        string   `json:"title"`
	Summary      string   `json:"summary"`
	Tags         []string `json:"tags,omitempty"`
	FailureShape string   `json:"failure_shape,omitempty"`
	OccurredAt   int64    `json:"occurred_at"`
	SpendUSD     float64  `json:"spend_usd,omitempty"`
	Attempts     int      `json:"attempts,omitempty"`
	Pointer      string   `json:"pointer"`
}

// sanitizeEvidenceText removes durable-workspace citations before incident-derived
// data enters briefs or audit evidence. Stable IDs and pointers are retained as IDs.
func sanitizeEvidenceText(s string) string {
	s = strings.ReplaceAll(s, "$YOLO_DURABLE_DIR", "[durable-path-redacted]")
	const scratchPrefix = ".yolo/durable/"
	for {
		i := strings.Index(s, scratchPrefix)
		if i < 0 {
			break
		}
		end := len(s)
		for j := i + len(scratchPrefix); j < len(s); j++ {
			b := s[j]
			if b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == ',' || b == ';' || b == ')' || b == ']' || b == '}' || b == '"' || b == '\'' {
				end = j
				break
			}
		}
		s = s[:i] + "[durable-path-redacted]" + s[end:]
	}
	return s
}

func sanitizeIncident(in Incident) Incident {
	out := in
	out.Source = sanitizeEvidenceText(in.Source)
	out.Title = sanitizeEvidenceText(in.Title)
	out.Summary = sanitizeEvidenceText(in.Summary)
	out.FailureShape = sanitizeEvidenceText(in.FailureShape)
	out.Pointer = sanitizeEvidenceText(in.Pointer)
	out.Tags = append([]string(nil), in.Tags...)
	for i := range out.Tags {
		out.Tags[i] = sanitizeEvidenceText(out.Tags[i])
	}
	return out
}

// sanitizeEvidencePayload defensively sanitizes every string in a JSON evidence object.
func sanitizeEvidencePayload(payload json.RawMessage) (json.RawMessage, error) {
	var value any
	if err := json.Unmarshal(payload, &value); err != nil {
		return nil, err
	}
	var sanitize func(any) any
	sanitize = func(v any) any {
		switch x := v.(type) {
		case string:
			return sanitizeEvidenceText(x)
		case []any:
			for i := range x {
				x[i] = sanitize(x[i])
			}
			return x
		case map[string]any:
			for k, v2 := range x {
				x[k] = sanitize(v2)
			}
			return x
		default:
			return v
		}
	}
	return json.Marshal(sanitize(value))
}

// ScanInput is the bounded window of incidents and aggregate spend/attempts fed to ClusterIncidents.
type ScanInput struct {
	WindowStart   int64      `json:"window_start"`
	WindowEnd     int64      `json:"window_end"`
	TotalSpendUSD float64    `json:"total_spend_usd"`
	TotalAttempts int        `json:"total_attempts"`
	Incidents     []Incident `json:"incidents"`
}

// Cluster is one group of incidents sharing a structural failure shape.
type Cluster struct {
	Fingerprint    string     `json:"fingerprint"`
	FailureShape   string     `json:"failure_shape"`
	ShapeName      string     `json:"shape_name"`
	Description    string     `json:"description"`
	IncidentCount  int        `json:"incident_count"`
	SpendUSD       float64    `json:"spend_usd"`
	SpendShare     float64    `json:"spend_share"`
	Attempts       int        `json:"attempts"`
	AttemptShare   float64    `json:"attempt_share"`
	ThresholdMet   bool       `json:"threshold_met"`
	TriggerReasons []string   `json:"trigger_reasons,omitempty"`
	Incidents      []Incident `json:"incidents"`
}

// ClusterReport is the output of ClusterIncidents and the payload of cluster_scan evidence.
type ClusterReport struct {
	WindowStart   int64     `json:"window_start"`
	WindowEnd     int64     `json:"window_end"`
	TotalSpendUSD float64   `json:"total_spend_usd"`
	TotalAttempts int       `json:"total_attempts"`
	Clusters      []Cluster `json:"clusters"`
}

// DefaultFailureShapes returns the five built-in structural failure shapes.
func DefaultFailureShapes() []FailureShapeRule {
	return []FailureShapeRule{
		{
			ID:          "routing-self-loop",
			Name:        "Routing self-loops & terminal hijacks",
			Description: "Scattered if/switch state transitions without a static self-loop progress witness or terminal immutability guard.",
			MatchTags:   []string{"routing-self-loop", "self-loop", "terminal-hijack"},
			MatchAny: []string{
				"self-loop", "prepareownerquestion", "reopenedafterrun", "stateinprogress",
				"terminal hijack", "settlement hijack", "stale base", "frozen design seat",
				"routing loop", "unbounded loop", "triage-failed", "alert settlement",
			},
			DefaultOptions: []BriefOption{
				{
					Label:         "Option A",
					Title:         "Declarative .sm transition specs + compile-time Go Handlers/Step() router (statemap)",
					Summary:       "Model routing state machines declaratively and statically verify self-loop progress witnesses and terminal immutability at build time.",
					BlastRadius:   "Medium (replaces hand-rolled routing switches in drain/triage)",
					Cost:          "Medium (1-2 slices per state machine)",
					Reversibility: "High (generated routers sit behind existing entry points)",
				},
				{
					Label:         "Option B",
					Title:         "Runtime progress-witness wrapper on every decide()/finish*() transition",
					Summary:       "Require every routing handler to emit a monotonic progress digest and halt on identical (state, actor, input_digest) repeats.",
					BlastRadius:   "Low-Medium (wraps existing routing call sites)",
					Cost:          "Low (single shared wrapper + unit tests)",
					Reversibility: "High (additive guard layer)",
				},
				{
					Label:         "Option C",
					Title:         "SQLite trigger guards on terminal state columns only",
					Summary:       "Add database triggers refusing updates out of terminal states without changing Go routing logic.",
					BlastRadius:   "Low (schema-only enforcement)",
					Cost:          "Low (migration + trigger tests)",
					Reversibility: "High (triggers are droppable), but leaves non-terminal self-loops unguarded",
				},
			},
			DefaultRecommendation: "Option A for high-churn routers (alert triage, planner dispatch, reopen) paired with Option B's runtime witness until all routers migrate to .sm specs.",
			WhatWouldChange:       "If statemap adoption is paused or deferred, adopt Option B across all drain routers immediately.",
			DecisionQuestion:      "Should we migrate the routing state machines to declarative .sm specs (Option A), add a runtime progress-witness wrapper first (Option B), or limit enforcement to SQLite terminal triggers (Option C)?",
		},
		{
			ID:          "subprocess-env-leak",
			Name:        "Subprocess env/PATH leaks",
			Description: "Ad-hoc cmd.Env and PATH assembly across separate pi-* and lane launchers instead of one canonical environment constructor.",
			MatchTags:   []string{"subprocess-env-leak", "env-leak", "path-leak"},
			MatchAny: []string{
				"cmd.env", "env/path", "env leak", "path leak",
				"tillr_trace_dir", "--no-session", "sibling-binary", "sibling binary",
				"lane shim", "pi-compact", "harness env", "subprocess env",
			},
			DefaultOptions: []BriefOption{
				{
					Label:         "Option A",
					Title:         "Single typed SubprocessEnvSpec builder enforced by TestArchitecture",
					Summary:       "Route every pi-* and lane exec.Cmd through one canonical SubprocessEnvSpec constructor and forbid raw cmd.Env assembly in architecture tests.",
					BlastRadius:   "Medium (touches all subprocess launcher call sites)",
					Cost:          "Low-Medium (1 builder package + AST architecture test)",
					Reversibility: "High (pure Go refactor)",
				},
				{
					Label:         "Option B",
					Title:         "Hermetic launcher wrapper binary injecting harness env at exec time",
					Summary:       "Invoke all agent/helper subprocesses through a thin wrapper binary that normalizes PATH and required TILLR_* env vars.",
					BlastRadius:   "Medium-High (adds a runtime wrapper hop for every spawn)",
					Cost:          "Medium (new binary + packaging + roll)",
					Reversibility: "Medium (requires rolling out wrapper across lanes)",
				},
				{
					Label:         "Option C",
					Title:         "Per-command CI smoke tests asserting required env keys",
					Summary:       "Keep current launcher code and add smoke tests checking env propagation for each known pi-* binary.",
					BlastRadius:   "Low (tests only)",
					Cost:          "Low (test additions), but new commands can still regress",
					Reversibility: "High",
				},
			},
			DefaultRecommendation: "Option A: a single typed SubprocessEnvSpec builder enforced by TestArchitecture makes ad-hoc env/PATH omission impossible for both existing and future launchers.",
			WhatWouldChange:       "If non-Go launchers also spawn pi-* subprocesses, pair Option A with Option B's wrapper binary.",
			DecisionQuestion:      "Should we enforce a single typed SubprocessEnvSpec builder via TestArchitecture (Option A), introduce a hermetic launcher wrapper binary (Option B), or rely on per-command smoke tests (Option C)?",
		},
		{
			ID:          "stale-field-read",
			Name:        "Stale or retired field/state reads",
			Description: "Readers still branch on retired column values or legacy state names that writers no longer emit.",
			MatchTags:   []string{"stale-field-read", "retired-field"},
			MatchAny: []string{
				"stale field", "retired field", "retired state", "deprecated field",
				"legacy column", "obsolete state", "dead constant", "never written",
			},
			DefaultOptions: []BriefOption{
				{
					Label:         "Option A",
					Title:         "Delete retired constants/columns and add static linter for retired names",
					Summary:       "Remove retired enum constants from shared packages and fail CI if any reader references a retired state or column.",
					BlastRadius:   "Low-Medium (compile-time cleanup of stale readers)",
					Cost:          "Low (single pass + check)",
					Reversibility: "High",
				},
				{
					Label:         "Option B",
					Title:         "Generated schema/state enum contract checked against SQLite migrations",
					Summary:       "Generate valid state constants from the charter/schema definition so retired names fail compilation automatically.",
					BlastRadius:   "Medium (introduces codegen step)",
					Cost:          "Medium",
					Reversibility: "Medium",
				},
			},
			DefaultRecommendation: "Option A immediately to eliminate current retired-state branches, followed by Option B as charters stabilize.",
			WhatWouldChange:       "If multiple external tools read the SQLite store directly, keep a compatibility view while enforcing Option A in Go.",
			DecisionQuestion:      "Should we delete retired state/field constants and add a static check (Option A), or generate state enums directly from schema definitions (Option B)?",
		},
		{
			ID:          "concurrency-stampede",
			Name:        "Concurrency stampedes & lock contention",
			Description: "Uncoordinated parallel workers or pollers contend on shared SQLite locks, berths, or external probes without single-flight coordination.",
			MatchTags:   []string{"concurrency-stampede", "stampede", "lock-contention"},
			MatchAny: []string{
				"stampede", "thundering herd", "lock contention", "sqlite_busy",
				"concurrent dispatch", "duplicate claim", "race condition", "busy timeout",
			},
			DefaultOptions: []BriefOption{
				{
					Label:         "Option A",
					Title:         "Single-flight coordinator + bounded concurrency semaphore per resource",
					Summary:       "Coalesce duplicate concurrent work by key and enforce explicit concurrency caps at the admission boundary.",
					BlastRadius:   "Medium (centralizes admission control)",
					Cost:          "Low-Medium",
					Reversibility: "High",
				},
				{
					Label:         "Option B",
					Title:         "Jittered backoff and lease-epoch fencing on contending writers",
					Summary:       "Keep decentralized callers but enforce monotonic lease epochs and jittered retry windows.",
					BlastRadius:   "Low",
					Cost:          "Low",
					Reversibility: "High",
				},
			},
			DefaultRecommendation: "Option A at the drain/store admission boundary so contending bursts coalesce instead of retrying in lockstep.",
			WhatWouldChange:       "If contention is strictly cross-process rather than in-process, combine Option A with Option B's lease-epoch fencing.",
			DecisionQuestion:      "Should we add single-flight admission control (Option A) or rely on jittered backoff with lease-epoch fencing (Option B)?",
		},
		{
			ID:          "spec-vs-code-drift",
			Name:        "Spec-vs-code and reference drift",
			Description: "Design documents, transition references, or JSON schemas diverge silently from live Go implementations.",
			MatchTags:   []string{"spec-vs-code-drift", "doc-drift", "schema-drift"},
			MatchAny: []string{
				"spec-vs-code", "doc-vs-code", "spec drift", "doc drift", "schema drift",
				"reference mismatch", "statemap drift", "out of sync with doc",
			},
			DefaultOptions: []BriefOption{
				{
					Label:         "Option A",
					Title:         "Gate-enforced --check generation from single source-of-truth specs",
					Summary:       "Run statemap/schema --check in the fast gate so any code or doc change that drifts from the spec fails before landing.",
					BlastRadius:   "Low-Medium (adds fast gate check)",
					Cost:          "Low",
					Reversibility: "High",
				},
				{
					Label:         "Option B",
					Title:         "Scheduled weekly deep-dive-audit loop filing deduplicated drift items",
					Summary:       "Detect drift asynchronously via deep-dive-audit rather than blocking every commit in the gate.",
					BlastRadius:   "Low",
					Cost:          "Low",
					Reversibility: "High",
				},
			},
			DefaultRecommendation: "Option A for machine-checkable specs (.sm, JSON schemas) and Option B for prose-heavy design references.",
			WhatWouldChange:       "If gate latency budgets are tight, run Option A only when touched packages own a spec file.",
			DecisionQuestion:      "Should we enforce spec-vs-code parity in the fast gate via --check (Option A) or audit drift asynchronously on a schedule (Option B)?",
		},
	}
}

// DefaultBugClassAuditConfig returns the default D-CAL3 configuration.
func DefaultBugClassAuditConfig() BugClassAuditConfig {
	return BugClassAuditConfig{
		Window:          "168h",
		MinIncidents:    DefaultMinIncidents,
		MinSpendShare:   DefaultMinSpendShare,
		MinAttemptShare: DefaultMinAttemptShare,
		FailureShapes:   DefaultFailureShapes(),
	}
}

func effectiveBugClassConfig(cfg BugClassAuditConfig) BugClassAuditConfig {
	if cfg.Window == "" {
		cfg.Window = "168h"
	}
	if cfg.MinIncidents <= 0 {
		cfg.MinIncidents = DefaultMinIncidents
	}
	if cfg.MinSpendShare <= 0 {
		cfg.MinSpendShare = DefaultMinSpendShare
	}
	if cfg.MinAttemptShare <= 0 {
		cfg.MinAttemptShare = DefaultMinAttemptShare
	}
	if len(cfg.FailureShapes) == 0 {
		cfg.FailureShapes = DefaultFailureShapes()
	}
	return cfg
}

// ClusterIncidents groups incidents by structural failure shape and flags
// clusters that cross the configured incident-count or spend/attempt-share bar.
func ClusterIncidents(input ScanInput, cfg BugClassAuditConfig) ClusterReport {
	eff := effectiveBugClassConfig(cfg)

	shapeByID := make(map[string]FailureShapeRule, len(eff.FailureShapes))
	for _, s := range eff.FailureShapes {
		shapeByID[s.ID] = s
	}

	// Filter to window and deduplicate by incident ID.
	seenIDs := map[string]bool{}
	var inWindow []Incident
	var sumSpend float64
	var sumAttempts int
	for _, inc := range input.Incidents {
		if inc.ID == "" || seenIDs[inc.ID] {
			continue
		}
		if input.WindowStart > 0 && inc.OccurredAt > 0 && inc.OccurredAt < input.WindowStart {
			continue
		}
		if input.WindowEnd > 0 && inc.OccurredAt > 0 && inc.OccurredAt > input.WindowEnd {
			continue
		}
		seenIDs[inc.ID] = true
		inc = sanitizeIncident(inc)
		inWindow = append(inWindow, inc)
		sumSpend += inc.SpendUSD
		sumAttempts += inc.Attempts
	}

	totalSpend := input.TotalSpendUSD
	if sumSpend > totalSpend {
		totalSpend = sumSpend
	}
	totalAttempts := input.TotalAttempts
	if sumAttempts > totalAttempts {
		totalAttempts = sumAttempts
	}

	grouped := map[string][]Incident{}
	for _, inc := range inWindow {
		shapeID := classifyIncident(inc, eff.FailureShapes, shapeByID)
		if shapeID == "" {
			continue
		}
		grouped[shapeID] = append(grouped[shapeID], inc)
	}

	clusters := make([]Cluster, 0, len(grouped))
	for shapeID, members := range grouped {
		sort.Slice(members, func(i, j int) bool {
			if members[i].OccurredAt != members[j].OccurredAt {
				return members[i].OccurredAt < members[j].OccurredAt
			}
			return members[i].ID < members[j].ID
		})
		var spend float64
		var attempts int
		for _, m := range members {
			spend += m.SpendUSD
			attempts += m.Attempts
		}
		var spendShare, attemptShare float64
		if totalSpend > 0 {
			spendShare = spend / totalSpend
		}
		if totalAttempts > 0 {
			attemptShare = float64(attempts) / float64(totalAttempts)
		}

		var reasons []string
		if len(members) >= eff.MinIncidents {
			reasons = append(reasons, fmt.Sprintf("incidents>=%d (%d)", eff.MinIncidents, len(members)))
		}
		if eff.MinSpendShare > 0 && spendShare >= eff.MinSpendShare {
			reasons = append(reasons, fmt.Sprintf("spend_share>=%.0f%% (%.1f%%)", eff.MinSpendShare*100, spendShare*100))
		}
		if eff.MinAttemptShare > 0 && attemptShare >= eff.MinAttemptShare {
			reasons = append(reasons, fmt.Sprintf("attempt_share>=%.0f%% (%.1f%%)", eff.MinAttemptShare*100, attemptShare*100))
		}

		rule := shapeByID[shapeID]
		name := rule.Name
		if name == "" {
			name = shapeID
		}
		desc := rule.Description
		if desc == "" {
			desc = fmt.Sprintf("Recurring incidents classified under %s.", shapeID)
		}

		clusters = append(clusters, Cluster{
			Fingerprint:    "shape:" + shapeID,
			FailureShape:   shapeID,
			ShapeName:      name,
			Description:    desc,
			IncidentCount:  len(members),
			SpendUSD:       spend,
			SpendShare:     spendShare,
			Attempts:       attempts,
			AttemptShare:   attemptShare,
			ThresholdMet:   len(reasons) > 0,
			TriggerReasons: reasons,
			Incidents:      members,
		})
	}

	sort.Slice(clusters, func(i, j int) bool {
		if clusters[i].ThresholdMet != clusters[j].ThresholdMet {
			return clusters[i].ThresholdMet
		}
		if clusters[i].IncidentCount != clusters[j].IncidentCount {
			return clusters[i].IncidentCount > clusters[j].IncidentCount
		}
		if clusters[i].SpendShare != clusters[j].SpendShare {
			return clusters[i].SpendShare > clusters[j].SpendShare
		}
		return clusters[i].FailureShape < clusters[j].FailureShape
	})

	return ClusterReport{
		WindowStart:   input.WindowStart,
		WindowEnd:     input.WindowEnd,
		TotalSpendUSD: totalSpend,
		TotalAttempts: totalAttempts,
		Clusters:      clusters,
	}
}

func classifyIncident(inc Incident, rules []FailureShapeRule, byID map[string]FailureShapeRule) string {
	if inc.FailureShape != "" {
		if _, ok := byID[inc.FailureShape]; ok {
			return inc.FailureShape
		}
		return inc.FailureShape
	}
	haystack := strings.ToLower(inc.Title + " " + inc.Summary + " " + strings.Join(inc.Tags, " "))
	tagSet := map[string]bool{}
	for _, t := range inc.Tags {
		tagSet[strings.ToLower(strings.TrimSpace(t))] = true
	}

	bestID := ""
	bestScore := 0
	for _, rule := range rules {
		score := 0
		for _, tag := range rule.MatchTags {
			if tagSet[strings.ToLower(tag)] {
				score += 3
			}
		}
		for _, kw := range rule.MatchAny {
			if kw != "" && strings.Contains(haystack, strings.ToLower(kw)) {
				score++
			}
		}
		if score > bestScore {
			bestScore = score
			bestID = rule.ID
		}
	}
	return bestID
}

// ScanStoreIncidents reads items, alert_episodes, and runs spend/attempts from s
// within [windowStart, windowEnd]. Missing optional tables are skipped cleanly.
func ScanStoreIncidents(ctx context.Context, s *store.Store, windowStart, windowEnd time.Time) (ScanInput, error) {
	if s == nil {
		return ScanInput{}, fmt.Errorf("loops: store is required")
	}
	ws := windowStart.UnixMilli()
	we := windowEnd.UnixMilli()
	in := ScanInput{
		WindowStart: ws,
		WindowEnd:   we,
	}

	err := s.ReadTx(ctx, func(r *store.Reader) error {
		spendByItem := map[string]float64{}
		attemptsByItem := map[string]int{}

		if tableExists(r, "runs") {
			hasCost := columnExistsReader(r, "runs", "usage_cost_usd")
			var rows *sql.Rows
			var err error
			if hasCost {
				rows, err = r.Query(
					`SELECT COALESCE(item_id, ''), COALESCE(usage_cost_usd, 0), started_at FROM runs WHERE started_at >= ? AND started_at <= ?`,
					ws, we,
				)
			} else {
				rows, err = r.Query(
					`SELECT COALESCE(item_id, ''), 0.0, started_at FROM runs WHERE started_at >= ? AND started_at <= ?`,
					ws, we,
				)
			}
			if err != nil {
				return fmt.Errorf("loops: scanning runs: %w", err)
			}
			defer rows.Close()
			for rows.Next() {
				var itemID string
				var cost float64
				var startedAt int64
				if err := rows.Scan(&itemID, &cost, &startedAt); err != nil {
					return err
				}
				in.TotalAttempts++
				in.TotalSpendUSD += cost
				if itemID != "" {
					spendByItem[itemID] += cost
					attemptsByItem[itemID]++
				}
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}

		if tableExists(r, "items") {
			rows, err := r.Query(
				`SELECT item_id, title, COALESCE(task, ''), COALESCE(finding, ''), COALESCE(kind, ''), updated_at
				 FROM items WHERE updated_at >= ? AND updated_at <= ?`,
				ws, we,
			)
			if err != nil {
				return fmt.Errorf("loops: scanning items: %w", err)
			}
			defer rows.Close()
			for rows.Next() {
				var id, title, task, finding, kind string
				var updatedAt int64
				if err := rows.Scan(&id, &title, &task, &finding, &kind, &updatedAt); err != nil {
					return err
				}
				summary := strings.TrimSpace(finding)
				if summary == "" {
					summary = strings.TrimSpace(task)
				}
				var tags []string
				if kind != "" {
					tags = append(tags, kind)
				}
				in.Incidents = append(in.Incidents, Incident{
					ID:         id,
					Source:     "item",
					Title:      title,
					Summary:    summary,
					Tags:       tags,
					OccurredAt: updatedAt,
					SpendUSD:   spendByItem[id],
					Attempts:   attemptsByItem[id],
					Pointer:    "item:" + id,
				})
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}

		if tableExists(r, "alert_episodes") {
			hasCause := columnExistsReader(r, "alert_episodes", "investigation_cause")
			hasOpened := columnExistsReader(r, "alert_episodes", "opened_at")
			var query string
			if hasCause && hasOpened {
				query = `SELECT alert_id, rule_id, subject_key, COALESCE(investigation_cause, ''), opened_at FROM alert_episodes WHERE opened_at >= ? AND opened_at <= ?`
			} else if hasOpened {
				query = `SELECT alert_id, rule_id, subject_key, '', opened_at FROM alert_episodes WHERE opened_at >= ? AND opened_at <= ?`
			} else {
				query = `SELECT alert_id, rule_id, subject_key, '', 0 FROM alert_episodes`
			}
			var rows *sql.Rows
			var err error
			if hasOpened {
				rows, err = r.Query(query, ws, we)
			} else {
				rows, err = r.Query(query)
			}
			if err != nil {
				return fmt.Errorf("loops: scanning alert_episodes: %w", err)
			}
			defer rows.Close()
			for rows.Next() {
				var alertID, ruleID, subjectKey, cause string
				var openedAt int64
				if err := rows.Scan(&alertID, &ruleID, &subjectKey, &cause, &openedAt); err != nil {
					return err
				}
				in.Incidents = append(in.Incidents, Incident{
					ID:         alertID,
					Source:     "alert",
					Title:      fmt.Sprintf("alert %s on %s", ruleID, subjectKey),
					Summary:    cause,
					Tags:       []string{ruleID},
					OccurredAt: openedAt,
					Pointer:    "alert:" + alertID,
				})
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}

		return nil
	})
	return in, err
}

func columnExistsReader(r *store.Reader, table, col string) bool {
	var n int
	err := r.QueryRow(`SELECT count(*) FROM pragma_table_info(?) WHERE name = ?`, table, col).Scan(&n)
	return err == nil && n > 0
}
