package auditsched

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

	"github.com/mschulkind-oss/tillr/loops"
	"github.com/mschulkind-oss/tillr/store"
)

// codeAuditFixture drives CodeAudit over a fake trunk whose commits are "c0", "c1", ....
type codeAuditFixture struct {
	t      *testing.T
	root   string
	path   string
	s      *store.Store
	now    time.Time
	head   int
	live   bool
	hold   string
	lost   map[string]string // rewritten-away commits and their merge base with the trunk
	report func(CodeAuditReservation) (CodeAuditReport, error)
	file   func(CodeAuditFinding) (CodeAuditFiling, error)

	runs  []CodeAuditReservation
	filed []string
	audit *CodeAudit
}

func newCodeAuditFixture(t *testing.T, head int) *codeAuditFixture {
	t.Helper()
	path, s := openTestStore(t)
	f := &codeAuditFixture{t: t, root: t.TempDir(), path: path, s: s, now: time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC), head: head, report: noChangeReport}
	for _, rel := range []string{DefaultCodeAuditConfigRelPath, filepath.Join("config", "tillr", "playbooks", "code-audit.md")} {
		raw, err := os.ReadFile(filepath.Join("..", "..", "..", "..", rel))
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
	f.write(`CREATE TABLE IF NOT EXISTS items (item_id TEXT PRIMARY KEY)`)
	f.restart()
	return f
}

// restart replaces the scheduler, as a relaunched loop does; only the store carries over.
func (f *codeAuditFixture) restart() {
	f.audit = NewCodeAudit(f.root, f.path, func() time.Time { return f.now }, CodeAuditHost{
		Head: func(context.Context) (string, error) { return fmt.Sprintf("c%d", f.head), nil },
		Count: func(_ context.Context, base, head string) (int, error) {
			if mergeBase, ok := f.lost[base]; ok {
				return 0, &CodeAuditRewrittenError{Base: base, Head: head, MergeBase: mergeBase}
			}
			var from, to int
			if _, err := fmt.Sscanf(base+" "+head, "c%d c%d", &from, &to); err != nil {
				return 0, err
			}
			return to - from, nil
		},
		Admit: func(context.Context) (func(), string, error) { return func() {}, f.hold, nil },
		Live:  func(context.Context) (bool, error) { return f.live, nil },
		Run: func(_ context.Context, res CodeAuditReservation) (CodeAuditReport, error) {
			f.runs = append(f.runs, res)
			return f.report(res)
		},
		Recover: func(_ context.Context, res CodeAuditReservation) (CodeAuditReport, error) { return f.report(res) },
		File: func(_ context.Context, _ CodeAuditReservation, finding CodeAuditFinding) (CodeAuditFiling, error) {
			f.filed = append(f.filed, finding.DedupeKey)
			if f.file != nil {
				return f.file(finding)
			}
			id := "item-" + finding.DedupeKey
			f.write(`INSERT INTO items (item_id) VALUES (?)`, id)
			return CodeAuditFiling{ItemID: id}, nil
		},
	})
}

func (f *codeAuditFixture) write(query string, args ...any) {
	f.t.Helper()
	if err := f.s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(query, args...)
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *codeAuditFixture) step() StepResult {
	f.t.Helper()
	res, err := f.audit.Step(context.Background())
	if err != nil {
		f.t.Fatalf("Step: %v", err)
	}
	return res
}

func (f *codeAuditFixture) state(cycleID string) string {
	f.t.Helper()
	var state string
	if err := f.s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM audit_cycles WHERE cycle_id = ?`, cycleID).Scan(&state)
	}); err != nil {
		f.t.Fatalf("reading cycle %s: %v", cycleID, err)
	}
	return state
}

func (f *codeAuditFixture) anchor() string {
	f.t.Helper()
	state, err := loadCodeAuditState(context.Background(), f.s, "unused")
	if err != nil {
		f.t.Fatal(err)
	}
	return state.anchor
}

// evidence decodes the cycle's latest payload of one kind into out.
func (f *codeAuditFixture) evidence(cycleID, kind string, out any) {
	f.t.Helper()
	var raw string
	if err := f.s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload_json FROM audit_evidence WHERE cycle_id = ? AND kind = ? ORDER BY rowid DESC LIMIT 1`, cycleID, kind).Scan(&raw)
	}); err != nil {
		f.t.Fatalf("reading %s: %v", kind, err)
	}
	if err := json.Unmarshal([]byte(raw), out); err != nil {
		f.t.Fatal(err)
	}
}

