package scenario_test

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/scenario"
)

var (
	sharedBinDir string
	sharedRoot   string
)

// worldSlots bounds how many scenario worlds run at once: each world starts
// several processes, so an unbounded fan-out only adds load.
var worldSlots = make(chan struct{}, 12)

// acquireWorld holds one slot until the calling (parallel) test finishes.
func acquireWorld(t *testing.T) {
	t.Helper()
	worldSlots <- struct{}{}
	t.Cleanup(func() { <-worldSlots })
}

func TestMain(m *testing.M) {
	// Go defaults test.parallel to GOMAXPROCS. Scenario worlds are process-heavy rather
	// than CPU-bound, and worldSlots already bounds them independently. Preserve an
	// explicit -parallel choice, but otherwise let all of the admitted worlds rendezvous.
	parallelExplicit := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "test.parallel" {
			parallelExplicit = true
		}
	})
	if !parallelExplicit {
		if err := flag.Set("test.parallel", fmt.Sprint(cap(worldSlots))); err != nil {
			fmt.Fprintf(os.Stderr, "scenario_test: set parallel limit: %v\n", err)
			os.Exit(1)
		}
	}
	os.Exit(runTests(m))
}

func runTests(m *testing.M) int {
	root, err := scenario.FindRepoRoot("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "scenario_test: %v\n", err)
		return 1
	}
	sharedRoot = root

	dir, err := os.MkdirTemp("", "tillr-scenario-bin-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "scenario_test: mkdtemp: %v\n", err)
		return 1
	}
	defer os.RemoveAll(dir)

	if prebuilt := os.Getenv("TILLR_SCENARIO_BIN_DIR"); prebuilt != "" {
		if err := scenario.BuildMissingBinaries(root, prebuilt, dir); err != nil {
			fmt.Fprintf(os.Stderr, "scenario_test: %v\n", err)
			return 1
		}
	} else if err := scenario.BuildBinaries(root, dir); err != nil {
		fmt.Fprintf(os.Stderr, "scenario_test: %v\n", err)
		return 1
	}
	sharedBinDir = dir
	return m.Run()
}

func TestPlannedBuildHappy(t *testing.T) {
	t.Parallel()
	bundleDir := filepath.Join(sharedRoot, "tools", "tillr", "scenario", "testdata", "planned-build-happy")
	for _, target := range scenario.AllTargetBackends {
		target := target
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			acquireWorld(t)
			ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
			defer cancel()

			res, err := scenario.RunScenario(ctx, scenario.RunOptions{
				BundlePath:    bundleDir,
				TargetBackend: target,
				SourceRoot:    sharedRoot,
				BinDir:        sharedBinDir,
			})
			if err != nil {
				t.Fatalf("RunScenario(%s) failed: %v", target, err)
			}
			if res.Check == nil || res.Check.CapturesChecked == 0 {
				t.Fatalf("expected at least 1 DialectContract capture checked, got %+v", res.Check)
			}
		})
	}

	t.Run("plan-do-it-now", func(t *testing.T) {
		t.Parallel()
		acquireWorld(t)
		ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
		defer cancel()

		variantPath := filepath.Join(bundleDir, "variant-do-it-now.json")
		res, err := scenario.RunScenario(ctx, scenario.RunOptions{
			BundlePath:    variantPath,
			TargetBackend: "native",
			SourceRoot:    sharedRoot,
			BinDir:        sharedBinDir,
		})
		if err != nil {
			t.Fatalf("RunScenario(plan-do-it-now) failed: %v", err)
		}
		if res.Check == nil || res.Check.CapturesChecked == 0 {
			t.Fatalf("expected DialectContract captures for plan-do-it-now, got %+v", res.Check)
		}
	})
}

