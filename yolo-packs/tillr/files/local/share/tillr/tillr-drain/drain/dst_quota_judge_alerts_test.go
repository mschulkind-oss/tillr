package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

// A plain-text quota refusal closes its backend until the reset it names. A loop
// restart during that closure must keep the fallback in force, dispatch the
// waiting item once on the fallback, and reopen the source backend at its reset
// rather than holding it shut for good.
func TestDSTBugClass_QuotaRefusalFallbackSurvivesRestart(t *testing.T) {
	sf := newSwitchFixture(t)
	reset := sf.at.Add(3 * time.Hour)
	fixtureWrite(t, sf.f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO backend_windows(backend,kind,fraction,status,reset_at,run_id) VALUES('pref','seven_day',1,'rejected',?,'refused-run')`, reset.UnixMilli())
		return err
	})

	restarted, err := NewLoop(sf.l.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := restarted.policyState.Profile; got != "fall" {
		t.Fatalf("restart profile = %q, want fall", got)
	}
	plans := mustPlan(t, restarted)
	dispatches := 0
	for _, p := range plans {
		if isDispatch(p.decision) {
			dispatches++
			if p.decision.RunRequest.Backend != "fall" {
				t.Fatalf("dispatch backend = %q, want fall", p.decision.RunRequest.Backend)
			}
		}
	}
	if dispatches != 1 {
		t.Fatalf("dispatches after restart = %d, want 1", dispatches)
	}

	shut, err := readShutBackendsAt(t, sf, sf.at)
	if err != nil {
		t.Fatal(err)
	}
	if !shut["pref"] {
		t.Fatal("source backend not closed inside its reopen window")
	}
	shut, err = readShutBackendsAt(t, sf, reset)
	if err != nil {
		t.Fatal(err)
	}
	if shut["pref"] {
		t.Fatal("source backend still closed at its reset")
	}
}

func readShutBackendsAt(t *testing.T, sf *switchFixture, at time.Time) (map[string]bool, error) {
	t.Helper()
	var shut map[string]bool
	var err error
	fixtureRead(t, sf.f, func(r *store.Reader) error {
		shut, err = readShutBackends(r, at)
		return err
	})
	return shut, err
}

// A parked judge session from an earlier generation must not leak into the
// amended retry: the latest refusal's multiline findings reach the rendered brief,
// the superseded findings and obsolete session id do not, and the session file
// names only the current judge session.
func TestDSTBugClass_JudgeFindingsAndRetryBriefAcrossGenerations(t *testing.T) {
	f, l, c := heldCandidateFixture(t)
	ctx := context.Background()
	receipt := JudgeReceipt{Request: run.Request{RunID: "generation-judge"}, Options: item.JudgeOptions{Head: c.HeadSHA}}
	dir := run.DurableDir(l.laneDirPath(c.LaneID), receipt.Request.RunID)
	briefPath := filepath.Join(dir, BriefFile)
	sessionPath := filepath.Join(dir, SessionIDFile)
	record := func(id, detail string) {
		t.Helper()
		fixtureWrite(t, f, func(tx *store.Tx) error {
			return appendEffect(tx, RefusalKind, id, refusalPayload{ItemID: c.ItemID, Step: RefusalVerifyNotDone, Detail: detail}, l.cfg.Now())
		})
	}
	read := func(path string) string {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}

	// The first generation parks under an obsolete session id.
	if err := l.stageJudge(ctx, c, &receipt, "obsolete-session"); err != nil {
		t.Fatal(err)
	}
	record("gen-1", "c1: stale first finding\nc2: stale second finding")
	record("gen-2", "c1: latest multiline finding\nc2: latest second finding")
	if err := l.stageJudge(ctx, c, &receipt, "judge-session"); err != nil {
		t.Fatal(err)
	}

	brief := read(briefPath)
	flat := strings.Join(strings.Fields(brief), " ")
	for _, want := range []string{`c1: latest multiline finding\nc2: latest second finding`} {
		if !strings.Contains(flat, want) {
			t.Errorf("retry brief lacks latest findings %q:\n%s", want, brief)
		}
	}
	for _, stale := range []string{"stale first finding", "stale second finding", "obsolete-session"} {
		if strings.Contains(brief, stale) {
			t.Errorf("retry brief leaks %q:\n%s", stale, brief)
		}
	}
	if got := strings.TrimSpace(read(sessionPath)); got != "judge-session" {
		t.Fatalf("session file = %q, want judge-session", got)
	}
}
