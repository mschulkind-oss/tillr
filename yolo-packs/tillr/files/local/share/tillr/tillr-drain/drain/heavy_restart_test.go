package drain

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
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

func TestHeavyUnattributableRangeFilesFixerWithBothEndpoints(t *testing.T) {
	for _, kind := range []string{"base-red", "no-touching-commits", "multiple-last-green"} {
		t.Run(kind, func(t *testing.T) {
			root, base := heavyRepo(t)
			heavyGit(t, root, "update-ref", GreenRef, base)
			landing := heavyCommit(t, root, "landing")
			last := landing
			if kind == "multiple-last-green" {
				last = heavyCommit(t, root, "last-green")
			}
			var tip string
			if kind == "no-touching-commits" {
				if err := os.WriteFile(filepath.Join(root, "unrelated"), []byte("unrelated"), 0644); err != nil {
					t.Fatal(err)
				}
				heavyGit(t, root, "add", ".")
				heavyGit(t, root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.invalid", "commit", "-qm", "unrelated")
				tip = heavyGit(t, root, "rev-parse", "HEAD")
			} else {
				tip = heavyCommit(t, root, "red")
			}
			s, err := store.InitFixture(context.Background(), filepath.Join(scratchUnderDurable(t), "store.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if kind != "no-touching-commits" {
				if err := s.WriteTx(context.Background(), func(tx *store.Tx) error { return recordFixtureLanding(tx, "fixture", "fixture-run", landing, 0) }); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "multiple-last-green" {
				if err := s.WriteTx(context.Background(), func(tx *store.Tx) error { return recordFixtureLanding(tx, "fixture-last", "fixture-run-last", last, 1) }); err != nil {
					t.Fatal(err)
				}
			}
			replayed := []string{}
			reads := []string{"value"}
			if kind == "no-touching-commits" {
				reads = []string{"other"}
			}
			steps := heavyTestSteps{judge: func(_ context.Context, dir, only string) ([]HeavyCheck, error) {
				sha := heavyGit(t, dir, "rev-parse", "HEAD")
				if only != "" {
					replayed = append(replayed, sha)
				}
				result := "pass"
				if sha == tip || kind == "base-red" || (kind == "multiple-last-green" && sha == landing) {
					result = "fail"
				}
				if only != "" && kind == "multiple-last-green" && sha == tip {
					result = "pass"
				}
				detail := ""
				if result == "fail" {
					detail = "unit output: fail"
				}
				return []HeavyCheck{{CheckID: "unit", Result: result, Detail: detail, Reads: reads}}, nil
			}}
			var log bytes.Buffer
			l := &Loop{gatePolicy: GatePolicy{LandingStrategy: "after-merge"}, cfg: LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: &log}}
			if err := l.startHeavy(context.Background(), tip); err != nil {
				t.Fatal(err)
			}
			l.heavyState.WG.Wait()
			var text string
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error { return r.QueryRow(`SELECT text FROM item_criteria`).Scan(&text) }); err != nil {
				t.Fatalf("no fixer: %v; %s", err, log.String())
			}
			if !strings.Contains(text, base[:7]) || !strings.Contains(text, tip[:7]) || !strings.Contains(text, "are the suspects:") || strings.Contains(log.String(), "runner fault") {
				t.Fatalf("text=%s log=%s", text, log.String())
			}
			r := heavyFixture(t, root, steps.judge)
			r.Store = s.Path()
			red, fault, reason, err := r.FindFirstRed(context.Background(), HeavyRun{BaseSHA: base, TipSHA: tip}, HeavyCheck{CheckID: "unit", Result: "fail", Reads: reads})
			if err != nil || !fault || red != "" || reason == "" {
				t.Fatalf("FindFirstRed = (%q, %v, %q, %v); want (\"\", true, non-empty, nil)", red, fault, reason, err)
			}
			if kind == "multiple-last-green" && (len(replayed) != 2 || replayed[0] != base || replayed[1] != tip) {
				t.Fatalf("last candidate was not checked before narrowing: %v", replayed)
			}
		})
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
func TestHeavyRestartMidBisectionReusesFinishedReplays(t *testing.T) {
	root, base := heavyRepo(t)
	heavyGit(t, root, "update-ref", GreenRef, base)
	c1 := heavyCommit(t, root, "one")
	c2 := heavyCommit(t, root, "two")
	c3 := heavyCommit(t, root, "three")
	tip := heavyCommit(t, root, "four")
	red := map[string]bool{c3: true, tip: true}
	s, err := store.InitFixture(context.Background(), filepath.Join(scratchUnderDurable(t), "store.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var mu sync.Mutex
	replayed := []string{}
	blockAt := c2
	entered := make(chan struct{})
	steps := heavyTestSteps{judge: func(ctx context.Context, dir, only string) ([]HeavyCheck, error) {
		sha := heavyGit(t, dir, "rev-parse", "HEAD")
		if only != "" {
			mu.Lock()
			replayed = append(replayed, sha)
			hold := sha == blockAt
			mu.Unlock()
			if hold {
				close(entered)
				<-ctx.Done()
				return nil, ctx.Err()
			}
		}
		result := "pass"
		detail := ""
		if red[sha] {
			result = "fail"
			detail = "unit_test.go:1: unit failed"
		}
		return []HeavyCheck{{CheckID: "unit", Result: result, Detail: detail, Reads: []string{"value"}}}, nil
	}}
	dir, err := heavyDirectory(context.Background(), root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	newRunner := func() HeavyRunner {
		r := heavyFixture(t, root, steps.judge)
		r.Store = s.Path()
		r.Progress = func(line string) { log.WriteString(line) }
		return r
	}
	check := HeavyCheck{CheckID: "unit", Result: "fail", Reads: []string{"value"}}
	run := HeavyRun{BaseSHA: base, TipSHA: tip}
	ctx, cancel := context.WithCancel(context.Background())
	findDone := make(chan error, 1)
	r1 := newRunner()
	go func() {
		_, _, _, err := r1.FindFirstRed(ctx, run, check)
		findDone <- err
	}()
	select {
	case <-entered:
	case <-time.After(hangGuard):
		cancel()
		<-findDone
		t.Fatal("bisection did not reach its third replay")
	}
	cancel()
	if err := <-findDone; err == nil {
		t.Fatal("cancelled FindFirstRed returned nil error")
	}
	if r1.Lock != nil {
		r1.Lock.Close()
	}
	mu.Lock()
	blockAt = ""
	mu.Unlock()
	r2 := newRunner()
	firstRed, fault, reason, err := r2.FindFirstRed(context.Background(), run, check)
	if r2.Lock != nil {
		r2.Lock.Close()
	}
	if err != nil || fault || firstRed != c3 {
		t.Fatalf("FindFirstRed after restart = (%q, %v, %q, %v); want (%s, false, \"\", nil)", firstRed, fault, reason, err, c3)
	}
	count := map[string]int{}
	for _, sha := range replayed {
		count[sha]++
	}
	if count[base] != 1 || count[tip] != 1 || count[c2] != 2 || count[c3] != 1 || count[c1] != 0 {
		t.Fatalf("replays ran %v; log=%s", count, log.String())
	}
	if !strings.Contains(log.String(), "reused replay") {
		t.Fatalf("log=%s", log.String())
	}
	l := &Loop{gatePolicy: GatePolicy{LandingStrategy: "after-merge"}, cfg: LoopConfig{Root: root, Store: s.Path(), LaneRoot: scratchUnderDurable(t), Steps: steps, Now: time.Now, Report: &log}}
	if err := l.startHeavy(context.Background(), tip); err != nil {
		t.Fatal(err)
	}
	l.heavyState.WG.Wait()
	var text string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error { return r.QueryRow(`SELECT text FROM item_criteria`).Scan(&text) }); err != nil || !strings.Contains(text, c3[:7]) || !strings.Contains(text, base[:7]) {
		t.Fatalf("no fixer against %s: %v; text=%s log=%s", c3, err, text, log.String())
	}
}