func TestHermeticIsolation(t *testing.T) {
	// 1. Secret scrubbing and proxy/credential isolation.
	dirtyEnv := []string{
		"PATH=/usr/bin:/bin",
		"HOME=/home/realuser",
		"AWS_ACCESS_KEY_ID=AKIAREALKEY",
		"AWS_SECRET_ACCESS_KEY=realsecret",
		"ANTHROPIC_API_KEY=sk-ant-real",
		"OPENAI_API_KEY=sk-real",
		"GH_TOKEN=ghp_real",
		"CUSTOM_SECRET=xyz",
		"PI_CODING_AGENT_DIR=/home/realuser/.pi/agent",
		"YOLO_DURABLE_DIR=/tmp/real-durable",
		"BOARD_DB=/tmp/real.db",
	}
	env, err := scenario.BuildSandboxEnv(dirtyEnv, scenario.SandboxEnvOptions{
		WorldDir:      "/tmp/world",
		BinDir:        "/tmp/world/bin",
		FakeStateDir:  "/tmp/world/fake-state",
		PolicyDir:     "/tmp/world/policy",
		TargetBackend: "pi",
		ProviderURL:   "http://127.0.0.1:43210",
		QuotaURL:      "http://127.0.0.1:43210/claude-quota",
	})
	if err != nil {
		t.Fatalf("BuildSandboxEnv failed: %v", err)
	}
	envMap := make(map[string]string)
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		envMap[k] = v
	}
	for _, forbidden := range []string{
		"AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "ANTHROPIC_API_KEY",
		"OPENAI_API_KEY", "GH_TOKEN", "CUSTOM_SECRET", "YOLO_DURABLE_DIR", "BOARD_DB",
	} {
		if _, ok := envMap[forbidden]; ok {
			t.Errorf("secret/host env key %s was not scrubbed", forbidden)
		}
	}
	if envMap["HTTP_PROXY"] != "http://127.0.0.1:1" || envMap["HTTPS_PROXY"] != "http://127.0.0.1:1" {
		t.Errorf("fail-closed proxy not set: HTTP_PROXY=%q HTTPS_PROXY=%q", envMap["HTTP_PROXY"], envMap["HTTPS_PROXY"])
	}
	if envMap["PI_CODING_AGENT_DIR"] != "/tmp/world/fake-state/pi-agent" {
		t.Errorf("PI_CODING_AGENT_DIR = %q", envMap["PI_CODING_AGENT_DIR"])
	}
	if envMap["GOCACHE"] == "" || strings.HasPrefix(envMap["GOCACHE"], "/tmp/world") {
		t.Errorf("GOCACHE must resolve to host cache rather than empty sandbox home, got %q", envMap["GOCACHE"])
	}

	xdgEnv, err := scenario.BuildSandboxEnv([]string{
		"PATH=/usr/bin:/bin",
		"HOME=/home/realuser",
		"XDG_CACHE_HOME=/tmp/real-xdg-cache",
	}, scenario.SandboxEnvOptions{
		WorldDir:     "/tmp/world",
		BinDir:       "/tmp/world/bin",
		FakeStateDir: "/tmp/world/fake-state",
	})
	if err != nil {
		t.Fatalf("BuildSandboxEnv(XDG_CACHE_HOME) failed: %v", err)
	}
	var gotXDGGoCache string
	for _, e := range xdgEnv {
		if k, v, ok := strings.Cut(e, "="); ok && k == "GOCACHE" {
			gotXDGGoCache = v
		}
	}
	if want := filepath.Join("/tmp/real-xdg-cache", "go-build"); gotXDGGoCache != want {
		t.Errorf("GOCACHE with XDG_CACHE_HOME = %q, want %q", gotXDGGoCache, want)
	}

	explicitEnv, err := scenario.BuildSandboxEnv([]string{
		"PATH=/usr/bin:/bin",
		"HOME=/home/realuser",
		"GOCACHE=/tmp/explicit-gocache",
	}, scenario.SandboxEnvOptions{
		WorldDir:     "/tmp/world",
		BinDir:       "/tmp/world/bin",
		FakeStateDir: "/tmp/world/fake-state",
	})
	if err != nil {
		t.Fatalf("BuildSandboxEnv(GOCACHE) failed: %v", err)
	}
	var gotExplicitGoCache string
	for _, e := range explicitEnv {
		if k, v, ok := strings.Cut(e, "="); ok && k == "GOCACHE" {
			gotExplicitGoCache = v
		}
	}
	if gotExplicitGoCache != "/tmp/explicit-gocache" {
		t.Errorf("explicit GOCACHE = %q, want /tmp/explicit-gocache", gotExplicitGoCache)
	}

	for _, target := range scenario.AllTargetBackends {
		pol, err := scenario.CompileSeatProfile(scenario.SeatProfile{
			Tiers: map[string]string{"build": "worker", "classify": "fast"},
		}, target)
		if err != nil {
			t.Fatalf("CompileSeatProfile(%s) failed: %v", target, err)
		}
		for name, spec := range pol.Backends {
			if spec.TimeoutSeconds < 300 {
				t.Errorf("CompileSeatProfile(%s) backend %s TimeoutSeconds = %d, want >= 300", target, name, spec.TimeoutSeconds)
			}
		}
	}

	// 2. Non-loopback URLs must be refused.
	for _, bad := range []string{
		"https://127.0.0.1:8080",
		"http://example.com:8080",
		"http://user:pass@127.0.0.1:8080",
		"http://127.0.0.1",
	} {
		if err := scenario.ValidateLoopbackURL(bad); err == nil {
			t.Errorf("ValidateLoopbackURL(%q) succeeded, want refusal", bad)
		}
	}

	// 3. Event contract validation rejects unknown event kinds.
	contractPath := filepath.Join(sharedRoot, "tools", "tillr", "eventcontract", "contract.json")
	if err := scenario.ValidateEventContract([]string{"item.add", "run.finish"}, contractPath); err != nil {
		t.Errorf("ValidateEventContract valid events failed: %v", err)
	}
	if err := scenario.ValidateEventContract([]string{"not.a.real.event"}, contractPath); err == nil {
		t.Error("ValidateEventContract accepted unknown event kind")
	}

	// 4. Intake modes (apply, request, roadmap) + synthetic credentials + global git identity.
	tmp := t.TempDir()
	bundle := map[string]any{
		"record_version": 1,
		"name":           "intake-check",
		"seed": map[string]any{
			"files": map[string]string{
				"docs/roadmap.md": "# Roadmap\n\n## Items\n\n- [ ] `item-road-1` — Roadmap item\n",
			},
			"roadmaps": []string{"docs/roadmap.md"},
		},
		"seat_profile": map[string]any{"tiers": map[string]string{"build": "worker"}},
		"items": []map[string]any{
			{
				"id_alias": "req_item",
				"intake":   "request",
				"seat":     "build",
				"title":    "Requested item",
				"words":    "Do requested work.",
			},
		},
		"scripts": map[string]any{},
		"expect":  map[string]any{},
	}
	bundlePath := filepath.Join(tmp, "bundle.json")
	rawBundle, _ := json.Marshal(bundle)
	if err := os.WriteFile(bundlePath, rawBundle, 0o644); err != nil {
		t.Fatal(err)
	}
	worldDir := filepath.Join(tmp, "world")
	w, err := scenario.CreateWorld(context.Background(), scenario.WorldOptions{
		Dir:           worldDir,
		BundlePath:    bundlePath,
		TargetBackend: "claude",
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
	})
	if err != nil {
		t.Fatalf("CreateWorld(request intake): %v", err)
	}
	if w.ItemAliases["req_item"] == "" {
		t.Errorf("request intake did not record item id alias")
	}
	if _, err := os.Stat(filepath.Join(w.FakeStateDir, "claude", ".credentials.json")); err != nil {
		t.Errorf("missing synthetic claude credentials: %v", err)
	}
}

