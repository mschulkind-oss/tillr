package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr/store"
)

func runConfigFace(t *testing.T, args ...string) (int, string) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	done := make(chan string)
	go func() { b, _ := io.ReadAll(r); done <- string(b) }()
	code := configFace(args)
	os.Stdout = old
	_ = w.Close()
	return code, <-done
}

func configFixture(t *testing.T) (root, storePath string) {
	t.Helper()
	root = t.TempDir()
	storePath = filepath.Join(root, ".tillr", "state.db")
	if err := os.MkdirAll(filepath.Dir(storePath), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	return root, storePath
}

func configJSON(t *testing.T, root, storePath string) map[string]configSetting {
	t.Helper()
	code, out := runConfigFace(t, "--root", root, "--store", storePath, "--json")
	if code != 0 {
		t.Fatalf("config --json exit %d: %s", code, out)
	}
	var doc struct {
		Settings []configSetting `json:"settings"`
	}
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		t.Fatalf("config --json: %v\n%s", err, out)
	}
	by := map[string]configSetting{}
	for _, s := range doc.Settings {
		by[s.Key] = s
	}
	return by
}

func configEvents(t *testing.T, storePath string) []map[string]any {
	t.Helper()
	s, err := store.OpenRead(context.Background(), storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var out []map[string]any
	err = s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind='drain.config-changed' ORDER BY seq`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw []byte
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var m map[string]any
			if err := json.Unmarshal(raw, &m); err != nil {
				return err
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestConfigFaceReportsEverySettingWithItsPrecedenceSource(t *testing.T) {
	root, storePath := configFixture(t)
	by := configJSON(t, root, storePath)
	for _, key := range runtimeconfig.Keys[:6] {
		if _, ok := by[key]; !ok {
			t.Errorf("config omits %s", key)
		}
	}
	if got := by["ordinary_lanes"]; got.Source != sourceBuiltinDefault || asInt(got.Value) != 2 {
		t.Errorf("default ordinary_lanes = %+v, want 2 from the built-in default", got)
	}

	t.Setenv("TILLR_DRAIN_LANES", "4")
	if got := configJSON(t, root, storePath)["ordinary_lanes"]; got.Source != sourceEnv || asInt(got.Value) != 4 {
		t.Errorf("env ordinary_lanes = %+v, want 4 from TILLR_DRAIN_LANES", got)
	}

	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[drain]\nlanes = 5\n[lanes]\nexpress = 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	by = configJSON(t, root, storePath)
	if got := by["ordinary_lanes"]; got.Source != sourceSettings || asInt(got.Value) != 5 {
		t.Errorf("toml ordinary_lanes = %+v, want 5 from .tillr.toml", got)
	}
	if got := by["express_lanes"]; got.Source != sourceSettings || asInt(got.Value) != 3 {
		t.Errorf("toml express_lanes = %+v, want 3 from .tillr.toml", got)
	}

	if err := drain.Scale(context.Background(), storePath, 7); err != nil {
		t.Fatal(err)
	}
	if got := configJSON(t, root, storePath)["ordinary_lanes"]; got.Source != "operator" || asInt(got.Value) != 7 || got.Status == "" {
		t.Errorf("operator ordinary_lanes = %+v, want 7 from operator with a status", got)
	}
	code, text := runConfigFace(t, "--root", root, "--store", storePath)
	if code != 0 || text == "" {
		t.Fatalf("text config exit %d: %q", code, text)
	}
}

func TestConfigResetClearsOverridesAndRecordsThePreviousValue(t *testing.T) {
	root, storePath := configFixture(t)
	ctx := context.Background()
	at := time.Now().UTC()
	if _, err := runtimeconfig.Set(ctx, storePath, "express_lanes", 2, "op", at, true); err != nil {
		t.Fatal(err)
	}
	if _, err := runtimeconfig.Set(ctx, storePath, "work_caps", map[string]int{"fixer": 1}, "op", at, false); err != nil {
		t.Fatal(err)
	}
	if got := configJSON(t, root, storePath)["work_caps"]; got.Source != "operator" {
		t.Fatalf("work_caps = %+v, want operator", got)
	}
	if code, out := runConfigFace(t, "--root", root, "--store", storePath, "--reset", "alloc"); code != 0 {
		t.Fatalf("reset alloc exit %d: %s", code, out)
	}
	by := configJSON(t, root, storePath)
	if by["work_caps"].Source == "operator" {
		t.Errorf("work_caps still operator after reset alloc")
	}
	if by["express_lanes"].Source != "operator" {
		t.Errorf("reset alloc cleared express_lanes")
	}
	events := configEvents(t, storePath)
	last := events[len(events)-1]
	prev, _ := last["previous"].(map[string]any)
	if last["key"] != "work_caps" || last["value"] != nil || prev["fixer"] != float64(1) {
		t.Errorf("reset event = %v, want work_caps cleared from {fixer:1}", last)
	}
	if code, _ := runConfigFace(t, "--root", root, "--store", storePath, "--reset", "all"); code != 0 {
		t.Fatalf("reset all exit %d", code)
	}
	if got := configJSON(t, root, storePath)["express_lanes"]; got.Source == "operator" {
		t.Errorf("express_lanes still operator after reset all")
	}
	if code, _ := runConfigFace(t, "--root", root, "--store", storePath, "--reset", "bogus"); code != 2 {
		t.Errorf("reset bogus exit %d, want 2", code)
	}
}

func TestConfigChangedEventCarriesSourceActorAndLoopPresence(t *testing.T) {
	_, storePath := configFixture(t)
	at := time.Now().UTC()
	if _, err := runtimeconfig.Set(context.Background(), storePath, "backend_caps", map[string]*int{"claude": new(int)}, "pat", at, true); err != nil {
		t.Fatal(err)
	}
	if changed, err := runtimeconfig.Set(context.Background(), storePath, "backend_caps", map[string]*int{"claude": new(int)}, "pat", at, true); err != nil || changed {
		t.Fatalf("an unchanged value wrote: changed=%v err=%v", changed, err)
	}
	events := configEvents(t, storePath)
	if len(events) != 1 {
		t.Fatalf("events = %v, want one", events)
	}
	e := events[0]
	if e["key"] != "backend_caps" || e["source"] != "operator" || e["updated_by"] != "pat" || e["loop_present"] != true || e["previous"] != nil {
		t.Errorf("event = %v", e)
	}
}
