package policy

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// Fake readings and a fixed clock only: nothing here probes a provider or sleeps.
var selAt = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func selProfiles() []*Policy {
	cmd := []string{"quota-a"}
	other := []string{"quota-b"}
	return []*Policy{
		{DefaultBackend: "a1", Seats: map[string]string{"build": "a1", "design": "a2"}, Backends: map[string]Backend{
			"a1": {Quota: cmd, Reserve: 0.2}, "a2": {Quota: cmd, Reserve: 0.2}}},
		{DefaultBackend: "b1", Seats: map[string]string{"build": "b1"}, Backends: map[string]Backend{
			"b1": {Quota: other, Reserve: 0.2}}},
	}
}

func selStatus(backend string, quota []string, at time.Time, errMsg string, windows ...QuotaWindow) QuotaStatus {
	return QuotaStatus{Backend: backend, ObservedAt: at, Reserve: 0.2, Windows: windows, Error: errMsg, Command: QuotaCommandKey(quota)}
}

func selWindow(kind string, fraction float64) QuotaWindow {
	reset := selAt.Add(3 * time.Hour)
	return QuotaWindow{Kind: kind, Fraction: fraction, ResetAt: &reset}
}

func selInputs(active int, windows map[string]time.Time, statuses ...QuotaStatus) ProfileInputs {
	return ProfileInputs{Policies: selProfiles(), Names: []string{"pref", "fallback"}, Active: active, Statuses: statuses, Windows: windows, At: selAt}
}

func poolStatuses(aFraction ...float64) []QuotaStatus {
	var ws []QuotaWindow
	kinds := []string{"five_hour", "seven_day"}
	for i, f := range aFraction {
		ws = append(ws, selWindow(kinds[i], f))
	}
	return []QuotaStatus{
		selStatus("a1", []string{"quota-a"}, selAt, "", ws...),
		selStatus("a2", []string{"quota-a"}, selAt, "", ws...),
		selStatus("b1", []string{"quota-b"}, selAt, "", selWindow("five_hour", 0.1)),
	}
}

func TestSelectProfileSwitchesAwayOnReserveClosure(t *testing.T) {
	t.Parallel()
	sel := SelectProfile(selInputs(0, nil, poolStatuses(0.8)...))
	if !sel.Changed || sel.Index != 1 || sel.Cause != CauseQuotaClosed {
		t.Fatalf("selection = %+v, want switch to index 1 on quota-closed", sel)
	}
	if sel.Closure == nil || sel.Closure.Backend != "a1" || sel.Closure.Window.Kind != "five_hour" {
		t.Fatalf("closure = %+v, want a1 five_hour", sel.Closure)
	}
	ev := SwitchEvent([]string{"pref", "fallback"}, 0, sel)
	if ev.FromProfile != "pref" || ev.ToProfile != "fallback" || ev.TriggerBackend != "a1" || ev.QuotaGroup != `cmd:["quota-a"]` || ev.Reading == nil || ev.Reading.Source != "probe" {
		t.Fatalf("event = %+v", ev)
	}
	if got := ProfileDetail([]string{"pref", "fallback"}, sel); !strings.Contains(got, "a1 five_hour used 0.80 >= 0.80 (reserve 0.20; resets 2026-11-28T15:00:00Z)") {
		t.Fatalf("detail = %q", got)
	}
}

func TestSelectProfileStaysBelowTheReserveLine(t *testing.T) {
	t.Parallel()
	sel := SelectProfile(selInputs(0, nil, poolStatuses(0.79)...))
	if sel.Changed || sel.Index != 0 {
		t.Fatalf("selection = %+v, want to stay on the preferred profile", sel)
	}
}

func TestSelectProfileSwitchesAwayOnRefusalWindow(t *testing.T) {
	t.Parallel()
	windows := map[string]time.Time{"a2": selAt.Add(time.Hour)}
	sel := SelectProfile(selInputs(0, windows, poolStatuses(0.1)...))
	if !sel.Changed || sel.Index != 1 || sel.Closure == nil || sel.Closure.Reading.Source != "refusal" {
		t.Fatalf("selection = %+v, want a switch on the runtime refusal", sel)
	}
	expired := map[string]time.Time{"a2": selAt.Add(-time.Second)}
	if sel := SelectProfile(selInputs(0, expired, poolStatuses(0.1)...)); sel.Changed {
		t.Fatalf("an expired refusal switched: %+v", sel)
	}
}

