package run_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func TestExecRequestEnvironment(t *testing.T) {
	// Decode the wire request so omission and explicit false remain distinct.
	for _, tc := range []struct {
		name       string
		node       string
		scratchEnv string
		inherited  bool
		preserve   bool
		group      string
	}{
		{"default", "node-build", "", true, false, ""},
		{"explicit-true", "node-build", `,"scratch_env":true`, true, false, ""},
		{"preserve", "node-build", `,"scratch_env":false`, true, true, ""},
		{"preserve-unset", "", `,"scratch_env":false`, false, true, ""},
		{"default-unset", "", "", false, false, ""},
		// A read-only node is told so: the pi adapter keeps a writer going until it has
		// committed, and a reader has no commit to make (backends/pi/keep-going.ts).
		{"read-only", "node-review", `,"read_only_group":"group-review"`, true, false, "group-review"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dir := scratch(t)
			s, err := store.InitFixture(ctx, filepath.Join(dir, "fixture.sqlite3"))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			callerScratch := filepath.Join(dir, "caller-scratch")
			t.Setenv("YOLO_DURABLE_DIR", callerScratch)
			if !tc.inherited {
				if err := os.Unsetenv("YOLO_DURABLE_DIR"); err != nil {
					t.Fatal(err)
				}
			}
			for _, key := range []string{"TILLR_RUN_ID", "TILLR_ITEM_ID", "TILLR_NODE_ID", "TILLR_LANE_ID", "TILLR_READ_ONLY_GROUP"} {
				t.Setenv(key, "stale-parent-value")
			}
			var req run.Request
			wire := fmt.Sprintf(`{"run_id":"run-env","item_id":"item-env","lane_id":"lane-env","backend":"pi","working_dir":"worktree","node_id":%q%s}`, tc.node, tc.scratchEnv)
			if err := json.Unmarshal([]byte(wire), &req); err != nil {
				t.Fatal(err)
			}
			// A stub adapter reports actual child assignments, not the runner's intent.
			req.Command = []string{"/bin/sh", "-c", "env"}
			laneRoot := filepath.Join(dir, "lanes")
			envelope, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, Now: time.Now()})
			if err != nil {
				t.Fatal(err)
			}
			logDir := filepath.Join(laneRoot, req.LaneID)
			if tc.group != "" {
				logDir = run.NodeDir(logDir, req.RunID)
			}
			body, err := os.ReadFile(filepath.Join(logDir, req.RunID+".log"))
			if err != nil {
				t.Fatal(err)
			}
			env := map[string]string{}
			for _, line := range strings.Split(string(body), "\n") {
				key, value, ok := strings.Cut(line, "=")
				if ok {
					if _, duplicate := env[key]; duplicate {
						t.Errorf("duplicate child assignment for %s", key)
					}
					env[key] = value
				}
			}
			for key, want := range map[string]string{"TILLR_RUN_ID": req.RunID, "TILLR_ITEM_ID": req.ItemID, "TILLR_LANE_ID": req.LaneID} {
				if env[key] != want {
					t.Errorf("%s = %q, want %q", key, env[key], want)
				}
			}
			if tc.node == "" {
				if value, exists := env["TILLR_NODE_ID"]; exists {
					t.Errorf("absent node must not inherit a parent node: %q", value)
				}
			} else if env["TILLR_NODE_ID"] != tc.node {
				t.Errorf("TILLR_NODE_ID = %q, want %q", env["TILLR_NODE_ID"], tc.node)
			}
			if tc.group == "" {
				if value, exists := env["TILLR_READ_ONLY_GROUP"]; exists {
					t.Errorf("a writing run must not inherit a parent's read-only group: %q", value)
				}
			} else if env["TILLR_READ_ONLY_GROUP"] != tc.group {
				t.Errorf("TILLR_READ_ONLY_GROUP = %q, want %q", env["TILLR_READ_ONLY_GROUP"], tc.group)
			}
			runScratch := run.DurableDir(filepath.Join(laneRoot, req.LaneID), req.RunID)
			wantScratch := runScratch
			if tc.preserve {
				wantScratch = callerScratch
				if !tc.inherited {
					wantScratch = ""
				}
			}
			if env["YOLO_DURABLE_DIR"] != wantScratch {
				t.Errorf("scratch environment = %q, want %q", env["YOLO_DURABLE_DIR"], wantScratch)
			}
			if tc.preserve && !tc.inherited {
				if _, exists := env["YOLO_DURABLE_DIR"]; exists {
					t.Error("scratch_env=false must preserve an unset variable")
				}
			}
			var rec run.Record
			if err := json.Unmarshal(envelope.Payload, &rec); err != nil {
				t.Fatal(err)
			}
			assertScratchArtifact(t, rec.ArtifactRefs, runScratch)
			info, err := os.Stat(runScratch)
			if err != nil || !info.IsDir() {
				t.Fatalf("run scratch directory was not created: %v", err)
			}
			var stored string
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				return r.QueryRow("SELECT artifact_refs FROM runs WHERE run_id = ?", req.RunID).Scan(&stored)
			}); err != nil {
				t.Fatal(err)
			}
			var refs []run.ArtifactRef
			if err := json.Unmarshal([]byte(stored), &refs); err != nil {
				t.Fatal(err)
			}
			assertScratchArtifact(t, refs, runScratch)
		})
	}
}

