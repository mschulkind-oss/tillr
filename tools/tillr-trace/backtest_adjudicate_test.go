package main

import (
	"bytes"
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeAdjudicator returns a fixed class per case index and records every call.
type fakeAdjudicator struct {
	classes map[int]string
	fail    map[int]error
	calls   []int
}

func (f *fakeAdjudicator) Adjudicate(_ context.Context, job AdjudicationJob) (AdjudicationResult, error) {
	f.calls = append(f.calls, job.CaseIndex)
	if err := f.fail[job.CaseIndex]; err != nil {
		return AdjudicationResult{}, err
	}
	return AdjudicationResult{Class: f.classes[job.CaseIndex], Reason: "fake"}, nil
}

// adjCell is one candidate's cell on a case with the given baseline.
func adjCell(c BacktestCase, label, status, verdict string, cost float64) BacktestCell {
	return BacktestCell{Case: c, Candidate: BacktestCandidate{Label: label},
		Outcome: BacktestOutcome{Status: status, Verdict: verdict, CostUSD: cost}}
}

// adjFixtureReport has three cases: 0 unanimous PASS, 1 unanimous FAIL, 2 contested.
func adjFixtureReport() BacktestReport {
	c0 := BacktestCase{Index: 0, BaselineVerdict: "PASS", BaselineCostUSD: 0.5}
	c1 := BacktestCase{Index: 1, BaselineVerdict: "FAIL", BaselineCostUSD: 0.5}
	c2 := BacktestCase{Index: 2, BaselineVerdict: "PASS", BaselineCostUSD: 0.5}
	return BacktestReport{
		SchemaVersion: backtestSchemaVersion, Kind: "backtest.report",
		Cohort: []BacktestCase{c0, c1, c2},
		Cells: []BacktestCell{
			adjCell(c0, "a", "ok", "PASS", 0.1), adjCell(c0, "b", "ok", "PASS", 0.1),
			adjCell(c1, "a", "ok", "FAIL", 0.1), adjCell(c1, "b", "ok", "FAIL", 0.1),
			adjCell(c2, "a", "ok", "PASS", 0.1), adjCell(c2, "b", "ok", "FAIL", 0.2),
		},
	}
}

func writeAdjFixture(t *testing.T, dir string, report BacktestReport) {
	t.Helper()
	body, err := marshalBacktest(report)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, backtestReportFile), body, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestBacktestAdjudicateClassesUnanimousWithoutModelAndContestedOnce(t *testing.T) {
	dir := backtestFixtureDir(t)
	writeAdjFixture(t, dir, adjFixtureReport())
	report, err := loadBacktestReport(dir)
	if err != nil {
		t.Fatal(err)
	}
	gt, err := loadBacktestGroundTruth(dir)
	if err != nil {
		t.Fatal(err)
	}
	fake := &fakeAdjudicator{classes: map[int]string{2: truthFalseAlarm}}
	if err := adjudicateBacktestCohort(fake, time.Minute, report, &gt); err != nil {
		t.Fatal(err)
	}
	if len(fake.calls) != 1 || fake.calls[0] != 2 {
		t.Fatalf("adjudicator calls = %v, want only the contested case 2", fake.calls)
	}
	want := map[int]string{0: truthClean, 1: truthRealDefect, 2: truthFalseAlarm}
	for idx, class := range want {
		if got := gt.truthByCase()[idx]; got != class {
			t.Fatalf("case %d class = %q, want %q", idx, got, class)
		}
	}
	if err := writeBacktestGroundTruth(dir, gt); err != nil {
		t.Fatal(err)
	}
	// A second pass reads the saved file and classifies nothing new.
	again, err := loadBacktestGroundTruth(dir)
	if err != nil {
		t.Fatal(err)
	}
	fake2 := &fakeAdjudicator{}
	if err := adjudicateBacktestCohort(fake2, time.Minute, report, &again); err != nil {
		t.Fatal(err)
	}
	if len(fake2.calls) != 0 || len(again.Cases) != 3 {
		t.Fatalf("second pass calls = %v cases = %d, want none and 3", fake2.calls, len(again.Cases))
	}
}

func TestBacktestGroundTruthKeepsHumanOverrideOnRescore(t *testing.T) {
	dir := backtestFixtureDir(t)
	writeAdjFixture(t, dir, adjFixtureReport())
	gt := BacktestGroundTruth{SchemaVersion: backtestSchemaVersion, Kind: backtestGroundTruthKind, Cases: []GroundTruthCase{
		{CaseIndex: 2, Class: truthFalseAlarm, Reason: "model", Override: truthRealDefect, OverriddenBy: "matt"},
	}}
	if err := writeBacktestGroundTruth(dir, gt); err != nil {
		t.Fatal(err)
	}
	loaded, err := loadBacktestGroundTruth(dir)
	if err != nil {
		t.Fatal(err)
	}
	report, _ := loadBacktestReport(dir)
	// The adjudicator would say clean now; the saved entry must not be re-classed.
	fake := &fakeAdjudicator{classes: map[int]string{2: truthClean}}
	if err := adjudicateBacktestCohort(fake, time.Minute, report, &loaded); err != nil {
		t.Fatal(err)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("adjudicator re-ran for a classed case: %v", fake.calls)
	}
	if err := writeBacktestGroundTruth(dir, loaded); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, backtestGroundTruthFile))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(raw, []byte(`"override": "real_defect"`)) || !bytes.Contains(raw, []byte(`"overridden_by": "matt"`)) {
		t.Fatalf("override lost on rewrite:\n%s", raw)
	}
	if got := loaded.truthByCase()[2]; got != truthRealDefect {
		t.Fatalf("effective class = %q, want the override real_defect", got)
	}
}

