package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/tlog"
)

// Use the neighboring history regression's 100-terminal-item fixture as 1×,
// not as an estimate of production history. Only the terminal history grows.
const passScaleBaseHistory = 100

func newPassScaleLoop(t testing.TB, history int) *Loop {
	t.Helper()
	path := seedWhyHistoryStore(t, history)
	ctx := context.Background()
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Use a recorded item, not just a materialized row, to exercise admission.
	seedRefusalItemWithBodyRef(t, s, "pass-ready", time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC), "")
	base := t.TempDir()
	root := filepath.Join(base, "repo")
	if err := copyTemplateDir(filepath.Join(getRefusalTemplate(t), "repo"), root); err != nil {
		t.Fatal(err)
	}
	lanes := filepath.Join(base, "lanes")
	lane := "lane-1"
	cmd := exec.Command("git", "-C", root, "worktree", "add", "-qb", LaneBranch(lanes, lane), filepath.Join(lanes, lane, WorktreeDir))
	cmd.Env = clearGitRepoEnv(os.Environ())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v: %s", err, out)
	}
	adapterDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(adapterDir, "ending-capability"), []byte("footer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := NewLoop(LoopConfig{
		Root: root, Store: path, LaneRoot: lanes, ExitWhenDrained: true,
		Lanes: []string{lane}, Steps: &recordingSteps{}, Stage: &itemContentStager{root: root, laneRoot: lanes},
		Policy:       &Policy{DefaultBackend: "fixture", Backends: map[string]Backend{"fixture": {Adapter: filepath.Join(adapterDir, "fixture")}}},
		Now:          func() time.Time { return time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC) },
		TmpUsagePath: t.TempDir(),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.workers.Wait)
	return l
}

type passScaleTrace struct {
	Message string      `json:"msg"`
	Module  tlog.Module `json:"module"`
	PassID  string      `json:"pass_id"`
	Phase   string      `json:"phase"`
	MS      float64     `json:"dur_ms"`
}

func capturePassScaleTrace(t testing.TB) func() []passScaleTrace {
	t.Helper()
	t.Setenv("TILLR_LOG", "drain.pass=debug,drain.plan=debug")
	var records []passScaleTrace
	var decodeErr error
	flush, err := tlog.Init(tlog.Config{Sink: func(raw []byte) error {
		var r passScaleTrace
		if err := json.Unmarshal(raw, &r); err != nil {
			decodeErr = err
		} else if r.Message == "pass.subphase" || r.Message == "pass.phase" {
			records = append(records, r)
		}
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(flush)
	return func() []passScaleTrace {
		flush()
		if decodeErr != nil {
			t.Fatalf("decode pass trace: %v", decodeErr)
		}
		return records
	}
}

func runPassScaleSample(t testing.TB, l *Loop) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()
	var result LoopResult
	stop, err := l.pass(ctx, &result)
	if err != nil || ctx.Err() != nil || stop == StopOperatorStop || result.Dispatched != 1 {
		t.Fatalf("pass result: stop=%q err=%v context=%v dispatched=%d detail=%q", stop, err, ctx.Err(), result.Dispatched, result.Detail)
	}
}

func passScaleMetrics(t testing.TB, traces []passScaleTrace) map[string]float64 {
	t.Helper()
	metrics := map[string]float64{}
	var passID string
	var partition float64
	for _, r := range traces {
		if passID == "" {
			passID = r.PassID
		}
		if r.PassID == "" || r.PassID != passID || r.MS <= 0 {
			t.Fatalf("uncorrelated or invalid pass duration: %+v (pass=%q)", r, passID)
		}
		name := r.Phase
		if r.Message == "pass.subphase" && r.Module == tlog.DrainPlan && name != passPlanTotal {
			partition += r.MS
			if name == internalplanner.PassGitWorktreeProbes {
				name = "planner_" + name
			}
		}
		metrics[name] += r.MS
	}
	for _, phase := range []string{"pass", passPlanTotal, "planning", "planner_" + internalplanner.PassGitWorktreeProbes, internalplanner.PassSnapshotLoad, internalplanner.PassFrontierReadiness,
		internalplanner.PassConflictHoldProjection, internalplanner.PassDecisionPlanning, internalplanner.PassGitWorktreeProbes, passDispatchSettle} {
		if metrics[phase] <= 0 {
			t.Fatalf("missing %q from pass trace: %v", phase, metrics)
		}
	}
	if metrics[passPlanTotal] < metrics["planning"] {
		t.Fatalf("full plan took %.9f ms, less than its planner reads (%.9f ms)", metrics[passPlanTotal], metrics["planning"])
	}
	if math.Abs(metrics["planning"]-partition) > 1e-6 {
		t.Fatalf("planner subphases account for %.9f ms, want %.9f ms", partition, metrics["planning"])
	}
	return metrics
}

func TestPassSubphaseSpans(t *testing.T) {
	l := newPassScaleLoop(t, 1)
	trace := capturePassScaleTrace(t)
	runPassScaleSample(t, l)
	passScaleMetrics(t, trace())
}

func TestPassScale(t *testing.T) {
	for _, factor := range []int{1, 10} {
		t.Run(fmt.Sprintf("%dx", factor), func(t *testing.T) {
			history := factor * passScaleBaseHistory
			l := newPassScaleLoop(t, history)
			ctx := context.Background()
			s, err := store.OpenRead(ctx, l.cfg.Store)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.Close() })
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				var items, runs, holds, events int
				err := r.QueryRow(`SELECT (SELECT COUNT(*) FROM items), (SELECT COUNT(*) FROM runs),
					(SELECT COUNT(*) FROM events WHERE kind = ?), (SELECT COUNT(*) FROM events)`, obstacles.HeldKind).Scan(&items, &runs, &holds, &events)
				if err == nil {
					t.Logf("fixture: terminal_items=%d items=%d runs=%d historical_hold_events=%d events=%d", history, items, runs, holds, events)
				}
				if err == nil && (items != history+4 || runs != history || holds != history || events < 10*history) {
					t.Errorf("wrong history shape: items=%d runs=%d hold events=%d events=%d (terminal items=%d)", items, runs, holds, events, history)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			trace := capturePassScaleTrace(t)
			runPassScaleSample(t, l)
			metrics := passScaleMetrics(t, trace())
			parts := make([]string, 0, len(metrics))
			for name, ms := range metrics {
				parts = append(parts, fmt.Sprintf("%s=%.6f ms", name, ms))
			}
			sort.Strings(parts)
			t.Logf("terminal items=%d: %s", history, strings.Join(parts, ", "))
		})
	}
}

// Each sample is the first pass against a populated store. Setup, log flushing,
// and aggregation are not timed. No external worker or gate is launched.
func BenchmarkPassScale(b *testing.B) {
	for _, factor := range []int{1, 10} {
		b.Run(fmt.Sprintf("%dx", factor), func(b *testing.B) {
			totals := map[string]float64{}
			for b.Loop() {
				b.StopTimer()
				l := newPassScaleLoop(b, factor*passScaleBaseHistory)
				trace := capturePassScaleTrace(b)
				b.StartTimer()
				runPassScaleSample(b, l)
				b.StopTimer()
				l.workers.Wait()
				for name, ms := range passScaleMetrics(b, trace()) {
					totals[name] += ms
				}
				b.StartTimer()
			}
			for name, ms := range totals {
				b.ReportMetric(ms/float64(b.N), name+"_ms/op")
			}
		})
	}
}