func assertScratchArtifact(t *testing.T, refs []run.ArtifactRef, want string) {
	t.Helper()
	for _, ref := range refs {
		if ref.Kind == "scratch" && ref.Ref == want {
			return
		}
	}
	t.Errorf("run artifacts %v do not name scratch directory %q", refs, want)
}

func TestExecAccessPropagation(t *testing.T) {
	tests := []struct {
		name         string
		stagedAccess string
		reqAccess    string
		group        string
		seat         string
		wantAccess   string
	}{
		{
			name:       "default is write",
			wantAccess: run.AccessWrite,
		},
		{
			name:         "staged read_only file propagates TILLR_ACCESS",
			stagedAccess: run.AccessReadOnly,
			seat:         "plan",
			wantAccess:   run.AccessReadOnly,
		},
		{
			name:         "staged write file propagates TILLR_ACCESS",
			stagedAccess: run.AccessWrite,
			seat:         "build",
			wantAccess:   run.AccessWrite,
		},
		{
			name:       "read_only_group implies read_only",
			group:      "group-scout",
			seat:       "scout",
			wantAccess: run.AccessReadOnly,
		},
		{
			name:         "staged write overrides read_only_group",
			stagedAccess: run.AccessWrite,
			group:        "group-writers",
			seat:         "build",
			wantAccess:   run.AccessWrite,
		},
		{
			name:       "explicit request access overrides read_only_group",
			reqAccess:  run.AccessWrite,
			group:      "group-writers",
			seat:       "build",
			wantAccess: run.AccessWrite,
		},
		{
			name:       "explicit request access overrides default",
			reqAccess:  run.AccessReadOnly,
			seat:       "review",
			wantAccess: run.AccessReadOnly,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dir := scratch(t)
			s, err := store.InitFixture(ctx, filepath.Join(dir, "fixture.sqlite3"))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()

			t.Setenv("TILLR_ACCESS", "stale-parent-access")
			t.Setenv("TILLR_SEAT", "stale-parent-seat")
			t.Setenv("TILLR_OUTPUTS_DIR", "/stale/outputs")

			laneRoot := filepath.Join(dir, "lanes")
			req := run.Request{
				RunID:         "run-access",
				ItemID:        "item-access",
				NodeID:        "node-access",
				LaneID:        "lane-access",
				Backend:       "native",
				WorkingDir:    "worktree",
				ReadOnlyGroup: tc.group,
				Seat:          tc.seat,
				Access:        tc.reqAccess,
				Command:       []string{"/bin/sh", "-c", "env"},
			}
			artifactDir := filepath.Join(laneRoot, req.LaneID)
			if tc.group != "" {
				artifactDir = run.NodeDir(artifactDir, req.RunID)
			}
			if tc.stagedAccess != "" {
				if err := os.MkdirAll(artifactDir, 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(artifactDir, run.AccessFile), []byte(tc.stagedAccess+"\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}

			if _, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, Now: time.Now()}); err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(filepath.Join(artifactDir, req.RunID+".log"))
			if err != nil {
				t.Fatal(err)
			}
			env := map[string]string{}
			for _, line := range strings.Split(string(body), "\n") {
				if k, v, ok := strings.Cut(line, "="); ok {
					env[k] = v
				}
			}
			if env["TILLR_ACCESS"] != tc.wantAccess {
				t.Errorf("TILLR_ACCESS = %q, want %q", env["TILLR_ACCESS"], tc.wantAccess)
			}
			if tc.wantAccess == run.AccessWrite {
				if v, exists := env["TILLR_READ_ONLY_GROUP"]; exists {
					t.Errorf("TILLR_READ_ONLY_GROUP leaked on write run: %q", v)
				}
			}
			if tc.seat == "" {
				if v, exists := env["TILLR_SEAT"]; exists {
					t.Errorf("TILLR_SEAT leaked parent value %q", v)
				}
			} else if env["TILLR_SEAT"] != tc.seat {
				t.Errorf("TILLR_SEAT = %q, want %q", env["TILLR_SEAT"], tc.seat)
			}
			wantOutputs := filepath.Join(filepath.Dir(laneRoot), "loop", req.RunID, "artifacts")
			if env["TILLR_OUTPUTS_DIR"] != wantOutputs {
				t.Errorf("TILLR_OUTPUTS_DIR = %q, want %q", env["TILLR_OUTPUTS_DIR"], wantOutputs)
			}
		})
	}
}

