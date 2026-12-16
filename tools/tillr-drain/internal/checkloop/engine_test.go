package checkloop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/workflow"
)

func TestRunExecPassAndHardFail(t *testing.T) {
	calls := 0
	e := Engine{Hooks: Hooks{Exec: func(context.Context, []string, string) (ExecResult, error) {
		calls++
		return ExecResult{ExitCode: 0}, nil
	}}}
	got := e.Run(context.Background(), Request{StageID: "validate", Spec: workflow.CheckSpec{Mode: "exec", Argv: []string{"validator"}}})
	if got.Outcome != OutcomePass || calls != 1 || got.Events[len(got.Events)-1].Kind != "loop.check.pass" {
		t.Fatalf("result=%+v calls=%d", got, calls)
	}
	got = e.Run(context.Background(), Request{StageID: "validate", HardFail: true, Spec: workflow.CheckSpec{Mode: "exec", Argv: []string{"validator"}}})
	if got.Outcome != OutcomeHardFail || calls != 1 {
		t.Fatalf("hard failure invoked checker: %+v calls=%d", got, calls)
	}
}

func TestRunInfrastructureRetriesOnlyChecker(t *testing.T) {
	calls, sleeps := 0, 0
	e := Engine{Hooks: Hooks{Exec: func(context.Context, []string, string) (ExecResult, error) {
		calls++
		if calls < 3 {
			return ExecResult{ExitCode: 75}, nil
		}
		return ExecResult{}, nil
	}, Sleep: func(_ context.Context, d time.Duration) error {
		sleeps++
		if d != time.Second {
			t.Fatalf("backoff=%s", d)
		}
		return nil
	}}}
	got := e.Run(context.Background(), Request{StageID: "check", Spec: workflow.CheckSpec{Mode: "exec", Argv: []string{"validate"}, InfraRetryMax: 2, InfraBackoffDurations: []time.Duration{time.Second, time.Second}}})
	if got.Outcome != OutcomePass || calls != 3 || sleeps != 2 {
		t.Fatalf("result=%+v calls=%d sleeps=%d", got, calls, sleeps)
	}
	e.Hooks.Exec = func(context.Context, []string, string) (ExecResult, error) { return ExecResult{ExitCode: 75}, nil }
	got = e.Run(context.Background(), Request{StageID: "check", Spec: workflow.CheckSpec{Mode: "exec", Argv: []string{"validate"}, InfraRetryMax: 0}})
	if got.Outcome != OutcomeInfraStalled {
		t.Fatalf("outcome=%s", got.Outcome)
	}
}

func TestRunUnlaunchableAndActionableExit(t *testing.T) {
	e := Engine{Hooks: Hooks{Exec: func(_ context.Context, argv []string, _ string) (ExecResult, error) {
		if argv[0] == "missing" {
			return ExecResult{ExitCode: 78}, nil
		}
		return ExecResult{ExitCode: 2}, nil
	}}}
	got := e.Run(context.Background(), Request{StageID: "check", Spec: workflow.CheckSpec{Mode: "exec", Argv: []string{"missing"}}})
	if got.Outcome != OutcomeConfigHold || got.Events[0].Kind != "loop.check.unlaunchable" {
		t.Fatalf("result=%+v", got)
	}
	got = e.Run(context.Background(), Request{StageID: "check", Spec: workflow.CheckSpec{Mode: "exec", Argv: []string{"invalid"}}})
	if got.Outcome != OutcomeFindings || len(got.Findings) != 1 {
		t.Fatalf("result=%+v", got)
	}
}