func TestSelectProfileNeverSwitchesOnAStaleOrMissingQuota(t *testing.T) {
	t.Parallel()
	stale := selAt.Add(-time.Hour)
	cases := map[string][]QuotaStatus{
		"stale reading": {selStatus("a1", []string{"quota-a"}, stale, "", selWindow("five_hour", 0.99)), selStatus("a2", []string{"quota-a"}, stale, "", selWindow("five_hour", 0.99)), poolStatuses(0.1)[2]},
		"no reading":    nil,
	}
	for name, statuses := range cases {
		if sel := SelectProfile(selInputs(0, nil, statuses...)); sel.Changed || sel.Index != 0 {
			t.Errorf("%s: selection = %+v, want no switch", name, sel)
		}
	}
}

func TestSelectProfileFallsBackOnProbeFailureAndReturnsOnFreshReading(t *testing.T) {
	t.Parallel()
	const probeError = "quota command failed: exit status 1: claude quota: HTTP 429; no reading recorded as open"
	failed := poolStatuses(0.1)
	failed[0].Error = probeError

	sel := SelectProfile(selInputs(0, nil, failed...))
	if !sel.Changed || sel.Index != 1 || sel.Cause != CauseQuotaClosed {
		t.Fatalf("selection = %+v, want fallback on probe failure", sel)
	}
	if sel.Closure == nil || sel.Closure.Backend != "a1" || sel.Closure.Reason != "quota probe failed: "+probeError {
		t.Fatalf("closure = %+v, want probe failure reason", sel.Closure)
	}
	if detail := ProfileDetail([]string{"pref", "fallback"}, sel); detail != "a1 quota probe failed: "+probeError {
		t.Fatalf("detail = %q", detail)
	}

	// The failed preferred profile is not an open switch-back target.
	if got := SelectProfile(selInputs(1, nil, failed...)); got.Changed {
		t.Fatalf("failed preferred profile switched back: %+v", got)
	}
	// A fresh, error-free reading below reserve retakes control immediately.
	if got := SelectProfile(selInputs(1, nil, poolStatuses(0.1)...)); !got.Changed || got.Index != 0 || got.Cause != CauseQuotaReopened {
		t.Fatalf("fresh preferred reading did not switch back: %+v", got)
	}
}

func TestSelectProfileSwitchesToFallbackWithoutQuotaCommandsOrRows(t *testing.T) {
	t.Parallel()
	primary := &Policy{Seats: map[string]string{}, Backends: map[string]Backend{}}
	fallback := &Policy{Seats: map[string]string{}, Backends: map[string]Backend{}}
	statuses := make([]QuotaStatus, 0, 5)
	for _, seat := range []string{"build", "high", "review", "tricky", "scout"} {
		primaryName, fallbackName := "claude-"+seat, "pi-"+seat
		primary.Seats[seat], fallback.Seats[seat] = primaryName, fallbackName
		primary.Backends[primaryName] = Backend{Quota: []string{"claude-quota"}, Reserve: 0.2}
		fallback.Backends[fallbackName] = Backend{Reserve: 0.2}
		statuses = append(statuses, selStatus(primaryName, []string{"claude-quota"}, selAt, "", selWindow("five_hour", 1.0)))
	}
	in := ProfileInputs{
		Policies: []*Policy{primary, fallback},
		Names:    []string{"claude-floor", "copilot-bedrock-floor"},
		Statuses: statuses,
		At:       selAt,
	}

	sel := SelectProfile(in)
	if !sel.Changed || sel.Index != 1 || sel.Cause != CauseQuotaClosed {
		t.Fatalf("selection = %+v, want 2/2 fallback with no quota rows", sel)
	}
	if why := ProfileHoldWhy(in, sel); strings.Contains(why, "no fresh quota reading") {
		t.Fatalf("quota-command-free fallback was reported as unread: %q", why)
	}
}

func TestSelectProfileDoesNotMoveToAnUnreadFallback(t *testing.T) {
	t.Parallel()
	// The preferred profile is verifiably closed but the fallback's quota command failed:
	// a failure is a fault to fix, not a place to route to.
	statuses := poolStatuses(0.9)
	statuses[2] = selStatus("b1", []string{"quota-b"}, selAt, "quota command failed: exit 1")
	if sel := SelectProfile(selInputs(0, nil, statuses...)); sel.Changed {
		t.Fatalf("selection = %+v, want to stay when the fallback cannot be read", sel)
	}
}

