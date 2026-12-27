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
