package runtimeconfig

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func TestValidateRuntimeConfigKeys(t *testing.T) {
	good := map[string]string{
		OrdinaryLanes: `0`, ExpressLanes: `3`, PolicyPath: `"config/p.json"`,
		BackendCaps: `{"claude":2,"codex":null}`, SeatCaps: `{}`, WorkCaps: `{"fixer":1}`, SeatProfile: `{"profile":"x"}`,
		DispatchIntakeSources: `["request","idea","generated","alert-triage"]`,
		DispatchScopeUnpaused: `["heavy-repair-1","alrt-1"]`,
	}
	for k, v := range good {
		if err := Validate(k, []byte(v)); err != nil {
			t.Errorf("Validate(%s, %s) = %v, want nil", k, v, err)
		}
	}
	bad := map[string]string{
		OrdinaryLanes: `-1`, ExpressLanes: `"x"`, PolicyPath: `""`, BackendCaps: `{"a":-1}`, SeatCaps: `[1]`, WorkCaps: `null`,
		DispatchIntakeSources: `[]`, DispatchScopeUnpaused: `null`, "bogus": `1`,
	}
	for k, v := range bad {
		if err := Validate(k, []byte(v)); err == nil {
			t.Errorf("Validate(%s, %s) = nil, want an error", k, v)
		}
	}
	for _, badDispatch := range []string{`["bogus"]`, `["request","request"]`, `"request"`} {
		if err := Validate(DispatchIntakeSources, []byte(badDispatch)); err == nil {
			t.Errorf("Validate(%s, %s) = nil, want an error", DispatchIntakeSources, badDispatch)
		}
	}
	for _, badUnpaused := range []string{`[""]`, `["a","a"]`, `"a"`} {
		if err := Validate(DispatchScopeUnpaused, []byte(badUnpaused)); err == nil {
			t.Errorf("Validate(%s, %s) = nil, want an error", DispatchScopeUnpaused, badUnpaused)
		}
	}
}

func TestResetGroupsCoverTheKeySet(t *testing.T) {
	if len(Groups["all"]) != len(Keys) {
		t.Fatalf("all resets %d keys, key set has %d", len(Groups["all"]), len(Keys))
	}
	if got := Groups["alloc"]; len(got) != 3 {
		t.Fatalf("alloc = %v, want backend_caps+seat_caps+work_caps", got)
	}
	if got := Groups["dispatch"]; !slices.Equal(got, []string{DispatchIntakeSources, DispatchRoadmapFocus}) {
		t.Fatalf("dispatch = %v, want [%s %s]", got, DispatchIntakeSources, DispatchRoadmapFocus)
	}
}