func TestSelectProfileSwitchesBackAsSoonAsEveryWindowIsBelowItsLine(t *testing.T) {
	t.Parallel()
	// Single window: below the line retakes control at once, with no dwell.
	sel := SelectProfile(selInputs(1, nil, poolStatuses(0.0)...))
	if !sel.Changed || sel.Index != 0 || sel.Cause != CauseQuotaReopened || sel.Opened == nil {
		t.Fatalf("selection = %+v, want a switch back on quota-reopened", sel)
	}
	if got := ProfileDetail([]string{"pref", "fallback"}, sel); got != "pref reopened (five_hour used 0.00 < 0.80; reserve 0.20)" {
		t.Fatalf("detail = %q", got)
	}
	// Two windows: a secondary window at the line keeps the fallback in force.
	if sel := SelectProfile(selInputs(1, nil, poolStatuses(0.0, 0.82)...)); sel.Changed {
		t.Fatalf("selection = %+v, want to stay while seven_day >= 1-reserve", sel)
	}
	if sel := SelectProfile(selInputs(1, nil, poolStatuses(0.0, 0.34)...)); !sel.Changed || sel.Index != 0 {
		t.Fatalf("selection = %+v, want a switch back once both windows are below the line", sel)
	}
}

func TestSelectProfileSwitchBackNeedsAFreshErrorFreeReadingAndNoRefusal(t *testing.T) {
	t.Parallel()
	statuses := poolStatuses(0.0)
	if sel := SelectProfile(selInputs(1, map[string]time.Time{"a1": selAt.Add(time.Hour)}, statuses...)); sel.Changed {
		t.Fatalf("an open refusal window did not hold the fallback: %+v", sel)
	}
	stale := poolStatuses(0.0)
	stale[0].ObservedAt, stale[1].ObservedAt = selAt.Add(-time.Hour), selAt.Add(-time.Hour)
	if sel := SelectProfile(selInputs(1, nil, stale...)); sel.Changed {
		t.Fatalf("a stale reading switched back: %+v", sel)
	}
	failed := poolStatuses(0.0)
	failed[0].Error = "quota command failed"
	if sel := SelectProfile(selInputs(1, nil, failed...)); sel.Changed {
		t.Fatalf("a failed quota command switched back: %+v", sel)
	}
}

func TestSelectProfileKeepsIndexZeroWhenEveryProfileIsClosed(t *testing.T) {
	t.Parallel()
	statuses := poolStatuses(0.9)
	statuses[2] = selStatus("b1", []string{"quota-b"}, selAt, "", selWindow("five_hour", 0.95))
	sel := SelectProfile(selInputs(0, nil, statuses...))
	if sel.Changed || sel.Index != 0 || !sel.AllClosed {
		t.Fatalf("selection = %+v, want index 0 kept with every profile closed", sel)
	}
	sel = SelectProfile(selInputs(1, nil, statuses...))
	if !sel.Changed || sel.Index != 0 || sel.Cause != CauseAllQuotaClosed {
		t.Fatalf("selection = %+v, want the loop back on index 0 when every profile closes", sel)
	}
}

func TestSelectProfileRecordsSkippedClosedProfile(t *testing.T) {
	t.Parallel()
	sel := SelectProfile(selInputs(0, nil, poolStatuses(0.9)...))
	if sel.Index != 1 || len(sel.Skipped) != 1 {
		t.Fatalf("selection = %+v, want one skipped profile", sel)
	}
	sp := sel.Skipped[0]
	if sp.Profile != "pref" || sp.Backend != "a1" || sp.ResetAt == nil || !sp.ResetAt.Equal(selAt.Add(3*time.Hour)) || sp.ReopenThreshold != 0 || sp.Reserve != 0.2 {
		t.Fatalf("skipped = %+v; reopen headroom must stay unset (OQ-QPS2 option B)", sp)
	}
}