func TestReadFacesOnThrowawayWorld(t *testing.T) {
	headBefore := gitOut(t, sharedRoot, "rev-parse", "HEAD")
	statusBefore := gitOut(t, sharedRoot, "status", "--porcelain")

	worldDir := filepath.Join(t.TempDir(), "world")
	bundleDir := filepath.Join(sharedRoot, "tools", "tillr", "scenario", "testdata", "planned-build-happy")

	ctx, cancel := context.WithTimeout(context.Background(), hangGuard)
	defer cancel()

	res, err := scenario.RunScenario(ctx, scenario.RunOptions{
		BundlePath:    bundleDir,
		TargetBackend: "native",
		Dir:           worldDir,
		Keep:          true,
		SourceRoot:    sharedRoot,
		BinDir:        sharedBinDir,
	})
	if err != nil {
		t.Fatalf("RunScenario failed: %v", err)
	}

	// Exercise ordinary tillr read faces via env.sh inside <dir>/repo.
	script := `
set -eu
. "$1"
cd "$2"
tillr item list --store .tillr/state.db >/dev/null
tillr item show --store .tillr/state.db --item item-scen-01 >/dev/null
tillr store check --store .tillr/state.db >/dev/null
tillr store events --store .tillr/state.db --output ../fake-state/events.json >/dev/null
tillr drain why --root . --store .tillr/state.db >/dev/null
tillr drain policy --root . >/dev/null
tillr run status --store .tillr/state.db --run run-item-scen-01-a1-n1 >/dev/null
tillr run lanes --store .tillr/state.db >/dev/null
tillr view status --root . --store .tillr/state.db >/dev/null
tillr watch status --store .tillr/state.db --root . >/dev/null
tillr trace cost >/dev/null
`
	cmd := exec.CommandContext(ctx, "sh", "-c", script, "sh", filepath.Join(res.WorldDir, "env.sh"), filepath.Join(res.WorldDir, "repo"))
	var cleanEnv []string
	for _, entry := range os.Environ() {
		k, _, ok := strings.Cut(entry, "=")
		if !ok || scenario.IsSecretOrHostEnvKey(k) {
			continue
		}
		if k == "GIT_DIR" || k == "GIT_WORK_TREE" || k == "GIT_INDEX_FILE" {
			continue
		}
		cleanEnv = append(cleanEnv, entry)
	}
	cmd.Env = cleanEnv
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("read faces via env.sh failed: %v\n%s", err, out)
	}

	headAfter := gitOut(t, sharedRoot, "rev-parse", "HEAD")
	statusAfter := gitOut(t, sharedRoot, "status", "--porcelain")
	if headBefore != headAfter || statusBefore != statusAfter {
		t.Fatalf("outer repository modified!\nHEAD before=%s after=%s\nstatus before=%q after=%q",
			headBefore, headAfter, statusBefore, statusAfter)
	}
}

