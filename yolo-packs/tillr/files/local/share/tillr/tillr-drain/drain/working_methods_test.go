package drain

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/workingmethods"
	"github.com/mschulkind-oss/tillr-drain/obstacles"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

type wmTestSteps struct {
	outsideWorkTestSteps
	gateFail bool
	onGate   func()
}

func (s *wmTestSteps) Gate(ctx context.Context, c Candidate) (GateOutcome, error) {
	if s.gateFail {
		if s.onGate != nil {
			s.onGate()
		}
		return GateOutcome{Outcome: GateFailed}, nil
	}
	return s.outsideWorkTestSteps.Gate(ctx, c)
}

func setupWorkingMethodsLoopFixture(t *testing.T, lanes []string, capability string, steps *wmTestSteps, itemIDs ...string) (refusalLoopFixture, *Loop, *LaneStager) {
	t.Helper()
	f := newRefusalLoopFixture(t, itemIDs...)
	steps.t = t
	steps.storePath = f.storePath
	steps.laneRoot = f.laneRoot

	writeForkFile(t, filepath.Join(f.root, ".tillr.toml"), "[working_methods]\nworker_activation = \"active\"\nbrief_scope = \"all\"\n")
	runGit(t, f.root, "add", ".tillr.toml")
	runGit(t, f.root, "commit", "-m", "configure working_methods")

	backends := filepath.Join("..", "..", "tillr-run", "backends")
	stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join(backends, "brief-template.md")}
	l := f.loop(t, steps, stager)
	l.cfg.Lanes = lanes
	l.cfg.ItemWorktrees = true
	l.cfg.Report = os.Stderr
	declareWorkerResumeFixture(t, l)
	l.cfg.PostLanding.WorkingMethods = settings.WorkingMethods{
		File:             settings.DefaultWorkingMethodsFile,
		BriefScope:       settings.BriefScopeAll,
		WorkerActivation: settings.WorkingMethodActive,
		FailureDemotion:  settings.WorkingMethodSuspect,
	}
	l.endingCapabilities = map[string]string{"fixture": capability}
	return f, l, stager
}

func wmWriteOffer(durableDir string, offer landingOffer) error {
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(offer)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(durableDir, "landing-offer.json"), raw, 0o644)
}

func wmRevParse(t *testing.T, dir, ref string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", ref).Output()
	if err != nil {
		t.Fatalf("git rev-parse %s: %v", ref, err)
	}
	return strings.TrimSpace(string(out))
}

func wmSeedItem(t *testing.T, ctx context.Context, dbPath, itemID, title, bodyRef string) {
	t.Helper()
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items (item_id, title, body_ref, state, allowed_paths, updated_at) VALUES (?, ?, ?, 'in-queue', '[]', ?)`,
			itemID, title, bodyRef, time.Now().UTC().UnixMilli()); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO item_criteria (item_id, criterion_id, text, state) VALUES (?, 'c1', 'build passes', 'not-done')`, itemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func runPreflightCheckOnBrief(t *testing.T, briefPath string) {
	t.Helper()
	absPreflight, err := filepath.Abs(filepath.Join("..", "..", "tillr-run", "backends", "preflight.sh"))
	if err != nil {
		t.Fatal(err)
	}
	absBrief, err := filepath.Abs(briefPath)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", `. "$1" && PROG=test && preflight_brief "$2"`, "sh", absPreflight, absBrief)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("preflight_brief failed on %s: %v\n%s", briefPath, err, out)
	}
}

