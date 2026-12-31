package drain

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

const namedWorkflow = `{"name":"scout-then-build","version":1,"stages":[{"id":"first","kind":"agent","seat":"scout","access":"read_only","outputs":{"findings":"json"}},{"id":"second","kind":"agent","seat":"scout","access":"read_only","outputs":{"findings":"markdown"}},{"id":"work","kind":"agent","seat":"build","access":"write","inputs":{"evidence":"json"}}],"edges":[{"from_node":"first","to_node":"second"},{"from_node":"second","to_node":"work"},{"from_node":"first","from_output":"findings","to_node":"work","to_input":"evidence"}]}`

func TestNamedOutputLoader(t *testing.T) {
	for _, tc := range []struct {
		name, rule string
		edit       func(map[string]any)
	}{
		{"valid", "", func(map[string]any) {}},
		{"absent output", "workflow-output", func(w map[string]any) { w["edges"].([]any)[2].(map[string]any)["from_output"] = "absent" }},
		{"duplicate input", "workflow-input", func(w map[string]any) { w["edges"] = append(w["edges"].([]any), w["edges"].([]any)[2]) }},
		{"unfed input", "workflow-input", func(w map[string]any) { w["edges"] = w["edges"].([]any)[:2] }},
		{"undeclared input", "workflow-input", func(w map[string]any) { w["edges"].([]any)[2].(map[string]any)["to_input"] = "absent" }},
		{"half wire", "workflow-input", func(w map[string]any) { delete(w["edges"].([]any)[2].(map[string]any), "to_input") }},
		{"type", "workflow-output", func(w map[string]any) {
			w["stages"].([]any)[0].(map[string]any)["outputs"] = map[string]any{"findings": "binary"}
		}},
		{"path escape", "workflow-output", func(w map[string]any) {
			w["stages"].([]any)[0].(map[string]any)["outputs"] = map[string]any{"../escape": "json"}
		}},
		{"type mismatch", "workflow-input", func(w map[string]any) {
			w["stages"].([]any)[2].(map[string]any)["inputs"] = map[string]any{"evidence": "patch"}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var w map[string]any
			if err := json.Unmarshal([]byte(namedWorkflow), &w); err != nil {
				t.Fatal(err)
			}
			tc.edit(w)
			raw, _ := json.Marshal(w)
			_, err := decodeWorkflow(raw, "scout-then-build@v1")
			if tc.rule == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), tc.rule) {
				t.Fatalf("wanted %s: %v", tc.rule, err)
			}
		})
	}
}

type outputSteps struct {
	*workflowSteps
	mode   string
	briefs []string
}

