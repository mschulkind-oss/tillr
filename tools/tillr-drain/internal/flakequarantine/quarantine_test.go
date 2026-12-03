package flakequarantine

import (
	"testing"
)

func TestJudgeUnrelatedChangeQuarantinesWithinCaps(t *testing.T) {
	res := Judge(JudgmentInput{
		Source:       SourcePostGate,
		ChangeSHA:    "abcdef123456",
		ChangedPaths: []string{"docs/guide.md", "tools/tillr-view/waiting.go"},
		FailingTests: []FailingTest{
			{Selector: "go-test:tools/tillr-drain:example.com/tillr-drain/drain:TestFlaky", CheckID: "go-test-tillr-drain", FirstLine: "flaky_test.go:12: timeout"},
		},
		CurrentQuarantined: 2,
	})
	if res.Verdict != VerdictUnrelated {
		t.Fatalf("Verdict = %q, want %q (reason: %s)", res.Verdict, VerdictUnrelated, res.Reason)
	}
	if len(res.QuarantineTargets) != 1 || res.QuarantineTargets[0].Selector != "go-test:tools/tillr-drain:example.com/tillr-drain/drain:TestFlaky" {
		t.Fatalf("QuarantineTargets = %+v", res.QuarantineTargets)
	}
}

func TestJudgeCausedBySameModuleChangeRefusesQuarantine(t *testing.T) {
	res := Judge(JudgmentInput{
		Source:       SourcePreGate,
		ChangeSHA:    "abcdef123456",
		ChangedPaths: []string{"tools/tillr-drain/drain/loop.go"},
		FailingTests: []FailingTest{
			{Selector: "go-test:tools/tillr-drain:example.com/tillr-drain/drain:TestLoop", CheckID: "go-test-tillr-drain", FirstLine: "loop_test.go:42: failed"},
		},
	})
	if res.Verdict != VerdictCausedByChange {
		t.Fatalf("Verdict = %q, want %q (reason: %s)", res.Verdict, VerdictCausedByChange, res.Reason)
	}
	if len(res.CausedTargets) != 1 {
		t.Fatalf("CausedTargets = %+v", res.CausedTargets)
	}
}

func TestJudgeDifferentSubpackageTestFileIsUnrelated(t *testing.T) {
	res := Judge(JudgmentInput{
		Source:       SourcePreGate,
		ChangeSHA:    "abcdef123456",
		ChangedPaths: []string{"tools/tillr-drain/heavy/status_test.go"},
		FailingTests: []FailingTest{
			{Selector: "go-test:tools/tillr-drain:example.com/tillr-drain/drain:TestFlaky", CheckID: "go-test-tillr-drain", FirstLine: "flaky_test.go:9: boom"},
		},
	})
	if res.Verdict != VerdictUnrelated {
		t.Fatalf("Verdict = %q, want %q (reason: %s)", res.Verdict, VerdictUnrelated, res.Reason)
	}
}

func TestJudgeBlastRadiusCapExceedingThreeTests(t *testing.T) {
	res := Judge(JudgmentInput{
		Source:       SourcePostGate,
		ChangeSHA:    "abcdef123456",
		ChangedPaths: []string{"docs/guide.md"},
		FailingTests: []FailingTest{
			{Selector: "go-test:tools/m:example.com/m:Test1"},
			{Selector: "go-test:tools/m:example.com/m:Test2"},
			{Selector: "go-test:tools/m:example.com/m:Test3"},
			{Selector: "go-test:tools/m:example.com/m:Test4"},
		},
	})
	if res.Verdict != VerdictBlastRadiusExceeded {
		t.Fatalf("Verdict = %q, want %q", res.Verdict, VerdictBlastRadiusExceeded)
	}
}

func TestJudgeGlobalCapExceeded(t *testing.T) {
	res := Judge(JudgmentInput{
		Source:       SourcePostGate,
		ChangeSHA:    "abcdef123456",
		ChangedPaths: []string{"docs/guide.md"},
		FailingTests: []FailingTest{
			{Selector: "go-test:tools/m:example.com/m:Test1"},
			{Selector: "go-test:tools/m:example.com/m:Test2"},
		},
		CurrentQuarantined: DefaultGlobalCap - 1,
	})
	if res.Verdict != VerdictGlobalCapExceeded {
		t.Fatalf("Verdict = %q, want %q", res.Verdict, VerdictGlobalCapExceeded)
	}
}

func TestJudgeBuildFailureIsUnpinnable(t *testing.T) {
	res := Judge(JudgmentInput{
		Source:       SourcePreGate,
		ChangeSHA:    "abcdef123456",
		ChangedPaths: []string{"docs/guide.md"},
		FailingTests: []FailingTest{
			{Selector: "go-test:tools/m:example.com/m:Test1", FirstLine: "FAIL example.com/m [build failed]"},
		},
	})
	if res.Verdict != VerdictUnpinnable {
		t.Fatalf("Verdict = %q, want %q", res.Verdict, VerdictUnpinnable)
	}
}
