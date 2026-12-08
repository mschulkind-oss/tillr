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
	}
	for k, v := range good {
		if err := Validate(k, []byte(v)); err != nil {
			t.Errorf("Validate(%s, %s) = %v, want nil", k, v, err)
		}
	}
	bad := map[string]string{
		OrdinaryLanes: `-1`, ExpressLanes: `"x"`, PolicyPath: `""`, BackendCaps: `{"a":-1}`, SeatCaps: `[1]`, WorkCaps: `null`,
		DispatchIntakeSources: `[]`, "bogus": `1`,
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
}

func TestResetGroupsCoverTheKeySet(t *testing.T) {
	if len(Groups["all"]) != len(Keys) {
		t.Fatalf("all resets %d keys, key set has %d", len(Groups["all"]), len(Keys))
	}
	if got := Groups["alloc"]; len(got) != 3 {
		t.Fatalf("alloc = %v, want backend_caps+seat_caps+work_caps", got)
	}
	if got := Groups["dispatch"]; !slices.Equal(got, []string{DispatchIntakeSources}) {
		t.Fatalf("dispatch = %v, want [%s]", got, DispatchIntakeSources)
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
}