// An infrastructure closure (backend_outcomes) is never a reason to leave the
// profile in force, and a profile holding one is not open as a target in
// either direction.
func TestSelectProfileTreatsAnInfrastructureClosedTargetAsNotOpen(t *testing.T) {
	t.Parallel()
	away := selInputs(0, nil, poolStatuses(0.9)...)
	away.Closed = map[string]bool{"b1": true}
	if sel := SelectProfile(away); sel.Changed || sel.Index != 0 {
		t.Fatalf("switched away onto an infrastructure-closed fallback: %+v", sel)
	}
	back := selInputs(1, nil, poolStatuses(0.0)...)
	back.Closed = map[string]bool{"a2": true}
	if sel := SelectProfile(back); sel.Changed || sel.Index != 1 {
		t.Fatalf("switched back onto an infrastructure-closed preferred profile: %+v", sel)
	}
	stay := selInputs(0, nil, poolStatuses(0.1)...)
	stay.Closed = map[string]bool{"a1": true}
	if sel := SelectProfile(stay); sel.Changed || sel.Index != 0 {
		t.Fatalf("an infrastructure failure on the profile in force switched it: %+v", sel)
	}
}

func TestSelectProfileRequiresActiveExhaustionForPartiallyClosedFallback(t *testing.T) {
	t.Parallel()
	in := selInputs(0, map[string]time.Time{"a1": selAt.Add(time.Hour)}, poolStatuses(0.1)...)
	fallback := in.Policies[1]
	fallback.Seats["design"] = "b2"
	fallback.Backends["b2"] = Backend{}
	in.Closed = map[string]bool{"b2": true}
	if sel := SelectProfile(in); sel.Changed || sel.Index != 0 {
		t.Fatalf("switched while the preferred profile still had a usable route: %+v", sel)
	}
	in.Windows["a2"] = selAt.Add(time.Hour)
	if sel := SelectProfile(in); !sel.Changed || sel.Index != 1 {
		t.Fatalf("did not switch when every preferred route was unavailable: %+v", sel)
	}
}

func TestStartupProfileChoosesTheFirstOpenProfileAsStartupState(t *testing.T) {
	t.Parallel()
	sel, why := StartupProfile(selInputs(1, nil, poolStatuses(0.9)...))
	if sel.Index != 1 || !strings.HasPrefix(why, "fallback profile (2/2) at startup: a1 five_hour used 0.90 >= 0.80") || len(sel.Skipped) != 1 {
		t.Fatalf("closed preferred profile at startup: index %d why %q skipped %+v", sel.Index, why, sel.Skipped)
	}
	sel, why = StartupProfile(selInputs(1, nil, poolStatuses(0.1)...))
	if sel.Index != 0 || why != "preferred profile (1/2); all quota windows open" {
		t.Fatalf("open preferred profile at startup: index %d why %q", sel.Index, why)
	}
	closed := selInputs(0, nil, poolStatuses(0.9)...)
	closed.Closed = map[string]bool{"b1": true}
	if sel, _ = StartupProfile(closed); sel.Index != 0 {
		t.Fatalf("startup chose an infrastructure-closed fallback: %+v", sel)
	}
}

// A quota-closed preferred profile with an infrastructure-closed fallback stays
// in force at index 0. Its explanation names the closure and the blocker, not
// "all quota windows open", at startup and on an unchanged live Select.
func TestProfileHoldExplainsClosureAndInfraBlockedFallback(t *testing.T) {
	t.Parallel()
	in := selInputs(0, nil, poolStatuses(0.9)...)
	in.Closed = map[string]bool{"b1": true}
	sel, why := StartupProfile(in)
	if sel.Index != 0 || sel.Changed {
		t.Fatalf("startup moved off index 0: %+v", sel)
	}
	for _, want := range []string{"preferred profile (1/2) stays in force: a1 five_hour used 0.90 >= 0.80", "fallback (2/2) infrastructure closure on b1"} {
		if !strings.Contains(why, want) {
			t.Fatalf("startup why %q lacks %q", why, want)
		}
	}
	if strings.Contains(why, "all quota windows open") {
		t.Fatalf("startup why still claims every quota window is open: %q", why)
	}
	live := SelectProfile(in)
	if live.Changed || live.Index != 0 || live.Cause != "" {
		t.Fatalf("unchanged live selection = %+v", live)
	}
	if got := ProfileHoldWhy(in, live); got != why {
		t.Fatalf("live hold why %q, want %q", got, why)
	}
}

