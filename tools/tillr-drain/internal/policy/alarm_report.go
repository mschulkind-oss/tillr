package policy

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/alarms"
	"github.com/mschulkind-oss/tillr/store"
)

func AlarmPolicy(p *Policy, since time.Time) *alarms.Policy {
	if p == nil {
		return nil
	}
	out := &alarms.Policy{Backends: make(map[string]alarms.Backend, len(p.Backends)), Since: since}
	for name, b := range p.Backends {
		out.Backends[name] = alarms.Backend{Quota: b.Quota, Reserve: b.Reserve}
	}
	return out
}

// Observing alarms never decides whether a pass runs or succeeds. Keep the last
// observed set only to report transitions. A store that cannot append a roll
// failure leaves its alarm beside the database instead.
func ReportAlarms(ctx context.Context, storePath string, at time.Time, currentPolicy *Policy, policyAt time.Time, profiles ProfileInputs, readClosed func(*store.Reader) (map[string]bool, error), reported *[]string, reportf func(string, ...any)) {
	if ctx.Err() != nil {
		return
	}
	s, err := store.OpenRead(ctx, storePath)
	var active []alarms.Alarm
	if err == nil {
		defer s.Close()
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			var err error
			active, err = alarms.Read(r, at, AlarmPolicy(currentPolicy, policyAt))
			if err != nil || profiles.Active+1 >= len(profiles.Policies) || !slices.ContainsFunc(active, isWindowAlarm) {
				return err
			}
			profiles.At = at
			if err := profiles.readAvailability(r, readClosed); err != nil {
				return err
			}
			if sel := SelectProfile(profiles); sel.Index > profiles.Active && sel.Cause == CauseQuotaClosed {
				active = slices.DeleteFunc(active, isWindowAlarm)
			}
			return nil
		})
	}
	if err != nil {
		reportf("loop: could not read alarms: %v\n", err)
	}
	if fallback, fileErr := alarms.ReadStoreRollFallback(storePath); fileErr != nil {
		reportf("loop: could not read store roll alarm: %v\n", fileErr)
	} else if fallback != nil {
		found := false
		for _, a := range active {
			found = found || a.Key() == fallback.Key()
		}
		if !found {
			active = append(active, *fallback)
		}
	}
	if sideFallbacks, sideErr := alarms.ReadSideDutyFallbacks(storePath); sideErr != nil {
		reportf("loop: could not read side-duty alarm file: %v\n", sideErr)
	} else {
		for _, fb := range sideFallbacks {
			found := false
			for _, a := range active {
				if a.Key() == fb.Key() {
					found = true
					break
				}
			}
			if !found {
				active = append(active, fb)
			}
		}
	}
	if err == nil || len(active) > 0 {
		ReportAlarmChanges(active, reported, reportf)
	}
}

func isWindowAlarm(a alarms.Alarm) bool { return a.Kind == alarms.Window }

func ReportAlarmChanges(active []alarms.Alarm, reported *[]string, reportf func(string, ...any)) {
	prior := map[string]bool{}
	next := map[string]bool{}
	for _, name := range *reported {
		prior[name] = true
	}
	names := make([]string, 0, len(active))
	for _, a := range active {
		key := a.Key()
		names = append(names, key)
		next[key] = true
		if !prior[key] {
			reportf("loop: alarm started: %s\n", a)
		}
	}
	for _, name := range *reported {
		if !next[name] {
			reportf("loop: alarm cleared: %s\n", name)
		}
	}
	if len(names) > 0 || len(*reported) > 0 {
		reportf("loop: pass alarms [%s]\n", strings.Join(names, ", "))
	}
	*reported = names
}
