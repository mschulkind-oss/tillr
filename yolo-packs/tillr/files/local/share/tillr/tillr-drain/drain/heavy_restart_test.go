package drain

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestHeavyLoopRestartReusesCompletedCheckOnFirstTick(t *testing.T) {
	root, _ := heavyRepo(t)
	work := scratchUnderDurable(t)
	checks := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(checks, 0755); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b"} {
		writeForkFile(t, filepath.Join(checks, id+".json"), `{"id":"`+id+`","scope":"tree","tier":"heavy"}`)
	}
	tip := heavyCommit(t, root, "ready")
	calls := filepath.Join(work, "calls")
	entered := filepath.Join(work, "entered-b")
	gate := executable(t, `id=all
while [ "$#" -gt 0 ]; do
 if [ "$1" = --only ]; then shift; id=$1; fi
 shift
done
echo "$id" >> `+calls+`
if [ "$id" = b ] && [ ! -e `+entered+` ]; then touch `+entered+`; sleep 1000; fi
printf '{"kind":"gate.verdict","payload":{"checks":[{"check_id":"%s","result":"pass"}]}}\n' "$id"`)
	s, err := store.InitFixture(context.Background(), filepath.Join(work, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	var log bytes.Buffer
	makeLoop := func() *Loop {
		steps := &ProcessSteps{Root: root, LaneRoot: work, HeavyGateBin: gate}
		judge := heavyTestSteps{judge: steps.JudgeHeavy}
		return &Loop{gatePolicy: GatePolicy{LandingStrategy: "after-merge"}, cfg: LoopConfig{Root: root, Store: s.Path(), LaneRoot: work, Steps: judge, Now: time.Now, Report: &log}}
	}
	l := makeLoop()
	if err := l.maybeRolling(ctx, tip, false, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(hangGuard)
waiting:
	for {
		if _, err := os.Stat(entered); err == nil {
			break waiting
		}
		select {
		case <-deadline:
			cancel()
			l.heavyState.WG.Wait()
			t.Fatal("second check did not start")
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	l.heavyState.WG.Wait()
	raw, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "a\nb\n" {
		t.Fatalf("first loop ran %q", raw)
	}
	// A new Loop has no in-memory trigger state and no new landing. Its very first tick owes proof.
	l = makeLoop()
	if err := l.maybeRolling(context.Background(), tip, false, &LoopResult{}); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	raw, err = os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "a\nb\nb\n" || !strings.Contains(log.String(), "reused checks=a") {
		t.Fatalf("calls=%q log=%s", raw, log.String())
	}
	status, err := ReadHeavyStatus(context.Background(), root, s.Path())
	if err != nil || status.GreenCommit != tip || status.GreenProvedAt.IsZero() {
		t.Fatalf("status=%+v err=%v", status, err)
	}
	if line := heavyStatusLine(status); !strings.Contains(line, "green="+shortSHA(tip)) || !strings.Contains(line, "proved_age=") {
		t.Fatal(line)
	}
}

// Each start of the loop has time for one check before it is replaced, and unrelated
// commits land between starts. Passes whose reads did not change carry forward, so the
// green pointer still reaches the newest tip instead of staying unproved.
func TestHeavyRepeatedRestartsCarryPassesForwardAndAdvanceGreen(t *testing.T) {
	root, base := heavyRepo(t)
	work := scratchUnderDurable(t)
	checks := filepath.Join(root, "tools", "gate", "checks")
	if err := os.MkdirAll(checks, 0755); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b", "c"} {
		writeForkFile(t, filepath.Join(checks, id+".json"), `{"id":"`+id+`","scope":"tree","tier":"heavy","reads":["read-`+id+`/"]}`)
	}
	heavyGit(t, root, "add", ".")
	heavyGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "declarations")
	declCommit := heavyGit(t, root, "rev-parse", "HEAD")
	heavyGit(t, root, "update-ref", GreenRef, base)
	calls := filepath.Join(work, "calls")
	// A check passes only when the test has allowed it; any other check hangs until the
	// loop is cancelled, which is "the loop was replaced mid-run".
	gate := executable(t, `id=all
while [ "$#" -gt 0 ]; do
 if [ "$1" = --only ]; then shift; id=$1; fi
 shift
done
echo "$id" >> `+calls+`
if [ ! -e `+work+`/allow-$id ]; then touch `+work+`/entered-$id; sleep 1000; fi
printf '{"kind":"gate.verdict","payload":{"checks":[{"check_id":"%s","result":"pass"}]}}\n' "$id"`)
	s, err := store.InitFixture(context.Background(), filepath.Join(work, "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	recordFixtureLandings(t, s.Path(), declCommit)
	start := func(ctx context.Context, tip string) *Loop {
		steps := &ProcessSteps{Root: root, LaneRoot: work, HeavyGateBin: gate}
		l := &Loop{gatePolicy: GatePolicy{LandingStrategy: "after-merge"}, cfg: LoopConfig{Root: root, Store: s.Path(), LaneRoot: work, Steps: heavyTestSteps{judge: steps.JudgeHeavy}, Now: time.Now, Report: io.Discard}}
		if err := l.maybeRolling(ctx, tip, false, &LoopResult{}); err != nil {
			t.Fatal(err)
		}
		return l
	}
	allow := func(id string) {
		if err := os.WriteFile(filepath.Join(work, "allow-"+id), nil, 0644); err != nil {
			t.Fatal(err)
		}
	}
	interrupted := func(tip, hung string) {
		ctx, cancel := context.WithCancel(context.Background())
		l := start(ctx, tip)
		deadline := time.After(hangGuard)
		for {
			if _, err := os.Stat(filepath.Join(work, "entered-"+hung)); err == nil {
				break
			}
			select {
			case <-deadline:
				cancel()
				l.heavyState.WG.Wait()
				t.Fatalf("check %s did not start", hung)
			case <-time.After(10 * time.Millisecond):
			}
		}
		cancel()
		l.heavyState.WG.Wait()
		if got := heavyGit(t, root, "rev-parse", GreenRef); got != base {
			t.Fatalf("green moved to %s before every check passed", got)
		}
	}
	allow("a")
	c1 := heavyCommit(t, root, "one")
	recordFixtureLandings(t, s.Path(), c1)
	interrupted(c1, "b")
	allow("b")
	c2 := heavyCommit(t, root, "two")
	recordFixtureLandings(t, s.Path(), c2)
	interrupted(c2, "c")
	allow("c")
	tip := heavyCommit(t, root, "three")
	recordFixtureLandings(t, s.Path(), tip)
	l := start(context.Background(), tip)
	l.heavyState.WG.Wait()
	raw, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "a\nb\nb\nc\nc\n" {
		t.Fatalf("checks ran %q", raw)
	}
	if got := heavyGit(t, root, "rev-parse", GreenRef); got != tip {
		t.Fatalf("green=%s want %s", got, tip)
	}
}

// A restart that cuts the culprit search short leaves its finished replays on disk; the
// next start does not run them again and still files the fixer.
