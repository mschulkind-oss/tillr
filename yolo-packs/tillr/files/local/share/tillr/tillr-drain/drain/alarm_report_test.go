package drain

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

func TestBackendAlarmPassReportStartsOnceAndClears(t *testing.T) {
	f, l := passFixture(t, "item-a")
	var log bytes.Buffer
	l.cfg.Report = &log
	backendRun(t, f, "outage", "fixture", 2)
	ctx := context.Background()
	if err := RecordBackendOutcomes(ctx, f.storePath); err != nil {
		t.Fatal(err)
	}
	l.reportAlarms(ctx, l.cfg.Now())
	l.reportAlarms(ctx, l.cfg.Now())
	if err := ProbeBackend(ctx, f.storePath, f.root, "fixture", []string{"/bin/true"}); err != nil {
		t.Fatal(err)
	}
	l.reportAlarms(ctx, l.cfg.Now())
	l.reportAlarms(ctx, l.cfg.Now())
	text := log.String()
	for want, n := range map[string]int{"alarm started: ALARM backend-closed (fixture)": 1, "pass alarms [backend-closed:fixture]": 2, "alarm cleared: backend-closed:fixture": 1} {
		if got := strings.Count(text, want); got != n {
			t.Errorf("%q: got %d, want %d:\n%s", want, got, n, text)
		}
	}
}

func TestBackendAlarmWhyUsesCurrentHoldAndOperatorClass(t *testing.T) {
	f, l := passFixture(t, "item-a")
	backendRun(t, f, "outage", "fixture", 2)
	if err := RecordBackendOutcomes(context.Background(), f.storePath); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		a, err := Why(tx.Reader(), Pass{}, l.cfg.Policy, nil)
		if err != nil {
			return err
		}
		if len(a.Rows) != 1 || a.Rows[0].Class != "alarm" || len(a.Alarms) != 1 || len(a.Alarms[0].Items) != 1 || a.Alarms[0].Items[0] != "item-a" || len(a.Summary.Alarms) != 1 {
			t.Fatalf("why: %+v", a)
		}
		return nil
	})
}

func TestBackendWindowPassAlarmRequiresUnavailableFallbackChain(t *testing.T) {
	for _, tc := range []struct {
		name          string
		fallback      bool
		closeFallback bool
		want          int
	}{
		{name: "usable fallback", fallback: true},
		{name: "final fallback exhausted", fallback: true, closeFallback: true, want: 1},
		{name: "only profile exhausted", want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sf := newSwitchFixture(t)
			if !tc.fallback {
				sf.l.profilePolicies = nil
			}
			fixtureWrite(t, sf.f, func(tx *store.Tx) error {
				for _, name := range []string{"pref", "fall"} {
					if name == "fall" && !tc.closeFallback {
						continue
					}
					if _, err := tx.Exec(`INSERT INTO backend_windows(backend,kind,fraction,status,reset_at,run_id) VALUES(?,'seven_day',1,'rejected',?,'closing-run')`, name, sf.at.Add(time.Hour).UnixMilli()); err != nil {
						return err
					}
				}
				return nil
			})
			sf.l.reportAlarms(context.Background(), sf.at)
			if log := sf.report.String(); strings.Count(log, "alarm started: ALARM backend-window") != tc.want || strings.Contains(log, "could not read alarms") {
				t.Fatalf("wanted %d window alarms, got:\n%s", tc.want, log)
			}
		})
	}
}

func TestBackendWindowPassAlarmOnFinalFallbackExhaustion(t *testing.T) {
	sf := newSwitchFixture(t)
	ctx := t.Context()
	const final = "last"
	fallback := sf.l.profilePolicies[1]
	sf.l.profilePolicies = append(sf.l.profilePolicies, &Policy{
		Root: sf.f.root, DefaultBackend: final,
		Seats:    map[string]string{"build": final},
		Backends: map[string]Backend{final: fallback.Backends["fall"]},
	})
	sf.l.policyState.Profiles = append(sf.l.policyState.Profiles, final)

	for _, step := range []struct {
		closing, next string
		wantAlarm     bool
	}{
		{closing: "pref", next: "fall"},
		{closing: "fall", next: final},
		{closing: final, next: "pref", wantAlarm: true},
	} {
		if got := sf.profile(); got != step.closing {
			t.Fatalf("before closing %s: active profile = %s", step.closing, got)
		}
		fixtureWrite(t, sf.f, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO backend_windows(backend,kind,fraction,status,reset_at,run_id) VALUES(?,'seven_day',1,'rejected',?,'closing-run')`, step.closing, sf.at.Add(time.Hour).UnixMilli())
			return err
		})
		sf.report.Reset()
		// A pass can observe the closure before the profile switch takes effect.
		sf.l.reportAlarms(ctx, sf.at)
		log := sf.report.String()
		if strings.Contains(log, "could not read alarms") || strings.Contains(log, "backend-window") != step.wantAlarm {
			t.Fatalf("after closing %s: want window alarm = %t, got:\n%s", step.closing, step.wantAlarm, log)
		}
		if step.wantAlarm && !strings.Contains(log, "alarm started: ALARM backend-window ("+step.closing+")") {
			t.Fatalf("after closing %s: missing alarm start for the final fallback:\n%s", step.closing, log)
		}
		if err := sf.l.selectProfile(ctx); err != nil {
			t.Fatal(err)
		}
		if got := sf.profile(); got != step.next {
			t.Fatalf("after closing %s: active profile = %s, want %s", step.closing, got, step.next)
		}
	}
}
