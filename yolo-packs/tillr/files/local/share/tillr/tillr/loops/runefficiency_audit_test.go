package loops

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func runEfficiencyTestConfig(t *testing.T) Config {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "config", "tillr", "loops", "run-efficiency-audit.json"))
	if err != nil {
		t.Fatalf("reading run-efficiency-audit.json: %v", err)
	}
	cfg, err := LoadConfigBytes(raw)
	if err != nil {
		t.Fatalf("LoadConfigBytes: %v", err)
	}
	return cfg
}

// runEfficiencyMetrics builds a window_metrics payload whose runs_analyzed is the raw JSON value.
func runEfficiencyMetrics(runsRaw string) string {
	return `{"window_start_run_id":"run-a","window_end_run_id":"run-z","runs_analyzed":` + runsRaw +
		`,"total_spend_usd":1.25,"top_bash_hotspots":[],"timeout_count":0,"churn_items":[]}`
}

const runEfficiencyFinding = `{"scope":"self","target_project":"tillr","dedupe_key":"k1","summary":"trim churn",` +
	`"evidence":{"runs":12,"seconds":40},"estimated_savings":"5s","disposition":"route"}`

// runEfficiencyCycle starts a cycle, records the three run-efficiency evidence kinds, and
// returns the cycle ID. The trigger is manual when manual is set.
func runEfficiencyCycle(t *testing.T, s *store.Store, cfg Config, manual bool, metrics, packet, receipts string) string {
	t.Helper()
	ctx := context.Background()
	trigger := json.RawMessage(`{}`)
	if manual {
		trigger = json.RawMessage(`{"invocation":"manual"}`)
	}
	cycle, err := StartCycle(ctx, s, cfg, trigger, time.Now().UTC())
	if err != nil {
		t.Fatalf("StartCycle: %v", err)
	}
	for kind, payload := range map[string]string{"window_metrics": metrics, "findings_packet": packet, "routing_receipts": receipts} {
		if _, err := RecordEvidence(ctx, s, cycle.CycleID, kind, json.RawMessage(payload), time.Time{}); err != nil {
			t.Fatalf("RecordEvidence %s: %v", kind, err)
		}
	}
	return cycle.CycleID
}

func TestRunEfficiencyStartCycleAdmitsOneConcurrentWinner(t *testing.T) {
	cfg := runEfficiencyTestConfig(t)
	s := openTestStore(t)
	ctx := context.Background()

	const starts = 2
	var wg sync.WaitGroup
	cycles := make([]Cycle, starts)
	errs := make([]error, starts)
	start := make(chan struct{})
	for i := range starts {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			cycles[i], errs[i] = StartCycle(ctx, s, cfg, json.RawMessage(`{}`), time.Now().UTC())
		}(i)
	}
	close(start)
	wg.Wait()

	var winner Cycle
	wins := 0
	for i, err := range errs {
		if err == nil {
			wins++
			winner = cycles[i]
		}
	}
	if wins != 1 {
		t.Fatalf("concurrent starts admitted %d cycles, want exactly 1 (errs=%v)", wins, errs)
	}
	for _, err := range errs {
		if err == nil {
			continue
		}
		var active *CycleAlreadyOpenError
		if !errors.As(err, &active) || active.CycleID != winner.CycleID {
			t.Fatalf("loser error = %v, want cycle-already-open naming %s", err, winner.CycleID)
		}
		if !strings.Contains(err.Error(), CycleAlreadyOpenCode) {
			t.Fatalf("loser error %q lacks the %s code", err, CycleAlreadyOpenCode)
		}
	}

	if err := EscalateCycle(ctx, s, winner.CycleID, "operator", "test escalation", time.Now().UTC()); err != nil {
		t.Fatalf("EscalateCycle: %v", err)
	}
	if _, err := StartCycle(ctx, s, cfg, json.RawMessage(`{}`), time.Now().UTC()); err != nil {
		t.Fatalf("start after escalation: %v", err)
	}
}