func noChangeReport(res CodeAuditReservation) (CodeAuditReport, error) {
	return CodeAuditReport{
		CycleID: res.CycleID, LastAuditedSHA: res.LastAuditedSHA, TargetSHA: res.TargetSHA,
		Outcome: "no-change", NoChangeReason: "read every commit; no bug qualifies",
	}, nil
}

func findingsReport(findings ...CodeAuditFinding) func(CodeAuditReservation) (CodeAuditReport, error) {
	return func(res CodeAuditReservation) (CodeAuditReport, error) {
		return CodeAuditReport{
			CycleID: res.CycleID, LastAuditedSHA: res.LastAuditedSHA, TargetSHA: res.TargetSHA,
			Outcome: "findings-routed", Findings: findings,
		}, nil
	}
}

func testFinding(key string) CodeAuditFinding {
	return CodeAuditFinding{DedupeKey: key, Title: "t", FailureMode: "f", Evidence: "e", AffectedInvariant: "i", Acceptance: "a"}
}

func TestCodeAuditAnchorStartsAtHeadAndTenthLandingReserves(t *testing.T) {
	t.Parallel()
	f := newCodeAuditFixture(t, 500)
	if res := f.step(); res.Ran || f.anchor() != "c500" {
		t.Fatalf("a new store replayed history: %+v anchor=%s", res, f.anchor())
	}
	f.head = 509
	if res := f.step(); res.Ran || res.SkipReason != "threshold-not-elapsed" || len(f.runs) != 0 {
		t.Fatalf("nine landings reserved a cycle: %+v", res)
	}
	f.head = 510
	res := f.step()
	if !res.Ran || len(f.runs) != 1 {
		t.Fatalf("the tenth landing did not run: %+v runs=%d", res, len(f.runs))
	}
	got := f.runs[0]
	if got.LastAuditedSHA != "c500" || got.TargetSHA != "c510" || got.CommitsAudited != 10 || got.SelfFileCap != 5 || got.WallBudget != time.Hour || got.Playbook == "" {
		t.Fatalf("reservation = %+v", got)
	}
	if f.state(res.CycleID) != loops.CycleStateClosed || f.anchor() != "c510" {
		t.Fatalf("state=%s anchor=%s, want closed at c510", f.state(res.CycleID), f.anchor())
	}
}

func TestCodeAuditReservesBeforeLaunchAndFreezesRange(t *testing.T) {
	t.Parallel()
	f := newCodeAuditFixture(t, 0)
	f.step()
	f.head = 10
	f.report = func(res CodeAuditReservation) (CodeAuditReport, error) {
		if got := f.state(res.CycleID); got != loops.CycleStateOpen {
			t.Errorf("cycle state at launch = %s, want open", got)
		}
		f.head = 19 // nine more commits land while the auditor reads
		return noChangeReport(res)
	}
	f.step()
	if f.anchor() != "c10" {
		t.Fatalf("anchor = %s, want the frozen target c10", f.anchor())
	}
	if res := f.step(); res.Ran {
		t.Fatalf("commits past the target ran early: %+v", res)
	}
	f.head = 20
	f.report = noChangeReport
	f.step()
	if len(f.runs) != 2 || f.runs[1].LastAuditedSHA != "c10" || f.runs[1].TargetSHA != "c20" {
		t.Fatalf("runs = %+v, want the second over c10..c20", f.runs)
	}
}

func TestCodeAuditActiveCycleLaunchesNothing(t *testing.T) {
	t.Parallel()
	f := newCodeAuditFixture(t, 0)
	f.step()
	f.head = 10
	f.report = func(res CodeAuditReservation) (CodeAuditReport, error) {
		// A second loop process steps while this session runs, with and without seeing it live.
		other := NewCodeAudit(f.root, f.path, func() time.Time { return f.now }, f.audit.host)
		f.head = 40
		f.live = true
		got, err := other.Step(context.Background())
		f.live = false
		if err != nil || got.Ran || got.SkipReason != CodeAuditSkipOpen || got.CycleID != res.CycleID {
			t.Errorf("overlapping Step = %+v, %v", got, err)
		}
		return noChangeReport(res)
	}
	f.step()
	if len(f.runs) != 1 {
		t.Fatalf("launched %d sessions, want 1", len(f.runs))
	}
}

