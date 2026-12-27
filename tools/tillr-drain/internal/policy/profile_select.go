package policy

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// ProfileSwitchedKind is the store event written when a quota closure or reopen
// changes the profile in force (docs/reference/tillr-quota-profile-switching.md).
const ProfileSwitchedKind = "drain.profile-switched"

// Switch causes recorded on the event.
const (
	CauseQuotaClosed    = "quota-closed"
	CauseQuotaReopened  = "quota-reopened"
	CauseAllQuotaClosed = "all-quota-closed"
)

func init() {
	if err := event.Register(ProfileSwitchedKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// ProfileReading is the quota evidence behind one profile decision.
type ProfileReading struct {
	Source     string        `json:"source"`
	ObservedAt *time.Time    `json:"observed_at,omitempty"`
	Reserve    float64       `json:"reserve"`
	Windows    []QuotaWindow `json:"windows,omitempty"`
	ResetAt    *time.Time    `json:"reset_at,omitempty"`
	Error      string        `json:"error,omitempty"`
}

// ProfileSwitched is the payload of a drain.profile-switched event.
type ProfileSwitched struct {
	FromProfile    string          `json:"from_profile"`
	ToProfile      string          `json:"to_profile"`
	FromIndex      int             `json:"from_index"`
	ToIndex        int             `json:"to_index"`
	Profiles       []string        `json:"profiles"`
	Cause          string          `json:"cause"`
	TriggerBackend string          `json:"trigger_backend,omitempty"`
	QuotaGroup     string          `json:"quota_group,omitempty"`
	Reading        *ProfileReading `json:"reading,omitempty"`
}

// ProfileClosure says why a profile is quota-closed.
type ProfileClosure struct {
	Backend string
	Pool    string
	Reading ProfileReading
	// Reason is non-empty when an active backend's quota probe failed.
	Reason string
	// Window is the closing window, or "" for a runtime refusal or probe failure.
	Window QuotaWindow
}

// ProfileInputs is everything selection reads: the loaded profiles in order,
// the stored quota readings, the unexpired runtime refusal windows and the clock.
type ProfileInputs struct {
	Policies []*Policy
	Names    []string
	Active   int
	Statuses []QuotaStatus
	Windows  map[string]time.Time
	// Closed is the backends an infrastructure ending holds closed in
	// backend_outcomes. Infrastructure closure never triggers a switch (D-JL24).
	Closed map[string]bool
	At     time.Time
}

// ProfileSelection is the answer: the index to run, why it changed, and the
// evidence. Index equals the input Active when nothing changes.
type ProfileSelection struct {
	Index   int
	Changed bool
	Cause   string
	// Closure is the active profile's closure for switch-away and all-closed answers.
	Closure *ProfileClosure
	// Opened is the reading of a reopened target for switch-back and switch-away.
	Opened *ProfileClosure
	// Skipped lists, for every profile ranked above Index, the closure that bypasses it.
	Skipped []SkippedProfileQuota
	// AllClosed is true when every profile is quota-closed.
	AllClosed bool
}

// ActiveSeatBackends lists the backends the policy's default, seats, seat lists
// and escalation lists name, sorted and without duplicates.
func ActiveSeatBackends(p *Policy) []string {
	if p == nil {
		return nil
	}
	seen := map[string]bool{}
	add := func(name string) {
		if name != "" {
			seen[name] = true
		}
	}
	add(p.DefaultBackend)
	for seat, name := range p.Seats {
		if !p.seatUnused(seat) {
			add(name)
		}
	}
	for seat, list := range p.SeatLists {
		if p.seatUnused(seat) {
			continue
		}
		for _, name := range list {
			add(name)
		}
	}
	for seat, list := range p.Escalate {
		if p.seatUnused(seat) {
			continue
		}
		for _, name := range list {
			add(name)
		}
	}
	out := make([]string, 0, len(seen))
	for name := range seen {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

func (in ProfileInputs) status(name string) (QuotaStatus, bool) {
	for _, q := range in.Statuses {
		if q.Backend == name {
			return q, true
		}
	}
	return QuotaStatus{}, false
}

// profileState classifies one profile as closed, strictly open (every probed
// backend freshly read and under its reserve line, with no infrastructure
// closure), or unknown. Failed probes close the active profile for switch-away,
// but are never strict-open targets. Stale or missing readings and
// infrastructure closures are unknown and never independently switch away.
func (in ProfileInputs) profileState(p *Policy) (closure *ProfileClosure, strictOpen bool) {
	strictOpen = true
	if p == nil {
		return nil, false
	}
	for _, name := range ActiveSeatBackends(p) {
		b, ok := p.Backends[name]
		if !ok {
			continue
		}
		c, open := in.backendQuotaState(name, b)
		if c != nil {
			return c, false
		}
		strictOpen = strictOpen && open && !in.Closed[name]
	}
	return nil, strictOpen
}

// backendQuotaState distinguishes verified quota closure from unknown quota.
func (in ProfileInputs) backendQuotaState(name string, b Backend) (*ProfileClosure, bool) {
	if reset, shut := in.Windows[name]; shut && reset.After(in.At) {
		return &ProfileClosure{Backend: name, Pool: QuotaPoolKey(name, b), Reading: ProfileReading{Source: "refusal", Reserve: b.Reserve, ResetAt: &reset}}, false
	}
	if len(b.Quota) == 0 {
		return nil, true
	}
	q, have := in.status(name)
	command := QuotaCommandKey(b.Quota)
	if have && q.Command == command && q.Error != "" {
		observed := q.ObservedAt
		return &ProfileClosure{
			Backend: name, Pool: QuotaPoolKey(name, b), Reason: "quota probe failed: " + q.Error,
			Reading: ProfileReading{Source: "probe", ObservedAt: &observed, Reserve: b.Reserve, Windows: q.Windows, Error: q.Error},
		}, false
	}
	if !have || !QuotaFresh(q, command, in.At) {
		return nil, false
	}
	for _, w := range q.Windows {
		if w.Fraction >= 1-b.Reserve {
			observed := q.ObservedAt
			return &ProfileClosure{
				Backend: name, Pool: QuotaPoolKey(name, b), Window: w,
				Reading: ProfileReading{Source: "probe", ObservedAt: &observed, Reserve: b.Reserve, Windows: q.Windows, ResetAt: w.ResetAt},
			}, false
		}
	}
	return nil, true
}

// profileUnavailable requires a verified closure on every configured route.
// A missing reading alone is not evidence that the active profile cannot work.
func (in ProfileInputs) profileUnavailable(p *Policy) bool {
	for _, name := range ActiveSeatBackends(p) {
		if b, ok := p.Backends[name]; ok && !in.Closed[name] {
			if closure, _ := in.backendQuotaState(name, b); closure == nil {
				return false
			}
		}
	}
	return true
}

// partialFallbackOpen allows unrelated infrastructure closures only when
// leaving an unavailable profile on quota evidence. All remaining routes must
// be quota-open and at least one must be usable. Switch-back remains strict.
func (in ProfileInputs) partialFallbackOpen(p *Policy) bool {
	usable := false
	for _, name := range ActiveSeatBackends(p) {
		if b, ok := p.Backends[name]; ok && !in.Closed[name] {
			if _, open := in.backendQuotaState(name, b); !open {
				return false
			}
			usable = true
		}
	}
	return usable
}

// openedReading returns a representative fresh reading of a strictly open profile.
func (in ProfileInputs) openedReading(p *Policy) *ProfileClosure {
	for _, name := range ActiveSeatBackends(p) {
		b := p.Backends[name]
		if len(b.Quota) == 0 {
			continue
		}
		if q, ok := in.status(name); ok {
			observed := q.ObservedAt
			return &ProfileClosure{Backend: name, Pool: QuotaPoolKey(name, b), Reading: ProfileReading{Source: "probe", ObservedAt: &observed, Reserve: b.Reserve, Windows: q.Windows}}
		}
	}
	return nil
}

// SelectProfile picks the profile in force. It never reads a clock and never
// waits: the same readings always give the same answer.
//
//   - A higher-ranked profile than the active one retakes control as soon as it
//     is strictly open (every probed window under 1-reserve, fresh, error-free).
//   - The active profile stays unless a verified quota closure or failed quota
//     probe shuts it; then the next strictly open profile below it takes over.
//   - A stale or missing reading never switches anything; a failed probe closes
//     the active profile but can never make a profile a switch target.
//   - Infrastructure closure never triggers a switch. If quota is the trigger
//     and no active route remains usable, a fallback may have infrastructure
//     closures as long as its other routes are quota-open.
//   - When every profile is closed, profile 0 stays in force.
func SelectProfile(in ProfileInputs) ProfileSelection {
	n := len(in.Policies)
	active := in.Active
	if active < 0 || active >= n {
		active = 0
	}
	sel := ProfileSelection{Index: active}
	if n < 2 {
		return sel
	}
	closures := make([]*ProfileClosure, n)
	open := make([]bool, n)
	for i, p := range in.Policies {
		closures[i], open[i] = in.profileState(p)
	}
	finish := func(index int, cause string) ProfileSelection {
		sel.Index, sel.Changed, sel.Cause = index, index != active, cause
		for i := 0; i < index; i++ {
			if c := closures[i]; c != nil {
				name := ""
				if i < len(in.Names) {
					name = in.Names[i]
				}
				skipped := SkippedProfileQuota{Profile: name, Backend: c.Backend, Windows: c.Reading.Windows, Reserve: c.Reading.Reserve, ResetAt: c.Reading.ResetAt}
				sel.Skipped = append(sel.Skipped, skipped)
			}
		}
		return sel
	}
	for i := 0; i < active; i++ {
		if open[i] {
			sel.Opened = in.openedReading(in.Policies[i])
			return finish(i, CauseQuotaReopened)
		}
	}
	if closures[active] == nil {
		return finish(active, "")
	}
	sel.Closure = closures[active]
	allowPartial := sel.Closure.Reason == "" && in.profileUnavailable(in.Policies[active])
	for i := active + 1; i < n; i++ {
		if open[i] || (closures[i] == nil && allowPartial && in.partialFallbackOpen(in.Policies[i])) {
			sel.Opened = in.openedReading(in.Policies[i])
			return finish(i, CauseQuotaClosed)
		}
	}
	all := true
	for _, c := range closures {
		if c == nil {
			all = false
		}
	}
	if all {
		sel.AllClosed = true
		if active != 0 {
			return finish(0, CauseAllQuotaClosed)
		}
	}
	return finish(active, "")
}

// ProfileDetail is the evidence half of a switch line: the closing reading for a
// switch-away, the reopened reading for a switch-back.
func ProfileDetail(names []string, sel ProfileSelection) string {
	name := ""
	if sel.Index >= 0 && sel.Index < len(names) {
		name = names[sel.Index]
	}
	switch sel.Cause {
	case CauseQuotaClosed, CauseAllQuotaClosed:
		return closureDetail(sel.Closure)
	case CauseQuotaReopened:
		if sel.Opened == nil {
			return name + " reopened"
		}
		var parts []string
		for _, w := range sel.Opened.Reading.Windows {
			parts = append(parts, fmt.Sprintf("%s used %.2f < %.2f", w.Kind, w.Fraction, 1-sel.Opened.Reading.Reserve))
		}
		return fmt.Sprintf("%s reopened (%s; reserve %.2f)", name, strings.Join(parts, ", "), sel.Opened.Reading.Reserve)
	}
	return ""
}

// closureDetail names one quota closure: the backend, the closing window or
// refusal or failed probe, and any reset time.
func closureDetail(c *ProfileClosure) string {
	if c == nil {
		return ""
	}
	if c.Reason != "" {
		return c.Backend + " " + c.Reason
	}
	if c.Window.Kind != "" {
		s := fmt.Sprintf("%s %s used %.2f >= %.2f (reserve %.2f", c.Backend, c.Window.Kind, c.Window.Fraction, 1-c.Reading.Reserve, c.Reading.Reserve)
		if c.Window.ResetAt != nil {
			s += "; resets " + c.Window.ResetAt.UTC().Format(time.RFC3339)
		}
		return s + ")"
	}
	s := c.Backend + " refused by the provider"
	if c.Reading.ResetAt != nil {
		s += "; resets " + c.Reading.ResetAt.UTC().Format(time.RFC3339)
	}
	return s
}

// profileName is the name of the profile at index i, or a numbered stand-in.
func profileName(names []string, i int) string {
	if i >= 0 && i < len(names) {
		return names[i]
	}
	return fmt.Sprintf("profile %d", i+1)
}

// infraClosedBackends lists the backends of p that an infrastructure ending holds closed.
func (in ProfileInputs) infraClosedBackends(p *Policy) []string {
	var out []string
	for _, name := range ActiveSeatBackends(p) {
		if in.Closed[name] {
			out = append(out, name)
		}
	}
	return out
}

func (in ProfileInputs) remainingInfraClosures(index int) string {
	if infra := in.infraClosedBackends(in.Policies[index]); len(infra) > 0 {
		return "; still closed (probe required to reopen): " + strings.Join(infra, ", ")
	}
	return ""
}

// blockerReason says why a profile cannot be taken over: its quota closure,
// its infrastructure-closed backends, or its missing fresh reading.
func (in ProfileInputs) blockerReason(p *Policy, closure *ProfileClosure) string {
	var parts []string
	if closure != nil {
		parts = append(parts, "quota-closed: "+closureDetail(closure))
	}
	if infra := in.infraClosedBackends(p); len(infra) > 0 {
		parts = append(parts, "infrastructure closure on "+strings.Join(infra, ", "))
	}
	if len(parts) == 0 {
		parts = append(parts, "no fresh quota reading")
	}
	return strings.Join(parts, "; ")
}

func (in ProfileInputs) blockerText(i int, p *Policy, closure *ProfileClosure) string {
	label := fmt.Sprintf("%s (%d/%d)", profileName(in.Names, i), i+1, len(in.Policies))
	return label + " " + in.blockerReason(p, closure)
}

// ProfileHoldWhy explains the profile in force when no switch happened. A
// preferred profile with a quota closure or another non-open state says so and
// names every fallback that stays blocked; a fallback in force names the
// higher-ranked profiles still closed. Only a strictly open preferred profile
// reads "all quota windows open".
func ProfileHoldWhy(in ProfileInputs, sel ProfileSelection) string {
	n := len(in.Policies)
	closures := make([]*ProfileClosure, n)
	open := make([]bool, n)
	for i, p := range in.Policies {
		closures[i], open[i] = in.profileState(p)
	}
	var head string
	var from, to int
	var lead string
	switch {
	case sel.AllClosed:
		head = ProfileWhy(in.Names, 0, ProfileSelection{Index: 0, Cause: CauseAllQuotaClosed, Closure: sel.Closure}, in.At)
		from, to = 1, n
		lead = "; no fallback is open: "
	case sel.Index == 0:
		if closures[0] == nil && open[0] {
			return fmt.Sprintf("preferred profile (1/%d); all quota windows open", n)
		}
		reason := in.blockerReason(in.Policies[0], closures[0])
		if closures[0] != nil {
			reason = closureDetail(closures[0])
			if infra := in.infraClosedBackends(in.Policies[0]); len(infra) > 0 {
				reason += "; infrastructure closure on " + strings.Join(infra, ", ")
			}
		}
		head = fmt.Sprintf("preferred profile (1/%d) stays in force: %s", n, reason)
		from, to = 1, n
		lead = "; no fallback is open: "
	default:
		head = fmt.Sprintf("fallback profile (%d/%d) stays in force", sel.Index+1, n) + in.remainingInfraClosures(sel.Index)
		from, to = 0, sel.Index
		lead = "; higher-ranked profiles still closed: "
	}
	var blockers []string
	for i := from; i < to; i++ {
		blockers = append(blockers, in.blockerText(i, in.Policies[i], closures[i]))
	}
	if len(blockers) == 0 {
		return head
	}
	return head + lead + strings.Join(blockers, "; ")
}

// ProfileWhy renders the human reason for the profile now in force.
func ProfileWhy(names []string, from int, sel ProfileSelection, at time.Time) string {
	name := func(i int) string {
		if i >= 0 && i < len(names) {
			return names[i]
		}
		return ""
	}
	stamp := at.UTC().Format(time.RFC3339)
	switch sel.Cause {
	case CauseQuotaClosed, CauseQuotaReopened:
		return fmt.Sprintf("switched from %s at %s: %s", name(from), stamp, ProfileDetail(names, sel))
	case CauseAllQuotaClosed:
		return fmt.Sprintf("every profile is quota-closed; %s stays in force: %s", name(0), ProfileDetail(names, sel))
	}
	if sel.Index == 0 {
		return fmt.Sprintf("preferred profile (1/%d); all quota windows open", len(names))
	}
	return fmt.Sprintf("fallback profile (%d/%d)", sel.Index+1, len(names))
}

// SwitchEvent builds the event payload for a selection that changed the profile.
func SwitchEvent(names []string, from int, sel ProfileSelection) ProfileSwitched {
	name := func(i int) string {
		if i >= 0 && i < len(names) {
			return names[i]
		}
		return ""
	}
	ev := ProfileSwitched{FromProfile: name(from), ToProfile: name(sel.Index), FromIndex: from, ToIndex: sel.Index, Profiles: append([]string(nil), names...), Cause: sel.Cause}
	trigger := sel.Closure
	if sel.Cause == CauseQuotaReopened {
		trigger = sel.Opened
	}
	if trigger != nil {
		ev.TriggerBackend, ev.QuotaGroup = trigger.Backend, trigger.Pool
		reading := trigger.Reading
		ev.Reading = &reading
	}
	return ev
}

// ReadProfileInputs reads the stored quota readings, unexpired refusal windows
// and, when readClosed is given, the infrastructure-closed backends, in one read
// transaction.
func ReadProfileInputs(ctx context.Context, storePath string, at time.Time, readClosed func(*store.Reader) (map[string]bool, error)) (ProfileInputs, error) {
	in := ProfileInputs{At: at}
	reader, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return in, err
	}
	defer reader.Close()
	err = reader.ReadTx(ctx, func(r *store.Reader) error {
		return in.readAvailability(r, readClosed)
	})
	return in, err
}

func (in *ProfileInputs) readAvailability(r *store.Reader, readClosed func(*store.Reader) (map[string]bool, error)) error {
	var err error
	if in.Statuses, err = ReadQuotaStatuses(r); err != nil {
		return err
	}
	if in.Windows, err = ReadBackendWindows(r, in.At); err != nil {
		return err
	}
	if readClosed != nil {
		in.Closed, err = readClosed(r)
	}
	return err
}

// StartupProfile evaluates the ordered profile list on stored readings as the
// loop starts. The answer is startup state, not a switch: the caller records no
// drain.profile-switched event. Why describes the profile chosen.
func StartupProfile(in ProfileInputs) (sel ProfileSelection, why string) {
	in.Active = 0
	sel = SelectProfile(in)
	n := len(in.Policies)
	switch {
	case sel.Index > 0:
		why = fmt.Sprintf("fallback profile (%d/%d) at startup", sel.Index+1, n)
		if detail := ProfileDetail(in.Names, sel); detail != "" {
			why += ": " + detail
		}
		why += in.remainingInfraClosures(sel.Index)
	default:
		why = ProfileHoldWhy(in, sel)
	}
	return sel, why
}

// RecordProfileSwitch appends the drain.profile-switched event in one write transaction.
func RecordProfileSwitch(ctx context.Context, storePath string, ev ProfileSwitched, at time.Time) error {
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		return runhistory.AppendEffectOn(tx, ProfileSwitchedKind, "drain", "policy", ev, at)
	})
}

// ProfileSwitcher carries what a profile switch reads and replaces on a loop: the
// shared policy pointer and state under their mutex, the loaded profiles by index
// and the files they came from. The loop builds one per call; nothing here is
// retained between calls.
type ProfileSwitcher struct {
	Root, Store, PolicyRef string
	Refs                   []string
	Now                    func() time.Time
	Mu                     *sync.RWMutex
	Active                 **Policy
	Profiles               []*Policy
	State                  *PolicyState
	Recorded               *bool
	Reportf                func(string, ...any)
	// ReadClosed reads the infrastructure-closed backends; nil reads none.
	ReadClosed func(*store.Reader) (map[string]bool, error)
}

// ActivePolicyRef is the file the profile in force came from, so a pass-boundary
// reload re-reads that profile rather than putting the first profile back.
func ActivePolicyRef(mu *sync.RWMutex, state *PolicyState, fallback string) string {
	mu.RLock()
	defer mu.RUnlock()
	if state.Ref != "" {
		return state.Ref
	}
	return fallback
}

// Select reads the stored quota facts, applies SelectProfile and, when the
// profile changes, puts the new profile in force. It runs at the top of each
// pass after the quota refresh and after a refusal window is recorded. It never
// reads a clock beyond Now and never waits. A run already handed to a worker
// keeps the request it launched with.
func (s ProfileSwitcher) Select(ctx context.Context) error {
	s.Mu.RLock()
	names := append([]string(nil), s.State.Profiles...)
	policies, active := AllPolicies(*s.Active, s.Profiles, s.State.ProfileIndex)
	s.Mu.RUnlock()
	if len(policies) < 2 {
		return nil
	}
	at := s.Now().UTC()
	in, err := ReadProfileInputs(ctx, s.Store, at, s.ReadClosed)
	if err != nil {
		return err
	}
	in.Policies, in.Names, in.Active = policies, names, active
	sel := SelectProfile(in)
	if !sel.Changed {
		// The profile stays in force: refresh its explanation only. No event,
		// no switch timestamp.
		s.Mu.Lock()
		if s.State.ProfileIndex == active {
			s.State.Why, s.State.SkippedProfiles = ProfileHoldWhy(in, sel), sel.Skipped
		}
		s.Mu.Unlock()
		return nil
	}
	return s.apply(ctx, names, active, sel, at, in.remainingInfraClosures(sel.Index))
}

// Startup evaluates the ordered profile list on the stored quota readings,
// refusal windows and infrastructure closures as the loop starts (and at
// --check), and puts the chosen profile in force as startup state: it records no
// drain.profile-switched event. A missing store or ref leaves the preferred profile.
func (s ProfileSwitcher) Startup(ctx context.Context) error {
	if s.Store == "" || s.PolicyRef == "" || len(s.Profiles) < 2 {
		return nil
	}
	in, err := ReadProfileInputs(ctx, s.Store, s.Now().UTC(), s.ReadClosed)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	in.Policies, in.Names = s.Profiles, s.State.Profiles
	sel, why := StartupProfile(in)
	s.State.Why, s.State.SkippedProfiles = why, sel.Skipped
	if sel.Index == 0 || sel.Index >= len(s.Refs) {
		return nil
	}
	_, raw, hash, err := ReadPolicyContentAt(s.Root, s.Refs[sel.Index])
	if err != nil {
		return err
	}
	*s.Active = s.Profiles[sel.Index]
	s.State.Ref, s.State.ProfileIndex = s.Refs[sel.Index], sel.Index
	if sel.Index < len(s.State.Profiles) {
		s.State.Profile = s.State.Profiles[sel.Index]
	}
	s.State.Hash, s.State.DiskHash, s.State.Content = hash, hash, string(raw)
	return nil
}

func (s ProfileSwitcher) apply(ctx context.Context, names []string, from int, sel ProfileSelection, at time.Time, remainingClosures string) error {
	target := s.Profiles[sel.Index]
	ref, refusal := "", ""
	if sel.Index < len(s.Refs) {
		ref = s.Refs[sel.Index]
	} else if target != nil {
		ref = target.Ref
	}
	var raw []byte
	var hash string
	if ref != "" {
		if p, content, h, err := ReadPolicyContentAt(s.Root, ref); err == nil {
			p.Root, p.Profile = s.Root, target.Profile
			target, raw, hash = p, content, h
			s.Profiles[sel.Index] = p
		} else {
			refusal = err.Error()
		}
	}
	if raw == nil {
		raw, _ = target.MarshalJSON()
		hash = ContentHash(raw)
	}
	name, fromName := "", ""
	if sel.Index < len(names) {
		name = names[sel.Index]
	}
	if from < len(names) {
		fromName = names[from]
	}
	s.Mu.Lock()
	old := *s.State
	*s.Active = target
	next := old
	next.Ref, next.Profile, next.ProfileIndex, next.Summary, next.Why = ref, name, sel.Index, target.EffectiveSummary(), ProfileWhy(names, from, sel, at)+remainingClosures
	next.SwitchedFrom, next.SwitchedAt, next.SkippedProfiles = fromName, &at, sel.Skipped
	next.Hash, next.DiskHash, next.Content, next.Refusal, next.At = hash, hash, string(raw), refusal, at
	*s.State = next
	s.Mu.Unlock()
	if s.PolicyRef != "" {
		change := PolicyChange{At: at, OldHash: old.DiskHash, NewHash: hash, InForceHash: hash, Refusal: refusal}
		if err := WritePolicyState(s.Root, next, change); err != nil {
			return err
		}
		*s.Recorded = true
	}
	if err := RecordProfileSwitch(ctx, s.Store, SwitchEvent(names, from, sel), at); err != nil {
		return err
	}
	s.Reportf("loop: profile switched %s -> %s (%d/%d): %s\n", fromName, name, sel.Index+1, len(names), ProfileDetail(names, sel)+remainingClosures)
	return nil
}