func TestRunMalformedAndSandboxRestoreRetry(t *testing.T) {
	calls, probes, restores := 0, 0, 0
	e := Engine{Hooks: Hooks{
		Review: func(context.Context, string, workflow.CheckSpec) (Verdict, error) {
			calls++
			if calls == 1 {
				return Verdict{Valid: false}, nil
			}
			return Verdict{Valid: true, Status: OutcomePass}, nil
		},
		Probe: func(context.Context, string) (ProbeResult, error) {
			probes++
			if probes == 1 {
				return ProbeResult{Clean: false}, nil
			}
			return ProbeResult{Clean: true}, nil
		},
		Restore: func(context.Context, string) error { restores++; return nil },
	}}
	got := e.Run(context.Background(), Request{StageID: "review", Readers: []Reader{{ID: "reader", Spec: workflow.CheckSpec{SandboxProbe: "domain:probe", MalformedRetryMax: 1}}}})
	if got.Outcome != OutcomePass || calls != 2 || probes != 2 || restores != 1 {
		t.Fatalf("result=%+v calls=%d probes=%d restores=%d", got, calls, probes, restores)
	}
}

func TestRunMalformedExhaustionAndRepeatWitnesses(t *testing.T) {
	e := Engine{Hooks: Hooks{Review: func(context.Context, string, workflow.CheckSpec) (Verdict, error) { return Verdict{Valid: false}, nil }}}
	got := e.Run(context.Background(), Request{StageID: "review", Readers: []Reader{{ID: "r", Spec: workflow.CheckSpec{MalformedRetryMax: 1}}}})
	if got.Outcome != OutcomeJudgeUnreadable {
		t.Fatalf("outcome=%s", got.Outcome)
	}
	got = e.Run(context.Background(), Request{StageID: "review", InputDigest: "same", PriorDigests: map[string]bool{"review\x00same": true}})
	if got.Outcome != OutcomeRepeatedFinding {
		t.Fatalf("digest outcome=%s", got.Outcome)
	}
	e.Hooks.Review = func(context.Context, string, workflow.CheckSpec) (Verdict, error) {
		return Verdict{Valid: true, Status: OutcomeFindings, Findings: []Finding{{Key: "stable"}}}, nil
	}
	got = e.Run(context.Background(), Request{StageID: "review", Readers: []Reader{{ID: "r", Spec: workflow.CheckSpec{}}}, PriorFindingKeys: map[string]bool{"stable": true}})
	if got.Outcome != OutcomeRepeatedFinding {
		t.Fatalf("finding outcome=%s", got.Outcome)
	}
}

func TestRunGroupOrdersFindingsAndRepairActors(t *testing.T) {
	e := Engine{Hooks: Hooks{Review: func(_ context.Context, id string, _ workflow.CheckSpec) (Verdict, error) {
		return Verdict{Valid: true, Status: OutcomeFindings, Findings: []Finding{{Key: id, Actor: map[string]string{"a": "worker", "b": "designer"}[id]}}}, nil
	}}}
	got := e.Run(context.Background(), Request{StageID: "group", Writer: "worker", RepairActorOrder: []string{"designer", "worker"}, Readers: []Reader{{ID: "a", Spec: workflow.CheckSpec{}}, {ID: "b", Spec: workflow.CheckSpec{}}}})
	if got.Outcome != OutcomeFindings || !reflect.DeepEqual([]string{got.Findings[0].Key, got.Findings[1].Key}, []string{"a", "b"}) {
		t.Fatalf("findings=%+v", got.Findings)
	}
	if !reflect.DeepEqual([]string{got.Batches[0].Actor, got.Batches[1].Actor}, []string{"designer", "worker"}) {
		t.Fatalf("batches=%+v", got.Batches)
	}
}

func TestExecRefusesPathEscape(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	binary := filepath.Join(outside, "check")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	e := Engine{Hooks: Hooks{Root: root}}
	got := e.Run(context.Background(), Request{StageID: "check", Spec: workflow.CheckSpec{Mode: "exec", Argv: []string{binary}}})
	if got.Outcome != OutcomeHardFail || got.Err == nil {
		t.Fatalf("escape outcome=%s err=%v", got.Outcome, got.Err)
	}
	if _, err := safePath(root, "../outside"); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("parent traversal error=%v", err)
	}
}

