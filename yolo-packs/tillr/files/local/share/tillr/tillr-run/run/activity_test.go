package run

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeProcs is a stub harness group: each process is pid -> (start, total ticks).
type fakeProcs struct {
	procs map[int][2]int64
	err   error
}

func (f *fakeProcs) read() (string, error) {
	if f.err != nil {
		return "", f.err
	}
	var b strings.Builder
	for pid, p := range f.procs {
		// pid:start:utime:stime:cutime:cstime; the total is what matters here.
		fmt.Fprintf(&b, "%d:%d:%d:0:0:0;", pid, p[0], p[1])
	}
	return b.String(), nil
}

type fixture struct {
	t        *testing.T
	dir      string
	procs    *fakeProcs
	rec      *activityRecorder
	appended []time.Time
	failNext int
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	f := &fixture{t: t, dir: dir, procs: &fakeProcs{procs: map[int][2]int64{}}}
	f.rec = newActivityRecorder(filepath.Join(dir, "run.log"), filepath.Join(dir, "stream.err"), f.procs.read, func(at time.Time) error {
		if f.failNext > 0 {
			f.failNext--
			return errors.New("store busy")
		}
		f.appended = append(f.appended, at)
		return nil
	})
	return f
}

// tick is one wait-loop second: observe, then flush, as observeActivity does.
func (f *fixture) tick(now time.Time) {
	f.rec.observe(now)
	f.rec.flush(now)
}

func (f *fixture) writeLog(n int) {
	f.t.Helper()
	path := filepath.Join(f.dir, "run.log")
	fh, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		f.t.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.WriteString(strings.Repeat("x", n)); err != nil {
		f.t.Fatal(err)
	}
}

var t0 = time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)

func TestActivityBaselineDoesNotStamp(t *testing.T) {
	f := newFixture(t)
	f.procs.procs[10] = [2]int64{5, 500}
	f.tick(t0)
	if len(f.appended) != 0 {
		t.Fatalf("baseline appended %v", f.appended)
	}
}

func TestActivityOutputGrowthIsRecordedAtItsTick(t *testing.T) {
	f := newFixture(t)
	f.tick(t0)
	f.writeLog(5)
	at := t0.Add(3 * time.Second)
	f.tick(at)
	if len(f.appended) != 1 || !f.appended[0].Equal(at) {
		t.Fatalf("appended %v, want one at %v", f.appended, at)
	}
}

func TestActivityNewProcessCounts(t *testing.T) {
	f := newFixture(t)
	f.tick(t0)
	f.procs.procs[10] = [2]int64{5, 0}
	at := t0.Add(15 * time.Second)
	f.tick(at)
	if len(f.appended) != 1 || !f.appended[0].Equal(at) {
		t.Fatalf("new process: appended %v, want %v", f.appended, at)
	}
}

// 100 ticks (1 CPU-second) per 15-second sample counts on every sample.
func TestActivitySteadyVerificationCountsEverySample(t *testing.T) {
	f := newFixture(t)
	f.procs.procs[10] = [2]int64{5, 0}
	f.tick(t0)
	var ticks int64
	for i := 1; i <= 3; i++ {
		ticks += 100
		f.procs.procs[10] = [2]int64{5, ticks}
		at := t0.Add(time.Duration(15*i) * time.Second)
		f.tick(at)
		// Flush is throttled to one minute; the newest stamp is what matters here.
		if got := f.rec.lastObserved; !got.Equal(at) {
			t.Fatalf("sample %d: lastObserved %v, want %v", i, got, at)
		}
	}
}

// A burst followed by flat samples is stamped once, at the sample after the burst.
func TestActivityBurstThenFlatStampsOnce(t *testing.T) {
	f := newFixture(t)
	f.procs.procs[10] = [2]int64{5, 0}
	f.tick(t0)
	f.procs.procs[10] = [2]int64{5, 300}
	burst := t0.Add(15 * time.Second)
	f.tick(burst)
	flat := t0.Add(30 * time.Second)
	f.tick(flat)
	f.tick(t0.Add(45 * time.Second))
	if !f.rec.lastObserved.Equal(burst) {
		t.Fatalf("lastObserved %v, want the burst sample %v", f.rec.lastObserved, burst)
	}
	if len(f.appended) != 1 {
		t.Fatalf("appended %v, want one", f.appended)
	}
}