func TestCodeAuditCapacityHoldReservesNothing(t *testing.T) {
	t.Parallel()
	f := newCodeAuditFixture(t, 0)
	f.step()
	f.head, f.hold = 10, "backend cap x (1/1)"
	if res := f.step(); res.Ran || res.SkipReason != f.hold || res.CycleID != "" {
		t.Fatalf("held Step = %+v", res)
	}
	f.hold = ""
	if res := f.step(); !res.Ran {
		t.Fatalf("Step after the hold cleared = %+v", res)
	}
}

func TestCodeAuditFailureKeepsAnchorAndRetriesFresh(t *testing.T) {
	t.Parallel()
	for name, report := range map[string]func(CodeAuditReservation) (CodeAuditReport, error){
		"timeout":       func(CodeAuditReservation) (CodeAuditReport, error) { return CodeAuditReport{}, errors.New("timed out") },
		"not json":      func(CodeAuditReservation) (CodeAuditReport, error) { return ParseCodeAuditReport([]byte("{")) },
		"another range": func(r CodeAuditReservation) (CodeAuditReport, error) { r.TargetSHA = "c99"; return noChangeReport(r) },
		"no reason": func(r CodeAuditReservation) (CodeAuditReport, error) {
			rep, _ := noChangeReport(r)
			rep.NoChangeReason = " "
			return rep, nil
		},
		"missing field":  findingsReport(CodeAuditFinding{DedupeKey: "k", Title: "t"}),
		"repeated key":   findingsReport(testFinding("k"), testFinding("k")),
		"key not a slug": findingsReport(testFinding("Not A Slug")),
		"empty findings": findingsReport(),
		"unknown outcome": func(r CodeAuditReservation) (CodeAuditReport, error) {
			rep, _ := noChangeReport(r)
			rep.Outcome = "ok"
			return rep, nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCodeAuditFixture(t, 0)
			f.step()
			f.head, f.report = 10, report
			res, err := f.audit.Step(context.Background())
			if err == nil {
				t.Fatal("a failed audit reported no error")
			}
			if f.anchor() != "c0" || f.state(res.CycleID) == loops.CycleStateClosed || len(f.filed) != 0 {
				t.Fatalf("anchor=%s state=%s filed=%v after failure", f.anchor(), f.state(res.CycleID), f.filed)
			}

			f.head, f.report = 12, noChangeReport
			f.now = f.now.Add(codeAuditRetryBase - time.Minute)
			if got := f.step(); got.Ran || got.NextDelay != time.Minute {
				t.Fatalf("retry inside the backoff = %+v", got)
			}
			f.now = f.now.Add(time.Minute)
			retry := f.step()
			if !retry.Ran || retry.CycleID == res.CycleID || f.runs[1].LastAuditedSHA != "c0" || f.anchor() != "c12" {
				t.Fatalf("retry = %+v runs=%+v anchor=%s", retry, f.runs, f.anchor())
			}
		})
	}
}

func TestCodeAuditBackoffDoublesToCap(t *testing.T) {
	t.Parallel()
	for failures, want := range map[int]time.Duration{1: time.Hour, 2: 2 * time.Hour, 5: 16 * time.Hour, 6: 24 * time.Hour, 50: 24 * time.Hour} {
		if got := codeAuditBackoff(failures); got != want {
			t.Errorf("codeAuditBackoff(%d) = %s, want %s", failures, got, want)
		}
	}
}

