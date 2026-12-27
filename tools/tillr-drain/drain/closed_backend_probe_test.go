package drain_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	pol "github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// closedProbeEnv is one closed backend `first` whose adapter reads its verdict
// from a file, so a case chooses what the smoke check answers.
type closedProbeEnv struct {
	t       *testing.T
	path    string
	root    string
	adapter string
	mode    string
	pol     *pol.Policy
	base    time.Time
	clock   atomic.Int64 // milliseconds since base
}

func newClosedProbeEnv(t *testing.T, records ...string) *closedProbeEnv {
	t.Helper()
	e := &closedProbeEnv{t: t, root: t.TempDir(), base: time.Now().Truncate(time.Millisecond)}
	all := append([]string{itemRecord("item_042", "in-queue")}, records...)
	e.path = fixture(t, all...)
	e.adapter = filepath.Join(e.root, "adapter.sh")
	e.mode = filepath.Join(e.root, "mode")
	e.setAdapter("# v1")
	e.setMode("ok")
	e.pol = e.loadPolicy("route-alpha")
	return e
}

func (e *closedProbeEnv) setAdapter(comment string) {
	e.t.Helper()
	body := "#!/bin/sh\n" + comment + "\ncat '" + e.mode + "' | { read verdict; if [ \"$verdict\" = ok ]; then exit 0; fi; echo \"$verdict\" >&2; exit 1; }\n"
	if err := os.WriteFile(e.adapter, []byte(body), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(e.adapter), "ending-capability"), []byte("footer\n"), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *closedProbeEnv) setMode(text string) {
	e.t.Helper()
	if err := os.WriteFile(e.mode, []byte(text+"\n"), 0o644); err != nil {
		e.t.Fatal(err)
	}
}

func (e *closedProbeEnv) loadPolicy(model string) *pol.Policy {
	e.t.Helper()
	ref := policyDoc(e.t, map[string]any{
		"default_backend": "first",
		"preference":      []string{"first"},
		"backends":        map[string]any{"first": map[string]any{"adapter": e.adapter, "model": model, "effort": "low"}},
	})
	p, err := pol.LoadPolicy(ref)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

func (e *closedProbeEnv) cfg() pol.ClosedProbeConfig {
	return pol.ClosedProbeConfig{
		Store: e.path, Root: e.root,
		Policy:         func() *pol.Policy { return e.pol },
		Now:            func() time.Time { return e.base.Add(time.Duration(e.clock.Load()) * time.Millisecond) },
		RecordOutcomes: drain.RecordBackendOutcomes,
		ReadClosed: func(r *store.Reader) (map[string]pol.BackendOutcome, error) {
			outcomes, _, _, err := pol.ReadBackendOutcomesWith(r, nil)
			if err != nil {
				return nil, err
			}
			probes, err := pol.QueryBackendProbes(r, 0)
			if err != nil {
				return nil, err
			}
			return pol.ResolveInfrastructureClosed(r, outcomes, probes, nil)
		},
	}
}

func (e *closedProbeEnv) step(cfg pol.ClosedProbeConfig) time.Duration {
	e.t.Helper()
	next, err := pol.RunClosedBackendProbes(context.Background(), cfg)
	if err != nil {
		e.t.Fatal(err)
	}
	return next
}

func (e *closedProbeEnv) seed(records ...string) {
	e.t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, e.path, true)
	if err != nil {
		e.t.Fatal(err)
	}
	defer s.Close()
	raw, err := json.Marshal(map[string]any{"kind": "fixture.seed", "payload": map[string]any{"records": rawRecords(records)}})
	if err != nil {
		e.t.Fatal(err)
	}
	if err := s.Seed(ctx, raw); err != nil {
		e.t.Fatal(err)
	}
}