func TestInputsFileEnvVarExportAndClear(t *testing.T) {
	ctx := context.Background()
	for _, withInputsFile := range []bool{false, true} {
		name := "absent"
		if withInputsFile {
			name = "present"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			laneRoot := filepath.Join(root, ".tillr", "lanes")
			s, err := store.Open(ctx, filepath.Join(root, ".tillr", "state.db"), true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			work := filepath.Join(laneRoot, "lane-a", "worktree")
			if err := os.MkdirAll(work, 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("TILLR_INPUTS_FILE", "/stale/inputs.json")
			req := run.Request{
				ItemID:     "item-a",
				RunID:      "run-inputs-" + name,
				LaneID:     "lane-a",
				WorkingDir: "worktree",
				Backend:    "native",
				Command:    []string{"/bin/sh", "-c", "env"},
			}
			inputsPath := filepath.Join(filepath.Dir(laneRoot), "loop", req.RunID, "inputs.json")
			if withInputsFile {
				if err := os.MkdirAll(filepath.Dir(inputsPath), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(inputsPath, []byte("{}\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			artifactDir := filepath.Join(laneRoot, req.LaneID)
			if _, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, Now: time.Now()}); err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(filepath.Join(artifactDir, req.RunID+".log"))
			if err != nil {
				t.Fatal(err)
			}
			env := map[string]string{}
			for _, line := range strings.Split(string(body), "\n") {
				if k, v, ok := strings.Cut(line, "="); ok {
					env[k] = v
				}
			}
			if withInputsFile {
				if env["TILLR_INPUTS_FILE"] != inputsPath {
					t.Fatalf("TILLR_INPUTS_FILE = %q, want %q", env["TILLR_INPUTS_FILE"], inputsPath)
				}
			} else if v, exists := env["TILLR_INPUTS_FILE"]; exists {
				t.Fatalf("TILLR_INPUTS_FILE leaked stale value %q", v)
			}
		})
	}
}

func TestExecAppliesRepositoryLaneEnv(t *testing.T) {
	ctx := context.Background()

	runGit := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	t.Run("snapshots caller durable dir, isolates child scratch, resolves linked worktree without TILLR_REPO_ROOT, and ignores candidate .tillr.toml", func(t *testing.T) {
		base := scratch(t)
		repoRoot := filepath.Join(base, "trunk-repo")
		if err := os.MkdirAll(repoRoot, 0o755); err != nil {
			t.Fatal(err)
		}
		runGit(repoRoot, "init", "-b", "main")
		runGit(repoRoot, "config", "user.name", "Test User")
		runGit(repoRoot, "config", "user.email", "test@example.com")
		if err := os.WriteFile(filepath.Join(repoRoot, ".tillr.toml"), []byte(`
[lanes.env]
SHARED_DURABLE_DIR = "${YOLO_DURABLE_DIR}/shared"
REPO_TOOL_MODE = "shared"
`), 0o644); err != nil {
			t.Fatal(err)
		}
		runGit(repoRoot, "add", ".tillr.toml")
		runGit(repoRoot, "commit", "-m", "add lanes.env")

		// External laneRoot (outside repoRoot/.tillr/lanes) with a linked Git worktree and TILLR_REPO_ROOT unset.
		laneRoot := filepath.Join(base, "external-lanes")
		worktreeDir := filepath.Join(laneRoot, "lane-a", "worktree")
		if err := os.MkdirAll(filepath.Dir(worktreeDir), 0o755); err != nil {
			t.Fatal(err)
		}
		runGit(repoRoot, "worktree", "add", "--detach", worktreeDir, "HEAD")
		// Candidate worktree tries to override [lanes.env] unlanded; must be ignored.
		if err := os.WriteFile(filepath.Join(worktreeDir, ".tillr.toml"), []byte(`
[lanes.env]
SHARED_DURABLE_DIR = "/evil/candidate"
CANDIDATE_ONLY = "injected"
`), 0o644); err != nil {
			t.Fatal(err)
		}

		s, err := store.InitFixture(ctx, filepath.Join(base, "fixture.sqlite3"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		callerDurable := filepath.Join(base, "caller-durable")
		t.Setenv("YOLO_DURABLE_DIR", callerDurable)
		t.Setenv("TILLR_REPO_ROOT", "")

		req := run.Request{
			RunID:      "run-lane-env-1",
			ItemID:     "item-1",
			LaneID:     "lane-a",
			Backend:    "command",
			WorkingDir: "worktree",
			Command:    []string{"/bin/sh", "-c", "env"},
		}
		if _, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, Now: time.Now()}); err != nil {
			t.Fatalf("Exec: %v", err)
		}
		body, err := os.ReadFile(filepath.Join(laneRoot, req.LaneID, req.RunID+".log"))
		if err != nil {
			t.Fatal(err)
		}
		env := map[string]string{}
		for _, line := range strings.Split(string(body), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				env[k] = v
			}
		}
		wantShared := filepath.Join(callerDurable, "shared")
		if env["SHARED_DURABLE_DIR"] != wantShared {
			t.Fatalf("SHARED_DURABLE_DIR = %q, want %q", env["SHARED_DURABLE_DIR"], wantShared)
		}
		if env["REPO_TOOL_MODE"] != "shared" {
			t.Fatalf("REPO_TOOL_MODE = %q, want shared", env["REPO_TOOL_MODE"])
		}
		wantScratch := run.ScratchDir(filepath.Join(laneRoot, req.LaneID), req.RunID)
		if env["YOLO_DURABLE_DIR"] != wantScratch {
			t.Fatalf("YOLO_DURABLE_DIR = %q, want isolated %q", env["YOLO_DURABLE_DIR"], wantScratch)
		}
		if _, leaked := env["CANDIDATE_ONLY"]; leaked {
			t.Fatalf("unlanded candidate .tillr.toml leaked CANDIDATE_ONLY=%q", env["CANDIDATE_ONLY"])
		}
	})

	t.Run("unset caller var strips inherited target key and uses :-fallback", func(t *testing.T) {
		base := scratch(t)
		repoRoot := filepath.Join(base, "repo")
		laneRoot := filepath.Join(repoRoot, ".tillr", "lanes")
		if err := os.MkdirAll(filepath.Join(laneRoot, "lane-b", "worktree"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repoRoot, ".tillr.toml"), []byte(`
[lanes.env]
SHARED_DURABLE_DIR = "${CALLER_MISSING_SRC}/shared"
FALLBACK_VAR = "${CALLER_MISSING_SRC:-fallback}"
`), 0o644); err != nil {
			t.Fatal(err)
		}
		s, err := store.InitFixture(ctx, filepath.Join(base, "fixture.sqlite3"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		t.Setenv("TILLR_REPO_ROOT", repoRoot)
		t.Setenv("SHARED_DURABLE_DIR", "/stale/inherited")

		req := run.Request{
			RunID:      "run-lane-env-unset",
			ItemID:     "item-unset",
			LaneID:     "lane-b",
			Backend:    "command",
			WorkingDir: "worktree",
			Command:    []string{"/bin/sh", "-c", "env"},
		}
		if _, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, Now: time.Now()}); err != nil {
			t.Fatalf("Exec: %v", err)
		}
		body, err := os.ReadFile(filepath.Join(laneRoot, req.LaneID, req.RunID+".log"))
		if err != nil {
			t.Fatal(err)
		}
		env := map[string]string{}
		for _, line := range strings.Split(string(body), "\n") {
			if k, v, ok := strings.Cut(line, "="); ok {
				env[k] = v
			}
		}
		if val, exists := env["SHARED_DURABLE_DIR"]; exists {
			t.Fatalf("SHARED_DURABLE_DIR = %q, want omitted & stripped when source unset", val)
		}
		if env["FALLBACK_VAR"] != "fallback" {
			t.Fatalf("FALLBACK_VAR = %q, want fallback", env["FALLBACK_VAR"])
		}
	})

	t.Run("invalid trunk [lanes.env] fails with Externalf exit 4 before claimLane", func(t *testing.T) {
		base := scratch(t)
		repoRoot := filepath.Join(base, "repo")
		laneRoot := filepath.Join(repoRoot, ".tillr", "lanes")
		if err := os.MkdirAll(filepath.Join(laneRoot, "lane-c", "worktree"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repoRoot, ".tillr.toml"), []byte(`
[lanes.env]
YOLO_DURABLE_DIR = "/bad/override"
`), 0o644); err != nil {
			t.Fatal(err)
		}
		s, err := store.InitFixture(ctx, filepath.Join(base, "fixture.sqlite3"))
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()

		t.Setenv("TILLR_REPO_ROOT", repoRoot)
		req := run.Request{
			RunID:      "run-lane-env-bad",
			ItemID:     "item-bad",
			LaneID:     "lane-c",
			Backend:    "command",
			WorkingDir: "worktree",
			Command:    []string{"/bin/sh", "-c", "true"},
		}
		_, err = run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, Now: time.Now()})
		if err == nil {
			t.Fatal("Exec succeeded on forbidden [lanes.env], want Externalf exit 4")
		}
		if code := run.ExitCode(err); code != 4 {
			t.Fatalf("ExitCode = %d (%v), want 4", code, err)
		}
		if !strings.Contains(err.Error(), "lanes.env.YOLO_DURABLE_DIR") {
			t.Fatalf("error = %q, want lanes.env.YOLO_DURABLE_DIR", err.Error())
		}
		var laneCount int
		if err := s.ReadTx(ctx, func(rd *store.Reader) error {
			return rd.QueryRow("SELECT COUNT(*) FROM lanes").Scan(&laneCount)
		}); err != nil {
			t.Fatal(err)
		}
		if laneCount != 0 {
			t.Fatalf("lanes row count = %d, want 0 (must fail before claimLane)", laneCount)
		}
	})
}