func TestCodeAuditFilesUpToCapAndKeepsOverflow(t *testing.T) {
	t.Parallel()
	f := newCodeAuditFixture(t, 0)
	f.step()
	f.head = 10
	known := testFinding("known")
	known.DuplicateOf = "item-open"
	findings := []CodeAuditFinding{known}
	for i := range 7 {
		findings = append(findings, testFinding(fmt.Sprintf("bug-%d", i)))
	}
	f.report = findingsReport(findings...)
	res := f.step()
	if got := strings.Join(f.filed, ","); got != "bug-0,bug-1,bug-2,bug-3,bug-4" {
		t.Fatalf("filed %s, want the first five new findings", got)
	}
	var packet CodeAuditReport
	f.evidence(res.CycleID, "findings_packet", &packet)
	if len(packet.Findings) != 8 {
		t.Fatalf("evidence keeps %d findings, want all 8", len(packet.Findings))
	}
	var routing struct {
		Receipts []map[string]string `json:"receipts"`
	}
	f.evidence(res.CycleID, "routing_receipts", &routing)
	counts := map[string]int{}
	for _, rc := range routing.Receipts {
		counts[rc["action"]]++
	}
	if counts[loops.CodeAuditFiled] != 5 || counts[loops.CodeAuditDuplicate] != 1 || counts[loops.CodeAuditOverflow] != 2 {
		t.Fatalf("receipts = %v", counts)
	}
	if f.state(res.CycleID) != loops.CycleStateClosed {
		t.Fatalf("cycle state = %s, want closed", f.state(res.CycleID))
	}
}

func TestCodeAuditDeduplicatedFilingSpendsNoCap(t *testing.T) {
	t.Parallel()
	f := newCodeAuditFixture(t, 0)
	f.step()
	f.head = 10
	f.file = func(CodeAuditFinding) (CodeAuditFiling, error) {
		return CodeAuditFiling{ItemID: "item-open", Deduplicated: true}, nil
	}
	var findings []CodeAuditFinding
	for i := range 6 {
		findings = append(findings, testFinding(fmt.Sprintf("bug-%d", i)))
	}
	f.report = findingsReport(findings...)
	res := f.step()
	if len(f.filed) != 6 || f.state(res.CycleID) != loops.CycleStateClosed {
		t.Fatalf("filed=%v state=%s, want all six joined and the cycle closed", f.filed, f.state(res.CycleID))
	}
}