// TestWorkingMethodRecordedByRunAppearsInLaterRunBrief settles a method reported by a landed
// run, then stages a different item and checks the brief, preflight, delivery row and cap.
func TestWorkingMethodRecordedByRunAppearsInLaterRunBrief(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-alpha")
	writeForkFile(t, filepath.Join(f.root, ".tillr.toml"), "[working_methods]\nworker_activation = \"active\"\nbrief_scope = \"all\"\n")
	runGit(t, f.root, "add", ".tillr.toml")
	runGit(t, f.root, "commit", "-m", "configure working_methods")
	stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}

	sample := item.WorkingMethodEntry{
		MethodKey: "pip/offline-wheelhouse", Summary: "Install from /opt/wheelhouse offline",
		Commands: []string{"pip install"}, Symptom: "Temporary failure in name resolution",
		Recipe:     "# comment line\npip install --no-index --find-links /opt/wheelhouse -r requirements.txt # {{literal}}\n## not a heading",
		RetireWhen: "wheelhouse flag wired into .justfile",
	}
	cfg := settings.WorkingMethods{WorkerActivation: settings.WorkingMethodActive, BriefScope: settings.BriefScopeAll}
	if err := workingmethods.SettleLandedReports(ctx, f.storePath, "item-alpha", "run-alpha", "sha1", []item.WorkingMethodEntry{sample}, "", "", cfg, time.Now()); err != nil {
		t.Fatal(err)
	}

	stage := func(id, runID string) string {
		t.Helper()
		wmSeedItem(t, ctx, f.storePath, id, "Build "+id, "docs/"+id+".md")
		if err := stager.Stage(ctx, StageSpec{ItemID: id, LaneID: id, RunID: runID, WorkingDir: WorktreeDir,
			BaseSHA: wmRevParse(t, f.root, "HEAD"), Backend: "fixture"}); err != nil {
			t.Fatalf("Stage %s: %v", id, err)
		}
		p := filepath.Join(f.laneRoot, id, BriefFile)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		runPreflightCheckOnBrief(t, p)
		return string(raw)
	}

	brief := stage("item-bravo", "run-item-bravo-a1-n1")
	for _, want := range []string{"### Recorded working methods", "pip/offline-wheelhouse", "> pip install --no-index --find-links /opt/wheelhouse -r requirements.txt", "> ## not a heading"} {
		if !strings.Contains(brief, want) {
			t.Fatalf("bravo brief missing %q:\n%s", want, brief)
		}
	}
	if strings.Contains(brief, "item-alpha") || strings.Contains(brief, "run-alpha") {
		t.Fatalf("bravo brief leaked source item/run id:\n%s", brief)
	}
	count := func(q string, args ...any) int {
		s, err := store.Open(ctx, f.storePath, false)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		var n int
		if err := s.ReadTx(ctx, func(r *store.Reader) error { return r.QueryRow(q, args...).Scan(&n) }); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT count(*) FROM working_method_deliveries WHERE run_id = 'run-item-bravo-a1-n1' AND item_id = 'item-bravo' AND method_key = 'pip/offline-wheelhouse' AND delivery_kind = 'staged-brief'`); n != 1 {
		t.Fatalf("deliveries = %d, want 1", n)
	}

	// Many large methods overflow the 2048-byte section: summarized, event emitted.
	// One ending call carries at most three entries and 600 recipe bytes each, so two calls.
	for call, keys := range [][]string{{"m/one", "m/two", "m/three"}, {"m/four", "m/five"}} {
		var many []item.WorkingMethodEntry
		for _, k := range keys {
			many = append(many, item.WorkingMethodEntry{MethodKey: k, Summary: "big " + k, Commands: []string{"tool " + k},
				Recipe: strings.Repeat("step with text; ", 30) + k, RetireWhen: "never"})
		}
		runID := "run-alpha-more-" + string(rune('a'+call))
		if err := workingmethods.SettleLandedReports(ctx, f.storePath, "item-alpha", runID, "sha2", many, "", "", cfg, time.Now()); err != nil {
			t.Fatal(err)
		}
		if n := count(`SELECT count(*) FROM working_methods WHERE method_key LIKE 'm/%'`); n != 3 && n != 5 {
			t.Fatalf("settled %d overflow methods after call %d (malformed entry?)", n, call)
		}
	}
	brief = stage("item-charlie", "run-item-charlie-a1-n1")
	section := brief[strings.Index(brief, "### Recorded working methods"):]
	// The section is the header plus every following paragraph the renderer produced; the
	// template text after {{METHOD}} starts a paragraph that is none of those.
	var kept []string
	for _, para := range strings.Split(section, "\n\n") {
		if len(kept) > 0 && !strings.HasPrefix(para, "- ") && !strings.HasPrefix(para, "Additional matching") {
			break
		}
		kept = append(kept, para)
	}
	section = strings.Join(kept, "\n\n")
	if len(section) > workingmethods.MaxBriefMethodsBytes {
		t.Fatalf("section is %d bytes, cap %d:\n%s", len(section), workingmethods.MaxBriefMethodsBytes, section)
	}
	if !strings.Contains(brief, "Additional matching methods (summarized)") {
		t.Fatalf("overflow not summarized:\n%s", section)
	}
	if n := count(`SELECT count(*) FROM events WHERE kind = ?`, workingmethods.WorkingMethodsOverBudgetKind); n != 1 {
		t.Fatalf("over-budget events = %d, want 1", n)
	}
}

func TestToolingObstacleAnsweredByRecordedMethodReturnsToWorkerWithoutDefectHold(t *testing.T) {
	ctx := context.Background()
	sampleMethod := item.WorkingMethodEntry{
		MethodKey:  "pip/offline-wheelhouse",
		Summary:    "Install from /opt/wheelhouse offline",
		Commands:   []string{"pip install"},
		Paths:      []string{"pyproject.toml"},
		Symptom:    "Temporary failure in name resolution",
		Recipe:     "pip install --no-index --find-links /opt/wheelhouse -r requirements.txt",
		RetireWhen: "wheelhouse flag wired into .justfile",
	}

	for _, tc := range []struct {
		name         string
		filedRequest bool
		suspending   bool
	}{
		{name: "doc_item_suspending_obstacle", filedRequest: false, suspending: true},
		{name: "doc_item_footer_obstacle", filedRequest: false, suspending: false},
		{name: "filed_request_suspending_obstacle", filedRequest: true, suspending: true},
		{name: "filed_request_footer_obstacle", filedRequest: true, suspending: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("unseen_method_answers_in_place", func(t *testing.T) {
				steps := &wmTestSteps{}
				capMode := run.EndingFooter
				if tc.suspending {
					capMode = run.EndingCallSuspends
				}
				f, l, stager := setupWorkingMethodsLoopFixture(t, []string{"lane-1"}, capMode, steps, "item-bravo")
				if tc.filedRequest {
					s, _ := store.Open(ctx, f.storePath, true)
					_ = s.WriteTx(ctx, func(tx *store.Tx) error {
						_, err := tx.Exec(`UPDATE items SET body_ref = '', intake_source = 'request' WHERE item_id = 'item-bravo'`)
						return err
					})
					s.Close()
				}

				base := wmRevParse(t, f.root, "HEAD")
				bravoRun := "run-item-bravo-a1-n1"
				if err := stager.Stage(ctx, StageSpec{
					ItemID: "item-bravo", LaneID: "lane-1", RunID: bravoRun, WorkingDir: WorktreeDir,
					BaseSHA: base, Backend: "fixture",
				}); err != nil {
					t.Fatalf("Stage bravo before method: %v", err)
				}

				// Now item-alpha lands and activates pip/offline-wheelhouse.
				if err := l.settleLandedWorkingMethodsInTxOrDirect(ctx, "item-alpha", "run-alpha-1", base, []item.WorkingMethodEntry{sampleMethod}); err != nil {
					t.Fatal(err)
				}

				req := run.Request{ItemID: "item-bravo", LaneID: "lane-1", RunID: bravoRun, Backend: "fixture"}
				dec := Decision{ItemID: "item-bravo", LaneID: "lane-1", Action: ActionDispatch, RunRequest: &req}
				obs := Obstacle{
					Kind: ObstacleTooling,
					Fields: map[string]string{
						"COMMAND":  "pip install -r requirements.txt",
						"EVIDENCE": "Temporary failure in name resolution",
						"PATHS":    "pyproject.toml",
					},
				}

				if tc.suspending {
					durableDir := run.DurableDir(filepath.Join(f.laneRoot, "lane-1"), bravoRun)
					_ = wmWriteOffer(durableDir, landingOffer{
						CallID: "call-obs-1", Tool: "obstacle", Base: base,
						Obstacle: &landingOfferObstacle{
							Kind: ObstacleTooling,
							Fields: map[string]string{
								"COMMAND":  "pip install -r requirements.txt",
								"EVIDENCE": "Temporary failure in name resolution",
								"PATHS":    "pyproject.toml",
							},
						},
					})
					s, _ := store.Open(ctx, f.storePath, true)
					if err := s.WriteTx(ctx, func(tx *store.Tx) error {
						payload, _ := json.Marshal(map[string]any{
							"call_id": "call-obs-1", "tool": "obstacle", "run_id": bravoRun, "base": base, "scratch": durableDir,
						})
						callID := "call-obs-1"
						_, err := tx.Append(event.Event{
							Kind: callOffered, ObjectType: "call", ObjectID: &callID, Payload: payload, At: time.Now().UTC(),
						})
						return err
					}); err != nil {
						t.Fatal(err)
					}
					s.Close()
				}
				var result LoopResult
				outcome, handled := l.routeObstacle(ctx, dec, req, "lane-1", "tick-1", base, obs, &result)
				if !handled || outcome.err != nil {
					t.Fatalf("routeObstacle = (%+v, handled=%v), want handled with nil err", outcome, handled)
				}

				// Assert zero defect-* items and item-bravo is not blocked.
				s, _ := store.Open(ctx, f.storePath, false)
				defer s.Close()
				var defects int
				var itemState string
				var answeredEvents int
				_ = s.ReadTx(ctx, func(r *store.Reader) error {
					_ = r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defects)
					_ = r.QueryRow(`SELECT state FROM items WHERE item_id = 'item-bravo'`).Scan(&itemState)
					return r.QueryRow(`SELECT count(*) FROM events WHERE kind = 'drain.tooling-obstacle-answered-by-method'`).Scan(&answeredEvents)
				})
				if defects != 0 {
					t.Fatalf("defect-* count = %d, want 0", defects)
				}
				if itemState == StateBlocked {
					t.Fatalf("item-bravo state = %q, must not be blocked", itemState)
				}
				if answeredEvents != 1 {
					t.Fatalf("answered events = %d, want 1", answeredEvents)
				}

				if tc.suspending {
					var ansPayload string
					_ = s.ReadTx(ctx, func(r *store.Reader) error {
						return r.QueryRow(`SELECT payload FROM events WHERE kind = ? AND object_type = 'call' AND object_id = 'call-obs-1'`, callAnswered).Scan(&ansPayload)
					})
					if !strings.Contains(ansPayload, "obstacle-answer") || !strings.Contains(ansPayload, "pip install --no-index --find-links /opt/wheelhouse") {
						t.Fatalf("call.answered payload missing obstacle-answer/recipe:\n%s", ansPayload)
					}
				} else {
					if err := stager.Stage(ctx, StageSpec{
						ItemID: "item-bravo", LaneID: "lane-1", RunID: "run-item-bravo-a1-n2", WorkingDir: WorktreeDir,
						BaseSHA: base, Backend: "fixture",
					}); err != nil {
						t.Fatalf("Stage continuation: %v", err)
					}
					briefBytes, _ := os.ReadFile(filepath.Join(f.laneRoot, "lane-1", BriefFile))
					if !strings.Contains(string(briefBytes), "pip install --no-index --find-links /opt/wheelhouse") {
						t.Fatalf("continuation brief missing pinned recipe:\n%s", string(briefBytes))
					}
				}
			})

			t.Run("already_seen_method_escalates_once", func(t *testing.T) {
				steps := &wmTestSteps{}
				f, l, stager := setupWorkingMethodsLoopFixture(t, []string{"lane-1"}, run.EndingFooter, steps, "item-bravo")
				if err := os.WriteFile(filepath.Join(f.root, "pyproject.toml"), []byte("[project]\nname = \"demo\"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				s0, _ := store.Open(ctx, f.storePath, true)
				_ = s0.WriteTx(ctx, func(tx *store.Tx) error {
					_, err := tx.Exec(`UPDATE items SET allowed_paths = '["pyproject.toml"]' WHERE item_id = 'item-bravo'`)
					return err
				})
				s0.Close()
				base := wmRevParse(t, f.root, "HEAD")
				if err := l.settleLandedWorkingMethodsInTxOrDirect(ctx, "item-alpha", "run-alpha-1", base, []item.WorkingMethodEntry{sampleMethod}); err != nil {
					t.Fatal(err)
				}
				// Stage item-bravo WITH the method already in its brief.
				bravoRun := "run-item-bravo-a1-n1"
				if err := stager.Stage(ctx, StageSpec{
					ItemID: "item-bravo", LaneID: "lane-1", RunID: bravoRun, WorkingDir: WorktreeDir,
					BaseSHA: base, Backend: "fixture",
				}); err != nil {
					t.Fatalf("Stage bravo: %v", err)
				}

				// Now item-bravo still hits OBSTACLE: tooling on pip install -> must escalate, never loop.
				req := run.Request{ItemID: "item-bravo", LaneID: "lane-1", RunID: bravoRun, Backend: "fixture"}
				dec := Decision{ItemID: "item-bravo", LaneID: "lane-1", Action: ActionDispatch, RunRequest: &req}
				obs := Obstacle{
					Kind: ObstacleTooling,
					Fields: map[string]string{
						"COMMAND":  "pip install -r requirements.txt",
						"EVIDENCE": "Temporary failure in name resolution",
						"PATHS":    "pyproject.toml",
					},
				}
				if tc.filedRequest {
					if err := l.holdToolingDefect(ctx, dec, obs); err != nil {
						t.Fatalf("holdToolingDefect: %v", err)
					}
				} else {
					var result LoopResult
					outcome, handled := l.routeObstacle(ctx, dec, req, "lane-1", "tick-1", base, obs, &result)
					if !handled || outcome.err != nil {
						t.Fatalf("routeObstacle = (%+v, handled=%v), want handled nil err", outcome, handled)
					}
				}

				s, _ := store.Open(ctx, f.storePath, false)
				defer s.Close()
				// pip has no shim-compatible reproduction, so the failed method escalates once to
				// the operator as a hold on item-bravo and files no defect item.
				var failures, defects, failedEvents int
				var itemState string
				var hold obstacles.Hold
				var holds int
				_ = s.ReadTx(ctx, func(r *store.Reader) error {
					_ = r.QueryRow(`SELECT count(*) FROM working_method_failures WHERE item_id = 'item-bravo' AND method_key = 'pip/offline-wheelhouse'`).Scan(&failures)
					_ = r.QueryRow(`SELECT count(*) FROM items WHERE item_id LIKE 'defect-%'`).Scan(&defects)
					_ = r.QueryRow(`SELECT state FROM items WHERE item_id = 'item-bravo'`).Scan(&itemState)
					_ = r.QueryRow(`SELECT count(*) FROM events WHERE kind = 'drain.working-method-failed'`).Scan(&failedEvents)
					active, _, err := obstacles.Read(r)
					if err != nil {
						return err
					}
					hold, holds = active["item-bravo"], len(active)
					return nil
				})
				if failures != 1 || failedEvents != 1 || defects != 0 || itemState == StateBlocked {
					t.Fatalf("failures=%d failedEvents=%d defects=%d state=%q, want 1/1/0/not blocked", failures, failedEvents, defects, itemState)
				}
				if holds != 1 || hold.Kind != ObstacleTooling || hold.Mover != "operator" {
					t.Fatalf("obstacle holds=%d item-bravo=%+v, want one tooling hold for the operator", holds, hold)
				}
			})
		})
	}
}

func (l *Loop) settleLandedWorkingMethodsInTxOrDirect(ctx context.Context, itemID, runID, landedSHA string, entries []item.WorkingMethodEntry) error {
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		return workingmethods.SettleLandedReportsInTx(ctx, tx, itemID, runID, landedSHA, entries, "", "", l.postLandingSettings().WorkingMethods, l.cfg.Now())
	})
}

func TestWorkingMethodsSettledDefaultsEndToEnd(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t, "item-alpha")
	// No [working_methods] table in .tillr.toml: flagless settled defaults apply.
	steps := &wmTestSteps{}
	steps.t = t
	steps.storePath = f.storePath
	steps.laneRoot = f.laneRoot
	stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath,
		Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	l := f.loop(t, steps, stager)
	l.cfg.Lanes = []string{"lane-1"}
	l.cfg.ItemWorktrees = true
	l.cfg.Report = os.Stderr
	declareWorkerResumeFixture(t, l)

	entry := item.WorkingMethodEntry{
		MethodKey: "pip/offline-flagless", Summary: "Offline pip install",
		Commands: []string{"pip install"}, Symptom: "Temporary failure",
		Recipe: "pip install --no-index -r requirements.txt", RetireWhen: "fixed",
	}
	// OQ-WM1 Option B: landed worker report activates immediately in store without [working_methods] config.
	if err := l.settleLandedWorkingMethodsInTxOrDirect(ctx, "item-alpha", "run-alpha", "sha1", []item.WorkingMethodEntry{entry}); err != nil {
		t.Fatalf("settle: %v", err)
	}

	// OQ-WM2 Option A: cold brief includes active method with default brief_scope = "all".
	wmSeedItem(t, ctx, f.storePath, "item-bravo", "Build bravo", "docs/bravo.md")
	base := wmRevParse(t, f.root, "HEAD")
	if err := stager.Stage(ctx, StageSpec{ItemID: "item-bravo", LaneID: "lane-1", RunID: "run-bravo-1", WorkingDir: WorktreeDir, BaseSHA: base, Backend: "fixture"}); err != nil {
		t.Fatalf("Stage bravo: %v", err)
	}
	briefRaw, err := os.ReadFile(filepath.Join(f.laneRoot, "lane-1", BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(briefRaw), "pip/offline-flagless") {
		t.Fatalf("expected active method in flagless cold brief:\n%s", briefRaw)
	}

	// OQ-WM3 Option A: repeat OBSTACLE: tooling from informed worker demotes unpromoted run-staged note to suspect.
	req := run.Request{ItemID: "item-bravo", LaneID: "lane-1", RunID: "run-bravo-1", Backend: "fixture"}
	dec := Decision{ItemID: "item-bravo", LaneID: "lane-1", Action: ActionDispatch, RunRequest: &req}
	obs := Obstacle{Kind: ObstacleTooling, Fields: map[string]string{"COMMAND": "pip install -r requirements.txt", "EVIDENCE": "Temporary failure"}}
	if err := l.holdToolingDefect(ctx, dec, obs); err != nil {
		t.Fatalf("holdToolingDefect: %v", err)
	}
	s, _ := store.Open(ctx, f.storePath, false)
	var rsState string
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM working_methods WHERE method_key = ?`, entry.MethodKey).Scan(&rsState)
	})
	s.Close()
	if rsState != item.WorkingMethodStateSuspect {
		t.Fatalf("run-staged state = %q, want suspect", rsState)
	}
}
