package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/store"
)

func TestBugClassAuditActorWiring(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	const rawCfg = `{
  "version": 1,
  "id": "bug-class-audit",
  "kind": "meta-loop",
  "charters": ["*"],
  "trigger": {
    "type": "schedule",
    "interval": "24h",
    "every_landings": 50
  },
  "prose": {
    "summary": "Test bug-class-audit config",
    "instructions": "Inspect clusters."
  },
  "mechanical": {
    "preconditions": [
      {"id": "store-readable", "check": "store.accessible"},
      {"id": "charter-match", "check": "charter.matches"}
    ],
    "evidence_required": [
      {"kind": "cluster_scan", "fields": ["window_start", "window_end", "total_spend_usd", "total_attempts", "clusters"]}
    ],
    "postconditions": [
      {"id": "cluster-scan-recorded", "predicate": "evidence.cluster_scan.present"},
      {"id": "flagged-clusters-briefed", "predicate": "briefs.covered_for_flagged_clusters"},
      {"id": "briefs-structured", "predicate": "briefs.valid"}
    ],
    "on_violation": "refuse-close"
  }
}`
	cfgDir := filepath.Join(dir, "config", "tillr", "loops")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "bug-class-audit.json"), []byte(rawCfg), 0o644); err != nil {
		t.Fatalf("writing config: %v", err)
	}

	var report syncBuffer
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	l := &Loop{
		cfg: LoopConfig{
			Store:  storePath,
			Root:   dir,
			Now:    func() time.Time { return now },
			Report: &report,
		},
	}

	stop := l.startBugClassAuditActor(ctx, &LoopResult{})
	defer stop()

	waitForCondition(t, "bug-class-audit actor to record closed cycle", func() bool {
		rs, err := store.OpenRead(ctx, storePath)
		if err != nil {
			return false
		}
		defer rs.Close()
		var closed int
		_ = rs.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(
				`SELECT COUNT(*) FROM audit_cycles WHERE loop_id = 'bug-class-audit' AND state = ?`,
				loops.CycleStateClosed,
			).Scan(&closed)
		})
		return closed >= 1
	})
	stop()
}

func TestBugClassAuditActorNonBlockingError(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	dir := t.TempDir()
	storePath := filepath.Join(dir, "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	if err := s.Close(); err != nil {
		t.Fatalf("close store: %v", err)
	}

	cfgDir := filepath.Join(dir, "config", "tillr", "loops")
	if err := os.MkdirAll(cfgDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(cfgDir, "bug-class-audit.json"), []byte("{invalid"), 0o644); err != nil {
		t.Fatalf("writing config: %v", err)
	}

	var report syncBuffer
	l := &Loop{
		cfg: LoopConfig{
			Store:  storePath,
			Root:   dir,
			Now:    time.Now,
			Report: &report,
		},
	}

	stop := l.startBugClassAuditActor(ctx, &LoopResult{})
	defer stop()

	waitForCondition(t, "non-blocking actor error in report", func() bool {
		return strings.Contains(report.String(), "loop: background actor bug-class-audit:")
	})
	stop()
}