func (s *outputSteps) Run(ctx context.Context, req run.Request) (run.Record, string, error) {
	s.runs = append(s.runs, req)
	brief, err := os.ReadFile(filepath.Join(s.f.laneRoot, req.LaneID, BriefFile))
	if err != nil {
		return run.Record{}, "", err
	}
	s.briefs = append(s.briefs, string(brief))
	target := filepath.Join(s.f.laneRoot, req.LaneID, WorktreeDir)
	if len(s.runs) == 1 {
		s.firstHead = runGit(s.t, target, "rev-parse", "HEAD")
	}
	if len(s.runs) < 3 {
		dir := filepath.Join(RunDir(s.f.root, req.RunID), "artifacts")
		if !strings.Contains(string(brief), dir) {
			s.t.Errorf("producer brief lacks output directory %s", dir)
		}
		if s.mode != "missing" {
			body := `{"found":true}`
			if len(s.runs) == 2 {
				body = "second scout findings"
			}
			if len(s.runs) == 1 {
				switch s.mode {
				case "invalid":
					body = `{"found":`
				case "duplicate":
					body = `{"found":true,"found":false}`
				case "nested-duplicate":
					body = `{"nested":{"x":1,"x":2}}`
				case "trailing":
					body = `{} {}`
				}
			}
			// Staging, not the worker, must create the directory.
			if s.mode == "directory" {
				err = os.Mkdir(filepath.Join(dir, "findings"), 0755)
			} else if s.mode == "symlink" {
				err = os.Symlink(filepath.Join(target, ".git"), filepath.Join(dir, "findings"))
			} else {
				err = os.WriteFile(filepath.Join(dir, "findings"), []byte(body), 0644)
			}
			if err != nil {
				return run.Record{}, "", err
			}
		}
	} else {
		if err := os.MkdirAll(filepath.Join(target, "tools/item-a"), 0755); err != nil {
			return run.Record{}, "", err
		}
		writeForkFile(s.t, filepath.Join(target, "tools/item-a/result.txt"), "built\n")
		runGit(s.t, target, "add", ".")
		runGit(s.t, target, "commit", "-qm", "build")
	}
	report := "RESULT: done\n"
	reportPath := filepath.Join(s.f.laneRoot, req.LaneID, "report.md")
	if err := os.WriteFile(reportPath, []byte(report), 0644); err != nil {
		return run.Record{}, "", err
	}
	rec := run.Record{RunID: req.RunID, ItemID: req.ItemID, LaneID: req.LaneID, Backend: req.Backend, State: run.StateExited, ExitCode: countPtr(0), StartedAt: "2026-11-15T00:00:00Z", FinishedAt: "2026-11-15T00:00:00Z", ArtifactRefs: []run.ArtifactRef{{Kind: "report", Ref: reportPath}}}
	st, err := store.Open(ctx, s.f.storePath, true)
	if err != nil {
		return rec, report, err
	}
	defer st.Close()
	err = st.WriteTx(ctx, func(tx *store.Tx) error { return applyTerminal(tx, rec) })
	return rec, report, err
}
func TestNamedOutputsProducerBindingAndValidation(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	t.Parallel()
	for _, mode := range []string{"valid", "missing", "invalid", "duplicate", "nested-duplicate", "trailing", "directory", "symlink"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			f, l, baseSteps := workflowLoopFixtureSetup(t, 1, "", func(f refusalLoopFixture) {
				writeForkFile(t, filepath.Join(f.root, "config/tillr/workflows/scout-then-build@v1.json"), namedWorkflow)
			}, `UPDATE items SET workflow='scout-then-build@v1', body_ref='' WHERE item_id='item-a'; UPDATE items SET state='closed' WHERE item_id='item-b'`)
			steps := &outputSteps{workflowSteps: baseSteps, mode: mode}
			l.cfg.Steps = steps
			result := &LoopResult{}
			for i := 0; i < 12; i++ {
				if _, err := l.pass(context.Background(), result); err != nil {
					t.Fatal(err)
				}
				drainOwned(t, l, result)
				if result.Landed > 0 || (mode != "valid" && i >= 1 && len(steps.runs) > 0) {
					break
				}
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				var outcome string
				if err := tx.QueryRow(`SELECT outcome FROM node_runs WHERE node_id='first'`).Scan(&outcome); err != nil {
					return err
				}
				if mode != "valid" {
					if len(steps.runs) != 1 || outcome != "failed" {
						t.Errorf("bad output released consumer: %d runs, %s", len(steps.runs), outcome)
					}
					var n int
					if err := tx.QueryRow(`SELECT COUNT(*) FROM node_artifacts`).Scan(&n); err != nil {
						return err
					}
					if n != 0 {
						t.Errorf("accepted invalid output: %d", n)
					}
					var payload string
					if err := tx.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=?`, RefusalKind, steps.runs[0].RunID).Scan(&payload); err != nil {
						return err
					}
					if !strings.Contains(payload, "node-output-missing") || !strings.Contains(payload, "first.findings") {
						t.Errorf("output failure lost reason or name: %s", payload)
					}
					return nil
				}
				if len(steps.runs) != 3 || result.Landed != 1 {
					t.Fatalf("runs=%d result=%+v", len(steps.runs), result)
				}
				first := filepath.Join(RunDir(f.root, steps.runs[0].RunID), "artifacts", "findings")
				second := filepath.Join(RunDir(f.root, steps.runs[1].RunID), "artifacts", "findings")
				if strings.Contains(steps.briefs[1], first) || strings.Contains(steps.briefs[1], "node-report.md") {
					t.Error("ordering-only edge leaked a producer file")
				}
				consumer := steps.briefs[2]
				if !strings.Contains(consumer, first) || strings.Contains(consumer, second) {
					t.Errorf("wrong producer paths: %s", consumer)
				}
				var hash, location, typ, runID string
				if err := tx.QueryRow(`SELECT sha256,location,type,run_id FROM node_artifacts WHERE item_id='item-a' AND attempt=1 AND node_id='first' AND name='findings'`).Scan(&hash, &location, &typ, &runID); err != nil {
					return err
				}
				raw, err := os.ReadFile(first)
				if err != nil {
					return err
				}
				if hash != fmt.Sprintf("%x", sha256.Sum256(raw)) || location != first || typ != "json" || runID != steps.runs[0].RunID {
					t.Errorf("artifact: %s %s %s %s", hash, location, typ, runID)
				}
				var evRaw string
				if err := tx.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_type='item' AND object_id='item-a' AND json_extract(payload,'$.node_id')='first'`, nodeOutputAcceptedKind).Scan(&evRaw); err != nil {
					return err
				}
				var ev nodeOutputAccepted
				if err := json.Unmarshal([]byte(evRaw), &ev); err != nil {
					return err
				}
				if ev.ItemID != "item-a" || ev.Attempt != 1 || ev.NodeID != "first" || ev.RunID != steps.runs[0].RunID || ev.Name != "findings" || ev.Type != "json" || ev.SHA256 != hash || ev.Location != first {
					t.Errorf("unexpected drain.node-output-accepted payload: %+v", ev)
				}
				diff := runGit(t, f.root, "diff", "HEAD^", "HEAD", "--name-only")
				if strings.Contains(diff, "artifacts") || strings.Contains(diff, "findings") {
					t.Errorf("output in diff: %s", diff)
				}
				return nil
			})
		})
	}
}