func TestSetReadAndResetDispatchIntakeSources(t *testing.T) {
	_ = event.Register(ChangedKind, "tillr-drain")
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	got, err := ReadDispatchIntakeSources(ctx, storePath)
	if err != nil {
		t.Fatalf("initial ReadDispatchIntakeSources: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("initial ReadDispatchIntakeSources = %v, want empty", got)
	}

	wantInterrupt := []string{"request", "idea", "comment", "doc-triage"}
	if !slices.Equal(InterruptIntakeSources, wantInterrupt) {
		t.Fatalf("InterruptIntakeSources = %v, want %v", InterruptIntakeSources, wantInterrupt)
	}

	at := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	changed, err := Set(ctx, storePath, DispatchIntakeSources, InterruptIntakeSources, "whale", at, false)
	if err != nil || !changed {
		t.Fatalf("Set = (%v, %v), want (true, nil)", changed, err)
	}
	got, err = ReadDispatchIntakeSources(ctx, storePath)
	if err != nil {
		t.Fatalf("ReadDispatchIntakeSources after Set: %v", err)
	}
	if !slices.Equal(got, InterruptIntakeSources) {
		t.Fatalf("ReadDispatchIntakeSources = %v, want %v", got, InterruptIntakeSources)
	}

	cleared, err := Reset(ctx, storePath, Groups["dispatch"], "whale", at.Add(time.Second), false)
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if !slices.Equal(cleared, []string{DispatchIntakeSources}) {
		t.Fatalf("cleared = %v, want [%s]", cleared, DispatchIntakeSources)
	}
	got, err = ReadDispatchIntakeSources(ctx, storePath)
	if err != nil {
		t.Fatalf("ReadDispatchIntakeSources after Reset: %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("ReadDispatchIntakeSources after Reset = %v, want empty", got)
	}

	// Per-target manual unpause/repause round-trip.
	changed, err = UnpauseDispatchScopeTargets(ctx, storePath, []string{"heavy-repair-1", "alrt-1", "heavy-repair-1"}, "whale", at.Add(2*time.Second), false)
	if err != nil || !changed {
		t.Fatalf("UnpauseDispatchScopeTargets = (%v, %v), want (true, nil)", changed, err)
	}
	unpaused, err := ReadDispatchScopeUnpaused(ctx, storePath)
	if err != nil {
		t.Fatalf("ReadDispatchScopeUnpaused: %v", err)
	}
	if !slices.Equal(unpaused, []string{"alrt-1", "heavy-repair-1"}) {
		t.Fatalf("ReadDispatchScopeUnpaused = %v, want [alrt-1 heavy-repair-1]", unpaused)
	}
	changed, err = RepauseDispatchScopeTargets(ctx, storePath, []string{"alrt-1"}, "whale", at.Add(3*time.Second), false)
	if err != nil || !changed {
		t.Fatalf("RepauseDispatchScopeTargets(alrt-1) = (%v, %v), want (true, nil)", changed, err)
	}
	unpaused, err = ReadDispatchScopeUnpaused(ctx, storePath)
	if err != nil {
		t.Fatalf("ReadDispatchScopeUnpaused after partial repause: %v", err)
	}
	if !slices.Equal(unpaused, []string{"heavy-repair-1"}) {
		t.Fatalf("ReadDispatchScopeUnpaused = %v, want [heavy-repair-1]", unpaused)
	}
	changed, err = RepauseDispatchScopeTargets(ctx, storePath, []string{"heavy-repair-1"}, "whale", at.Add(4*time.Second), false)
	if err != nil || !changed {
		t.Fatalf("RepauseDispatchScopeTargets(heavy-repair-1) = (%v, %v), want (true, nil)", changed, err)
	}
	unpaused, err = ReadDispatchScopeUnpaused(ctx, storePath)
	if err != nil {
		t.Fatalf("ReadDispatchScopeUnpaused after full repause: %v", err)
	}
	if len(unpaused) != 0 {
		t.Fatalf("ReadDispatchScopeUnpaused after full repause = %v, want empty", unpaused)
	}
}

func TestExpressBonusValidationAndResolution(t *testing.T) {
	good := []string{
		`0`,
		`3`,
		`{"mode":"ratio","ratio":0.5,"floor":1}`,
		`{"mode":"fixed","count":2}`,
		`{"mode":"floor","floor":3}`,
	}
	for _, raw := range good {
		if err := Validate(ExpressLanes, []byte(raw)); err != nil {
			t.Errorf("Validate(express_lanes, %s) = %v, want nil", raw, err)
		}
	}
	bad := []string{
		`-1`,
		`{}`,
		`{"mode":"bogus"}`,
		`{"mode":"fixed"}`,
		`{"mode":"floor"}`,
		`{"mode":"ratio","ratio":-0.1}`,
	}
	for _, raw := range bad {
		if err := Validate(ExpressLanes, []byte(raw)); err == nil {
			t.Errorf("Validate(express_lanes, %s) = nil, want error", raw)
		}
	}

	// Default when unset and no settings fallback: ratio 0.5 with floor 1.
	if got, set := ResolveExpressLimit(0, 0, nil, false); !set || got != 1 {
		t.Fatalf("ResolveExpressLimit(0, 0, nil, false) = (%d, %v), want (1, true)", got, set)
	}
	if got, set := ResolveExpressLimit(4, 0, nil, false); !set || got != 2 {
		t.Fatalf("ResolveExpressLimit(4, 0, nil, false) = (%d, %v), want (2, true)", got, set)
	}
	if got, set := ResolveExpressLimit(5, 0, nil, false); !set || got != 3 {
		t.Fatalf("ResolveExpressLimit(5, 0, nil, false) = (%d, %v), want (3, true)", got, set)
	}
	// Settings fallback when positive and no override.
	if got, set := ResolveExpressLimit(4, 5, nil, false); !set || got != 5 {
		t.Fatalf("ResolveExpressLimit(4, 5, nil, false) = (%d, %v), want (5, true)", got, set)
	}
	// Fixed integer override 0 is binding.
	if got, set := ResolveExpressLimit(4, 5, 0, true); !set || got != 0 {
		t.Fatalf("ResolveExpressLimit(4, 5, 0, true) = (%d, %v), want (0, true)", got, set)
	}
	// Ratio with floor.
	ratio := 0.25
	floor := 2
	if got, set := ResolveExpressLimit(4, 0, ExpressBonusSpec{Mode: "ratio", Ratio: &ratio, Floor: &floor}, true); !set || got != 2 {
		t.Fatalf("ratio+floor(4) = (%d, %v), want (2, true)", got, set)
	}
	if got, set := ResolveExpressLimit(12, 0, ExpressBonusSpec{Mode: "ratio", Ratio: &ratio, Floor: &floor}, true); !set || got != 3 {
		t.Fatalf("ratio+floor(12) = (%d, %v), want (3, true)", got, set)
	}
	// Fixed mode.
	count := 3
	if got, set := ResolveExpressLimit(4, 0, ExpressBonusSpec{Mode: "fixed", Count: &count}, true); !set || got != 3 {
		t.Fatalf("fixed(3) = (%d, %v), want (3, true)", got, set)
	}
	// Floor mode.
	if got, set := ResolveExpressLimit(2, 0, ExpressBonusSpec{Mode: "floor", Floor: &floor}, true); !set || got != 2 {
		t.Fatalf("floor(2) = (%d, %v), want (2, true)", got, set)
	}
}

func TestReadCapsFromReaderZeroAndNullOmitted(t *testing.T) {
	_ = event.Register(ChangedKind, "tillr-drain")
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	at := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	if _, err := Set(ctx, storePath, BackendCaps, map[string]any{"agy-build": 2, "agy-designer": 0, "other": nil}, "whale", at, false); err != nil {
		t.Fatal(err)
	}
	if _, err := Set(ctx, storePath, SeatCaps, map[string]any{"design": 1, "build": 0}, "whale", at, false); err != nil {
		t.Fatal(err)
	}
	s, err = store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var bCaps, sCaps map[string]int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var rErr error
		bCaps, sCaps, rErr = ReadCapsFromReader(r)
		return rErr
	}); err != nil {
		t.Fatal(err)
	}
	if len(bCaps) != 1 || bCaps["agy-build"] != 2 {
		t.Fatalf("backendCaps = %v, want only agy-build=2", bCaps)
	}
	if len(sCaps) != 1 || sCaps["design"] != 1 {
		t.Fatalf("seatCaps = %v, want only design=1", sCaps)
	}
}

