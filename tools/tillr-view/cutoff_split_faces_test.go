package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/record"
)

const cutoffRuntimeValue = `{"target":"v0.9","kind":"milestone","rank":"am","item_id":"item-2","milestone":"v0.9: Reliable local storage"}`

// seedCutoff writes an active release cutoff into the harness store, as the drain's operator does.
func seedCutoff(h *serveHarness) {
	h.exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL, updated_at TEXT NOT NULL, updated_by TEXT NOT NULL)`)
	h.exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by) VALUES(?,?,?,?,?)`,
		heavy.ReleaseCutoffKey, cutoffRuntimeValue, "operator", "2026-12-03T12:00:00Z", "owner")
}

// fakeCutoffPlanner replaces the planner seam for one test. It answers raw, or err when err is set,
// and returns a pointer to the number of asks it received.
func fakeCutoffPlanner(t *testing.T, raw string, err error) *int {
	t.Helper()
	calls := new(int)
	prev := cutoffPlannerAsk
	cutoffPlannerAsk = func(_ context.Context, _ string, _ buildStamp, _, _, _, _, _ string, _ []string, _ []byte) (json.RawMessage, []waitingRow, error) {
		*calls++
		if err != nil {
			return nil, nil, err
		}
		return json.RawMessage(raw), nil, nil
	}
	t.Cleanup(func() { cutoffPlannerAsk = prev })
	return calls
}