// A restart finds the reserved cycle, reads the finished report, and files only what the
// earlier loop had not filed. It never pays for a second session.
func TestCodeAuditRestartRecoversWithoutRefilingOrRelaunching(t *testing.T) {
	t.Parallel()
	f := newCodeAuditFixture(t, 0)
	f.step()
	f.head = 10
	f.report = findingsReport(testFinding("one"), testFinding("two"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.file = func(finding CodeAuditFinding) (CodeAuditFiling, error) {
		if finding.DedupeKey == "two" {
			cancel()
			return CodeAuditFiling{}, context.Canceled
		}
		f.write(`INSERT INTO items (item_id) VALUES ('item-one')`)
		return CodeAuditFiling{ItemID: "item-one"}, nil
	}
	first, err := f.audit.Step(ctx)
	if !errors.Is(err, context.Canceled) || f.state(first.CycleID) != loops.CycleStateOpen {
		t.Fatalf("interrupted Step: %v, state %s", err, f.state(first.CycleID))
	}

	f.file = nil
	f.restart()
	res := f.step()
	if res.CycleID != first.CycleID || f.state(res.CycleID) != loops.CycleStateClosed || f.anchor() != "c10" {
		t.Fatalf("recovery = %+v state=%s anchor=%s", res, f.state(res.CycleID), f.anchor())
	}
	if len(f.runs) != 1 || strings.Join(f.filed, ",") != "one,two,two" {
		t.Fatalf("runs=%d filing attempts=%v, want one session and no second filing of one", len(f.runs), f.filed)
	}
}

// Items an earlier failed attempt filed for the same range still use up the cap.
func TestCodeAuditCapSpansFailedAttempts(t *testing.T) {
	t.Parallel()
	f := newCodeAuditFixture(t, 0)
	f.step()
	f.head = 10
	f.report = findingsReport(testFinding("a"), testFinding("b"), testFinding("c"), testFinding("d"))
	f.file = func(finding CodeAuditFinding) (CodeAuditFiling, error) {
		if finding.DedupeKey == "d" {
			return CodeAuditFiling{}, errors.New("item binary broke")
		}
		id := "item-" + finding.DedupeKey
		f.write(`INSERT INTO items (item_id) VALUES (?)`, id)
		return CodeAuditFiling{ItemID: id}, nil
	}
	for range codeAuditSettleAttempts {
		if _, err := f.audit.Step(context.Background()); err == nil {
			t.Fatal("a failed filing reported no error")
		}
	}
	if len(f.runs) != 1 || f.anchor() != "c0" {
		t.Fatalf("runs=%d anchor=%s, want one session and an unmoved anchor", len(f.runs), f.anchor())
	}

	f.file, f.filed = nil, nil
	f.now = f.now.Add(codeAuditRetryBase)
	f.report = findingsReport(testFinding("a"), testFinding("v"), testFinding("w"), testFinding("x"))
	res := f.step()
	if strings.Join(f.filed, ",") != "v,w" || f.state(res.CycleID) != loops.CycleStateClosed {
		t.Fatalf("filed=%v state=%s, want two more items under the cap of five", f.filed, f.state(res.CycleID))
	}
}

func TestCodeAuditWithoutConfigIsIdle(t *testing.T) {
	t.Parallel()
	f := newCodeAuditFixture(t, 0)
	if err := os.Remove(filepath.Join(f.root, DefaultCodeAuditConfigRelPath)); err != nil {
		t.Fatal(err)
	}
	if res := f.step(); res.Ran || res.SkipReason != "config-missing" || res.NextDelay != 0 {
		t.Fatalf("Step without a config = %+v", res)
	}
}

func (f *codeAuditFixture) reanchors() []CodeAuditReanchor {
	f.t.Helper()
	var out []CodeAuditReanchor
	if err := f.s.ReadTx(context.Background(), func(r *store.Reader) error {
		events, err := r.EventsOfKind(0, CodeAuditReanchoredKind)
		for _, e := range events {
			var move CodeAuditReanchor
			if err := json.Unmarshal(e.Payload, &move); err != nil {
				return err
			}
			out = append(out, move)
		}
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return out
}

// A rewrite that drops the audited commit is recorded once, and the audit resumes from the
// merge base, or from the trunk head when the histories share nothing.
func TestCodeAuditRewrittenTrunkReanchorsOnce(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ mergeBase, want string }{
		"merge base": {"c6", "c6"},
		"unrelated":  {"", "c12"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newCodeAuditFixture(t, 0)
			f.step()
			f.head = 10
			closed := f.step()
			f.lost = map[string]string{"c10": tc.mergeBase}
			f.head = 12
			for range 2 {
				if res := f.step(); res.Ran || res.SkipReason != "threshold-not-elapsed" {
					t.Fatalf("Step after the rewrite = %+v", res)
				}
				f.restart()
			}
			want := CodeAuditReanchor{LostAnchor: "c10", Anchor: tc.want, MergeBase: tc.mergeBase, TrunkHead: "c12", AfterCycle: closed.CycleID}
			if got := f.reanchors(); len(got) != 1 || got[0] != want {
				t.Fatalf("re-anchors = %+v, want one %+v", got, want)
			}
			f.head = 22
			f.step()
			if len(f.runs) != 2 || f.runs[1].LastAuditedSHA != tc.want || f.anchor() != "c22" {
				t.Fatalf("runs = %+v anchor=%s, want the second from %s and the close to move the anchor", f.runs, f.anchor(), tc.want)
			}
			// The closed cycle's own target can be rewritten away in turn.
			f.lost["c22"] = "c20"
			f.step()
			if got := f.reanchors(); len(got) != 2 || f.anchor() != "c20" {
				t.Fatalf("second rewrite: re-anchors = %+v anchor=%s", got, f.anchor())
			}
		})
	}
}

func TestCodeAuditRewriteRetiresFailedCycle(t *testing.T) {
	t.Parallel()
	f := newCodeAuditFixture(t, 0)
	f.step()
	f.head = 10
	f.report = func(CodeAuditReservation) (CodeAuditReport, error) { return CodeAuditReport{}, errors.New("timed out") }
	failed, err := f.audit.Step(context.Background())
	if err == nil {
		t.Fatal("a failed audit reported no error")
	}
	f.lost, f.head, f.report = map[string]string{"c0": ""}, 11, noChangeReport
	f.now = f.now.Add(codeAuditRetryBase)
	f.step()
	if got := f.reanchors(); len(got) != 1 || got[0].RetiredCycle != failed.CycleID || f.state(failed.CycleID) != loops.CycleStateEscalated {
		t.Fatalf("re-anchors = %+v state=%s, want the failed cycle retired", got, f.state(failed.CycleID))
	}
	if f.anchor() != "c11" {
		t.Fatalf("anchor = %s, want c11", f.anchor())
	}
}
