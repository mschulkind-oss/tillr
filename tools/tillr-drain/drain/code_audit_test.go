package drain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/auditsched"
	internalplanner "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/store"
)

func codeAuditLoop(t *testing.T, steps Steps) (refusalLoopFixture, *Loop) {
	t.Helper()
	f := newRefusalLoopFixture(t, "item-a")
	l := setupTriageLoop(t, f, steps, nil)
	l.cfg.Report = &syncBuffer{}
	for _, rel := range []string{auditsched.DefaultCodeAuditConfigRelPath, filepath.Join("config", "tillr", "playbooks", "code-audit.md")} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", rel))
		if err != nil {
			t.Fatal(err)
		}
		dst := filepath.Join(f.root, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(dst, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return f, l
}

func landCodeAuditCommits(t *testing.T, root string, from, n int) string {
	t.Helper()
	for i := from; i < from+n; i++ {
		name := fmt.Sprintf("landed-%d.txt", i)
		if err := os.WriteFile(filepath.Join(root, name), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(t, root, "add", name)
		runGit(t, root, "commit", "-q", "-m", fmt.Sprintf("feat: landing %d", i))
	}
	return strings.TrimSpace(runGit(t, root, "rev-parse", "HEAD"))
}

func closedCodeAudits(t *testing.T, storePath string) int {
	t.Helper()
	rd, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer rd.Close()
	var n int
	_ = rd.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM audit_cycles WHERE loop_id = ? AND state = ?`, loops.CodeAuditLoopID, loops.CycleStateClosed).Scan(&n)
	})
	return n
}

func TestDetachedAuditEveryTenLandingsTakesNoLane(t *testing.T) {
	t.Parallel()
	started, release := make(chan run.Request, 4), make(chan struct{})
	steps := &triageSteps{started: started}
	f, l := codeAuditLoop(t, steps)
	steps.onRun = func(ctx context.Context, req run.Request) (run.Record, string, error) {
		select {
		case <-release:
		case <-ctx.Done():
			return run.Record{}, "", ctx.Err()
		}
		var res auditsched.CodeAuditReservation
		rd, err := store.OpenRead(ctx, f.storePath)
		if err != nil {
			return run.Record{}, "", err
		}
		defer rd.Close()
		if err := rd.ReadTx(ctx, func(r *store.Reader) error {
			var payload string
			if err := r.QueryRow(`SELECT trigger_payload FROM audit_cycles WHERE cycle_id = ?`, req.ItemID).Scan(&payload); err != nil {
				return err
			}
			return json.Unmarshal([]byte(payload), &res)
		}); err != nil {
			return run.Record{}, "", err
		}
		raw, err := json.Marshal(auditsched.CodeAuditReport{
			CycleID: req.ItemID, LastAuditedSHA: res.LastAuditedSHA, TargetSHA: res.TargetSHA,
			Outcome: "no-change", NoChangeReason: "nothing qualifies",
		})
		if err != nil {
			return run.Record{}, "", err
		}
		if err := os.WriteFile(filepath.Join(l.codeAuditDurableDir(req.RunID), codeAuditReportFile), raw, 0o644); err != nil {
			return run.Record{}, "", err
		}
		code := 0
		return run.Record{RunID: req.RunID, State: run.StateExited, ExitCode: &code, EndCause: run.EndNormalExit}, "", nil
	}

	stop := l.startCodeAuditActor(context.Background())
	defer stop()
	anchorSet := func() bool {
		rd, err := store.OpenRead(context.Background(), f.storePath)
		if err != nil {
			return false
		}
		defer rd.Close()
		var n int
		_ = rd.ReadTx(context.Background(), func(r *store.Reader) error {
			return r.QueryRow(`SELECT count(*) FROM meta WHERE key = 'code-audit.initial-anchor'`).Scan(&n)
		})
		return n == 1
	}
	waitForCondition(t, "the audit anchor", anchorSet)
	base := strings.TrimSpace(runGit(t, f.root, "rev-parse", "HEAD"))

	landCodeAuditCommits(t, f.root, 0, 9)
	before := l.actors.CodeAudit.Runs.Load()
	l.actors.SignalCodeAudit()
	waitForCondition(t, "the step after nine landings", func() bool { return l.actors.CodeAudit.Runs.Load() > before })
	target := landCodeAuditCommits(t, f.root, 9, 1)
	l.actors.SignalCodeAudit()
	req := <-started

	if req.LaneID != codeAuditLane || req.Resume || req.Access != run.AccessReadOnly || req.Seat != item.SeatTriage || req.TimeoutMS <= 0 || req.TimeoutMS > int(time.Hour.Milliseconds()) {
		t.Fatalf("launch request = %+v, want a fresh read-only run in %s within the wall budget", req, codeAuditLane)
	}
	brief, err := os.ReadFile(filepath.Join(l.cfg.LaneRoot, codeAuditLane, "brief.md"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{base + ".." + target, req.ItemID, "feat: landing 0", "feat: landing 9", "# Code-audit playbook"} {
		if !strings.Contains(string(brief), want) {
			t.Errorf("brief lacks %q", want)
		}
	}

	// The run holds a run row and a leased lane, as tillr-run writes them. It must fill no
	// agent pool, and an exclusive item must not wait for it.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO runs(run_id, item_id, backend, seat, lane_id, state, started_at, finished_at) VALUES(?,?,?,?,?,'running',?,0)`,
			req.RunID, req.ItemID, req.Backend, req.Seat, codeAuditLane, l.cfg.Now().UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO lanes(lane_id, state, run_id, leased_until) VALUES(?,?,?,NULL)`, codeAuditLane, run.LaneStateLeased, req.RunID)
		return err
	})
	rd, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := rd.ReadTx(context.Background(), func(r *store.Reader) error {
		snap, err := collectOccupancySnapshot(r, l.cfg.Now(), nil, nil, nil, true, l.extraActiveRuns())
		if err != nil {
			return err
		}
		if len(snap.Ordinary)+len(snap.Express)+len(snap.Mechanic) != 0 || len(snap.BySeat) != 0 {
			t.Errorf("the audit occupies a lane or seat: %+v", snap)
		}
		if snap.ByBackend["pi-scout"] != 1 {
			t.Errorf("backend use = %v, want the audit counted once", snap.ByBackend)
		}
		blockers, busy, err := internalplanner.CollectExclusiveState(r, l.cfg.Now(), nil, nil, nil, Pass{})
		if err != nil {
			return err
		}
		if len(blockers)+len(busy) != 0 {
			t.Errorf("the audit blocks an exclusive item: %v %v", blockers, busy)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	rd.Close()
	if !l.isTriageRunActive(req.RunID) {
		t.Error("orphan recovery would treat the live auditor as abandoned")
	}

	// More landings signal the busy actor. No signal blocks, and none starts a session.
	landCodeAuditCommits(t, f.root, 10, 9)
	for range 10 {
		l.actors.SignalCodeAudit()
	}
	select {
	case extra := <-started:
		t.Fatalf("a second auditor started: %+v", extra)
	default:
	}
	close(release)
	waitForCondition(t, "the audit to close", func() bool { return closedCodeAudits(t, f.storePath) == 1 })
	stop()
	if n := len(l.extraActiveRuns()); n != 0 {
		t.Fatalf("%d backend slots are still held", n)
	}
	if len(steps.reqs) != 1 {
		t.Fatalf("launched %d sessions, want 1", len(steps.reqs))
	}
}

func TestDetachedAuditErrorIsReportedAndNotFatal(t *testing.T) {
	t.Parallel()
	f, l := codeAuditLoop(t, &triageSteps{})
	if err := os.WriteFile(filepath.Join(f.root, auditsched.DefaultCodeAuditConfigRelPath), []byte("{invalid"), 0o644); err != nil {
		t.Fatal(err)
	}
	report := &syncBuffer{}
	l.cfg.Report = report
	stop := l.startCodeAuditActor(context.Background())
	defer stop()
	waitForCondition(t, "the actor error", func() bool {
		return strings.Contains(report.String(), "loop: background actor code-audit:")
	})
}

func TestCodeAuditRunFailuresAreErrors(t *testing.T) {
	t.Parallel()
	one, zero := 1, 0
	for name, tc := range map[string]struct {
		rec  run.Record
		err  error
		want string
	}{
		"launch":    {err: errors.New("no adapter"), want: "no adapter"},
		"timeout":   {rec: run.Record{State: run.StateTimedOut, EndCause: run.EndTimeLimit}, want: "timed out"},
		"exit code": {rec: run.Record{State: run.StateExited, ExitCode: &one}, want: "failed"},
		"no report": {rec: run.Record{State: run.StateExited, ExitCode: &zero}, want: "without a report"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, l := codeAuditLoop(t, &triageSteps{onRun: func(context.Context, run.Request) (run.Record, string, error) {
				return tc.rec, "", tc.err
			}})
			head := strings.TrimSpace(runGit(t, f.root, "rev-parse", "HEAD"))
			_, err := l.runCodeAudit(context.Background(), auditsched.CodeAuditReservation{
				CycleID: "cycle-code-audit-1", LastAuditedSHA: head, TargetSHA: head, WallBudget: time.Hour,
			})
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("runCodeAudit = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestCodeAuditCountReportsRewrittenAnchor(t *testing.T) {
	t.Parallel()
	f, l := codeAuditLoop(t, &triageSteps{})
	ctx := context.Background()
	base := strings.TrimSpace(runGit(t, f.root, "rev-parse", "HEAD"))
	old := landCodeAuditCommits(t, f.root, 0, 3)
	host := l.codeAuditHost()
	if n, err := host.Count(ctx, base, old); err != nil || n != 3 {
		t.Fatalf("Count = %d, %v, want 3", n, err)
	}
	unrelated := strings.TrimSpace(runGit(t, f.root, "commit-tree", "-m", "unrelated", "HEAD^{tree}"))
	runGit(t, f.root, "reset", "-q", "--hard", base)
	head := landCodeAuditCommits(t, f.root, 10, 2)
	for name, tc := range map[string]struct{ anchor, mergeBase string }{
		"shared history": {old, base},
		"unrelated":      {unrelated, ""},
		"pruned":         {strings.Repeat("1", 40), ""},
	} {
		_, err := host.Count(ctx, tc.anchor, head)
		var rewritten *auditsched.CodeAuditRewrittenError
		if !errors.As(err, &rewritten) || rewritten.MergeBase != tc.mergeBase {
			t.Errorf("%s: Count = %v, want a rewrite with merge base %q", name, err, tc.mergeBase)
		}
	}
	// A git failure that says nothing about the anchor must not move it.
	var rewritten *auditsched.CodeAuditRewrittenError
	if _, err := host.Count(ctx, base, strings.Repeat("2", 40)); err == nil || errors.As(err, &rewritten) {
		t.Errorf("Count at a missing head = %v, want an ordinary error", err)
	}
}

func TestFileCodeAuditFindingRequest(t *testing.T) {
	t.Parallel()
	dir := scratchUnderDurable(t)
	bin := filepath.Join(dir, "tillr-item")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > " + filepath.Join(dir, "args") + "\ncat > " + filepath.Join(dir, "body") +
		"\necho '{\"payload\":{\"item_id\":\"item-9\",\"deduplicated\":true}}'\n"
	if err := writeForkSafe(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	steps := &ProcessSteps{ItemBin: bin, Store: "s.db", Root: dir, Now: time.Now}
	got, err := steps.FileCodeAuditFinding(context.Background(),
		auditsched.CodeAuditReservation{CycleID: "cycle-1", LastAuditedSHA: "a", TargetSHA: "b"},
		auditsched.CodeAuditFinding{DedupeKey: "lost-error", Title: "one\nline", FailureMode: "drops it", Evidence: "e", AffectedInvariant: "i", Acceptance: "kept"})
	if err != nil || got.ItemID != "item-9" || !got.Deduplicated {
		t.Fatalf("filing = %+v, %v", got, err)
	}
	args, err := os.ReadFile(filepath.Join(dir, "args"))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"request\n", "--title\none line\n", "--criterion\nkept\n", "--dedup-key\ncode-audit:lost-error\n"} {
		if !strings.Contains(string(args), want) {
			t.Errorf("args lack %q:\n%s", want, args)
		}
	}
	body, err := os.ReadFile(filepath.Join(dir, "body"))
	if err != nil || !strings.Contains(string(body), "Failure mode: drops it") {
		t.Fatalf("body = %q, %v", body, err)
	}
}

var _ codeAuditFiler = (*ProcessSteps)(nil)