// A reading whose reset timestamp has just passed is stale until it is
// re-probed. It must not make a quota-closed preferred profile sound open.
func TestProfileHoldDoesNotCallAnExpiredReadingOpen(t *testing.T) {
	t.Parallel()
	statuses := poolStatuses(0.9)
	reset := selAt
	statuses[0].Windows[0].ResetAt = &reset
	statuses[1].Windows[0].ResetAt = &reset
	in := selInputs(0, nil, statuses...)
	in.Closed = map[string]bool{"b1": true}
	sel := SelectProfile(in)
	why := ProfileHoldWhy(in, sel)
	if sel.Changed || sel.Index != 0 {
		t.Fatalf("selection = %+v, want index 0 held before a fresh reset probe", sel)
	}
	for _, want := range []string{"preferred profile (1/2) stays in force", "no fresh quota reading", "fallback (2/2) infrastructure closure on b1"} {
		if !strings.Contains(why, want) {
			t.Fatalf("hold why %q lacks %q", why, want)
		}
	}
	if strings.Contains(why, "all quota windows open") {
		t.Fatalf("expired quota reading still explained as open: %q", why)
	}
}

// Recovery: once the closure clears, the explanation returns to the open text,
// and a reopened fallback is still explained as an actual switch.
func TestProfileHoldRecoversWhenClosuresClear(t *testing.T) {
	t.Parallel()
	in := selInputs(0, nil, poolStatuses(0.1)...)
	in.Closed = map[string]bool{"b1": true}
	sel := SelectProfile(in)
	if got := ProfileHoldWhy(in, sel); got != "preferred profile (1/2); all quota windows open" {
		t.Fatalf("recovered hold why = %q", got)
	}
	away := selInputs(0, nil, poolStatuses(0.9)...)
	switched := SelectProfile(away)
	if !switched.Changed || !strings.HasPrefix(ProfileWhy(away.Names, 0, switched, selAt), "switched from pref at ") {
		t.Fatalf("actual switch explanation lost: %+v", switched)
	}
}

// A fallback in force names the higher-ranked closure while it stays selected.
func TestProfileHoldNamesHigherRankedClosureForFallbackInForce(t *testing.T) {
	t.Parallel()
	in := selInputs(1, nil, poolStatuses(0.9)...)
	sel := SelectProfile(in)
	if sel.Changed || sel.Index != 1 {
		t.Fatalf("selection = %+v", sel)
	}
	if got := ProfileHoldWhy(in, sel); !strings.HasPrefix(got, "fallback profile (2/2) stays in force; higher-ranked profiles still closed: pref (1/2) quota-closed: a1 five_hour used 0.90") {
		t.Fatalf("fallback hold why = %q", got)
	}
}

// Every profile is quota-closed and the fallback is also infrastructure-closed:
// profile 0 stays in force, and the explanation names both the preferred closure
// and the fallback's quota and infrastructure blockers, at startup and on an
// unchanged live Select, without recording a switch.
func TestProfileHoldNamesInfraBlockerWhenEveryProfileIsQuotaClosed(t *testing.T) {
	t.Parallel()
	statuses := poolStatuses(0.9)
	statuses[2] = selStatus("b1", []string{"quota-b"}, selAt, "", selWindow("five_hour", 0.9))
	in := selInputs(0, nil, statuses...)
	in.Closed = map[string]bool{"b1": true}
	sel, why := StartupProfile(in)
	if sel.Index != 0 || sel.Changed {
		t.Fatalf("startup moved off index 0: %+v", sel)
	}
	for _, want := range []string{"a1 five_hour used 0.90 >= 0.80", "fallback (2/2) quota-closed: b1 five_hour used 0.90", "infrastructure closure on b1"} {
		if !strings.Contains(why, want) {
			t.Fatalf("startup why %q lacks %q", why, want)
		}
	}
	live := SelectProfile(in)
	if live.Changed || live.Index != 0 || live.Cause != "" {
		t.Fatalf("unchanged live selection = %+v", live)
	}
	if got := ProfileHoldWhy(in, live); got != why {
		t.Fatalf("live hold why %q, want %q", got, why)
	}
}

