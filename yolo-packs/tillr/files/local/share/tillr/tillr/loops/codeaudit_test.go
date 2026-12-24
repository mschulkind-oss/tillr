package loops

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestCodeAuditConfig(t *testing.T) {
	t.Parallel()
	cfg := loadRepoLoopConfig(t, CodeAuditLoopID)
	if cfg.Trigger.Type != "threshold" || cfg.Trigger.EveryLandings != 10 || cfg.CodeAudit.SelfFileCap != 5 {
		t.Fatalf("trigger=%+v code_audit=%+v", cfg.Trigger, cfg.CodeAudit)
	}
	for name, tc := range map[string]struct {
		change func(*Config)
		want   string
	}{
		"no block":      {func(c *Config) { c.CodeAudit = nil }, "requires a code_audit block"},
		"zero interval": {func(c *Config) { c.Trigger.EveryLandings = 0 }, "positive every_landings"},
		"wrong trigger": {func(c *Config) { c.Trigger.Type = "schedule" }, "type threshold"},
		"zero cap":      {func(c *Config) { c.CodeAudit = &CodeAuditConfig{WallBudget: "1h"} }, "self_file_cap"},
		"no budget":     {func(c *Config) { c.CodeAudit = &CodeAuditConfig{SelfFileCap: 5} }, "wall_budget"},
		"zero budget":   {func(c *Config) { c.CodeAudit = &CodeAuditConfig{SelfFileCap: 5, WallBudget: "0s"} }, "wall_budget"},
	} {
		bad := cfg
		tc.change(&bad)
		if err := bad.Validate(); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: Validate = %v, want %q", name, err, tc.want)
		}
	}
}

func TestCodeAuditCloseChecksRangeAndRouting(t *testing.T) {
	t.Parallel()
	const (
		goodRange = `{"last_audited_sha":"a","target_sha":"b","commits_audited":10,"trigger_reason":"10 landings"}`
		finding   = `{"dedupe_key":"k","title":"t","failure_mode":"f","evidence":"e","affected_invariant":"i","acceptance":"a"}`
		found     = `{"outcome":"findings-routed","findings":[` + finding + `]}`
		noChange  = `{"outcome":"no-change","no_change_reason":"nothing qualifies","findings":[]}`
		noRoutes  = `{"receipts":[],"prior_filed":0}`
	)
	receipt := func(body string) string { return `{"receipts":[` + body + `],"prior_filed":0}` }
	for name, tc := range map[string]struct {
		audited, packet, routing string
		wantID                   string // "" means the cycle closes
	}{
		"no change":           {goodRange, noChange, noRoutes, ""},
		"filed":               {goodRange, found, receipt(`{"dedupe_key":"k","action":"filed","item_id":"real"}`), ""},
		"duplicate":           {goodRange, found, receipt(`{"dedupe_key":"k","action":"duplicate","duplicate_of":"real"}`), ""},
		"overflow at cap":     {goodRange, found, `{"receipts":[{"dedupe_key":"k","action":"overflow"}],"prior_filed":5}`, ""},
		"another range":       {strings.Replace(goodRange, `"b"`, `"z"`, 1), noChange, noRoutes, "code-audit.range"},
		"no reason":           {goodRange, `{"outcome":"no-change","findings":[]}`, noRoutes, "code-audit.no-change-reason"},
		"unrouted finding":    {goodRange, found, noRoutes, "code-audit.receipt-missing"},
		"orphan receipt":      {goodRange, noChange, receipt(`{"dedupe_key":"k","action":"overflow"}`), "code-audit.receipt-orphan"},
		"item does not exist": {goodRange, found, receipt(`{"dedupe_key":"k","action":"filed","item_id":"ghost"}`), "code-audit.receipt-item"},
		"over the cap":        {goodRange, found, `{"receipts":[{"dedupe_key":"k","action":"filed","item_id":"real"}],"prior_filed":5}`, "code-audit.filing-cap"},
		"early overflow":      {goodRange, found, receipt(`{"dedupe_key":"k","action":"overflow"}`), "code-audit.overflow"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			s := openTestStore(t)
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY)`); err != nil {
					return err
				}
				_, err := tx.Exec(`INSERT INTO items (item_id) VALUES ('real')`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
			cycle, err := StartCycle(ctx, s, loadRepoLoopConfig(t, CodeAuditLoopID), json.RawMessage(goodRange), now)
			if err != nil {
				t.Fatalf("StartCycle: %v", err)
			}
			for kind, payload := range map[string]string{"audit_range": tc.audited, "findings_packet": tc.packet, "routing_receipts": tc.routing} {
				if _, err := RecordEvidence(ctx, s, cycle.CycleID, kind, json.RawMessage(payload), now); err != nil {
					t.Fatalf("RecordEvidence %s: %v", kind, err)
				}
			}
			res, err := CloseCycle(ctx, s, cycle.CycleID, "test", now)
			if tc.wantID != "" {
				assertRefusalContains(t, res, err, tc.wantID)
			} else if err != nil {
				t.Fatalf("CloseCycle: %v (%+v)", err, res.Failures)
			}
		})
	}
}