func TestRunEfficiencyManualZeroRunCloseEmitsNoChange(t *testing.T) {
	cfg := runEfficiencyTestConfig(t)
	s := openTestStore(t)
	ctx := context.Background()
	cycleID := runEfficiencyCycle(t, s, cfg, true,
		runEfficiencyMetrics("0"),
		`{"outcome":"no-change","no_change_reason":"no completed runs in window","findings":[]}`,
		`{"receipts":[]}`)
	if _, err := CloseCycle(ctx, s, cycleID, "operator", time.Now().UTC()); err != nil {
		t.Fatalf("zero-run manual close refused: %v", err)
	}
	var payload string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind = ? ORDER BY seq DESC LIMIT 1`, EventCycleClosed).Scan(&payload)
	}); err != nil {
		t.Fatalf("reading loop.cycle.closed: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(payload), &got); err != nil {
		t.Fatalf("decoding closed payload: %v", err)
	}
	if got["loop_id"] != cfg.ID || got["outcome"] != "no-change" {
		t.Fatalf("loop.cycle.closed payload = %s, want loop_id %q and outcome no-change", payload, cfg.ID)
	}
}

func TestRunEfficiencyCloseRefusesMalformedOrUnsupportedPackets(t *testing.T) {
	cfg := runEfficiencyTestConfig(t)
	noChange := `{"outcome":"no-change","no_change_reason":"no completed runs in window","findings":[]}`
	actionable := `{"outcome":"findings-routed","findings":[` + runEfficiencyFinding + `]}`
	filed := `{"receipts":[{"dedupe_key":"k1","action":"filed","destination":"tillr-item","external_id":"item-9","status":"filed"}]}`

	cases := []struct {
		name    string
		manual  bool
		metrics string
		packet  string
		recs    string
		brief   string // optional SQL seeded for this cycle; %[1]s is the cycle ID
		want    bool   // true when close must succeed
	}{
		{name: "malformed runs_analyzed on manual fresh store", manual: true,
			metrics: runEfficiencyMetrics(`"not a count"`), packet: `{"outcome":"no-change","no_change_reason":"no completed runs in window","findings":{}}`, recs: `{"receipts":[]}`},
		{name: "non-object findings on manual fresh store", manual: true,
			metrics: runEfficiencyMetrics("0"), packet: `{"outcome":"no-change","no_change_reason":"no completed runs in window","findings":{}}`, recs: `{"receipts":[]}`},
		{name: "automated zero-run window", metrics: runEfficiencyMetrics("0"), packet: noChange, recs: `{"receipts":[]}`},
		{name: "empty findings without reason", metrics: runEfficiencyMetrics("5"),
			packet: `{"outcome":"no-change","findings":[]}`, recs: `{"receipts":[]}`},
		{name: "finding without receipt", metrics: runEfficiencyMetrics("5"), packet: actionable, recs: `{"receipts":[]}`},
		{name: "finding without quantitative evidence", metrics: runEfficiencyMetrics("5"),
			packet: `{"outcome":"findings-routed","findings":[{"scope":"self","target_project":"tillr","dedupe_key":"k1","summary":"s","evidence":"none","estimated_savings":"5s","disposition":"route"}]}`,
			recs:   filed},
		{name: "filed receipt with failure status", metrics: runEfficiencyMetrics("5"), packet: actionable,
			recs: `{"receipts":[{"dedupe_key":"k1","action":"filed","destination":"tillr-item","external_id":"item-9","status":"filing-failed"}]}`},
		{name: "filed receipt without external_id", metrics: runEfficiencyMetrics("5"), packet: actionable,
			recs: `{"receipts":[{"dedupe_key":"k1","action":"filed","destination":"tillr-item","status":"filed"}]}`},
		{name: "recorded-in-brief without brief entry", metrics: runEfficiencyMetrics("5"), packet: actionable,
			recs: `{"receipts":[{"dedupe_key":"k1","action":"recorded-in-brief","brief_id":"b1","status":"sink-failed"}]}`},
		{name: "recorded-in-brief from another cycle", metrics: runEfficiencyMetrics("5"), packet: actionable,
			recs:  `{"receipts":[{"dedupe_key":"k1","action":"recorded-in-brief","brief_id":"b1","status":"sink-failed"}]}`,
			brief: `INSERT INTO brainstorm_briefs (brief_id, cycle_id, fingerprint, failure_shape, title, status, incident_count, brief_json, brief_markdown, created_at, updated_at) VALUES ('b1', 'other-cycle', 'k1', 'shape', 't', 'open', 1, '{}', '', 1, 1)`},
		{name: "recorded-in-brief bound to another finding", metrics: runEfficiencyMetrics("5"), packet: actionable,
			recs:  `{"receipts":[{"dedupe_key":"k1","action":"recorded-in-brief","brief_id":"b1","status":"skipped"}]}`,
			brief: `INSERT INTO brainstorm_briefs (brief_id, cycle_id, fingerprint, failure_shape, title, status, incident_count, brief_json, brief_markdown, created_at, updated_at) VALUES ('b1', '%[1]s', 'other-key', 'shape', 't', 'open', 1, '{}', '', 1, 1)`},
		{name: "filed receipt closes", metrics: runEfficiencyMetrics("5"), packet: actionable, recs: filed, want: true},
		{name: "unknown timeout and spend metrics", metrics: `{"window_start_run_id":"run-a","window_end_run_id":"run-z","runs_analyzed":5,"total_spend_usd":"unknown","top_bash_hotspots":[],"timeout_count":"unknown","churn_items":[]}`,
			packet: actionable, recs: filed},
		{name: "proposed receipt with destination and external_id closes", metrics: runEfficiencyMetrics("5"), packet: actionable,
			recs: `{"receipts":[{"dedupe_key":"k1","action":"proposed","destination":"tillr-item","external_id":"proposal-1","status":"proposed"}]}`, want: true},
		{name: "proposed receipt without external_id refused", metrics: runEfficiencyMetrics("5"), packet: actionable,
			recs: `{"receipts":[{"dedupe_key":"k1","action":"proposed","destination":"tillr-item","status":"proposed"}]}`},
		{name: "proposed receipt with failure status refused", metrics: runEfficiencyMetrics("5"), packet: actionable,
			recs: `{"receipts":[{"dedupe_key":"k1","action":"proposed","destination":"tillr-item","status":"filing-failed"}]}`},
		{name: "recorded-in-brief with retained entry closes", metrics: runEfficiencyMetrics("5"), packet: actionable,
			recs:  `{"receipts":[{"dedupe_key":"k1","action":"recorded-in-brief","brief_id":"b1","status":"sink-failed"}]}`,
			brief: `INSERT INTO brainstorm_briefs (brief_id, cycle_id, fingerprint, failure_shape, title, status, incident_count, brief_json, brief_markdown, created_at, updated_at) VALUES ('b1', '%[1]s', 'k1', 'shape', 't', 'open', 1, '{}', '', 1, 1)`,
			want:  true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s := openTestStore(t)
			cycleID := runEfficiencyCycle(t, s, cfg, tc.manual, tc.metrics, tc.packet, tc.recs)
			if tc.brief != "" {
				seedCheckinSQL(t, s, strings.ReplaceAll(tc.brief, "%[1]s", cycleID))
			}
			_, err := CloseCycle(context.Background(), s, cycleID, "operator", time.Now().UTC())
			if tc.want && err != nil {
				t.Fatalf("close refused, want accepted: %v", err)
			}
			if !tc.want && err == nil {
				t.Fatalf("close accepted, want refused")
			}
		})
	}
}