func TestBacktestAdjudicateKeepsEntriesWhenAdjudicatorFails(t *testing.T) {
	dir := backtestFixtureDir(t)
	writeAdjFixture(t, dir, adjFixtureReport())
	report, _ := loadBacktestReport(dir)
	gt, _ := loadBacktestGroundTruth(dir)
	fake := &fakeAdjudicator{fail: map[int]error{2: errors.New("provider down")}}
	err := adjudicateBacktestCohort(fake, time.Minute, report, &gt)
	if err == nil || !strings.Contains(err.Error(), "provider down") {
		t.Fatalf("err = %v, want the adjudicator failure", err)
	}
	if !gt.has(0) || !gt.has(1) || gt.has(2) {
		t.Fatalf("cases = %+v, want the unanimous cases kept and contested case 2 absent", gt.Cases)
	}
}

func TestBacktestAdjudicateNeedsAdjudicatorForContestedCase(t *testing.T) {
	report := adjFixtureReport()
	gt := BacktestGroundTruth{SchemaVersion: backtestSchemaVersion, Kind: backtestGroundTruthKind, Cases: []GroundTruthCase{}}
	if err := adjudicateBacktestCohort(nil, time.Minute, report, &gt); err == nil {
		t.Fatal("a contested case with no adjudicator must refuse")
	}
}