// A re-run classification (a later attempt) may decide a different delivery than the
// one an earlier attempt recorded; settle appends it, and the latest record wins.
func TestSettleClassifyTopicsRecordedOnItem(t *testing.T) {
	f, l, c := heldWorkflowCandidate(t)
	d := pendingForTest(t, f, c.ItemID).Decision
	ctx := context.Background()
	want := deliveryDecision{Kind: "repo", WritePaths: []string{"a.go"}, Topics: []string{"pkg:tools/item"}}
	if err := l.acceptNodeSettlementWithDelivery(ctx, &d, nil, &want); err != nil {
		t.Fatal(err)
	}
	var topics []string
	fixtureRead(t, f, func(rd *store.Reader) error {
		var err error
		topics, err = item.ItemTopics(rd, c.ItemID)
		return err
	})
	if !slices.Equal(topics, want.Topics) {
		t.Fatalf("stored classify topics = %v, want %v", topics, want.Topics)
	}
	// Omitting topics in a later classification must not erase existing explicit tags.
	without := deliveryDecision{Kind: "repo", WritePaths: []string{"b.go"}}
	if err := l.acceptNodeSettlementWithDelivery(ctx, &d, nil, &without); err != nil {
		t.Fatal(err)
	}
	fixtureRead(t, f, func(rd *store.Reader) error {
		var err error
		topics, err = item.ItemTopics(rd, c.ItemID)
		return err
	})
	if !slices.Equal(topics, want.Topics) {
		t.Fatalf("untagged classification erased topics: %v", topics)
	}
}

func TestSettleSupersedesRecordedDeliveryWithNewDecision(t *testing.T) {
	f, l, c := heldWorkflowCandidate(t)
	d := pendingForTest(t, f, c.ItemID).Decision
	ctx := context.Background()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return appendEffectOn(tx, deliveryDecisionKind, "item", c.ItemID, deliveryDecision{Kind: "repo", WritePaths: []string{"a.go"}}, l.cfg.Now().UTC())
	})
	want := deliveryDecision{Kind: "repo", WritePaths: []string{"a.go", "b.go"}}
	if err := l.acceptNodeSettlementWithDelivery(ctx, &d, nil, &want); err != nil {
		t.Fatalf("settle refused a changed delivery: %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		got, err := readDelivery(tx.Reader(), c.ItemID)
		if err != nil {
			return err
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("latest delivery = %+v, want %+v", got, want)
		}
		return nil
	})
}