func (e *closedProbeEnv) probes() []map[string]any {
	e.t.Helper()
	ctx := context.Background()
	s, err := store.Open(ctx, e.path, false)
	if err != nil {
		e.t.Fatal(err)
	}
	defer s.Close()
	var out []map[string]any
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind='drain.backend-probe' ORDER BY seq`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(raw), &m); err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func (e *closedProbeEnv) closed() map[string]pol.BackendOutcome {
	e.t.Helper()
	ctx := context.Background()
	if err := drain.RecordBackendOutcomes(ctx, e.path); err != nil {
		e.t.Fatal(err)
	}
	s, err := store.Open(ctx, e.path, false)
	if err != nil {
		e.t.Fatal(err)
	}
	defer s.Close()
	var out map[string]pol.BackendOutcome
	if err := s.ReadTx(ctx, func(r *store.Reader) (err error) {
		out, err = e.cfg().ReadClosed(r)
		return err
	}); err != nil {
		e.t.Fatal(err)
	}
	return out
}

func brokenRun(id string) string {
	return runRecord(id, "item_042", "lane-9", "first", run.StateExited, exitCode(2), "")
}

func goodRun(id string) string {
	return runRecord(id, "item_042", "lane-9", "first", run.StateExited, exitCode(0), "")
}

func (e *closedProbeEnv) wantTriggers(want ...string) {
	e.t.Helper()
	var got []string
	for _, p := range e.probes() {
		got = append(got, p["trigger"].(string))
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		e.t.Fatalf("probe triggers = %v, want %v", got, want)
	}
}

func TestClosedBackendProbeReopensTransientSingleClosure(t *testing.T) {
	t.Parallel()
	e := newClosedProbeEnv(t, brokenRun("broken"))
	if len(e.closed()) != 1 {
		t.Fatal("backend should start closed")
	}
	cfg := e.cfg()
	e.step(cfg)
	if len(e.closed()) != 0 {
		t.Fatalf("probe did not reopen the backend: %v", e.closed())
	}
	e.step(cfg)
	e.wantTriggers("closing-outcome")
	p := e.probes()[0]
	if p["success"] != true || p["actor"] != "drain" || p["closing_run_id"] != "broken" || p["route"] != "route-alpha" {
		t.Fatalf("probe record = %v", p)
	}
}

func TestClosedBackendProbeUnchangedLoopWaitsUntilInputsChange(t *testing.T) {
	t.Parallel()
	e := newClosedProbeEnv(t, brokenRun("broken"))
	e.setMode("401 unauthorized: credential rejected")
	e.step(e.cfg())
	e.wantTriggers("closing-outcome")
	// Without a loop identity change, fresh configs still respect backoff.
	e.step(e.cfg())
	e.step(e.cfg())
	e.wantTriggers("closing-outcome")
	if len(e.closed()) != 1 {
		t.Fatal("a failed probe must leave the backend closed")
	}
	e.setAdapter("# v2: the adapter changed")
	e.step(e.cfg())
	e.wantTriggers("closing-outcome", "input-change")
	e.step(e.cfg())
	e.wantTriggers("closing-outcome", "input-change")
	e.setMode("ok")
	e.setAdapter("# v3")
	e.step(e.cfg())
	e.wantTriggers("closing-outcome", "input-change", "input-change")
	if len(e.closed()) != 0 {
		t.Fatal("a passing input-change probe should reopen the backend")
	}
}

func TestClosedBackendProbePolicyReloadReprobesOnce(t *testing.T) {
	t.Parallel()
	e := newClosedProbeEnv(t, brokenRun("broken"))
	e.setMode("403 forbidden")
	cfg := e.cfg()
	e.step(cfg)
	e.pol = e.loadPolicy("route-beta") // policy edit: the entry, so the digest, changes
	e.step(cfg)
	e.step(cfg)
	e.wantTriggers("closing-outcome", "input-change")
	if got := e.probes()[1]["route"]; got != "route-beta" {
		t.Fatalf("reload probe route = %v", got)
	}
}

func TestClosedBackendProbeBackoffCapsAndPassingProbeReopens(t *testing.T) {
	t.Parallel()
	e := newClosedProbeEnv(t, brokenRun("broken"))
	e.setMode("connection reset by peer")
	cfg := e.cfg()
	var elapsed time.Duration
	triggers := []string{"closing-outcome"}
	for i, step := range []time.Duration{time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour, time.Hour} {
		if next := e.step(cfg); next != step {
			t.Fatalf("step %d: next probe in %v, want %v", i, next, step)
		}
		e.clock.Store((elapsed + step - time.Millisecond).Milliseconds())
		if next := e.step(cfg); next != time.Millisecond {
			t.Fatalf("step %d: next probe in %v, want 1ms", i, next)
		}
		e.wantTriggers(triggers...)
		elapsed += step
		e.clock.Store(elapsed.Milliseconds())
		triggers = append(triggers, "backoff")
	}
	e.setMode("ok")
	if next := e.step(cfg); next != 0 || len(e.closed()) != 0 {
		t.Fatalf("passing probe left next=%v, closed=%v", next, e.closed())
	}
	e.wantTriggers(triggers...)
}

func TestClosedBackendProbeLoopChangeProbesOnceBeforeBackoff(t *testing.T) {
	t.Parallel()
	e := newClosedProbeEnv(t, brokenRun("broken"))
	e.setMode("unknown adapter flag")
	cfg := e.cfg()
	cfg.LoopSession, cfg.LoopDigest = "session-1", "digest-1"
	e.step(cfg)
	e.step(cfg)
	e.wantTriggers("closing-outcome")

	cfg.LoopSession = "session-2"
	e.step(cfg)
	e.step(cfg)
	e.wantTriggers("closing-outcome", "loop-change")
	if len(e.closed()) != 1 {
		t.Fatal("a failed fast-path probe reopened the backend")
	}
	cfg.LoopDigest = "digest-2"
	e.setMode("ok")
	e.step(cfg)
	e.step(cfg)
	e.wantTriggers("closing-outcome", "loop-change", "loop-change")
	if len(e.closed()) != 0 {
		t.Fatal("a passing fast-path probe must reopen the backend")
	}
}

func TestClosedBackendProbeDoesNotReprobeQuotaFailure(t *testing.T) {
	t.Parallel()
	e := newClosedProbeEnv(t, brokenRun("broken"))
	e.setMode("quota exceeded, billing required")
	cfg := e.cfg()
	if next := e.step(cfg); next != 0 {
		t.Fatalf("quota failure scheduled a backoff: %v", next)
	}
	e.clock.Store(time.Hour.Milliseconds())
	cfg.LoopSession, cfg.LoopDigest = "new-session", "new-digest"
	e.step(cfg)
	e.wantTriggers("closing-outcome")
}

func TestClosedBackendProbeNewerClosureCannotBeReopenedByOlderProbe(t *testing.T) {
	t.Parallel()
	e := newClosedProbeEnv(t, brokenRun("broken-1"))
	cfg := e.cfg()
	cfg.Probe = func(ctx context.Context, argv []string, prov pol.ProbeProvenance, backend string) error {
		e.seed(brokenRun("broken-2")) // a second run fails while the probe is in flight
		return pol.ProbeBackendProvenance(ctx, e.path, e.root, backend, argv, prov, drain.RecordBackendOutcomes)
	}
	e.step(cfg)
	if got := e.closed()["first"].Rec.RunID; got != "broken-2" {
		t.Fatalf("closure after the stale probe = %q, want broken-2", got)
	}
	if n := len(e.probes()); n != 0 {
		t.Fatalf("a stale probe recorded %d events", n)
	}
	e.step(e.cfg()) // the newest closure now owes its own probe
	e.wantTriggers("closing-outcome")
	if len(e.closed()) != 0 {
		t.Fatal("the probe for the newest closure should reopen")
	}
}

func TestClosedBackendProbeFalsifiedByRepeatUsesSlowSameInputReprobe(t *testing.T) {
	t.Parallel()
	e := newClosedProbeEnv(t, brokenRun("broken-1"))
	cfg := e.cfg()
	e.step(cfg)
	if len(e.closed()) != 0 {
		t.Fatal("first closure should reopen")
	}
	e.seed(brokenRun("broken-2"))
	var ran atomic.Int32
	cfg.Probe = func(ctx context.Context, argv []string, prov pol.ProbeProvenance, backend string) error {
		ran.Add(1)
		return pol.ProbeBackendProvenance(ctx, e.path, e.root, backend, argv, prov, drain.RecordBackendOutcomes)
	}
	if next := e.step(cfg); next != time.Hour {
		t.Fatalf("falsified closure scheduled retry in %v, want 1h", next)
	}
	if ran.Load() != 0 {
		t.Fatal("recording a falsified closure ran a subprocess")
	}
	e.wantTriggers("closing-outcome", "falsified-by-repeat")
	f := e.probes()[1]
	if f["success"] != false || f["closing_run_id"] != "broken-2" || f["previous_run_id"] != "broken-1" ||
		!strings.Contains(f["summary"].(string), "broken-1") || !strings.Contains(f["summary"].(string), "broken-2") {
		t.Fatalf("falsified record = %v", f)
	}
	if len(e.closed()) != 1 {
		t.Fatal("a falsified closure must stay closed")
	}
	// The repeat record starts a slow retry window; nearing its end must still
	// wait, while reaching the deadline probes the same digest and recovers.
	e.setMode("ok")
	e.clock.Store((time.Hour - time.Minute).Milliseconds())
	if next := e.step(cfg); next != time.Minute {
		t.Fatalf("probe before falsified retry deadline in %v, want 1m", next)
	}
	if ran.Load() != 0 {
		t.Fatal("falsified closure retried inside the slow backoff window")
	}
	e.clock.Store(time.Hour.Milliseconds())
	if next := e.step(cfg); next != 0 {
		t.Fatalf("successful slow retry scheduled another probe in %v", next)
	}
	if ran.Load() != 1 {
		t.Fatalf("slow retry ran %d probes, want 1", ran.Load())
	}
	if len(e.closed()) != 0 {
		t.Fatal("healthy same-input re-probe did not reopen the backend")
	}
	e.wantTriggers("closing-outcome", "falsified-by-repeat", "backoff")
}

func TestClosedBackendProbeGoodRunBetweenClosuresIsNotFalsified(t *testing.T) {
	t.Parallel()
	e := newClosedProbeEnv(t, brokenRun("broken-1"))
	cfg := e.cfg()
	e.step(cfg)
	e.seed(goodRun("good"), brokenRun("broken-2"))
	e.step(cfg)
	e.wantTriggers("closing-outcome", "closing-outcome")
}

func TestClosedBackendProbeShutdownRecordsNoFailedProbe(t *testing.T) {
	t.Parallel()
	e := newClosedProbeEnv(t, brokenRun("broken"))
	// Shutdown before opening the store is not a probe failure either.
	canceled, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	if _, err := pol.RunClosedBackendProbes(canceled, e.cfg()); err != nil {
		t.Fatalf("pre-canceled shutdown is not a probe failure: %v", err)
	}
	started := filepath.Join(e.root, "probe-started")
	script := fmt.Sprintf("#!/bin/sh\n: > %q\nexec sleep 30\n", started)
	if err := os.WriteFile(e.adapter, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(started); err == nil {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		cancel()
	}()
	if _, err := pol.RunClosedBackendProbes(ctx, e.cfg()); err != nil {
		t.Fatalf("shutdown is not a probe failure: %v", err)
	}
	if n := len(e.probes()); n != 0 {
		t.Fatalf("shutdown recorded %d probe events", n)
	}
	if _, err := os.Stat(filepath.Join(e.root, ".tillr", "loop", "backend-probe")); err == nil {
		t.Fatal("shutdown wrote a failure evidence file")
	}
}

func TestClosedBackendProbeSkipsActiveQuotaWindow(t *testing.T) {
	t.Parallel()
	e := newClosedProbeEnv(t, brokenRun("broken"))
	ctx := context.Background()
	s, err := store.Open(ctx, e.path, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	reset := time.Now().Add(time.Hour).UnixMilli()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO backend_windows (backend,kind,fraction,status,reset_at,run_id,closure_state,window_gen)
			VALUES ('first','five_hour',1,'refused',?, 'broken','closed',1)`, reset)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	cfg := e.cfg()
	cfg.LoopSession, cfg.LoopDigest = "new-session", "new-digest"
	e.step(cfg)
	e.clock.Store((30 * time.Minute).Milliseconds())
	e.step(cfg)
	e.wantTriggers()
}
