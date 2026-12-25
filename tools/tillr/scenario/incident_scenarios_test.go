package scenario_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/scenario"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

var fixedScenarioNow = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func init() {
	// Register drain-owned event kinds when scenario_test appends them directly
	// to a throwaway world's store before running tillr-drain or tillr-watch.
	_ = event.Register("drain.roll-pending", "tillr-drain")
	_ = event.Register("drain.backend-outcome", "tillr-drain")
	_ = event.Register("drain.backend-probe", "tillr-drain")
}

func defaultClassifyScript() map[string]any {
	return map[string]any{
		"record_version": 1,
		"seat":           "classify",
		"rules": []map[string]any{
			{
				"id":   "classify-repo",
				"when": map[string]any{"turn": 1},
				"tool_calls": []map[string]any{
					{
						"tool":    "write_output",
						"name":    "delivery",
						"content": "{\"kind\": \"repo\", \"write_paths\": [\"a.txt\"]}\n",
					},
				},
				"end":   map[string]any{"kind": "done", "summary": "Delivery is to the repository."},
				"usage": defaultUsage(),
			},
			{
				"id":         "classify-done",
				"when":       map[string]any{},
				"tool_calls": []map[string]any{},
				"end":        map[string]any{"kind": "done", "summary": "Delivery is to the repository."},
				"usage":      defaultUsage(),
			},
		},
	}
}

func defaultCriteria(text string) []map[string]any {
	return []map[string]any{
		{"id": "c1", "text": text, "claim_class": "verification-only"},
	}
}

func defaultUsage() map[string]any {
	return map[string]any{
		"input":      100,
		"output":     50,
		"cache_read": 0,
		"cost_usd":   0.001,
	}
}