func TestCheckNodeOutputsMissingFileListsOutputDirEntries(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	d := Decision{
		RunRequest: &run.Request{RunID: "run-1"},
		NodeIndex:  0,
		Workflow: &Workflow{
			Stages: []WorkflowStage{{
				ID:      "2_objective_preflight",
				Outputs: map[string]string{"preflight_result": "json"},
			}},
		},
	}
	dir := nodeOutputsDir(root, d.RunRequest.RunID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "preflight_result.json"), []byte(`{"ok":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := checkNodeOutputs(root, d)
	if err == nil {
		t.Fatal("expected node-output-missing error")
	}
	if !strings.Contains(err.Error(), "preflight_result.json") {
		t.Fatalf("error = %q, want actual output file preflight_result.json listed", err.Error())
	}
}

func TestAcceptNodeOutputsReplacesSupersededArtifactOnResumedRun(t *testing.T) {
	f, l, c := heldWorkflowCandidate(t)
	d := pendingForTest(t, f, c.ItemID).Decision
	d.Attempt = 1
	d.NodeIndex = 0
	d.Workflow = &Workflow{
		Stages: []WorkflowStage{
			{ID: "1_implement_and_render", Kind: "agent", Seat: "build", Access: "write", Outputs: map[string]string{"render_manifest": "json"}},
			{ID: "2_objective_preflight", Kind: "command", Access: "read_only"},
		},
	}
	ctx := context.Background()

	oldArt := nodeArtifact{
		Name:     "render_manifest",
		Type:     "json",
		SHA256:   "1111111111111111111111111111111111111111111111111111111111111111",
		Location: "old/render_manifest.json",
	}
	newArt := nodeArtifact{
		Name:     "render_manifest",
		Type:     "json",
		SHA256:   "2222222222222222222222222222222222222222222222222222222222222222",
		Location: "new/render_manifest.json",
	}

	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES(?,?,?,?,?,?,?,?)`,
			c.ItemID, 1, "1_implement_and_render", "run-"+c.ItemID+"-a1-n1", oldArt.Name, oldArt.Type, oldArt.SHA256, oldArt.Location); err != nil {
			return err
		}
		// Downstream artifact from prior run should be cleared by startNode on resumed run.
		if _, err := tx.Exec(`INSERT INTO node_artifacts(item_id,attempt,node_id,run_id,name,type,sha256,location) VALUES(?,?,?,?,?,?,?,?)`,
			c.ItemID, 1, "2_objective_preflight", "run-"+c.ItemID+"-a1-n2", "preflight_result", "json", oldArt.SHA256, "old/preflight.json"); err != nil {
			return err
		}
		return nil
	})

	// Resumed run (-r1-) supersedes the prior run's artifact.
	resumedRunID := "run-" + c.ItemID + "-a1-r1-n1"
	d.RunRequest = &run.Request{RunID: resumedRunID, ItemID: c.ItemID}
	if err := l.acceptNodeSettlementWithExtras(ctx, &d, []nodeArtifact{newArt}, nil, nil); err != nil {
		t.Fatalf("resumed run settlement refused superseded artifact: %v", err)
	}

	fixtureRead(t, f, func(r *store.Reader) error {
		var runID, sha, loc string
		if err := r.QueryRow(`SELECT run_id, sha256, location FROM node_artifacts WHERE item_id=? AND attempt=1 AND node_id='1_implement_and_render' AND name='render_manifest'`, c.ItemID).Scan(&runID, &sha, &loc); err != nil {
			return err
		}
		if runID != resumedRunID || sha != newArt.SHA256 || loc != newArt.Location {
			t.Fatalf("got (%q, %q, %q), want (%q, %q, %q)", runID, sha, loc, resumedRunID, newArt.SHA256, newArt.Location)
		}
		var evCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND object_id=? AND json_extract(payload,'$.run_id')=?`, nodeOutputAcceptedKind, c.ItemID, resumedRunID).Scan(&evCount); err != nil {
			return err
		}
		if evCount != 1 {
			t.Fatalf("nodeOutputAccepted event count for %s = %d, want 1", resumedRunID, evCount)
		}
		return nil
	})

	// Same-run content mismatch must still fail.
	mismatch := newArt
	mismatch.SHA256 = "3333333333333333333333333333333333333333333333333333333333333333"
	if err := l.acceptNodeSettlementWithExtras(ctx, &d, []nodeArtifact{mismatch}, nil, nil); err == nil || !strings.Contains(err.Error(), "already recorded with different contents") {
		t.Fatalf("expected same-run mismatch error, got %v", err)
	}

	// Non-resumed different-run collision must still fail.
	d.RunRequest = &run.Request{RunID: "run-" + c.ItemID + "-a1-n2", ItemID: c.ItemID}
	if err := l.acceptNodeSettlementWithExtras(ctx, &d, []nodeArtifact{mismatch}, nil, nil); err == nil || !strings.Contains(err.Error(), "already recorded with different contents") {
		t.Fatalf("expected non-resumed collision error, got %v", err)
	}

	// startNode on resumed run clears downstream node_artifacts.
	d.RunRequest = &run.Request{RunID: resumedRunID, ItemID: c.ItemID}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return startNode(tx, d)
	})
	fixtureRead(t, f, func(r *store.Reader) error {
		var downstreamCount int
		if err := r.QueryRow(`SELECT COUNT(*) FROM node_artifacts WHERE item_id=? AND attempt=1 AND node_id='2_objective_preflight'`, c.ItemID).Scan(&downstreamCount); err != nil {
			return err
		}
		if downstreamCount != 0 {
			t.Fatalf("downstream node_artifacts count = %d, want 0 after resumed startNode", downstreamCount)
		}
		return nil
	})
}