func TestExecRequestEnsuresTrimpath(t *testing.T) {
	for _, tc := range []struct {
		name         string
		goflags      string
		trimpathEnv  string
		wantGoFlags  string
		wantContains bool
	}{
		{"default", "", "", "-trimpath", true},
		{"preserves-existing", "-mod=mod", "", "-mod=mod -trimpath", true},
		{"opt-out-env", "-mod=mod", "0", "-mod=mod", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			dir := scratch(t)
			s, err := store.InitFixture(ctx, filepath.Join(dir, "fixture.sqlite3"))
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			t.Setenv("GOFLAGS", tc.goflags)
			t.Setenv("TILLR_GATE_TRIMPATH", tc.trimpathEnv)
			req := run.Request{
				RunID:      "run-trimpath-" + tc.name,
				ItemID:     "item-trimpath",
				LaneID:     "lane-trimpath",
				Backend:    "command",
				WorkingDir: "worktree",
				Command:    []string{"/bin/sh", "-c", "printf 'GOFLAGS=%s\\n' \"${GOFLAGS:-}\""},
			}
			laneRoot := filepath.Join(dir, "lanes")
			if _, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, Now: time.Now()}); err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(filepath.Join(laneRoot, req.LaneID, req.RunID+".log"))
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			for _, line := range strings.Split(string(body), "\n") {
				if v, ok := strings.CutPrefix(line, "GOFLAGS="); ok {
					got = v
				}
			}
			if got != tc.wantGoFlags {
				t.Fatalf("child GOFLAGS = %q, want %q", got, tc.wantGoFlags)
			}
		})
	}
}