// statusWithPlanner runs the status face on the store and returns its payload.
func statusWithPlanner(t *testing.T, store string) statusPayload {
	t.Helper()
	env, code := statusFace([]string{"--store", store, "--root", t.TempDir()})
	if code != record.ExitOK {
		t.Fatalf("status exited %d, want ok", code)
	}
	var p statusPayload
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

const (
	cutoffFaceReached = `{"summary":{"above_cutoff":{"running":1,"ready":0,"stuck_held":0,"blocked":0},"below_cutoff":{"held":2}}}`
	cutoffFaceStalled = `{"summary":{"above_cutoff":{"running":0,"ready":0,"stuck_held":2,"blocked":0,"stuck_held_ids":["item-a","item-b"]},"below_cutoff":{"held":1}}}`
)

// captureStdout runs fn and returns what it printed to os.Stdout.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "stdout"))
	if err != nil {
		t.Fatal(err)
	}
	prev := os.Stdout
	os.Stdout = f
	defer func() { os.Stdout = prev }()
	fn()
	os.Stdout = prev
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(f.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Status with an active cutoff and the planner answering: the split is in the payload and the text;
// the banner appears only when stuck holds remain above the cutoff.
func TestStatusCutoffReachedShowsSplitWithoutBanner(t *testing.T) {
	h := newServeHarness(t)
	seedCutoff(h)
	calls := fakeCutoffPlanner(t, cutoffFaceReached, nil)

	p := statusWithPlanner(t, h.store)
	if *calls != 1 {
		t.Fatalf("planner asks = %d, want 1 while a cutoff is active", *calls)
	}
	if p.CutoffSplit == nil || p.CutoffSplit.AboveCutoff.Running != 1 || p.CutoffSplit.BelowCutoff.Held != 2 {
		t.Fatalf("cutoff_split = %+v, want running 1 and held 2", p.CutoffSplit)
	}
	if p.CutoffSplitFault != "" {
		t.Fatalf("cutoff_split_fault = %q, want none", p.CutoffSplitFault)
	}
	text := statusText(p)
	if !strings.Contains(text, "Cutoff split: above cutoff [running 1, ready 0, stuck 0, blocked 0]; below cutoff [held 2]") {
		t.Fatalf("status text = %q, want the split line", text)
	}
	if strings.Contains(text, "Cutoff NOT reached") {
		t.Fatalf("status text = %q, want no banner", text)
	}
}

// Status with an active cutoff and stuck holds above it: the split and the Cutoff NOT reached banner.
func TestStatusCutoffStalledShowsSplitAndBanner(t *testing.T) {
	h := newServeHarness(t)
	seedCutoff(h)
	fakeCutoffPlanner(t, cutoffFaceStalled, nil)

	p := statusWithPlanner(t, h.store)
	if p.CutoffSplit == nil || p.CutoffSplit.AboveCutoff.StuckHeld != 2 || p.CutoffSplit.BelowCutoff.Held != 1 {
		t.Fatalf("cutoff_split = %+v, want stuck 2 and held 1", p.CutoffSplit)
	}
	text := statusText(p)
	if !strings.Contains(text, "above cutoff [running 0, ready 0, stuck 2, blocked 0]; below cutoff [held 1]") {
		t.Fatalf("status text = %q, want the split line", text)
	}
	if !strings.Contains(text, "Cutoff NOT reached: 2 items stuck in holds above cutoff") {
		t.Fatalf("status text = %q, want the banner", text)
	}
}

// A planner that fails while a cutoff is active: status still answers, and the fault is reported
// in the payload and in the text rather than dropped.
func TestStatusCutoffPlannerFailureReportsFault(t *testing.T) {
	h := newServeHarness(t)
	seedCutoff(h)
	fakeCutoffPlanner(t, "", errors.New("planner not found: tillr-drain"))

	p := statusWithPlanner(t, h.store)
	if p.CutoffSplit != nil || p.CutoffSplitFault != "planner not found: tillr-drain" {
		t.Fatalf("split %+v fault %q, want no split and the planner error", p.CutoffSplit, p.CutoffSplitFault)
	}
	if text := statusText(p); !strings.Contains(text, "Cutoff split unavailable: planner not found: tillr-drain\n") {
		t.Fatalf("status text = %q, want the unavailable line naming the planner error", text)
	}
}

// A planner answer with no above_cutoff while a cutoff is active is also a fault, not a silent absence.
func TestStatusCutoffAnswerWithoutSplitReportsFault(t *testing.T) {
	h := newServeHarness(t)
	seedCutoff(h)
	fakeCutoffPlanner(t, `{"summary":{"held":{}}}`, nil)

	p := statusWithPlanner(t, h.store)
	if p.CutoffSplitFault != "planner answer has no above_cutoff" {
		t.Fatalf("cutoff_split_fault = %q, want the missing above_cutoff", p.CutoffSplitFault)
	}
}

// Status with no active cutoff never asks the planner and carries neither split nor fault.
func TestStatusWithoutCutoffNeverAsksPlanner(t *testing.T) {
	h := newServeHarness(t)
	calls := fakeCutoffPlanner(t, cutoffFaceStalled, nil)

	p := statusWithPlanner(t, h.store)
	if *calls != 0 {
		t.Fatalf("planner asks = %d, want 0 with no cutoff", *calls)
	}
	if p.CutoffSplit != nil || p.CutoffSplitFault != "" {
		t.Fatalf("split %+v fault %q, want neither without a cutoff", p.CutoffSplit, p.CutoffSplitFault)
	}
	if strings.Contains(statusText(p), "Cutoff split") {
		t.Fatalf("status text printed a cutoff line without a cutoff")
	}
}

// waiting --history with no active cutoff makes no planner call, and its --json stays the bare row array.
func TestWaitingHistoryWithoutCutoffNeverAsksPlanner(t *testing.T) {
	h := newServeHarness(t)
	calls := fakeCutoffPlanner(t, cutoffFaceStalled, nil)

	out := captureStdout(t, func() {
		if _, code := waitingFace([]string{"--store", h.store, "--history", "--json", "--root", t.TempDir()}); code != record.ExitOK {
			t.Fatalf("waiting --history exited %d", code)
		}
	})
	if *calls != 0 {
		t.Fatalf("planner asks = %d, want 0 with no cutoff", *calls)
	}
	if strings.Contains(out, "cutoff") {
		t.Fatalf("waiting --history --json = %s, want the bare row array", out)
	}
	var rows []waitingRow
	if err := json.Unmarshal([]byte(out), &rows); err != nil {
		t.Fatalf("waiting --history --json = %q, want a bare array: %v", out, err)
	}
}

// waiting --history with an active cutoff and a failing planner still prints its rows, and the
// fault is in the text and in the --json envelope with cutoff_split null.
func TestWaitingHistoryCutoffPlannerFailureReportsFault(t *testing.T) {
	h := newServeHarness(t)
	seedCutoff(h)
	fakeCutoffPlanner(t, "", errors.New("planner not found: tillr-drain"))

	text := captureStdout(t, func() {
		if _, code := waitingFace([]string{"--store", h.store, "--history", "--root", t.TempDir()}); code != record.ExitOK {
			t.Fatalf("waiting --history exited %d", code)
		}
	})
	if !strings.Contains(text, "Cutoff split unavailable: planner not found: tillr-drain\n") {
		t.Fatalf("waiting --history text = %q, want the unavailable line", text)
	}

	js := captureStdout(t, func() {
		if _, code := waitingFace([]string{"--store", h.store, "--history", "--json", "--root", t.TempDir()}); code != record.ExitOK {
			t.Fatalf("waiting --history --json exited %d", code)
		}
	})
	var got struct {
		CutoffSplit      *json.RawMessage `json:"cutoff_split"`
		CutoffSplitFault string           `json:"cutoff_split_fault"`
	}
	if err := json.Unmarshal([]byte(js), &got); err != nil {
		t.Fatalf("waiting --history --json = %q: %v", js, err)
	}
	if got.CutoffSplit != nil || got.CutoffSplitFault != "planner not found: tillr-drain" {
		t.Fatalf("waiting --history --json = %s, want cutoff_split null and the fault", js)
	}
}

// waiting --history with an active cutoff and the planner answering carries the split in its JSON.
func TestWaitingHistoryCutoffAnsweringCarriesSplit(t *testing.T) {
	h := newServeHarness(t)
	seedCutoff(h)
	calls := fakeCutoffPlanner(t, cutoffFaceStalled, nil)

	js := captureStdout(t, func() {
		if _, code := waitingFace([]string{"--store", h.store, "--history", "--json", "--root", t.TempDir()}); code != record.ExitOK {
			t.Fatalf("waiting --history --json exited %d", code)
		}
	})
	if *calls != 1 {
		t.Fatalf("planner asks = %d, want 1", *calls)
	}
	var got struct {
		CutoffSplit struct {
			AboveCutoff struct {
				StuckHeld int `json:"stuck_held"`
			} `json:"above_cutoff"`
		} `json:"cutoff_split"`
	}
	if err := json.Unmarshal([]byte(js), &got); err != nil || got.CutoffSplit.AboveCutoff.StuckHeld != 2 {
		t.Fatalf("waiting --history --json = %s, want stuck 2", js)
	}
}