func TestExecCapturesOutputAndDistinguishesFindings(t *testing.T) {
	root := t.TempDir()
	binary := filepath.Join(root, "check")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\necho \"$1\" >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	e := Engine{Hooks: Hooks{Root: root}}
	run := func(message string) Result {
		return e.Run(context.Background(), Request{StageID: "check", Spec: workflow.CheckSpec{Mode: "exec", Argv: []string{binary, message}}})
	}
	first, second := run("first"), run("second")
	if first.Outcome != OutcomeFindings || second.Outcome != OutcomeFindings || first.Findings[0].Text == "" || first.Findings[0].Key == second.Findings[0].Key {
		t.Fatalf("first=%+v second=%+v", first, second)
	}
}

func TestExecTimeoutDuration(t *testing.T) {
	e := Engine{Hooks: Hooks{Exec: func(ctx context.Context, _ []string, _ string) (ExecResult, error) {
		<-ctx.Done()
		return ExecResult{}, ctx.Err()
	}}}
	got := e.Run(context.Background(), Request{StageID: "check", Spec: workflow.CheckSpec{Mode: "exec", Argv: []string{"unused"}, TimeoutDuration: 10 * time.Millisecond}})
	if got.Outcome != OutcomeInfraStalled || !errors.Is(got.Err, context.DeadlineExceeded) {
		t.Fatalf("result=%+v", got)
	}
}

func TestExecCommandContextTimeout(t *testing.T) {
	e := Engine{Hooks: Hooks{Root: t.TempDir()}}
	got := e.Run(context.Background(), Request{StageID: "check", Spec: workflow.CheckSpec{Mode: "exec", Argv: []string{"sh", "-c", "sleep 1"}, TimeoutDuration: 20 * time.Millisecond}})
	if got.Outcome != OutcomeInfraStalled || !errors.Is(got.Err, context.DeadlineExceeded) {
		t.Fatalf("result=%+v", got)
	}
}

func TestExecSymlinkEscape(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	target := filepath.Join(outside, "check")
	if err := os.WriteFile(target, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "check")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := safePath(root, link); !errors.Is(err, ErrPathEscape) {
		t.Fatalf("symlink escape error=%v", err)
	}
	got := (Engine{Hooks: Hooks{Root: root}}).Run(context.Background(), Request{StageID: "check", Spec: workflow.CheckSpec{Mode: "exec", Argv: []string{link}}})
	if got.Outcome != OutcomeHardFail || !errors.Is(got.Err, ErrPathEscape) {
		t.Fatalf("symlink outcome=%s err=%v", got.Outcome, got.Err)
	}
}

func TestStalledVerdictRetriesAsInfrastructure(t *testing.T) {
	calls, sleeps := 0, 0
	e := Engine{Hooks: Hooks{
		Review: func(context.Context, string, workflow.CheckSpec) (Verdict, error) {
			calls++
			return Verdict{Valid: true, Status: "stalled"}, nil
		},
		Sleep: func(_ context.Context, d time.Duration) error {
			sleeps++
			if d != 2*time.Second {
				t.Fatalf("backoff=%s", d)
			}
			return nil
		},
	}}
	got := e.Run(context.Background(), Request{StageID: "review", Readers: []Reader{{ID: "reader", Spec: workflow.CheckSpec{
		InfraRetryMax: 1, InfraBackoffDurations: []time.Duration{2 * time.Second}, MalformedRetryMax: 0,
	}}}})
	if got.Outcome != OutcomeInfraStalled || calls != 2 || sleeps != 1 {
		t.Fatalf("result=%+v calls=%d sleeps=%d", got, calls, sleeps)
	}
}