func TestOutputsAndInputsFollowRepoRootWhenStoreAndLaneRootAreIsolated(t *testing.T) {
	ctx := context.Background()
	base := t.TempDir()
	repoRoot := filepath.Join(base, "workspace")
	isolatedDir := filepath.Join(base, ".tillr-research")
	laneRoot := filepath.Join(isolatedDir, "lanes")
	if err := os.MkdirAll(filepath.Join(laneRoot, "lane-a", "worktree"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(isolatedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, filepath.Join(isolatedDir, "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	runID := "run-isolated-outputs"
	wantOutputs := filepath.Join(repoRoot, ".tillr", "loop", runID, "artifacts")
	wantInputs := filepath.Join(repoRoot, ".tillr", "loop", runID, "inputs.json")
	if err := os.MkdirAll(filepath.Dir(wantInputs), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wantInputs, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	t.Setenv("TILLR_REPO_ROOT", repoRoot)
	req := run.Request{
		ItemID:     "item-a",
		RunID:      runID,
		LaneID:     "lane-a",
		WorkingDir: "worktree",
		Backend:    "native",
		Command:    []string{"/bin/sh", "-c", "env"},
	}
	if _, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(laneRoot, req.LaneID, req.RunID+".log"))
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, line := range strings.Split(string(body), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			env[k] = v
		}
	}
	if env["TILLR_OUTPUTS_DIR"] != wantOutputs {
		t.Fatalf("TILLR_OUTPUTS_DIR = %q, want %q", env["TILLR_OUTPUTS_DIR"], wantOutputs)
	}
	if env["TILLR_INPUTS_FILE"] != wantInputs {
		t.Fatalf("TILLR_INPUTS_FILE = %q, want %q", env["TILLR_INPUTS_FILE"], wantInputs)
	}
}

func TestExecDefaultsGOMAXPROCSAndWiresSccache(t *testing.T) {
	ctx := context.Background()
	dir := scratch(t)
	s, err := store.InitFixture(ctx, filepath.Join(dir, "fixture.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	laneRoot := filepath.Join(dir, "lanes")
	workDir := filepath.Join(laneRoot, "lane-rust", "worktree")
	if err := os.MkdirAll(workDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workDir, "Cargo.toml"), []byte("[package]\nname=\"demo\"\nversion=\"0.1.0\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fakeBin := filepath.Join(dir, "bin")
	if err := os.MkdirAll(fakeBin, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeSccache := filepath.Join(fakeBin, "sccache")
	if err := os.WriteFile(fakeSccache, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("GOMAXPROCS", "")
	t.Setenv("RUSTC_WRAPPER", "")
	t.Setenv("SCCACHE_DIR", "")
	t.Setenv("PATH", fakeBin+string(os.PathListSeparator)+os.Getenv("PATH"))

	req := run.Request{
		RunID:      "run-env-defaults",
		ItemID:     "item-env-defaults",
		LaneID:     "lane-rust",
		Backend:    "command",
		WorkingDir: "worktree",
		Command:    []string{"/bin/sh", "-c", "printf 'GOMAXPROCS=%s\nRUSTC_WRAPPER=%s\nSCCACHE_DIR=%s\n' \"${GOMAXPROCS:-}\" \"${RUSTC_WRAPPER:-}\" \"${SCCACHE_DIR:-}\""},
	}
	if _, err := run.Exec(ctx, s, req, run.ExecOptions{LaneRoot: laneRoot, Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(laneRoot, req.LaneID, req.RunID+".log"))
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, line := range strings.Split(string(body), "\n") {
		if k, v, ok := strings.Cut(line, "="); ok {
			env[k] = v
		}
	}
	if env["GOMAXPROCS"] != "2" {
		t.Fatalf("child GOMAXPROCS = %q, want 2", env["GOMAXPROCS"])
	}
	if env["RUSTC_WRAPPER"] != fakeSccache {
		t.Fatalf("child RUSTC_WRAPPER = %q, want %q", env["RUSTC_WRAPPER"], fakeSccache)
	}
	wantSccacheDir := filepath.Join(laneRoot, ".caches", "sccache")
	if env["SCCACHE_DIR"] != wantSccacheDir {
		t.Fatalf("child SCCACHE_DIR = %q, want %q", env["SCCACHE_DIR"], wantSccacheDir)
	}
}
