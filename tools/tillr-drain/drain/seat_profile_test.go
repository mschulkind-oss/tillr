package drain

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/policy"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/store"
)

func writeSeatProfileFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, "backend-policy."+name+".json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func seatProfileDoc(adapter, backend, model, extra string) string {
	return `{` + extra + `"default_backend":"` + backend + `","seats":{"build":"` + backend + `","design":"` + backend + `"},` +
		`"backends":{"` + backend + `":{"adapter":"` + adapter + `","model":"` + model + `","effort":"low"}}}`
}

func TestSeatProfileStartupSyncWithOptionAndInPlaceRestart(t *testing.T) {
	f, l := passFixture(t)
	ctx := context.Background()

	l.cfg.PolicySource = "option"
	l.cfg.PolicyProfile = "alpha"
	if err := l.resolveStartupSeatProfile(ctx, false); err != nil {
		t.Fatal(err)
	}
	sel, found, err := ReadSeatProfile(ctx, f.storePath)
	if err != nil || !found || sel.Profile != "alpha" {
		t.Fatalf("after fresh option start: sel=%+v found=%v err=%v", sel, found, err)
	}

	// In-place restart must not overwrite existing seat_profile.
	l.cfg.PolicyProfile = "boot-arg"
	if err := l.resolveStartupSeatProfile(ctx, true); err != nil {
		t.Fatal(err)
	}
	sel, found, err = ReadSeatProfile(ctx, f.storePath)
	if err != nil || !found || sel.Profile != "alpha" {
		t.Fatalf("after in-place restart: sel=%+v found=%v err=%v", sel, found, err)
	}

	// .tillr.toml / env source must never overwrite existing seat_profile.
	l.cfg.PolicySource = ".tillr.toml"
	l.cfg.PolicyProfile = "toml-prof"
	if err := l.resolveStartupSeatProfile(ctx, false); err != nil {
		t.Fatal(err)
	}
	sel, found, err = ReadSeatProfile(ctx, f.storePath)
	if err != nil || !found || sel.Profile != "alpha" {
		t.Fatalf("after .tillr.toml: sel=%+v found=%v err=%v", sel, found, err)
	}
}