func TestBacktestAdjudicateRejectsBadClassOnLoad(t *testing.T) {
	dir := backtestFixtureDir(t)
	body := []byte(`{"schema_version":1,"kind":"backtest.ground_truth","cases":[{"case_index":0,"class":"maybe"}]}`)
	if err := os.WriteFile(filepath.Join(dir, backtestGroundTruthFile), body, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadBacktestGroundTruth(dir); err == nil {
		t.Fatal("unknown class must not load")
	}
}

func TestBacktestAdjudicationFooterTakesLastFooter(t *testing.T) {
	class, ok := parseAdjudicationFooter("first ADJUDICATION: false_alarm\nnow ADJUDICATION: real_defect")
	if !ok || class != truthRealDefect {
		t.Fatalf("footer = %q %v, want real_defect", class, ok)
	}
	if _, ok := parseAdjudicationFooter("ADJUDICATION: maybe"); ok {
		t.Fatal("an unknown class is not a footer")
	}
}

func TestBacktestScoreProtocolFailuresStayOutOfRecall(t *testing.T) {
	truth := map[int]string{0: truthRealDefect, 1: truthClean}
	real := BacktestCase{Index: 0, BaselineVerdict: "FAIL"}
	clean := BacktestCase{Index: 1, BaselineVerdict: "PASS"}
	cells := []BacktestCell{
		adjCell(real, "m", "ok", "FAIL", 0),    // caught
		adjCell(real, "m", "timeout", "", 0),   // unscored, not missed
		adjCell(real, "m", "no-footer", "", 0), // unscored, not missed
		adjCell(clean, "m", "ok", "FAIL", 0),   // false alarm
		adjCell(clean, "m", "ok", "PASS", 0),   // clean
		adjCell(clean, "m", "timeout", "", 0),  // never a false alarm
		adjCell(real, "m", "ok", "PASS", 0),    // missed
	}
	got := summarizeBacktestCandidates([]BacktestCandidate{{Label: "m"}}, cells, truth)[0]
	if got.RealDefectCaught != 1 || got.RealDefectMissed != 1 || got.RealDefectUnscored != 2 {
		t.Fatalf("real-defect counts = caught %d missed %d unscored %d, want 1 1 2",
			got.RealDefectCaught, got.RealDefectMissed, got.RealDefectUnscored)
	}
	if got.FalseAlarms != 1 || got.NonDefectCases != 2 {
		t.Fatalf("false alarms = %d of %d ok non-defect cells, want 1 of 2", got.FalseAlarms, got.NonDefectCases)
	}
	if got.RealDefectRecall == nil || *got.RealDefectRecall != 0.5 {
		t.Fatalf("recall = %v, want 0.5 (1 caught, 1 missed)", got.RealDefectRecall)
	}
	if got.FalseAlarmRate == nil || *got.FalseAlarmRate != 0.5 {
		t.Fatalf("false-alarm rate = %v, want 0.5", got.FalseAlarmRate)
	}
	if got.Timeouts != 2 || got.NoFooter != 1 || got.Errors != 0 {
		t.Fatalf("protocol counts timeouts %d no_footer %d errors %d, want 2 1 0", got.Timeouts, got.NoFooter, got.Errors)
	}
}

func TestBacktestScoreEffectiveUSDAddsFalseAlarmRetries(t *testing.T) {
	c := BacktestCase{Index: 1, BaselineVerdict: "PASS", BaselineCostUSD: 0.5}
	cells := []BacktestCell{
		adjCell(c, "m", "ok", "FAIL", 0.2), // false alarm, costs a retry
		adjCell(c, "m", "ok", "PASS", 0.4),
	}
	truth := map[int]string{1: truthClean}
	got := summarizeBacktestCandidates([]BacktestCandidate{{Label: "m"}}, cells, truth)[0]
	// Total real spend 0.6; baseline 1.0; average per cell 0.3; one false alarm adds one 0.3 retry.
	assertNear(t, "total", got.TotalCostUSD, 0.6)
	assertNear(t, "baseline", got.BaselineUSD, 1.0)
	assertNear(t, "avg", got.AvgUSD, 0.3)
	assertNear(t, "effective", got.EffectiveUSD, 0.9)
	assertNear(t, "cost ratio", *got.CostRatio, 0.6)
	assertNear(t, "effective ratio", *got.EffectiveCostRatio, 0.9)
}

func TestBacktestScoreRatesAreNilWithoutDenominator(t *testing.T) {
	c := BacktestCase{Index: 0, BaselineVerdict: "PASS"}
	cells := []BacktestCell{adjCell(c, "m", "ok", "PASS", 0.1)}
	got := summarizeBacktestCandidates([]BacktestCandidate{{Label: "m"}}, cells, nil)[0]
	if got.RealDefectRecall != nil || got.FalseAlarmRate != nil || got.CostRatio != nil {
		t.Fatalf("rates with no denominator must be nil: %+v", got.CandidateScore)
	}
	var b strings.Builder
	writeCostMatrix(&b, []costMatrixRow{{Label: "m", Score: got.CandidateScore, TotalUSD: 0.1}})
	if !strings.Contains(b.String(), "| n/a |") {
		t.Fatalf("cost table should print n/a for an empty denominator:\n%s", b.String())
	}
}

func TestBacktestCostMatrixHeadsRecallAndEffectiveUSD(t *testing.T) {
	var b strings.Builder
	writeCostMatrix(&b, nil)
	head := b.String()
	for _, col := range []string{"Real-Defect Recall", "False-Alarm Rate", "Effective USD", "Cost vs Baseline", "Timeout", "No-Footer"} {
		if !strings.Contains(head, col) {
			t.Fatalf("cost matrix missing column %q:\n%s", col, head)
		}
	}
}

func assertNear(t *testing.T, name string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-9 {
		t.Fatalf("%s = %v, want %v", name, got, want)
	}
}