func TestValidNotDoneVerdictReturnsFindings(t *testing.T) {
	e := Engine{Hooks: Hooks{Review: func(context.Context, string, workflow.CheckSpec) (Verdict, error) {
		return Verdict{Valid: true, Status: "not-done", Findings: []Finding{{Key: "needs-work"}}}, nil
	}}}
	got := e.Run(context.Background(), Request{StageID: "review", Readers: []Reader{{ID: "reader", Spec: workflow.CheckSpec{}}}})
	if got.Outcome != OutcomeFindings || len(got.Findings) != 1 || got.Findings[0].Key != "needs-work" {
		t.Fatalf("result=%+v", got)
	}
}

func TestMalformedFindingStatusesRetryAndExhaust(t *testing.T) {
	for _, status := range []string{OutcomeFindings, "not-done"} {
		for _, malformedFinding := range []struct {
			name     string
			findings []Finding
		}{
			{name: "empty findings"},
			{name: "empty key", findings: []Finding{{Key: ""}}},
		} {
			t.Run(status+"/"+malformedFinding.name, func(t *testing.T) {
				calls := 0
				e := Engine{Hooks: Hooks{Review: func(context.Context, string, workflow.CheckSpec) (Verdict, error) {
					calls++
					return Verdict{Valid: true, Status: status, Findings: malformedFinding.findings}, nil
				}}}
				got := e.Run(context.Background(), Request{StageID: "review", Readers: []Reader{{ID: "reader", Spec: workflow.CheckSpec{MalformedRetryMax: 2}}}})
				if got.Outcome != OutcomeJudgeUnreadable || calls != 3 {
					t.Fatalf("result=%+v calls=%d", got, calls)
				}
			})
		}
	}
}

func TestConcurrentReadersProbeByReaderID(t *testing.T) {
	var mu sync.Mutex
	probed := map[string]bool{}
	e := Engine{Hooks: Hooks{
		Review: func(context.Context, string, workflow.CheckSpec) (Verdict, error) {
			return Verdict{Valid: true, Status: OutcomePass}, nil
		},
		Probe: func(_ context.Context, id string) (ProbeResult, error) {
			mu.Lock()
			probed[id] = true
			mu.Unlock()
			return ProbeResult{Clean: true}, nil
		},
	}}
	got := e.Run(context.Background(), Request{StageID: "group", Readers: []Reader{
		{ID: "reader-a", Spec: workflow.CheckSpec{SandboxProbe: "enabled"}},
		{ID: "reader-b", Spec: workflow.CheckSpec{SandboxProbe: "enabled"}},
	}})
	if got.Outcome != OutcomePass || len(probed) != 2 || !probed["reader-a"] || !probed["reader-b"] {
		t.Fatalf("result=%+v probed=%v", got, probed)
	}
}

func TestScopeAndTeardownOrdering(t *testing.T) {
	if ScopeAlive("abort_scope", OutcomeFindings) || !ScopeAlive("abort_scope", OutcomePass) || !ScopeAlive("", OutcomeHardFail) {
		t.Fatal("scope close policy mismatch")
	}
	stages := []workflow.Stage{{ID: "a"}, {ID: "clean", Role: "teardown"}, {ID: "b", Role: "teardown"}}
	got := TeardownStages(stages)
	if !reflect.DeepEqual([]string{got[0].ID, got[1].ID}, []string{"clean", "b"}) {
		t.Fatalf("teardown stages=%+v", got)
	}
}

func TestParentCancellationDuringExecStalls(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	e := Engine{Hooks: Hooks{Exec: func(context.Context, []string, string) (ExecResult, error) {
		cancel()
		return ExecResult{ExitCode: 1, Stderr: "cancelled"}, nil
	}}}
	got := e.Run(ctx, Request{StageID: "check", Spec: workflow.CheckSpec{Mode: "exec", Argv: []string{"x"}}})
	if got.Outcome != OutcomeInfraStalled {
		t.Fatalf("outcome=%s", got.Outcome)
	}
}