func TestSeatProfileReloadAtPassBoundaryAndRefusal(t *testing.T) {
	t.Parallel()
	f, l := passFixture(t)
	cfgDir := t.TempDir()
	adapter := profileFixtureAdapter(t)

	alphaRef := writeSeatProfileFile(t, cfgDir, "alpha", seatProfileDoc(adapter, "b1", "m1", ""))
	betaRef := writeSeatProfileFile(t, cfgDir, "beta", seatProfileDoc(adapter, "b2", "m2", `"summary":"beta summary",`))
	heldRef := writeSeatProfileFile(t, cfgDir, "held", seatProfileDoc(adapter, "b3", "m3", `"hold":{"reason":"held in test"},`))
	_ = heldRef

	alphaPol, err := LoadPolicy(alphaRef)
	if err != nil {
		t.Fatal(err)
	}
	alphaPol.Profile = "alpha"
	l.cfg.ConfigDir = cfgDir
	l.cfg.Policy = alphaPol
	l.cfg.PolicyRef = alphaRef
	l.cfg.PolicyProfile = "alpha"
	l.cfg.PolicyProfiles = []string{"alpha"}
	l.cfg.PolicyProfileRefs = []string{alphaRef}
	l.profilePolicies = []*Policy{alphaPol}
	l.policyState = PolicyState{Ref: alphaRef, Profile: "alpha", Profiles: []string{"alpha"}, Hash: "h0", DiskHash: "h0"}
	var report bytes.Buffer
	l.cfg.Report = &report

	ctx := context.Background()
	// 1. Switch to beta via SaveSeatProfile and refresh at pass boundary.
	if _, _, err := SaveSeatProfile(ctx, f.storePath, SeatProfileSelection{Profile: "beta"}); err != nil {
		t.Fatal(err)
	}
	if err := l.refreshPolicy(); err != nil {
		t.Fatal(err)
	}
	if got := l.currentPolicy(); got == nil || got.DefaultBackend != "b2" || got.Profile != "beta" {
		t.Fatalf("currentPolicy = %+v, want b2 / beta", got)
	}
	state, err := ReadPolicyState(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if state.Profile != "beta" || state.Ref != betaRef || state.Source != "operator" || state.Refusal != "" || state.Summary != "beta summary" {
		t.Fatalf("PolicyState = %+v", state)
	}
	changesRaw, err := os.ReadFile(filepath.Join(LoopDir(f.root), "backend-policy-changes.jsonl"))
	if err != nil || !strings.Contains(string(changesRaw), state.Hash) {
		t.Fatalf("changes = %q err=%v", string(changesRaw), err)
	}

	// D-DSP6: warm worker session sees seat-changed; escalation is scoped by profile.
	laneDir := t.TempDir()
	sessPath := filepath.Join(laneDir, run.SessionIDFile)
	if err := os.MkdirAll(filepath.Dir(sessPath), 0o755); err != nil {
		t.Fatal(err)
	}
	const sessID = "11111111-1111-4111-8111-111111111111"
	if err := os.WriteFile(sessPath, []byte(sessID+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if reason := workerSessionReason(
		&WorkerSession{SessionID: sessID, LaneDir: laneDir, Backend: "b1", Route: "m1"},
		&run.Request{Backend: l.currentPolicy().DefaultBackend},
	); reason != "seat-changed" {
		t.Fatalf("workerSessionReason = %q, want seat-changed", reason)
	}
	esc := policy.EscalatedBackend([]policy.SeatEscalation{{Profile: "alpha", From: "b2", To: "b1"}}, l.currentPolicy())
	if esc != "" {
		t.Fatalf("EscalatedBackend leaked alpha escalation into beta: %q", esc)
	}

	// 2. Switch to ordered profile list [alpha, beta].
	if _, _, err := SaveSeatProfile(ctx, f.storePath, SeatProfileSelection{Profiles: []string{"alpha", "beta"}}); err != nil {
		t.Fatal(err)
	}
	if err := l.refreshPolicy(); err != nil {
		t.Fatal(err)
	}
	policies, _ := l.allPolicies()
	if len(policies) != 2 || l.currentPolicy().Profile != "alpha" {
		t.Fatalf("after list switch: len=%d active=%q", len(policies), l.currentPolicy().Profile)
	}

	// 3. Switch to --file path.
	customPath := filepath.Join(f.root, "custom-policy.json")
	if err := os.WriteFile(customPath, []byte(seatProfileDoc(adapter, "b4", "m4", "")), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := SaveSeatProfile(ctx, f.storePath, SeatProfileSelection{Path: customPath}); err != nil {
		t.Fatal(err)
	}
	if err := l.refreshPolicy(); err != nil {
		t.Fatal(err)
	}
	if got := l.currentPolicy(); got == nil || got.DefaultBackend != "b4" || got.Profile != "" {
		t.Fatalf("after --file switch: %+v", got)
	}

	// 4. Held seat_profile keeps last accepted policy (b4) running and sets PolicyState.Refusal.
	if _, _, err := SaveSeatProfile(ctx, f.storePath, SeatProfileSelection{Profile: "held"}); err != nil {
		t.Fatal(err)
	}
	if err := l.refreshPolicy(); err != nil {
		t.Fatal(err)
	}
	if got := l.currentPolicy(); got == nil || got.DefaultBackend != "b4" {
		t.Fatalf("held switch replaced active policy: %+v", got)
	}
	state, err = ReadPolicyState(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(state.Refusal, "held in test") {
		t.Fatalf("PolicyState.Refusal = %q, want held in test", state.Refusal)
	}

	// 5. Switch back to beta, then edit beta on disk into invalid JSON: keeps beta running with Refusal.
	if _, _, err := SaveSeatProfile(ctx, f.storePath, SeatProfileSelection{Profile: "beta"}); err != nil {
		t.Fatal(err)
	}
	if err := l.refreshPolicy(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(betaRef, []byte(`{"default_backend":`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := l.refreshPolicy(); err != nil {
		t.Fatal(err)
	}
	if got := l.currentPolicy(); got == nil || got.DefaultBackend != "b2" {
		t.Fatalf("broken disk edit replaced active policy: %+v", got)
	}
	state, err = ReadPolicyState(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if state.Refusal == "" {
		t.Fatal("expected PolicyState.Refusal after broken disk edit")
	}
	var lastChange policyChange
	lines := strings.Split(strings.TrimSpace(string(mustReadFile(t, filepath.Join(LoopDir(f.root), "backend-policy-changes.jsonl")))), "\n")
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &lastChange); err != nil || lastChange.Refusal == "" {
		t.Fatalf("last policy change = %+v err=%v", lastChange, err)
	}
}

func TestClearedSeatProfileReResolvesLowerPolicySources(t *testing.T) {
	f, l := passFixture(t)
	cfgDir := t.TempDir()
	adapter := profileFixtureAdapter(t)
	alphaRef := writeSeatProfileFile(t, cfgDir, "alpha", seatProfileDoc(adapter, "b1", "m1", ""))
	betaRef := writeSeatProfileFile(t, cfgDir, "beta", seatProfileDoc(adapter, "b2", "m2", `"summary":"lower summary",`))
	alphaPol, err := LoadPolicyAt(f.root, alphaRef)
	if err != nil {
		t.Fatal(err)
	}
	alphaPol.Profile = "alpha"
	l.cfg.ConfigDir = cfgDir
	l.cfg.Policy = alphaPol
	l.cfg.PolicyRef = alphaRef
	l.cfg.PolicyProfile = "alpha"
	l.cfg.PolicyProfiles = []string{"alpha"}
	l.cfg.PolicyProfileRefs = []string{alphaRef}
	l.profilePolicies = []*Policy{alphaPol}
	l.policyState = PolicyState{Ref: alphaRef, Source: "operator", Profile: "alpha", Profiles: []string{"alpha"}, Hash: "h0", DiskHash: "h0"}
	l.cfg.ResolveLowerPolicy = func() (LowerPolicySelection, error) {
		return LowerPolicySelection{
			Selection: SeatProfileSelection{Profile: "beta"},
			Source:    "user-default",
			Detail:    filepath.Join(cfgDir, "drain.json"),
		}, nil
	}

	if _, _, err := SaveSeatProfile(context.Background(), f.storePath, SeatProfileSelection{Profile: "alpha"}); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`DELETE FROM drain_runtime_config WHERE key='seat_profile'`)
		return err
	})
	if err := l.refreshPolicy(); err != nil {
		t.Fatal(err)
	}
	if got := l.currentPolicy(); got == nil || got.DefaultBackend != "b2" || got.Profile != "beta" {
		t.Fatalf("currentPolicy = %+v, want lower beta profile", got)
	}
	state, err := ReadPolicyState(f.root)
	if err != nil {
		t.Fatal(err)
	}
	if state.Ref != betaRef || state.Source != "user-default" || state.Profile != "beta" || state.Summary != "lower summary" {
		t.Fatalf("PolicyState after clear = %+v", state)
	}
	if l.cfg.PolicyRef != betaRef || l.cfg.PolicySource != "user-default" {
		t.Fatalf("config after clear: ref=%q source=%q", l.cfg.PolicyRef, l.cfg.PolicySource)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSeatProfileConfigChangedWakesIdleLoop(t *testing.T) {
	socketRuntimeDir(t)
	f, l := passFixture(t)
	l.cfg.NoNotify = false
	l.cfg.NotifyBin = filepath.Join(t.TempDir(), "missing-tillr")
	l.enablePollReader()
	defer l.disableAndClosePollReader()

	// Auto-start is best effort. Start a real relay before subscribing so the
	// profile write cannot race a retry or depend on an installed tillr.
	startInProcessRelay(t, f.storePath)
	changed := make(chan struct{}, 1)
	l.notifyFrameObs = func(frame notify.Frame) {
		if frame.Topic == notify.TopicQueueChanged && frame.Seq > 0 {
			signalWake(changed)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stopNotify := l.startTriggerNotify(ctx)
	defer stopNotify()

	// Commit as the idle wait arms its timer. The buffered notification is
	// the only wake source: the fallback timer never fires.
	l.triggerTimer = func(time.Duration) (<-chan time.Time, func()) {
		if _, _, err := SaveSeatProfile(ctx, f.storePath, SeatProfileSelection{Profile: "next"}); err != nil {
			t.Fatal(err)
		}
		return nil, func() {}
	}
	stop, err := l.waitForTrigger(ctx, nil, l.cfg.Now(), &LoopResult{})
	if stop != "" || err != nil || ctx.Err() != nil {
		t.Fatalf("waitForTrigger did not wake on drain.config-changed: stop=%q err=%v context=%v", stop, err, ctx.Err())
	}
	select {
	case <-changed:
	default:
		t.Fatal("idle loop woke without a relayed queue.changed event")
	}
}