func TestProfileSwitcherAppliesSelectedSnapshotAfterDiskEdit(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	root := t.TempDir()
	storePath := filepath.Join(root, "state.db")
	db, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	adapter := filepath.Join(root, "adapter")
	write := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(adapter, "#!/bin/sh\nexit 0\n", 0o700)
	load := func(name, content string) *Policy {
		t.Helper()
		ref := filepath.Join(root, name+".json")
		write(ref, content, 0o600)
		p, _, _, err := ReadPolicyContentAt(root, ref)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.CheckAdapters(root); err != nil {
			t.Fatal(err)
		}
		p.Profile = name
		return p
	}
	preferred := `{"default_backend":"closed","backends":{"closed":{"adapter":"./adapter","model":"m","quota_group":"shared","quota":["quota-original"]}}}`
	// Noncanonical whitespace ensures the recorded bytes cannot come from MarshalJSON.
	accepted := "  " + `{"default_backend":"open","backends":{"open":{"adapter":"./adapter","model":"m"}}}` + "\n"
	profiles := []*Policy{load("preferred", preferred), load("fallback", accepted)}
	if err := CheckQuotaGroups(profiles...); err != nil {
		t.Fatal(err)
	}
	reset := selAt.Add(time.Hour)
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		return closeBackendWindowTx(tx, "closed", "five_hour", 1, reset, "run-1", selAt)
	}); err != nil {
		t.Fatal(err)
	}
	in, err := ReadProfileInputs(ctx, storePath, selAt, nil)
	if err != nil {
		t.Fatal(err)
	}
	in.Policies, in.Names = profiles, []string{"preferred", "fallback"}
	sel := SelectProfile(in)
	if !sel.Changed || sel.Index != 1 {
		t.Fatalf("selection = %+v, want fallback", sel)
	}

	// Replace the selected file after deciding, before the switch is applied.
	// The edit decodes in isolation, but routes to the closed backend and
	// conflicts with the accepted preferred profile's shared quota command.
	edited := strings.Replace(preferred, "quota-original", "quota-edited", 1)
	write(profiles[1].Ref, edited, 0o600)
	active := profiles[0]
	var mu sync.RWMutex
	var recorded bool
	state := PolicyState{Ref: active.Ref, Profile: active.Profile, Profiles: in.Names, Hash: ContentHash([]byte(preferred))}
	switcher := ProfileSwitcher{Root: root, Store: storePath, PolicyRef: active.Ref, Mu: &mu, Active: &active, State: &state, Recorded: &recorded, Reportf: func(string, ...any) {}}
	if err := switcher.apply(ctx, in.Policies[sel.Index], in.Names, in.Active, sel, selAt, ""); err != nil {
		t.Fatal(err)
	}
	if active != profiles[1] || active.FirstBackend("item", "") != "open" {
		t.Fatalf("installed route = %q, want selected open route", active.DefaultBackend)
	}
	persisted, err := ReadPolicyState(root)
	if err != nil {
		t.Fatal(err)
	}
	hash := ContentHash([]byte(accepted))
	if persisted.Ref != profiles[1].Ref || persisted.Profile != "fallback" || persisted.ProfileIndex != 1 || persisted.Content != accepted || persisted.Hash != hash || persisted.DiskHash != hash || persisted.Refusal != "" {
		t.Fatalf("persisted switch did not match accepted snapshot: %+v", persisted)
	}
	var raw []byte
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT payload FROM events WHERE kind=?`, ProfileSwitchedKind).Scan(&raw)
	}); err != nil {
		t.Fatal(err)
	}
	var got ProfileSwitched
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if want := SwitchEvent(in.Names, in.Active, sel); !reflect.DeepEqual(got, want) {
		t.Fatalf("switch event = %+v, want %+v", got, want)
	}

	if err := RefreshPolicyWithStore(ctx, root, storePath, ReloadTarget{Loaded: &profiles}, func() time.Time { return selAt }, &mu, &active, &state, &recorded, switcher.Reportf); err != nil {
		t.Fatal(err)
	}
	if active != profiles[1] || active.DefaultBackend != "open" || state.Hash != hash || state.DiskHash != ContentHash([]byte(edited)) || !strings.Contains(state.Refusal, "conflicting quota commands") {
		t.Fatalf("reconciliation did not refuse the edit and retain the accepted snapshot: %+v (route %q)", state, active.DefaultBackend)
	}
}
