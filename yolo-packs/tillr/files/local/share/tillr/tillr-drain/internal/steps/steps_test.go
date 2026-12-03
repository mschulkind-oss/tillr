package steps

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestRunOutputFilesNameBothStreamsUnderTheRunDir(t *testing.T) {
	t.Parallel()
	got := RunOutputFiles("", "/lane", "run-1")
	want := []string{
		filepath.Join("/lane", ".runs", "run-1", RunRecordFile),
		filepath.Join("/lane", ".runs", "run-1", RunStderrFile),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("RunOutputFiles = %v, want %v", got, want)
	}
}

func TestGateOutcomeFinishJudgmentPublishesOnce(t *testing.T) {
	t.Parallel()
	calls := 0
	g := GateOutcome{Outcome: GatePassed, Finish: func(cur GateOutcome) error {
		calls++
		return nil
	}}
	if err := g.FinishFailed(); err != nil {
		t.Fatal(err)
	}
	if err := g.FinishJudgment(); err != nil {
		t.Fatal(err)
	}
	if calls != 1 || g.Outcome != GateFailed || g.Finish != nil {
		t.Fatalf("calls=%d outcome=%q finish nil=%v, want one publish as failed", calls, g.Outcome, g.Finish == nil)
	}
}

func TestGateFailingChecksReadsOnlyFailedChecksSorted(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	body := `{"payload":{"checks":[{"check_id":"b","result":"fail"},{"check_id":"ok","result":"pass"},{"check_id":"a","result":"fail"}]}}`
	if err := os.WriteFile(filepath.Join(dir, "gate.verdict.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, c := range GateFailingChecks(dir, "run-x") {
		ids = append(ids, c.CheckID)
	}
	if !reflect.DeepEqual(ids, []string{"a", "b"}) {
		t.Fatalf("failing checks = %v, want [a b]", ids)
	}
}