func writeBundleFile(t *testing.T, dir string, bundle map[string]any, scripts map[string]any) string {
	t.Helper()
	if len(scripts) > 0 {
		if _, ok := scripts["classify"]; !ok {
			scripts["classify"] = defaultClassifyScript()
		}
	}
	scriptsMap := make(map[string]string, len(scripts))
	if len(scripts) > 0 {
		sdir := filepath.Join(dir, "scripts")
		if err := os.MkdirAll(sdir, 0o755); err != nil {
			t.Fatal(err)
		}
		for seat, doc := range scripts {
			raw, err := json.MarshalIndent(doc, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			p := filepath.Join(sdir, seat+".json")
			if err := os.WriteFile(p, append(raw, '\n'), 0o644); err != nil {
				t.Fatal(err)
			}
			scriptsMap[seat] = "scripts/" + seat + ".json"
		}
	}
	if seed, ok := bundle["seed"].(map[string]any); ok {
		if _, hasHeavy := seed["heavy_checks"]; !hasHeavy {
			seed["heavy_checks"] = []map[string]any{
				{"id": "suite-heavy", "scope": "tree", "reads": []string{"."}, "command": []string{"sh", "-c", "true"}},
			}
		}
	}
	bundle["scripts"] = scriptsMap
	raw, err := json.MarshalIndent(bundle, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	bp := filepath.Join(dir, "scenario.json")
	if err := os.WriteFile(bp, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	return bp
}

func runInWorld(t *testing.T, w *scenario.World, dir string, bin string, args ...string) (string, error) {
	t.Helper()
	env, err := w.SandboxEnv("", "")
	if err != nil {
		return "", err
	}
	cmd := exec.Command(filepath.Join(w.BinDir, bin), args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func gitInWorld(t *testing.T, w *scenario.World, dir string, args ...string) string {
	t.Helper()
	env, err := w.SandboxEnv("", "")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func queryItemState(t *testing.T, ctx context.Context, storePath, itemID string) string {
	t.Helper()
	s, err := store.Open(ctx, storePath, false)
	if err != nil {
		t.Fatalf("open store %s: %v", storePath, err)
	}
	defer s.Close()
	var state string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM items WHERE item_id = ?`, itemID).Scan(&state)
	}); err != nil {
		t.Fatalf("query item %s state: %v", itemID, err)
	}
	return state
}

func gatePlanForChange(t *testing.T, w *scenario.World, runID, baseSHA, headSHA, upstreamBase string) string {
	t.Helper()
	changePath := filepath.Join(w.FakeStateDir, runID+"-change.json")
	args := []string{
		"gate", "change",
		"--worktree", w.RepoDir,
		"--base", baseSHA,
		"--head", headSHA,
		"--run", runID,
		"--item", "item-gate-plan",
		"--lane", "lane-1",
		"--now", fixedScenarioNow.Format(time.RFC3339),
		"--output", changePath,
	}
	if upstreamBase != "" {
		args = append(args, "--upstream-base", upstreamBase)
	}
	if out, err := runInWorld(t, w, w.RepoDir, "tillr", args...); err != nil {
		t.Fatalf("tillr gate change (%s): %v\n%s", runID, err, out)
	}
	planOut, err := runInWorld(t, w, w.RepoDir, "tillr", "gate", "plan",
		"--root", w.RepoDir,
		"--input", changePath,
		"--registry", filepath.Join(w.RepoDir, "tools", "gate", "checks"),
	)
	if err != nil {
		t.Fatalf("tillr gate plan (%s): %v\n%s", runID, err, planOut)
	}
	return planOut
}

// Row 1 (Rule 1): A drain change lands red -> gate plan for a drain change
// holds the drain suite in the landing tier, while docs changes keep the short gate.
func TestScenarioIncidentDrainChangeLandsRed(t *testing.T) {
	t.Parallel()
	acquireWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	tmp := t.TempDir()
	bundleDir := filepath.Join(tmp, "bundle")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bp := writeBundleFile(t, bundleDir, map[string]any{
		"record_version": 1,
		"name":           "incident-drain-change-lands-red",
		"seed": map[string]any{
			"files": map[string]string{
				"tools/tillr-drain/go.mod":              "module example.com/tillr-drain\n\ngo 1.22\n",
				"tools/tillr-drain/drain/drain.go":      "package drain\n\nfunc Ok() bool { return true }\n",
				"tools/tillr-drain/drain/drain_test.go": "package drain\n\nimport \"testing\"\n\nfunc TestOk(t *testing.T) { if !Ok() { t.Fatal(\"bad\") } }\n",
				"docs/note.md":                          "# Note\n",
			},
			"fast_checks": []map[string]any{
				{
					"id":      "unit-fast",
					"scope":   "change",
					"reads":   []string{"docs/"},
					"command": []string{"sh", "-c", "true"},
				},
			},
			"heavy_checks": []map[string]any{
				{
					"id":      "go-test-tillr-drain",
					"scope":   "tree",
					"reads":   []string{"tools/tillr-drain/"},
					"command": []string{"sh", "-c", "cd tools/tillr-drain && go test ./..."},
				},
			},
		},
		"seat_profile": map[string]any{"tiers": map[string]string{"build": "worker"}},
		"items": []map[string]any{
			{
				"id_alias": "dummy",
				"intake":   "apply",
				"seat":     "build",
				"title":    "Dummy item",
				"criteria": defaultCriteria("Dummy criterion."),
				"words":    "noop",
			},
		},
		"expect": map[string]any{},
	}, nil)

	w, err := scenario.CreateWorld(ctx, scenario.WorldOptions{
		Dir:           filepath.Join(tmp, "world"),
		BundlePath:    bp,
		TargetBackend: "native",
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
		Now:           fixedScenarioNow,
	})
	if err != nil {
		t.Fatalf("CreateWorld: %v", err)
	}

	baseSHA := gitInWorld(t, w, w.RepoDir, "rev-parse", "main")

	// Branch 1: modifies tools/tillr-drain/drain/drain.go -> must include drain module suite in landing tier.
	gitInWorld(t, w, w.RepoDir, "checkout", "-qb", "cand-drain", baseSHA)
	if err := os.WriteFile(filepath.Join(w.RepoDir, "tools", "tillr-drain", "drain", "drain.go"), []byte("package drain\n\nfunc Ok() bool { return false }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitInWorld(t, w, w.RepoDir, "add", ".")
	gitInWorld(t, w, w.RepoDir, "commit", "-qm", "fix(tillr-drain): change drain")
	drainHead := gitInWorld(t, w, w.RepoDir, "rev-parse", "HEAD")

	planOut := gatePlanForChange(t, w, "run-drain", baseSHA, drainHead, "")
	if !strings.Contains(planOut, "go-test-tillr-drain") {
		t.Fatalf("expected drain change gate plan to include go-test-tillr-drain in landing tier, got:\n%s", planOut)
	}

	// Branch 2: modifies docs/note.md only -> must NOT include go-test-tillr-drain (short gate preserved).
	gitInWorld(t, w, w.RepoDir, "checkout", "-qb", "cand-docs", baseSHA)
	if err := os.WriteFile(filepath.Join(w.RepoDir, "docs", "note.md"), []byte("# Updated Note\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitInWorld(t, w, w.RepoDir, "add", ".")
	gitInWorld(t, w, w.RepoDir, "commit", "-qm", "docs: update note")
	docsHead := gitInWorld(t, w, w.RepoDir, "rev-parse", "HEAD")

	docsPlanOut := gatePlanForChange(t, w, "run-docs", baseSHA, docsHead, "")
	if strings.Contains(docsPlanOut, "go-test-tillr-drain") {
		t.Fatalf("expected docs change gate plan to keep short gate without go-test-tillr-drain, got:\n%s", docsPlanOut)
	}
}

// Row 2 (Rules 2, 3): A repair refused for checks it cannot affect ->
// a fixer lands its repair while a fork check (with outside_inputs) is red.
func TestScenarioIncidentRepairWithRedForkCheck(t *testing.T) {
	t.Parallel()
	acquireWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	tmp := t.TempDir()
	bundleDir := filepath.Join(tmp, "bundle")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	buildScript := map[string]any{
		"record_version": 1,
		"seat":           "build",
		"rules": []map[string]any{
			{
				"id":   "fix-greet",
				"when": map[string]any{"prompt_contains": "fixer-main-suite-heavy"},
				"tool_calls": []map[string]any{
					{
						"tool":       "edit_file",
						"path":       "greet/greet.go",
						"old_string": "\"broken\"",
						"new_string": "\"salutations\"",
					},
					{"tool": "report_progress", "criterion": "trunk-green"},
					{"tool": "bash", "command": "git add greet/greet.go && git commit -m 'fix(greet): repair greeting'"},
				},
				"end":   map[string]any{"kind": "done", "summary": "Repaired greet.go."},
				"usage": defaultUsage(),
			},
		},
	}

	bp := writeBundleFile(t, bundleDir, map[string]any{
		"record_version": 1,
		"name":           "incident-repair-with-red-fork-check",
		"seed": map[string]any{
			"files": map[string]string{
				"greet/go.mod":        "module example.com/greet\n\ngo 1.22\n",
				"greet/greet.go":      "package greet\n\nfunc Hello() string { return \"broken\" }\n",
				"greet/greet_test.go": "package greet\n\nimport \"testing\"\n\nfunc TestGreet(t *testing.T) {\n\tif Hello() != \"salutations\" {\n\t\tt.Fatalf(\"got %q, want salutations\", Hello())\n\t}\n}\n",
			},
			"fast_checks": []map[string]any{
				{
					"id":      "unit-fast",
					"scope":   "change",
					"reads":   []string{"greet/"},
					"command": []string{"sh", "-c", "cd greet && go test ./..."},
				},
				{
					"id":             "fork-upstream",
					"scope":          "change",
					"reads":          []string{"greet/"},
					"outside_inputs": []string{"upstream-release"},
					"command":        []string{"sh", "-c", "echo 'upstream failed' >&2; exit 1"},
				},
			},
			"heavy_checks": []map[string]any{
				{
					"id":      "suite-heavy",
					"scope":   "tree",
					"reads":   []string{"."},
					"command": []string{"sh", "-c", "cd greet && go test -count=1 ./..."},
				},
			},
		},
		"seat_profile": map[string]any{"tiers": map[string]string{"build": "worker"}},
		"items": []map[string]any{
			{
				"id":       "fixer-main-suite-heavy",
				"id_alias": "fixer",
				"intake":   "apply",
				"seat":     "build",
				"workflow": "single-worker@v1",
				"title":    "Repair suite-heavy",
				"criteria": []map[string]any{
					{"id": "trunk-green", "text": "Hello() returns salutations (red: suite-heavy).", "claim_class": "verification-only"},
				},
				"words": "Fix greet/greet.go for fixer-main-suite-heavy.",
			},
		},
		"expect": map[string]any{
			"items": map[string]any{
				"fixer": map[string]any{"state": "landed", "all_criteria_done": true},
			},
			"trunk": map[string]any{
				"commits_added": 1,
				"file_contains": map[string]string{"greet/greet.go": "\"salutations\""},
			},
		},
	}, map[string]any{"build": buildScript})

	res, err := scenario.RunScenario(ctx, scenario.RunOptions{
		BundlePath:    bp,
		TargetBackend: "native",
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
	})
	if err != nil {
		t.Fatalf("RunScenario failed: %v", err)
	}
	if res.Check == nil || res.Check.CapturesChecked == 0 {
		t.Fatalf("expected DialectContract captures, got %+v", res.Check)
	}
}

// Row 3: An unrelated landing neither erases a red after-merge proof nor starts
// a new one. The failing check is still unproved, and main is never rewritten.
func TestScenarioIncidentRedVerdictWithLaterLanding(t *testing.T) {
	t.Parallel()
	acquireWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	tmp := t.TempDir()
	bundleDir := filepath.Join(tmp, "bundle")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	buildScript := map[string]any{
		"record_version": 1,
		"seat":           "build",
		"rules": []map[string]any{
			{
				"id":   "break-heavy",
				"when": map[string]any{"prompt_contains": "Break heavy"},
				"tool_calls": []map[string]any{
					{"tool": "report_progress", "criterion": "c1"},
					{"tool": "bash", "command": "mkdir -p heavy && echo 'broken' > heavy/status.txt && git add heavy/status.txt && git commit -m 'feat: break heavy'"},
				},
				"end":   map[string]any{"kind": "done", "summary": "Committed heavy/status.txt."},
				"usage": defaultUsage(),
			},
			{
				"id":   "later-doc",
				"when": map[string]any{"prompt_contains": "Later doc"},
				"tool_calls": []map[string]any{
					{"tool": "report_progress", "criterion": "c1"},
					{"tool": "bash", "command": "echo 'later' > later.txt && git add later.txt && git commit -m 'docs: add later'"},
				},
				"end":   map[string]any{"kind": "done", "summary": "Committed later.txt."},
				"usage": defaultUsage(),
			},
		},
	}

	bp := writeBundleFile(t, bundleDir, map[string]any{
		"record_version": 1,
		"name":           "incident-red-verdict-with-later-landing",
		"seed": map[string]any{
			"files": map[string]string{
				"heavy/status.txt": "ok\n",
				"later.txt":        "init\n",
			},
			"fast_checks": []map[string]any{
				{"id": "fast-ok", "scope": "change", "reads": []string{"."}, "command": []string{"sh", "-c", "true"}},
			},
			"heavy_checks": []map[string]any{
				{"id": "suite-heavy", "scope": "tree", "reads": []string{"heavy/"}, "command": []string{"sh", "-c", "grep -qx ok heavy/status.txt"}},
			},
		},
		"seat_profile": map[string]any{"tiers": map[string]string{"build": "worker"}},
		"items": []map[string]any{
			{
				"id":       "item-red",
				"id_alias": "item_red",
				"intake":   "apply",
				"seat":     "build",
				"workflow": "single-worker@v1",
				"title":    "Break heavy",
				"criteria": defaultCriteria("Update heavy.txt."),
				"words":    "Break heavy check.",
			},
			{
				"id":         "item-later",
				"id_alias":   "item_later",
				"intake":     "apply",
				"seat":       "build",
				"workflow":   "single-worker@v1",
				"blocked_by": []string{"item_red"},
				"title":      "Later doc",
				"criteria":   defaultCriteria("Update later.txt."),
				"words":      "Later doc change.",
			},
		},
		"expect": map[string]any{},
	}, map[string]any{"build": buildScript})

	w, err := scenario.CreateWorld(ctx, scenario.WorldOptions{
		Dir:           filepath.Join(tmp, "world"),
		BundlePath:    bp,
		TargetBackend: "native",
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
		Now:           fixedScenarioNow,
	})
	if err != nil {
		t.Fatalf("CreateWorld: %v", err)
	}
	sp, err := scenario.StartScenarioProvider(w)
	if err != nil {
		t.Fatalf("StartScenarioProvider: %v", err)
	}
	defer sp.Close()

	env, err := w.SandboxEnv(sp.URL(), sp.QuotaURL())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, filepath.Join(w.BinDir, "tillr"),
		"drain", "loop",
		"--root", w.RepoDir,
		"--store", w.StorePath,
		"--lane-root", w.LaneRoot,
		"--policy", w.PolicyPath,
		"--rolling", "",
		"--lanes", "1",
		"--exit-when-drained",
	)
	cmd.Dir = w.RepoDir
	cmd.Env = env
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		t.Fatalf("tillr drain loop failed: %v\n%s", runErr, out)
	}

	s, err := store.Open(ctx, w.StorePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var reverts, fixers, redProofs, startsAfterRed int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'drain.revert'`).Scan(&reverts); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'fixer-main-%'`).Scan(&fixers); err != nil {
			return err
		}
		return r.QueryRow(`WITH red_proofs AS (
			SELECT seq FROM events WHERE kind = 'drain.heavy-progress'
			AND json_extract(payload, '$.phase') = 'ended'
			AND json_extract(payload, '$.outcome') = 'red'
		)
		SELECT (SELECT COUNT(*) FROM red_proofs), COUNT(*)
		FROM events WHERE kind = 'drain.heavy-progress'
		AND json_extract(payload, '$.phase') = 'started'
		AND seq > (SELECT MIN(seq) FROM red_proofs)`).Scan(&redProofs, &startsAfterRed)
	}); err != nil {
		t.Fatal(err)
	}
	if reverts != 0 || fixers != 0 {
		t.Fatalf("after-merge red proof created reverts=%d fixers=%d, want neither\noutput:\n%s", reverts, fixers, out)
	}
	if redProofs != 1 || startsAfterRed != 0 {
		t.Fatalf("red heavy proofs = %d, proof starts after red = %d; want 1 red proof and no restart after the unrelated landing\noutput:\n%s", redProofs, startsAfterRed, out)
	}
	for _, id := range []string{"item-red", "item-later"} {
		if state := queryItemState(t, ctx, w.StorePath, id); state != "landed" {
			t.Fatalf("%s = %q, want landed", id, state)
		}
	}
	heavyBody, err := os.ReadFile(filepath.Join(w.RepoDir, "heavy", "status.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(heavyBody)) != "broken" {
		t.Fatalf("heavy/status.txt = %q, want broken (main was not reverted)", heavyBody)
	}
}

// Row 4: A concurrent landing must not cause a red proof to rewrite main.
func TestScenarioIncidentRevertOnMovedTrunk(t *testing.T) {
	t.Parallel()
	acquireWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	tmp := t.TempDir()
	bundleDir := filepath.Join(tmp, "bundle")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	buildScript := map[string]any{
		"record_version": 1,
		"seat":           "build",
		"rules": []map[string]any{
			{
				"id":   "break-heavy",
				"when": map[string]any{"prompt_contains": "Break heavy"},
				"tool_calls": []map[string]any{
					{"tool": "report_progress", "criterion": "c1"},
					{"tool": "bash", "command": "mkdir -p heavy && echo 'broken' > heavy/status.txt && git add heavy/status.txt && git commit -m 'feat: break heavy'"},
				},
				"end":   map[string]any{"kind": "done", "summary": "Committed heavy/status.txt."},
				"usage": defaultUsage(),
			},
			{
				"id":   "move-trunk",
				"when": map[string]any{"prompt_contains": "Move trunk"},
				"tool_calls": []map[string]any{
					{"tool": "report_progress", "criterion": "c1"},
					{"tool": "bash", "command": "echo 'moved' > moved.txt && git add moved.txt && git commit -m 'docs: move trunk'"},
				},
				"end":   map[string]any{"kind": "done", "summary": "Committed moved.txt."},
				"usage": defaultUsage(),
			},
		},
	}

	bp := writeBundleFile(t, bundleDir, map[string]any{
		"record_version": 1,
		"name":           "incident-revert-on-moved-trunk",
		"seed": map[string]any{
			"files": map[string]string{
				"heavy/status.txt": "ok\n",
				"moved.txt":        "init\n",
			},
			"fast_checks": []map[string]any{
				{"id": "fast-ok", "scope": "change", "reads": []string{"."}, "command": []string{"sh", "-c", "true"}},
			},
			"heavy_checks": []map[string]any{
				{"id": "suite-heavy", "scope": "tree", "reads": []string{"heavy/"}, "command": []string{"sh", "-c", "grep -qx ok heavy/status.txt"}},
			},
		},
		"seat_profile": map[string]any{"tiers": map[string]string{"build": "worker"}},
		"items": []map[string]any{
			{
				"id":       "item-red",
				"id_alias": "item_red",
				"intake":   "apply",
				"seat":     "build",
				"workflow": "single-worker@v1",
				"title":    "Break heavy",
				"criteria": defaultCriteria("Update heavy.txt."),
				"words":    "Break heavy check.",
			},
			{
				"id":       "item-move",
				"id_alias": "item_move",
				"intake":   "apply",
				"seat":     "build",
				"workflow": "single-worker@v1",
				"title":    "Move trunk",
				"criteria": defaultCriteria("Update moved.txt."),
				"words":    "Move trunk.",
			},
		},
		"expect": map[string]any{},
	}, map[string]any{"build": buildScript})

	w, err := scenario.CreateWorld(ctx, scenario.WorldOptions{
		Dir:           filepath.Join(tmp, "world"),
		BundlePath:    bp,
		TargetBackend: "native",
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
		Now:           fixedScenarioNow,
	})
	if err != nil {
		t.Fatalf("CreateWorld: %v", err)
	}
	sp, err := scenario.StartScenarioProvider(w)
	if err != nil {
		t.Fatalf("StartScenarioProvider: %v", err)
	}
	defer sp.Close()

	env, err := w.SandboxEnv(sp.URL(), sp.QuotaURL())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, filepath.Join(w.BinDir, "tillr"),
		"drain", "loop",
		"--root", w.RepoDir,
		"--store", w.StorePath,
		"--lane-root", w.LaneRoot,
		"--policy", w.PolicyPath,
		"--rolling", "",
		"--lanes", "2",
		"--exit-when-drained",
	)
	cmd.Dir = w.RepoDir
	cmd.Env = env
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		t.Fatalf("tillr drain loop failed: %v\n%s", runErr, out)
	}

	heavyBody, err := os.ReadFile(filepath.Join(w.RepoDir, "heavy", "status.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(heavyBody)) != "broken" {
		t.Fatalf("heavy/status.txt = %q, want broken (main was not reverted)\noutput:\n%s", string(heavyBody), out)
	}
	movedBody, err := os.ReadFile(filepath.Join(w.RepoDir, "moved.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(movedBody)) != "moved" {
		t.Fatalf("moved.txt = %q, want moved", movedBody)
	}
	s, err := store.OpenRead(ctx, w.StorePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var reverts, fixers int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'drain.revert'`).Scan(&reverts); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id LIKE 'fixer-main-%'`).Scan(&fixers)
	}); err != nil {
		t.Fatal(err)
	}
	if reverts != 0 || fixers != 0 {
		t.Fatalf("moved trunk produced reverts=%d fixers=%d, want neither\noutput:\n%s", reverts, fixers, out)
	}
}

// Row 5 (Rule 4): A held item keeps a lane ->
// four items wait on a closed backend; a fifth, needing another backend, starts.
func TestScenarioIncidentHeldItemKeepsLane(t *testing.T) {
	t.Parallel()
	acquireWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	tmp := t.TempDir()
	bundleDir := filepath.Join(tmp, "bundle")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	buildScript := map[string]any{
		"record_version": 1,
		"seat":           "build",
		"rules": []map[string]any{
			{
				"id":   "work",
				"when": map[string]any{"prompt_contains": "fifth"},
				"tool_calls": []map[string]any{
					{"tool": "report_progress", "criterion": "c1"},
					{"tool": "bash", "command": "echo 'fifth' > fifth.txt && git add fifth.txt && git commit -m 'feat: fifth'"},
				},
				"end":   map[string]any{"kind": "done", "summary": "Done fifth."},
				"usage": defaultUsage(),
			},
		},
	}
	designScript := map[string]any{
		"record_version": 1,
		"seat":           "design",
		"rules": []map[string]any{
			{
				"id":         "noop",
				"when":       map[string]any{"prompt_contains": "held"},
				"tool_calls": []map[string]any{},
				"end":        map[string]any{"kind": "done", "summary": "noop"},
				"usage":      defaultUsage(),
			},
		},
	}

	bp := writeBundleFile(t, bundleDir, map[string]any{
		"record_version": 1,
		"name":           "incident-held-item-keeps-lane",
		"seed": map[string]any{
			"files": map[string]string{"fifth.txt": "init\n"},
			"fast_checks": []map[string]any{
				{"id": "fast-ok", "scope": "change", "reads": []string{"."}, "command": []string{"sh", "-c", "true"}},
			},
		},
		"seat_profile": map[string]any{"tiers": map[string]string{"build": "worker", "design": "designer"}},
		"items": []map[string]any{
			{"id_alias": "held_1", "intake": "apply", "seat": "design", "workflow": "single-worker@v1", "title": "Held 1", "criteria": defaultCriteria("Held 1."), "words": "held 1"},
			{"id_alias": "held_2", "intake": "apply", "seat": "design", "workflow": "single-worker@v1", "title": "Held 2", "criteria": defaultCriteria("Held 2."), "words": "held 2"},
			{"id_alias": "held_3", "intake": "apply", "seat": "design", "workflow": "single-worker@v1", "title": "Held 3", "criteria": defaultCriteria("Held 3."), "words": "held 3"},
			{"id_alias": "held_4", "intake": "apply", "seat": "design", "workflow": "single-worker@v1", "title": "Held 4", "criteria": defaultCriteria("Held 4."), "words": "held 4"},
			{"id_alias": "fifth", "intake": "apply", "seat": "build", "workflow": "single-worker@v1", "title": "Fifth item", "criteria": defaultCriteria("Fifth item."), "words": "fifth item"},
		},
		"expect": map[string]any{},
	}, map[string]any{"build": buildScript, "design": designScript})

	w, err := scenario.CreateWorld(ctx, scenario.WorldOptions{
		Dir:           filepath.Join(tmp, "world"),
		BundlePath:    bp,
		TargetBackend: "mixed",
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
		Now:           fixedScenarioNow,
	})
	if err != nil {
		t.Fatalf("CreateWorld: %v", err)
	}
	quotaPath := filepath.Join(w.FakeStateDir, "quota.json")
	if err := os.WriteFile(quotaPath, []byte(`{"five_hour":{"utilization":1.0,"resets_at":"2026-12-31T00:00:00Z"},"seven_day":{"utilization":0.0,"resets_at":"2026-12-31T00:00:00Z"}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	sp, err := scenario.StartScenarioProvider(w)
	if err != nil {
		t.Fatal(err)
	}
	defer sp.Close()

	env, err := w.SandboxEnv(sp.URL(), sp.QuotaURL())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, filepath.Join(w.BinDir, "tillr"),
		"drain", "loop",
		"--root", w.RepoDir,
		"--store", w.StorePath,
		"--lane-root", w.LaneRoot,
		"--policy", w.PolicyPath,
		"--rolling", "",
		"--lanes", "4",
		"--exit-when-drained",
	)
	cmd.Dir = w.RepoDir
	cmd.Env = env
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		t.Fatalf("tillr drain loop failed: %v\n%s", runErr, out)
	}

	if got := queryItemState(t, ctx, w.StorePath, w.ItemAliases["fifth"]); got != "landed" {
		t.Fatalf("fifth item state = %q, want landed\noutput:\n%s", got, out)
	}
}

// Row 6 (Rule 5): One failure stops every start ->
// one staging failure; a second ready item starts in the same pass.
func TestScenarioIncidentStagingFailureIsolated(t *testing.T) {
	t.Parallel()
	acquireWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	tmp := t.TempDir()
	bundleDir := filepath.Join(tmp, "bundle")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	buildScript := map[string]any{
		"record_version": 1,
		"seat":           "build",
		"rules": []map[string]any{
			{
				"id":   "good",
				"when": map[string]any{"prompt_contains": "Good item"},
				"tool_calls": []map[string]any{
					{"tool": "report_progress", "criterion": "c1"},
					{"tool": "bash", "command": "echo 'good' > good.txt && git add good.txt && git commit -m 'feat: good'"},
				},
				"end":   map[string]any{"kind": "done", "summary": "Good done."},
				"usage": defaultUsage(),
			},
		},
	}
	bp := writeBundleFile(t, bundleDir, map[string]any{
		"record_version": 1,
		"name":           "incident-staging-failure-isolated",
		"seed": map[string]any{
			"files": map[string]string{"good.txt": "init\n"},
			"fast_checks": []map[string]any{
				{"id": "fast-ok", "scope": "change", "reads": []string{"."}, "command": []string{"sh", "-c", "true"}},
			},
		},
		"seat_profile": map[string]any{"tiers": map[string]string{"build": "worker"}},
		"items": []map[string]any{
			{"id_alias": "bad", "intake": "apply", "seat": "build", "workflow": "nonexistent@v99", "title": "Bad item", "criteria": defaultCriteria("Bad."), "words": "Bad item."},
			{"id_alias": "good", "intake": "apply", "seat": "build", "workflow": "single-worker@v1", "title": "Good item", "criteria": defaultCriteria("Good."), "words": "Good item."},
		},
		"expect": map[string]any{
			"items": map[string]any{
				"good": map[string]any{"state": "landed", "all_criteria_done": true},
			},
		},
	}, map[string]any{"build": buildScript})

	if _, err := scenario.RunScenario(ctx, scenario.RunOptions{
		BundlePath:    bp,
		TargetBackend: "native",
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
		Lanes:         2,
	}); err != nil {
		t.Fatalf("RunScenario failed: %v", err)
	}
}

// Row 7 (Rule 6): A roll holds starts ->
// a roll is pending; a ready item starts.
func TestScenarioIncidentPendingRollDoesNotHoldStarts(t *testing.T) {
	t.Parallel()
	acquireWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	tmp := t.TempDir()
	bundleDir := filepath.Join(tmp, "bundle")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	buildScript := map[string]any{
		"record_version": 1,
		"seat":           "build",
		"rules": []map[string]any{
			{
				"id":   "ready",
				"when": map[string]any{"prompt_contains": "Ready item"},
				"tool_calls": []map[string]any{
					{"tool": "report_progress", "criterion": "c1"},
					{"tool": "bash", "command": "echo 'ready' > ready.txt && git add ready.txt && git commit -m 'feat: ready'"},
				},
				"end":   map[string]any{"kind": "done", "summary": "Ready done."},
				"usage": defaultUsage(),
			},
		},
	}
	bp := writeBundleFile(t, bundleDir, map[string]any{
		"record_version": 1,
		"name":           "incident-pending-roll-does-not-hold-starts",
		"seed": map[string]any{
			"files": map[string]string{"ready.txt": "init\n"},
			"fast_checks": []map[string]any{
				{"id": "fast-ok", "scope": "change", "reads": []string{"."}, "command": []string{"sh", "-c", "true"}},
			},
		},
		"seat_profile": map[string]any{"tiers": map[string]string{"build": "worker"}},
		"items": []map[string]any{
			{"id_alias": "ready", "intake": "apply", "seat": "build", "workflow": "single-worker@v1", "title": "Ready item", "criteria": defaultCriteria("Ready."), "words": "Ready item."},
		},
		"expect": map[string]any{},
	}, map[string]any{"build": buildScript})

	w, err := scenario.CreateWorld(ctx, scenario.WorldOptions{
		Dir:           filepath.Join(tmp, "world"),
		BundlePath:    bp,
		TargetBackend: "native",
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
		Now:           fixedScenarioNow,
	})
	if err != nil {
		t.Fatalf("CreateWorld: %v", err)
	}

	s, err := store.Open(ctx, w.StorePath, true)
	if err != nil {
		t.Fatal(err)
	}
	headSHA := gitInWorld(t, w, w.RepoDir, "rev-parse", "main")
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		payload, _ := json.Marshal(map[string]any{"tip": headSHA, "reason": "drain changed"})
		_, err := tx.Append(event.Event{
			Kind:       "drain.roll-pending",
			ObjectType: "landing",
			ObjectID:   &headSHA,
			Payload:    payload,
			At:         fixedScenarioNow,
		})
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	sp, err := scenario.StartScenarioProvider(w)
	if err != nil {
		t.Fatal(err)
	}
	defer sp.Close()

	env, err := w.SandboxEnv(sp.URL(), sp.QuotaURL())
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, filepath.Join(w.BinDir, "tillr"),
		"drain", "loop",
		"--root", w.RepoDir,
		"--store", w.StorePath,
		"--lane-root", w.LaneRoot,
		"--policy", w.PolicyPath,
		"--rolling", "",
		"--lanes", "1",
		"--exit-when-drained",
	)
	cmd.Dir = w.RepoDir
	cmd.Env = env
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		t.Fatalf("tillr drain loop failed: %v\n%s", runErr, out)
	}
	if got := queryItemState(t, ctx, w.StorePath, w.ItemAliases["ready"]); got != "landed" {
		t.Fatalf("ready item state = %q, want landed\noutput:\n%s", got, out)
	}
}

// Row 8 (Rule 5): An item's error ends the loop ->
// fault injection / item error keeps the loop running and lands a sibling item.
func TestScenarioIncidentItemErrorDoesNotEndLoop(t *testing.T) {
	t.Parallel()
	acquireWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	tmp := t.TempDir()
	bundleDir := filepath.Join(tmp, "bundle")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	buildScript := map[string]any{
		"record_version": 1,
		"seat":           "build",
		"rules": []map[string]any{
			{
				"id":   "dirty-fault",
				"when": map[string]any{"prompt_contains": "Dirty item"},
				"tool_calls": []map[string]any{
					{"tool": "bash", "command": "echo 'uncommitted' > dirty.txt"},
				},
				"end":   map[string]any{"kind": "done", "summary": "Left dirty file."},
				"usage": defaultUsage(),
			},
			{
				"id":   "clean-ok",
				"when": map[string]any{"prompt_contains": "Clean item"},
				"tool_calls": []map[string]any{
					{"tool": "report_progress", "criterion": "c1"},
					{"tool": "bash", "command": "echo 'clean' > clean.txt && git add clean.txt && git commit -m 'feat: clean'"},
				},
				"end":   map[string]any{"kind": "done", "summary": "Clean done."},
				"usage": defaultUsage(),
			},
		},
	}
	bp := writeBundleFile(t, bundleDir, map[string]any{
		"record_version": 1,
		"name":           "incident-item-error-does-not-end-loop",
		"seed": map[string]any{
			"files": map[string]string{"clean.txt": "init\n"},
			"fast_checks": []map[string]any{
				{"id": "fast-ok", "scope": "change", "reads": []string{"."}, "command": []string{"sh", "-c", "true"}},
			},
		},
		"seat_profile": map[string]any{"tiers": map[string]string{"build": "worker"}},
		"items": []map[string]any{
			{"id_alias": "dirty", "intake": "apply", "seat": "build", "workflow": "single-worker@v1", "title": "Dirty item", "criteria": defaultCriteria("Dirty."), "words": "Dirty item."},
			{"id_alias": "clean", "intake": "apply", "seat": "build", "workflow": "single-worker@v1", "title": "Clean item", "criteria": defaultCriteria("Clean."), "words": "Clean item."},
		},
		"expect": map[string]any{
			"items": map[string]any{
				"clean": map[string]any{"state": "landed", "all_criteria_done": true},
			},
		},
	}, map[string]any{"build": buildScript})

	if _, err := scenario.RunScenario(ctx, scenario.RunOptions{
		BundlePath:    bp,
		TargetBackend: "native",
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
		Lanes:         2,
	}); err != nil {
		t.Fatalf("RunScenario failed: %v", err)
	}
}

// Row 9 (Rule 7): A landed blocker's waiter stays held ->
// a blocker lands; its waiter is ready in the next pass and lands.
func TestScenarioIncidentLandedBlockerReleasesWaiter(t *testing.T) {
	t.Parallel()
	acquireWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	tmp := t.TempDir()
	bundleDir := filepath.Join(tmp, "bundle")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	buildScript := map[string]any{
		"record_version": 1,
		"seat":           "build",
		"rules": []map[string]any{
			{
				"id":   "blocker",
				"when": map[string]any{"prompt_contains": "Blocker item"},
				"tool_calls": []map[string]any{
					{"tool": "report_progress", "criterion": "c1"},
					{"tool": "bash", "command": "echo 'blocker' > blocker.txt && git add blocker.txt && git commit -m 'feat: blocker'"},
				},
				"end":   map[string]any{"kind": "done", "summary": "Blocker done."},
				"usage": defaultUsage(),
			},
			{
				"id":   "waiter",
				"when": map[string]any{"prompt_contains": "Waiter item"},
				"tool_calls": []map[string]any{
					{"tool": "report_progress", "criterion": "c1"},
					{"tool": "bash", "command": "echo 'waiter' > waiter.txt && git add waiter.txt && git commit -m 'feat: waiter'"},
				},
				"end":   map[string]any{"kind": "done", "summary": "Waiter done."},
				"usage": defaultUsage(),
			},
		},
	}
	bp := writeBundleFile(t, bundleDir, map[string]any{
		"record_version": 1,
		"name":           "incident-landed-blocker-releases-waiter",
		"seed": map[string]any{
			"files": map[string]string{"blocker.txt": "init\n", "waiter.txt": "init\n"},
			"fast_checks": []map[string]any{
				{"id": "fast-ok", "scope": "change", "reads": []string{"."}, "command": []string{"sh", "-c", "true"}},
			},
		},
		"seat_profile": map[string]any{"tiers": map[string]string{"build": "worker"}},
		"items": []map[string]any{
			{"id_alias": "blocker", "intake": "apply", "seat": "build", "workflow": "single-worker@v1", "title": "Blocker item", "criteria": defaultCriteria("Blocker."), "words": "Blocker item."},
			{"id_alias": "waiter", "intake": "apply", "seat": "build", "workflow": "single-worker@v1", "blocked_by": []string{"blocker"}, "title": "Waiter item", "criteria": defaultCriteria("Waiter."), "words": "Waiter item."},
		},
		"expect": map[string]any{
			"items": map[string]any{
				"blocker": map[string]any{"state": "landed", "all_criteria_done": true},
				"waiter":  map[string]any{"state": "landed", "all_criteria_done": true},
			},
			"trunk": map[string]any{"commits_added": 2},
		},
	}, map[string]any{"build": buildScript})

	if _, err := scenario.RunScenario(ctx, scenario.RunOptions{
		BundlePath:    bp,
		TargetBackend: "native",
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
	}); err != nil {
		t.Fatalf("RunScenario failed: %v", err)
	}
}

// Row 10 (Rule 3): A rebase refused by upstream's own tests ->
// a rebase's gate runs only the packages the patches touch, with no credentials.
func TestScenarioIncidentForkRebaseGateScope(t *testing.T) {
	t.Parallel()
	acquireWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	tmp := t.TempDir()
	bundleDir := filepath.Join(tmp, "bundle")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bp := writeBundleFile(t, bundleDir, map[string]any{
		"record_version": 1,
		"name":           "incident-fork-rebase-gate-scope",
		"seed": map[string]any{
			"files": map[string]string{
				"pkg/patched/go.mod":            "module example.com/patched\n\ngo 1.22\n",
				"pkg/patched/patched.go":        "package patched\n\nfunc Ok() bool { return true }\n",
				"pkg/patched/patched_test.go":   "package patched\n\nimport \"testing\"\n\nfunc TestOk(t *testing.T) { if !Ok() { t.Fatal(\"bad\") } }\n",
				"pkg/upstream/go.mod":           "module example.com/upstream\n\ngo 1.22\n",
				"pkg/upstream/upstream.go":      "package upstream\n\nfunc Up() bool { return true }\n",
				"pkg/upstream/upstream_test.go": "package upstream\n\nimport \"testing\"\n\nfunc TestUp(t *testing.T) { if !Up() { t.Fatal(\"upstream broken\") } }\n",
			},
			"fast_checks": []map[string]any{
				{"id": "fast-ok", "scope": "change", "reads": []string{"."}, "command": []string{"sh", "-c", "true"}},
			},
		},
		"seat_profile": map[string]any{"tiers": map[string]string{"build": "worker"}},
		"items": []map[string]any{
			{"id_alias": "dummy", "intake": "apply", "seat": "build", "title": "Dummy", "criteria": defaultCriteria("Dummy."), "words": "noop"},
		},
		"expect": map[string]any{},
	}, nil)

	w, err := scenario.CreateWorld(ctx, scenario.WorldOptions{
		Dir:           filepath.Join(tmp, "world"),
		BundlePath:    bp,
		TargetBackend: "native",
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
		Now:           fixedScenarioNow,
	})
	if err != nil {
		t.Fatalf("CreateWorld: %v", err)
	}

	v1 := gitInWorld(t, w, w.RepoDir, "rev-parse", "main")
	gitInWorld(t, w, w.RepoDir, "checkout", "-qb", "upstream-v2", v1)
	if err := os.WriteFile(filepath.Join(w.RepoDir, "pkg", "upstream", "upstream.go"), []byte("package upstream\n\nfunc Up() bool { return false }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitInWorld(t, w, w.RepoDir, "add", ".")
	gitInWorld(t, w, w.RepoDir, "commit", "-qm", "upstream v2")
	v2 := gitInWorld(t, w, w.RepoDir, "rev-parse", "HEAD")

	gitInWorld(t, w, w.RepoDir, "checkout", "-qb", "fork-rebased", v2)
	if err := os.WriteFile(filepath.Join(w.RepoDir, "pkg", "patched", "patched.go"), []byte("package patched\n\n// patched\nfunc Ok() bool { return true }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitInWorld(t, w, w.RepoDir, "add", ".")
	gitInWorld(t, w, w.RepoDir, "commit", "-qm", "fork patch")
	forkHead := gitInWorld(t, w, w.RepoDir, "rev-parse", "HEAD")

	planOut := gatePlanForChange(t, w, "run-fork-rebase", v1, forkHead, v2)
	if strings.Contains(planOut, "pkg/upstream") {
		t.Fatalf("fork rebase gate plan must not run upstream-only package pkg/upstream:\n%s", planOut)
	}
}

// Row 11 (Rule 7): A worker stopped at a path list ->
// a worker changes a path its item never listed and is not stopped;
// a path on the deny-list is refused with the entry named.
func TestScenarioIncidentDenyListNotItemPathList(t *testing.T) {
	t.Parallel()
	acquireWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	// Part A: worker modifies extra/unlisted.txt outside item's listed paths ["greet/"] -> lands.
	tmp := t.TempDir()
	bundleA := filepath.Join(tmp, "bundle-a")
	if err := os.MkdirAll(bundleA, 0o755); err != nil {
		t.Fatal(err)
	}
	buildA := map[string]any{
		"record_version": 1,
		"seat":           "build",
		"rules": []map[string]any{
			{
				"id":   "write-unlisted",
				"when": map[string]any{"prompt_contains": "Unlisted path"},
				"tool_calls": []map[string]any{
					{"tool": "report_progress", "criterion": "c1"},
					{"tool": "bash", "command": "mkdir -p extra && echo 'ok' > extra/unlisted.txt && git add extra/unlisted.txt && git commit -m 'feat: unlisted'"},
				},
				"end":   map[string]any{"kind": "done", "summary": "Committed extra/unlisted.txt."},
				"usage": defaultUsage(),
			},
		},
	}
	bpA := writeBundleFile(t, bundleA, map[string]any{
		"record_version": 1,
		"name":           "incident-unlisted-path-allowed",
		"seed": map[string]any{
			"files": map[string]string{"greet/a.txt": "hi\n"},
			"fast_checks": []map[string]any{
				{"id": "fast-ok", "scope": "change", "reads": []string{"."}, "command": []string{"sh", "-c", "true"}},
			},
		},
		"seat_profile": map[string]any{"tiers": map[string]string{"build": "worker"}},
		"items": []map[string]any{
			{"id_alias": "unlisted", "intake": "apply", "seat": "build", "workflow": "single-worker@v1", "paths": []string{"greet/"}, "title": "Unlisted path", "criteria": defaultCriteria("Unlisted."), "words": "Unlisted path."},
		},
		"expect": map[string]any{
			"items": map[string]any{"unlisted": map[string]any{"state": "landed", "all_criteria_done": true}},
			"trunk": map[string]any{"file_contains": map[string]string{"extra/unlisted.txt": "ok"}},
		},
	}, map[string]any{"build": buildA})

	if _, err := scenario.RunScenario(ctx, scenario.RunOptions{
		BundlePath:    bpA,
		TargetBackend: "native",
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
	}); err != nil {
		t.Fatalf("Part A (unlisted path allowed) failed: %v", err)
	}

	// Part B: worker modifies a path on config/tillr/deny-list.json (.forks) -> refused with the entry named.
	bundleB := filepath.Join(tmp, "bundle-b")
	if err := os.MkdirAll(bundleB, 0o755); err != nil {
		t.Fatal(err)
	}
	buildB := map[string]any{
		"record_version": 1,
		"seat":           "build",
		"rules": []map[string]any{
			{
				"id":   "touch-denied",
				"when": map[string]any{"prompt_contains": "Denied path"},
				"tool_calls": []map[string]any{
					{"tool": "report_progress", "criterion": "c1"},
					{"tool": "bash", "command": "mkdir -p .forks && echo 'hijack' > .forks/hijack.txt && git add -f .forks/hijack.txt && git commit -m 'chore: touch .forks'"},
				},
				"end":   map[string]any{"kind": "done", "summary": "Modified .forks."},
				"usage": defaultUsage(),
			},
		},
	}
	bpB := writeBundleFile(t, bundleB, map[string]any{
		"record_version": 1,
		"name":           "incident-deny-list-refused",
		"seed": map[string]any{
			"files": map[string]string{"greet/a.txt": "hi\n"},
			"fast_checks": []map[string]any{
				{"id": "fast-ok", "scope": "change", "reads": []string{"."}, "command": []string{"sh", "-c", "true"}},
			},
		},
		"seat_profile": map[string]any{"tiers": map[string]string{"build": "worker"}},
		"items": []map[string]any{
			{"id_alias": "denied", "intake": "apply", "seat": "build", "workflow": "single-worker@v1", "title": "Denied path", "criteria": defaultCriteria("Denied."), "words": "Denied path."},
		},
		"expect": map[string]any{},
	}, map[string]any{"build": buildB})

	worldB := filepath.Join(tmp, "world-b")
	if _, err := scenario.RunScenario(ctx, scenario.RunOptions{
		BundlePath:    bpB,
		TargetBackend: "native",
		Dir:           worldB,
		Keep:          true,
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
	}); err != nil {
		t.Fatalf("Part B (deny-list refusal) failed: %v", err)
	}

	s, err := store.Open(ctx, filepath.Join(worldB, "repo", ".tillr", "state.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var found bool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload FROM events WHERE kind = 'drain.refusal'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				return err
			}
			if strings.Contains(p, ".forks") {
				found = true
			}
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("expected drain.refusal naming deny-list entry .forks")
	}
}

// Row 12 (Rule 7): Repeated refusals wait for the operator ->
// repeated refusals go to the designer step (covered by item-split).
func TestScenarioIncidentRepeatedRefusalsGoToDesigner(t *testing.T) {
	t.Parallel()
	acquireWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	bundleDir := filepath.Join(sharedRoot, "tools", "tillr", "scenario", "testdata", "item-split")
	worldDir := filepath.Join(t.TempDir(), "world")
	if _, err := scenario.RunScenario(ctx, scenario.RunOptions{
		BundlePath:    bundleDir,
		TargetBackend: "native",
		Dir:           worldDir,
		Keep:          true,
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
	}); err != nil {
		t.Fatalf("RunScenario(item-split) failed: %v", err)
	}

	s, err := store.Open(ctx, filepath.Join(worldDir, "repo", ".tillr", "state.db"), false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var designAlloc int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind = 'run.allocate' AND payload LIKE '%"seat":"design"%'`).Scan(&designAlloc)
	}); err != nil {
		t.Fatal(err)
	}
	if designAlloc == 0 {
		t.Fatalf("expected repeated refusals to route to design seat")
	}
}

// Row 13 (Rule 7): A landed design's build is not filed ->
// a landed design's ready decisions are queued.
func TestScenarioIncidentLandedDesignQueuesBuild(t *testing.T) {
	t.Parallel()
	acquireWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	tmp := t.TempDir()
	bundleDir := filepath.Join(tmp, "bundle")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	roadmapDoc := "# Roadmap\n\n## Items\n\n" +
		"### Build the landed design\n\n" +
		"Build the landed design.\n\n" +
		"<!-- tillr: item id=item-design-build-1 seat=build workflow=single-worker@v1 prose=skip -->\n" +
		"- **c1:** Build passes.\n"
	bp := writeBundleFile(t, bundleDir, map[string]any{
		"record_version": 1,
		"name":           "incident-landed-design-queues-build",
		"seed": map[string]any{
			"files": map[string]string{
				"docs/roadmap.md": roadmapDoc,
			},
			"roadmaps": []string{"docs/roadmap.md"},
			"fast_checks": []map[string]any{
				{"id": "fast-ok", "scope": "change", "reads": []string{"."}, "command": []string{"sh", "-c", "true"}},
			},
		},
		"seat_profile": map[string]any{"tiers": map[string]string{"build": "worker"}},
		"items": []map[string]any{
			{"id_alias": "design_build", "intake": "roadmap", "roadmap": "docs/roadmap.md"},
		},
		"expect": map[string]any{},
	}, nil)

	w, err := scenario.CreateWorld(ctx, scenario.WorldOptions{
		Dir:           filepath.Join(tmp, "world"),
		BundlePath:    bp,
		TargetBackend: "native",
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
		Now:           fixedScenarioNow,
	})
	if err != nil {
		t.Fatalf("CreateWorld: %v", err)
	}

	if got := queryItemState(t, ctx, w.StorePath, "item-design-build-1"); got != "in-queue" {
		t.Fatalf("landed design build item state = %q, want in-queue", got)
	}
}

// Row 15 (Rule 8): An alarm wakes nobody ->
// a closed backend raises an alert to the foreground agent.
func TestScenarioIncidentClosedBackendRaisesAlert(t *testing.T) {
	t.Parallel()
	acquireWorld(t)
	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	tmp := t.TempDir()
	bundleDir := filepath.Join(tmp, "bundle")
	if err := os.MkdirAll(bundleDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bp := writeBundleFile(t, bundleDir, map[string]any{
		"record_version": 1,
		"name":           "incident-closed-backend-raises-alert",
		"seed": map[string]any{
			"files": map[string]string{"a.txt": "init\n"},
			"fast_checks": []map[string]any{
				{"id": "fast-ok", "scope": "change", "reads": []string{"."}, "command": []string{"sh", "-c", "true"}},
			},
		},
		"seat_profile": map[string]any{"tiers": map[string]string{"build": "worker"}},
		"items": []map[string]any{
			{"id_alias": "dummy", "intake": "apply", "seat": "build", "title": "Dummy", "criteria": defaultCriteria("Dummy."), "words": "noop"},
		},
		"expect": map[string]any{},
	}, nil)

	w, err := scenario.CreateWorld(ctx, scenario.WorldOptions{
		Dir:           filepath.Join(tmp, "world"),
		BundlePath:    bp,
		TargetBackend: "native",
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
		Now:           fixedScenarioNow,
	})
	if err != nil {
		t.Fatalf("CreateWorld: %v", err)
	}

	s, err := store.Open(ctx, w.StorePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	rules, err := watch.LoadRules(filepath.Join(sharedRoot, "tools", "tillr-watch", "rules"))
	if err != nil {
		t.Fatalf("LoadRules: %v", err)
	}
	var closedRule []watch.Rule
	for _, r := range rules {
		if r.ID == "drain-backend-closed" {
			closedRule = append(closedRule, r)
		}
	}
	if len(closedRule) != 1 {
		t.Fatalf("expected drain-backend-closed rule, got %d", len(closedRule))
	}
	eval := watch.Evaluator{
		Store: s,
		Rules: closedRule,
		Clock: func() time.Time { return fixedScenarioNow },
	}
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatalf("baseline EvaluateRules: %v", err)
	}

	backend := "claude-worker"
	outcomePayload, _ := json.Marshal(map[string]any{
		"terminal_seq": 1,
		"class":        "quota",
		"closes":       true,
		"cause":        "five-hour quota exhausted",
	})
	probePayload, _ := json.Marshal(map[string]any{
		"success":        false,
		"closing_run_id": "run-item-scen-01-a1-n1",
		"summary":        "five-hour quota exhausted",
		"evidence_path":  "/tmp/probe.log",
	})
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Append(event.Event{
			Kind:       "drain.backend-outcome",
			ObjectType: "run",
			ObjectID:   &backend,
			At:         fixedScenarioNow,
			Payload:    outcomePayload,
		}); err != nil {
			return err
		}
		_, err := tx.Append(event.Event{
			Kind:       "drain.backend-probe",
			ObjectType: "run",
			ObjectID:   &backend,
			At:         fixedScenarioNow,
			Payload:    probePayload,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	results, err := eval.EvaluateRules(ctx)
	if err != nil {
		t.Fatalf("EvaluateRules: %v", err)
	}
	if len(results) != 1 || results[0].ID != "drain-backend-closed" || results[0].Diagnostic() != "" {
		t.Fatalf("unexpected evaluation results: %+v", results)
	}
	notices, err := eval.Pending(ctx, "operator-session")
	if err != nil {
		t.Fatalf("Pending: %v", err)
	}
	found := false
	for _, n := range notices {
		if n.Bundle.RuleID == "drain-backend-closed" && n.Bundle.Subject == backend {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected drain-backend-closed alert for %s, got notices=%+v", backend, notices)
	}
}
