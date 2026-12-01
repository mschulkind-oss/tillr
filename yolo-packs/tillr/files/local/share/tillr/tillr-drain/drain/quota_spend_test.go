package drain

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func buildTillrRunForTest(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "tillr-run")
	cmd := exec.Command("go", "build", "-C", filepath.Join("..", "..", "tillr-run"), "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build tillr-run: %v\n%s", err, out)
	}
	return bin
}

func setupClaudeQuotaSpendFixture(t *testing.T, claudeScript string) (refusalLoopFixture, *Loop, *quotaContinuationSteps, Decision, *bytes.Buffer) {
	t.Helper()
	tillrRunBin := buildTillrRunForTest(t)
	t.Setenv("TILLR_RUN_BIN", tillrRunBin)

	fakeBinDir := t.TempDir()
	writeForkFile(t, filepath.Join(fakeBinDir, "claude"), claudeScript)
	if err := os.Chmod(filepath.Join(fakeBinDir, "claude"), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBinDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	backendsDir, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends"))
	if err != nil {
		t.Fatal(err)
	}
	claudeAdapter := filepath.Join(backendsDir, "claude", "run-claude")

	f, l := passFixture(t, "item-a")
	l.cfg.Lanes = []string{"lane-1"}
	var reportBuf bytes.Buffer
	l.cfg.Report = &reportBuf
	steps := &quotaContinuationSteps{
		continuationSteps: continuationSteps{
			t:        t,
			store:    f.storePath,
			laneRoot: f.laneRoot,
			at:       time.Now().UTC(),
		},
		backends: backendsDir,
	}
	l.cfg.Steps = steps
	l.cfg.Now = func() time.Time { return steps.at }
	l.cfg.Policy.Backends = map[string]Backend{
		"claude": {
			Adapter: claudeAdapter,
			Model:   "claude-sonnet-4-5-20250929",
			Effort:  "medium",
		},
	}
	l.cfg.Policy.DefaultBackend = "claude"
	l.cfg.Stage = &LaneStager{
		Root:     f.root,
		LaneRoot: f.laneRoot,
		Store:    f.storePath,
		Template: filepath.Join(backendsDir, "brief-template.md"),
		Now:      l.cfg.Now,
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET allowed_paths='["one.txt","two.txt"]'`)
		return err
	})
	base := runGit(t, f.root, "rev-parse", TrunkRef)

	plan := mustPlan(t, l)[0]
	ok, _, err := l.applyPlan(context.Background(), plan, base, steps.at)
	if err != nil || !ok {
		t.Fatalf("dispatch: ok=%v err=%v", ok, err)
	}
	staged, err := l.stageDispatches(context.Background(), []Decision{plan.decision}, base, &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stage: err=%v staged=%+v", err, staged)
	}
	return f, l, steps, staged[0], &reportBuf
}

func TestQuotaPausedRunReportsTurnCostAndContinuationSums(t *testing.T) {
	resetAt := time.Now().UTC().Add(time.Hour).Unix()
	claudeScript := fmt.Sprintf(`#!/bin/sh
cat >/dev/null
is_resume=0
for arg in "$@"; do
  if [ "$arg" = "--resume" ]; then is_resume=1; fi
done
if [ "$is_resume" -eq 0 ]; then
  echo one > one.txt
  echo two > two.txt
  printf '%%s\n' '{"type":"system","subtype":"init","session_id":"33b5f2d2-0cd4-4a49-b293-c58f5635561f","model":"claude-sonnet-4-5-20250929"}'
  printf '%%s\n' '{"type":"assistant","message":{"id":"msg_1","model":"claude-sonnet-4-5-20250929","role":"assistant","usage":{"input_tokens":100000,"output_tokens":10000,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"content":[{"type":"text","text":"working"}]}}'
  printf '{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","utilization":1.0,"resetsAt":%d}}\n'
  exit 1
fi
test -f one.txt && test -f two.txt || exit 9
git add one.txt two.txt
git commit -qm candidate
printf '%%s\n' '{"type":"system","subtype":"init","session_id":"33b5f2d2-0cd4-4a49-b293-c58f5635561f","model":"claude-sonnet-4-5-20250929"}'
printf '%%s\n' '{"type":"assistant","message":{"id":"msg_2","model":"claude-sonnet-4-5-20250929","role":"assistant","usage":{"input_tokens":50000,"output_tokens":5000,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"content":[{"type":"text","text":"RESULT: done"}]}}'
printf '%%s\n' '{"type":"result","subtype":"success","is_error":false,"num_turns":1,"total_cost_usd":0.2475,"usage":{"input_tokens":50000,"output_tokens":5000,"cache_creation_input_tokens":0,"cache_read_input_tokens":0},"result":"RESULT: done","session_id":"33b5f2d2-0cd4-4a49-b293-c58f5635561f"}'
`, resetAt)

	f, l, steps, d, reportBuf := setupClaudeQuotaSpendFixture(t, claudeScript)

	rec1, _, err := steps.Run(context.Background(), *d.RunRequest)
	if err != nil {
		t.Fatal(err)
	}
	if rec1.Usage == nil || rec1.Usage.CostUSD == nil || math.Abs(*rec1.Usage.CostUSD-0.495) > 1e-9 {
		t.Fatalf("paused run cost = %+v, want 0.495", rec1.Usage)
	}
	if got := spendWords(rec1.Usage); strings.Contains(got, "unreported cost") {
		t.Fatalf("spendWords(paused) = %q, want reported cost", got)
	}

	var result LoopResult
	out := l.settle(context.Background(), d, rec1, logTail(rec1.ArtifactRefs), l.laneBase(d.LaneID), "tick-1", steps.at, &result, &PassTiming{}, nil, false)
	if out.err != nil || out.stop != "" {
		t.Fatalf("settle paused: %+v", out)
	}
	l.countSpend(&result, rec1)

	fixtureRead(t, f, func(r *store.Reader) error {
		var cost sql.NullFloat64
		if err := r.QueryRow(`SELECT usage_cost_usd FROM runs WHERE run_id=?`, d.RunRequest.RunID).Scan(&cost); err != nil {
			return err
		}
		if !cost.Valid || math.Abs(cost.Float64-0.495) > 1e-9 {
			t.Errorf("stored paused usage_cost_usd = %+v, want 0.495", cost)
		}
		return nil
	})
	if strings.Contains(reportBuf.String(), "unreported cost") {
		t.Fatalf("loop report unexpectedly contained unreported cost:\n%s", reportBuf.String())
	}

	// Reopen the window and continue the same attempt.
	steps.at = steps.at.Add(2 * time.Hour)
	reportBuf.Reset()
	settleContinuation(t, l, &result)
	if len(steps.requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(steps.requests))
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var cost sql.NullFloat64
		if err := r.QueryRow(`SELECT usage_cost_usd FROM runs WHERE run_id=?`, d.RunRequest.RunID).Scan(&cost); err != nil {
			return err
		}
		if !cost.Valid || math.Abs(cost.Float64-0.7425) > 1e-9 {
			t.Errorf("stored final usage_cost_usd = %+v, want 0.7425", cost)
		}
		return nil
	})
	finalRec, ok := result.spendRecords[d.RunRequest.RunID]
	if !ok || finalRec.Usage == nil || finalRec.Usage.CostUSD == nil || math.Abs(*finalRec.Usage.CostUSD-0.7425) > 1e-9 {
		t.Fatalf("final spendRecord = %+v, want cost 0.7425", finalRec.Usage)
	}
	if got := spendWords(finalRec.Usage); !strings.Contains(got, "$0.742500") {
		t.Fatalf("spendWords(final) = %q, want $0.742500", got)
	}
}

func TestQuotaPausedRunWithoutUsageReportsUnreportedCost(t *testing.T) {
	resetAt := time.Now().UTC().Add(time.Hour).Unix()
	claudeScript := fmt.Sprintf(`#!/bin/sh
cat >/dev/null
printf '%%s\n' '{"type":"system","subtype":"init","session_id":"33b5f2d2-0cd4-4a49-b293-c58f5635561f","model":"claude-sonnet-4-5-20250929"}'
printf '{"type":"rate_limit_event","rate_limit_info":{"status":"rejected","rateLimitType":"five_hour","utilization":1.0,"resetsAt":%d}}\n'
exit 1
`, resetAt)

	f, l, steps, d, reportBuf := setupClaudeQuotaSpendFixture(t, claudeScript)

	rec, _, err := steps.Run(context.Background(), *d.RunRequest)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Usage != nil && rec.Usage.CostUSD != nil {
		t.Fatalf("no-usage paused run cost = %v, want nil", *rec.Usage.CostUSD)
	}
	if got := spendWords(rec.Usage); !strings.Contains(got, "unreported cost") {
		t.Fatalf("spendWords(no-usage) = %q, want unreported cost", got)
	}

	var result LoopResult
	out := l.settle(context.Background(), d, rec, logTail(rec.ArtifactRefs), l.laneBase(d.LaneID), "tick-1", steps.at, &result, &PassTiming{}, nil, false)
	if out.err != nil || out.stop != "" {
		t.Fatalf("settle paused: %+v", out)
	}
	l.countSpend(&result, rec)

	fixtureRead(t, f, func(r *store.Reader) error {
		var cost sql.NullFloat64
		if err := r.QueryRow(`SELECT usage_cost_usd FROM runs WHERE run_id=?`, d.RunRequest.RunID).Scan(&cost); err != nil {
			return err
		}
		if cost.Valid {
			t.Errorf("stored no-usage usage_cost_usd = %v, want NULL", cost.Float64)
		}
		return nil
	})
	if !strings.Contains(reportBuf.String(), "unreported cost") {
		t.Fatalf("loop report = %q, want unreported cost", reportBuf.String())
	}
}