func TestActivitySmallGrowthAndExitedProcessDoNotCount(t *testing.T) {
	f := newFixture(t)
	f.procs.procs[10] = [2]int64{5, 0}
	f.procs.procs[11] = [2]int64{6, 900}
	f.tick(t0)
	// 9 ticks of growth is below the cutoff; process 11 exits and is not a drop.
	f.procs.procs[10] = [2]int64{5, 9}
	delete(f.procs.procs, 11)
	f.tick(t0.Add(15 * time.Second))
	if !f.rec.lastObserved.IsZero() {
		t.Fatalf("below-cutoff sample stamped %v", f.rec.lastObserved)
	}
}

func TestActivityRecordingIsThrottledToOneMinute(t *testing.T) {
	f := newFixture(t)
	f.tick(t0)
	f.writeLog(1)
	f.tick(t0.Add(time.Second))
	if len(f.appended) != 1 {
		t.Fatalf("first activity: appended %v", f.appended)
	}
	f.writeLog(1)
	f.tick(t0.Add(10 * time.Second))
	if len(f.appended) != 1 {
		t.Fatalf("within a minute: appended %v, want still one", f.appended)
	}
	f.tick(t0.Add(time.Minute + time.Second))
	if len(f.appended) != 2 || !f.appended[1].Equal(t0.Add(10*time.Second)) {
		t.Fatalf("after a minute: appended %v, want the 10s activity time", f.appended)
	}
}

// A failed append keeps the activity pending and is retried on the next tick.
func TestActivityAppendFailureRetries(t *testing.T) {
	f := newFixture(t)
	f.tick(t0)
	f.writeLog(1)
	f.failNext = 1
	f.tick(t0.Add(time.Second))
	if len(f.appended) != 0 {
		t.Fatalf("failed append recorded %v", f.appended)
	}
	f.tick(t0.Add(2 * time.Second))
	if len(f.appended) != 1 || !f.appended[0].Equal(t0.Add(time.Second)) {
		t.Fatalf("retry: appended %v", f.appended)
	}
}

func TestParseProcTicks(t *testing.T) {
	got := parseProcTicks("10:5:1:2:3:4;11:6:x:0:0:0;")
	if len(got) != 1 || got["10:5"] != 10 {
		t.Fatalf("parseProcTicks = %v", got)
	}
}

// When /proc cannot be read, the recorder reports one observation error for the run of
// identical failures, keeps counting output growth, and does not stop the run.
func TestActivityUnreadableProcReportsOnceAndKeepsOutput(t *testing.T) {
	f := newFixture(t)
	var reported []string
	f.rec.reportErr = func(message string) error {
		reported = append(reported, message)
		return nil
	}
	f.procs.err = errors.New("permission denied")

	f.tick(t0)
	f.writeLog(4)
	f.tick(t0.Add(time.Second))
	for s := 15; s <= 60; s += 15 {
		f.tick(t0.Add(time.Duration(s) * time.Second))
	}

	if len(reported) != 1 || !strings.Contains(reported[0], "permission denied") {
		t.Fatalf("reported = %q, want one observation error naming the failure", reported)
	}
	if len(f.appended) != 1 || !f.appended[0].Equal(t0.Add(time.Second)) {
		t.Fatalf("appended = %v, want the output activity at t0+1s", f.appended)
	}

	// A readable sample clears the failure, so a later failure is reported again.
	f.procs.err = nil
	f.tick(t0.Add(75 * time.Second))
	f.procs.err = errors.New("permission denied")
	f.tick(t0.Add(90 * time.Second))
	if len(reported) != 2 {
		t.Fatalf("reported after recovery = %q, want a second observation error", reported)
	}
}

// A failed process sample invalidates the CPU baseline: growth from before the failure
// is not counted against the next readable sample, so sub-threshold CPU use across a
// failed sample does not record activity.
func TestActivityFailedSampleInvalidatesCPUBaseline(t *testing.T) {
	f := newFixture(t)
	f.procs.procs[10] = [2]int64{5, 0}
	f.tick(t0)
	f.procs.err = errors.New("permission denied")
	f.tick(t0.Add(15 * time.Second))
	f.procs.err = nil
	// 12 ticks since the pre-failure sample, but 6 per interval: below the cutoff.
	f.procs.procs[10] = [2]int64{5, 12}
	f.tick(t0.Add(30 * time.Second))
	f.procs.procs[10] = [2]int64{5, 18}
	f.tick(t0.Add(45 * time.Second))
	if !f.rec.lastObserved.IsZero() || len(f.appended) != 0 {
		t.Fatalf("sub-threshold CPU across a failed sample recorded activity %v", f.rec.lastObserved)
	}
}