func TestSignalKilledChildStalls(t *testing.T) {
	e := Engine{Hooks: Hooks{Exec: func(context.Context, []string, string) (ExecResult, error) { return ExecResult{ExitCode: -1}, nil }}}
	got := e.Run(context.Background(), Request{StageID: "check", Spec: workflow.CheckSpec{Mode: "exec", Argv: []string{"x"}}})
	if got.Outcome != OutcomeInfraStalled {
		t.Fatalf("outcome=%s", got.Outcome)
	}
}

func TestRestoreErrorIsPropagated(t *testing.T) {
	want := errors.New("restore failed")
	e := Engine{Hooks: Hooks{
		Review: func(context.Context, string, workflow.CheckSpec) (Verdict, error) {
			return Verdict{Valid: true, Status: OutcomePass}, nil
		},
		Probe: func(_ context.Context, id string) (ProbeResult, error) {
			if id != "reader" {
				t.Fatalf("probe id=%q", id)
			}
			return ProbeResult{Clean: false}, nil
		},
		Restore: func(_ context.Context, id string) error {
			if id != "reader" {
				t.Fatalf("restore id=%q", id)
			}
			return want
		},
	}}
	got := e.Run(context.Background(), Request{StageID: "review", Readers: []Reader{{ID: "reader", Spec: workflow.CheckSpec{SandboxProbe: "enabled"}}}})
	if got.Outcome != OutcomeJudgeUnreadable || !errors.Is(got.Err, want) {
		t.Fatalf("result=%+v", got)
	}
}

func TestContextCancellationStalls(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	e := Engine{Hooks: Hooks{Exec: func(context.Context, []string, string) (ExecResult, error) {
		t.Fatal("checker launched after cancellation")
		return ExecResult{}, errors.New("unreachable")
	}}}
	got := e.Run(ctx, Request{StageID: "check", Spec: workflow.CheckSpec{Mode: "exec", Argv: []string{"x"}}})
	if got.Outcome != OutcomeInfraStalled {
		t.Fatalf("outcome=%s", got.Outcome)
	}
}

func TestRecordedHistoryIgnoresNonFindingHoldRetries(t *testing.T) {
	for _, kind := range []string{EventPassKind, EventFindingsKind, EventInfraStalledKind, EventConfigHoldKind, EventJudgeUnreadableKind, EventRepeatedFindingKind, EventHardFailKind, EventUnlaunchableKind} {
		if err := event.Register(kind, "tillr-drain"); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		code int
	}{
		{name: "infra-stalled", code: 75},
		{name: "config-hold", code: 78},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storePath := filepath.Join(t.TempDir(), "state.db")
			s, err := store.Open(context.Background(), storePath, true)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			calls := 0
			hooks := Hooks{Exec: func(context.Context, []string, string) (ExecResult, error) {
				calls++
				if calls == 1 {
					return ExecResult{ExitCode: tc.code}, nil
				}
				return ExecResult{ExitCode: 1, Stderr: "novel finding"}, nil
			}}
			writer := TransitionWriter{Store: storePath}
			req := RecordedRequest{ItemID: "item-a", RunID: "run-1", Request: Request{
				StageID: "review", InputDigest: "same-candidate", Spec: workflow.CheckSpec{Mode: "exec", Argv: []string{"validator"}, InfraRetryMax: 0},
			}}
			first, err := RunRecorded(context.Background(), writer, hooks, req)
			if err != nil {
				t.Fatal(err)
			}
			req.RunID = "run-2"
			second, err := RunRecorded(context.Background(), writer, hooks, req)
			if err != nil {
				t.Fatal(err)
			}
			if second.Outcome != OutcomeFindings {
				t.Fatalf("retry outcome = %q, want %q after %q", second.Outcome, OutcomeFindings, first.Outcome)
			}
			for _, event := range append(first.Events, second.Events...) {
				if event.Round != 1 {
					t.Fatalf("non-finding retry poisoned round: %+v", event)
				}
			}
		})
	}
}
