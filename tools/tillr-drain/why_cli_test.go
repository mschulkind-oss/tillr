package main_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/readiness"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

func TestWhyShowsSkippedRoadmapEntries(t *testing.T) {
	path := fixture(t)
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO item_sync_skipped_roadmap_entries(roadmap,heading,line,title,path,reason) VALUES('docs/roadmap.md','Next',5,'Unlinked build','','skipped-roadmap-entry'),('docs/roadmap.md','Next',6,'Foo plan','docs/design/foo-plan.md','planning-actions-none')`)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	code, out := invoke(t, "why", "--store", path)
	if code != 0 {
		t.Fatalf("why: %d %s", code, out)
	}
	for _, want := range []string{"skipped roadmap entries: 2", "skipped-roadmap-entry: docs/roadmap.md:5 (Next): Unlinked build", "planning-actions-none: docs/roadmap.md:6 (Next): docs/design/foo-plan.md"} {
		if !strings.Contains(string(out), want) {
			t.Fatalf("why missing %q:\n%s", want, out)
		}
	}

	code, raw := invoke(t, "why", "--store", path, "--json")
	if code != 0 {
		t.Fatalf("why --json: %d %s", code, raw)
	}
	var answer struct {
		Entries []item.SyncSkippedRoadmapEntry `json:"skipped_roadmap_entries"`
	}
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatal(err)
	}
	if len(answer.Entries) != 2 {
		t.Fatalf("why json entries = %+v", answer.Entries)
	}
}

func TestWhyFixNeedsOneItem(t *testing.T) {
	path := fixture(t)
	code, out := invoke(t, "why", "--store", path, "--fix")
	if code != 2 || !strings.Contains(string(out), "why --fix needs one item") {
		t.Fatalf("why --fix without item: %d %s", code, out)
	}
}

func TestWhyEmptyStoreAndMissingStore(t *testing.T) {
	t.Parallel()
	path := fixture(t)
	code, out := invoke(t, "why", "--store", path)
	if code != 0 || strings.TrimSpace(string(out)) != "definition: "+definition.GitLeanName+"\nlanes (store): none\nworktrees: 0 active (0 in use, 0 idle; no count limit, disk check only), 0 B worktrees + 0 B scratch / 0 B budget, 0 B run logs\nsummary: lanes 0/0 busy; reserved 0; workers 0; examining 0; running 0; could run now 0; owner-waiting 0; next [drain=0, design seat=0]; held []; operator hand actions today [none]\nno ordered work remains: queue is idle\nmedian cost, last 20 landed build items: unknown" {
		t.Fatalf("empty: %d %s", code, out)
	}
	path = filepath.Join(scratch(t, "absent-why"), "absent.db")
	code, _ = invoke(t, "why", "--store", path)
	if code == 0 {
		t.Fatal("missing store succeeded")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("missing store was created: %v", err)
	}
}

func TestWhyCharterAndWorkflowsDirFlags(t *testing.T) {
	t.Parallel()
	path := fixture(t)
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id,title,state,workflow,updated_at) VALUES('item-custom-wf','Custom workflow item','in-queue','custom-wf@v1',1)`)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	wfDir := filepath.Join(scratch(t, "custom-workflows"), "workflows")
	if err := os.MkdirAll(wfDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wfJSON := `{
  "name": "custom-wf",
  "version": 1,
  "stages": [
    {"id": "work", "kind": "agent", "seat": "build", "access": "write", "prompt": "do it"}
  ],
  "edges": []
}`
	if err := os.WriteFile(filepath.Join(wfDir, "custom-wf@v1.json"), []byte(wfJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	// Without --workflows-dir, custom-wf@v1 is unknown.
	code, out := invoke(t, "why", "--store", path, "item-custom-wf")
	if code != 0 {
		t.Fatalf("why without --workflows-dir failed: %d %s", code, out)
	}
	if !strings.Contains(string(out), "workflow-invalid") {
		t.Fatalf("expected workflow-invalid without --workflows-dir, got:\n%s", out)
	}

	// With --workflows-dir, why resolves custom-wf@v1 cleanly.
	code, out = invoke(t, "why", "--store", path, "--workflows-dir", wfDir, "item-custom-wf")
	if code != 0 {
		t.Fatalf("why with --workflows-dir failed: %d %s", code, out)
	}
	if strings.Contains(string(out), "workflow-invalid") {
		t.Fatalf("why with --workflows-dir still hit workflow-invalid:\n%s", out)
	}
}

func TestWhyCachedSummaryQuietLaneWithHighLeaseEpoch(t *testing.T) {
	path := fixture(t)
	s, err := store.Open(t.Context(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(t.Context(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO lanes (lane_id, state, lease_epoch) VALUES ('quiet','idle',135), ('low','idle',99)`)
		return err
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"why", "--summary", "--store", path, "--root", t.TempDir()}
	code, out := invoke(t, args...)
	if code != 0 || !strings.Contains(string(out), "1 lane(s) with high cumulative lease epoch (lease_epoch >= 100, max 135)") || strings.Contains(string(out), "churning") || strings.Contains(string(out), "free<->leased") {
		t.Fatalf("why summary exit %d: %s", code, out)
	}
	code, out = invoke(t, append(args, "--json")...)
	var got struct {
		HighLeaseEpoch struct {
			Lanes    int
			MaxEpoch int `json:"max_lease_epoch"`
		} `json:"high_lease_epoch"`
	}
	if err := json.Unmarshal(out, &got); code != 0 || err != nil || got.HighLeaseEpoch.Lanes != 1 || got.HighLeaseEpoch.MaxEpoch != 135 {
		t.Fatalf("why summary JSON exit %d, decode %v: %s", code, err, out)
	}
}

func TestWhyCachedSummaryClassifiesTrunkRedEvidence(t *testing.T) {
	root := t.TempDir()
	runFixtureGit(t, root, "init", "-b", "main")
	runFixtureGit(t, root, "config", "user.name", "Fixture")
	runFixtureGit(t, root, "config", "user.email", "fixture@example.invalid")
	writeFile(t, filepath.Join(root, "tools/gate/checks/go-test-suite.json"), `{"id":"go-test-suite","tier":"heavy","scope":"tree"}`)
	runFixtureGit(t, root, "add", ".")
	runFixtureGit(t, root, "commit", "-qm", "declare suite")
	old := runFixtureGit(t, root, "rev-parse", "HEAD")
	writeFile(t, filepath.Join(root, "change"), "new tree")
	runFixtureGit(t, root, "add", "change")
	runFixtureGit(t, root, "commit", "-qm", "change tree")
	tip := runFixtureGit(t, root, "rev-parse", "HEAD")
	const live = "go-test:tools/suite:./pkg:TestLive"
	const historical = "go-test:tools/suite:./pkg:TestHistorical"
	const worker = "worker-command"
	raw, err := json.Marshal(heavy.HeavyRun{TipSHA: tip, Result: "red", Checks: []heavy.HeavyCheck{
		{CheckID: live, Result: "fail"},
		{CheckID: historical, Result: "fail", CarriedRedFrom: old},
		{CheckID: worker, Result: "fail"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, ".git/tillr-gate/heavy.json"), string(raw))
	args := []string{"why", "--summary", "--store", fixture(t), "--root", root}
	code, out := invoke(t, args...)
	if code != 0 {
		t.Fatalf("why summary exit %d: %s", code, out)
	}
	for _, line := range []string{"live-red: " + live, "historical-red: " + historical, "out-of-catalog: " + worker} {
		if !strings.Contains(string(out), "trunk evidence: "+line) {
			t.Fatalf("why summary missing %q:\n%s", line, out)
		}
	}
	code, out = invoke(t, append(args, "--json")...)
	var got struct {
		RedEvidence []heavy.RedCheckEvidence `json:"red_evidence"`
	}
	if err := json.Unmarshal(out, &got); code != 0 || err != nil || len(got.RedEvidence) != 3 {
		t.Fatalf("why summary JSON exit %d, decode %v: %s", code, err, out)
	}
}

func TestWhySummaryMatchesLaneOccupancy(t *testing.T) {
	path := fixture(t)
	ctx := t.Context()
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO drain_runtime_config(key,value_json,source,updated_at,updated_by)
			VALUES ('ordinary_lanes','3','operator','','owner')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO runs(run_id,item_id,lane_id,backend,state,started_at,finished_at,seat) VALUES
			('run-active','item-active','lane-1','fixture','running',1,0,'build'),
			('run-held','item-held','lane-2','fixture','exited',1,2,'build')`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO lanes(lane_id,state,retention_state,run_id,leased_until) VALUES
			('lane-1','leased','leased','run-active',NULL),
			('lane-2','leased','leased','run-held',?),
			('lane-3','idle','free','',NULL)`, time.Now().Add(time.Hour).UnixMilli())
		return err
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	args := []string{"why", "--summary", "--store", path, "--root", t.TempDir()}
	code, out := invoke(t, append(args, "--json")...)
	var got struct {
		Capacity struct{ Ordinary readiness.CapacityPool }
		Running  []struct {
			ItemID string `json:"item_id"`
		}
	}
	if err := json.Unmarshal(out, &got); code != 0 || err != nil {
		t.Fatalf("why summary JSON exit %d, decode %v: %s", code, err, out)
	}
	want := readiness.CapacityPool{Limit: 3, Occupied: 2, Workers: 1, Reserved: 1}
	if got.Capacity.Ordinary != want || len(got.Running) != 1 || got.Running[0].ItemID != "item-active" {
		t.Fatalf("why summary = %+v, want ordinary capacity %+v and only item-active running", got, want)
	}

	code, out = invoke(t, args...)
	// The text counts reclaimable warm capacity as free, but never as active.
	if code != 0 || !strings.Contains(string(out), "ordinary 1/3 active (1 workers, 0 gating), 2 free, 1 warm reserved") {
		t.Fatalf("why summary exit %d: %s", code, out)
	}
}

func TestWhyMissingPendingEventsExitsIncompatible(t *testing.T) {
	t.Parallel()
	path := fixture(t)
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`DROP TABLE active_item_pending_events`)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	code, out := invoke(t, "why", "--store", path)
	if code != 3 {
		t.Fatalf("why on store missing active_item_pending_events exited %d, want 3 (incompatible); out=%s", code, out)
	}
	if !strings.Contains(string(out), "active_item_pending_events") {
		t.Fatalf("why output = %q, want mention of active_item_pending_events", out)
	}
}