func TestSetReadAndResetDispatchRoadmapFocus(t *testing.T) {
	_ = event.Register(ChangedKind, "tillr-drain")
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	at := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	if _, err := Set(ctx, storePath, DispatchRoadmapFocus, []string{"docs/a/roadmap.md", ""}, "whale", at, false); err == nil {
		t.Fatal("Set with an empty roadmap path = nil error, want refusal")
	}
	changed, err := Set(ctx, storePath, DispatchRoadmapFocus, []string{"docs/a/roadmap.md", "docs/b/roadmap.md"}, "whale", at, false)
	if err != nil || !changed {
		t.Fatalf("Set = (%v, %v), want (true, nil)", changed, err)
	}
	s, err = store.OpenRead(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var readErr error
		got, readErr = ReadDispatchRoadmapFocusFromReader(r)
		return readErr
	})
	s.Close()
	if err != nil || !slices.Equal(got, []string{"docs/a/roadmap.md", "docs/b/roadmap.md"}) {
		t.Fatalf("ReadDispatchRoadmapFocusFromReader = (%v, %v), want both roadmaps", got, err)
	}
	cleared, err := Reset(ctx, storePath, Groups["dispatch"], "whale", at.Add(time.Second), false)
	if err != nil {
		t.Fatalf("Reset: %v", err)
	}
	if !slices.Equal(cleared, []string{DispatchRoadmapFocus}) {
		t.Fatalf("cleared = %v, want [%s]", cleared, DispatchRoadmapFocus)
	}
}