func TestBuildMissingBinariesPartialPrebuiltResolvesSiblings(t *testing.T) {
	// Mirror tillr-roll's staged directory: all managed binaries present except
	// tillr-trace, which BuildMissingBinaries must compile into outDir.
	prebuiltDir := filepath.Join(t.TempDir(), "prebuilt")
	if err := os.MkdirAll(prebuiltDir, 0o755); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(sharedBinDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == "tillr-trace" {
			continue
		}
		info, err := os.Lstat(filepath.Join(sharedBinDir, e.Name()))
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if err := os.Link(filepath.Join(sharedBinDir, e.Name()), filepath.Join(prebuiltDir, e.Name())); err != nil {
			raw, rerr := os.ReadFile(filepath.Join(sharedBinDir, e.Name()))
			if rerr != nil {
				t.Fatal(rerr)
			}
			if werr := os.WriteFile(filepath.Join(prebuiltDir, e.Name()), raw, 0o755); werr != nil {
				t.Fatal(werr)
			}
		}
	}

	outDir := filepath.Join(t.TempDir(), "out")
	if err := scenario.BuildMissingBinaries(sharedRoot, prebuiltDir, outDir); err != nil {
		t.Fatalf("BuildMissingBinaries: %v", err)
	}
	info, err := os.Lstat(filepath.Join(outDir, "tillr"))
	if err != nil {
		t.Fatalf("lstat outDir/tillr: %v", err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("outDir/tillr mode = %v, want regular file (not symlink into prebuiltDir)", info.Mode())
	}

	// Execute via a symlink in a separate world/bin dir, matching World.populateBinaries.
	worldBin := filepath.Join(t.TempDir(), "world-bin")
	if err := os.MkdirAll(worldBin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outDir, "tillr"), filepath.Join(worldBin, "tillr")); err != nil {
		t.Fatal(err)
	}

	fakeHome := t.TempDir()
	cmd := exec.Command(filepath.Join(worldBin, "tillr"), "trace", "cost")
	cmd.Env = []string{
		"PATH=" + worldBin + string(filepath.ListSeparator) + "/usr/bin:/bin",
		"HOME=" + fakeHome,
		"XDG_CONFIG_HOME=" + filepath.Join(fakeHome, "xdg-config"),
		"XDG_STATE_HOME=" + filepath.Join(fakeHome, "xdg-state"),
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("tillr trace cost via partial prebuilt bundle failed: %v\n%s", err, out)
	}
}

func gitOut(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}
