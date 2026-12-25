package main_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestRunAgyIsolatesHome(t *testing.T) {
	adapter, err := filepath.Abs(filepath.Join("backends", "agy", "run-agy"))
	if err != nil {
		t.Fatal(err)
	}

	runCase := func(t *testing.T, extraEnv ...string) (origHome, capturedHome, capturedYOLO string) {
		t.Helper()
		dir := t.TempDir()
		binDir := filepath.Join(dir, "bin")
		origHome = filepath.Join(dir, "orig-home")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(origHome, ".gemini", "antigravity-cli"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(origHome, ".gemini", "config"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(origHome, ".local", "bin"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(origHome, ".gemini", "antigravity-cli", "antigravity-oauth-token"), []byte("tok"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(origHome, ".gemini", "antigravity-cli", "settings.json"), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(origHome, ".gemini", "antigravity-cli", "conversation_summaries.db"), []byte("sqlite"), 0o644); err != nil {
			t.Fatal(err)
		}

		homeOut := filepath.Join(dir, "agy.home")
		yoloOut := filepath.Join(dir, "agy.yolo")
		writeExecutable(t, filepath.Join(binDir, "agy"), "#!/bin/sh\nprintf '%s' \"$HOME\" > \""+homeOut+"\"\nprintenv YOLO_AGENT_HOME > \""+yoloOut+"\" 2>/dev/null || true\nprintf '{\"status\":\"SUCCESS\"}\\n'\n")

		workDir := filepath.Join(dir, "work")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}
		brief := filepath.Join(dir, "brief.md")
		if err := os.WriteFile(brief, []byte(filledBrief(t, workDir)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "brace-literals"), []byte("0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		baseEnv := testEnv(
			[]string{"YOLO_AGENT_HOME", "YOLO_DURABLE_DIR", "XDG_STATE_HOME", "TILLR_AGY_HOME", "TILLR_RUN_ID", "TILLR_TRACE_DIR", "TILLR_NODE_ENDING_CONTRACT"},
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"HOME="+origHome,
		)
		baseEnv = append(baseEnv, extraEnv...)

		cmd := exec.Command(adapter, "--backend", "agy", "--model", "gemini-flash-low", "--brief", brief)
		cmd.Dir = workDir
		cmd.Env = baseEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("run-agy failed: %v\n%s", err, out)
		}
		rawHome, err := os.ReadFile(homeOut)
		if err != nil {
			t.Fatalf("read homeOut: %v", err)
		}
		rawYOLO, _ := os.ReadFile(yoloOut)
		return origHome, strings.TrimSpace(string(rawHome)), strings.TrimSpace(string(rawYOLO))
	}

	assertIsolatedLayout := func(t *testing.T, workerHome string) {
		t.Helper()
		cliDir := filepath.Join(workerHome, ".gemini", "antigravity-cli")
		info, err := os.Lstat(cliDir)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("expected real directory at %s, got info=%v err=%v", cliDir, info, err)
		}
		for _, wantLink := range []string{
			filepath.Join(cliDir, "antigravity-oauth-token"),
			filepath.Join(cliDir, "settings.json"),
			filepath.Join(workerHome, ".gemini", "config"),
			filepath.Join(workerHome, ".local", "bin"),
		} {
			fi, lerr := os.Lstat(wantLink)
			if lerr != nil || fi.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("expected symlink at %s, got fi=%v err=%v", wantLink, fi, lerr)
			}
		}
		if _, err := os.Lstat(filepath.Join(cliDir, "conversation_summaries.db")); !os.IsNotExist(err) {
			t.Fatalf("conversation_summaries.db must not be symlinked into worker home, err=%v", err)
		}
		if fi, err := os.Lstat(filepath.Join(workerHome, ".local")); err != nil || fi.Mode()&os.ModeSymlink != 0 {
			t.Fatalf(".local must be a real dir (no symlink cycle), got fi=%v err=%v", fi, err)
		}
	}

	t.Run("defaults to XDG state dir under HOME without YOLO env", func(t *testing.T) {
		origHome, gotHome, gotYOLO := runCase(t, "YOLO_AGENT_HOME=stale")
		wantHome := filepath.Join(origHome, ".local", "state", "tillr", "agy-home")
		if gotHome != wantHome {
			t.Fatalf("HOME = %q, want %q", gotHome, wantHome)
		}
		if gotYOLO != "" {
			t.Fatalf("YOLO_AGENT_HOME = %q, want unset", gotYOLO)
		}
		assertIsolatedLayout(t, gotHome)
	})

	t.Run("respects XDG_STATE_HOME", func(t *testing.T) {
		xdgState := t.TempDir()
		_, gotHome, _ := runCase(t, "XDG_STATE_HOME="+xdgState)
		wantHome := filepath.Join(xdgState, "tillr", "agy-home")
		if gotHome != wantHome {
			t.Fatalf("HOME = %q, want %q", gotHome, wantHome)
		}
		assertIsolatedLayout(t, gotHome)
	})

	t.Run("respects TILLR_AGY_HOME override", func(t *testing.T) {
		customHome := filepath.Join(t.TempDir(), "custom-agy-home")
		_, gotHome, _ := runCase(t, "TILLR_AGY_HOME="+customHome)
		if gotHome != customHome {
			t.Fatalf("HOME = %q, want %q", gotHome, customHome)
		}
		assertIsolatedLayout(t, gotHome)
	})

	t.Run("scrubs inherited ANTIGRAVITY_* env vars", func(t *testing.T) {
		dir := t.TempDir()
		binDir := filepath.Join(dir, "bin")
		origHome := filepath.Join(dir, "orig-home")
		workerHome := filepath.Join(dir, "worker-agy-home")
		for _, d := range []string{binDir, filepath.Join(origHome, ".gemini", "antigravity-cli")} {
			if err := os.MkdirAll(d, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		envOut := filepath.Join(dir, "agy.env")
		writeExecutable(t, filepath.Join(binDir, "agy"), "#!/bin/sh\nprintenv | sort > \""+envOut+"\"\nprintf '{\"status\":\"SUCCESS\"}\\n'\n")

		workDir := filepath.Join(dir, "work")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}
		brief := filepath.Join(dir, "brief.md")
		if err := os.WriteFile(brief, []byte(filledBrief(t, workDir)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "brace-literals"), []byte("0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		cmd := exec.Command(adapter, "--backend", "agy", "--model", "gemini-flash-low", "--brief", brief)
		cmd.Dir = workDir
		cmd.Env = testEnv(
			[]string{"YOLO_AGENT_HOME", "YOLO_DURABLE_DIR", "XDG_STATE_HOME", "TILLR_AGY_HOME", "TILLR_RUN_ID", "TILLR_TRACE_DIR", "TILLR_NODE_ENDING_CONTRACT"},
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"HOME="+origHome,
			"TILLR_AGY_HOME="+workerHome,
			"ANTIGRAVITY_APP_DATA_DIR="+filepath.Join(origHome, ".gemini", "antigravity-cli"),
			"ANTIGRAVITY_LS_ADDRESS=localhost:12345",
			"ANTIGRAVITY_CONVERSATION_ID=parent-conv",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("run-agy failed: %v\n%s", err, out)
		}
		rawEnv, err := os.ReadFile(envOut)
		if err != nil {
			t.Fatalf("read envOut: %v", err)
		}
		for _, forbidden := range []string{"ANTIGRAVITY_APP_DATA_DIR=", "ANTIGRAVITY_LS_ADDRESS=", "ANTIGRAVITY_CONVERSATION_ID="} {
			if strings.Contains(string(rawEnv), forbidden) {
				t.Fatalf("expected %s to be scrubbed, got env:\n%s", forbidden, rawEnv)
			}
		}
	})

	t.Run("concurrent launches on fresh agy-home with read-only ctx symlink", func(t *testing.T) {
		dir := t.TempDir()
		binDir := filepath.Join(dir, "bin")
		origHome := filepath.Join(dir, "orig-home")
		roCtx := filepath.Join(dir, "ro-ctx")
		workerHome := filepath.Join(dir, "fresh-agy-home")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(origHome, ".gemini", "antigravity-cli"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(roCtx, 0o555); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(roCtx, 0o755) })
		if err := os.Symlink(roCtx, filepath.Join(origHome, "ctx")); err != nil {
			t.Fatal(err)
		}
		writeExecutable(t, filepath.Join(binDir, "agy"), "#!/bin/sh\nprintf '{\"status\":\"SUCCESS\"}\\n'\n")

		workDir := filepath.Join(dir, "work")
		if err := os.MkdirAll(workDir, 0o755); err != nil {
			t.Fatal(err)
		}
		brief := filepath.Join(dir, "brief.md")
		if err := os.WriteFile(brief, []byte(filledBrief(t, workDir)), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "brace-literals"), []byte("0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "base_sha"), []byte(strings.Repeat("0", 40)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "ending-capability"), []byte("footer\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		env := testEnv(
			[]string{"YOLO_AGENT_HOME", "YOLO_DURABLE_DIR", "XDG_STATE_HOME", "TILLR_AGY_HOME", "TILLR_RUN_ID", "TILLR_TRACE_DIR", "TILLR_NODE_ENDING_CONTRACT"},
			"PATH="+binDir+string(os.PathListSeparator)+os.Getenv("PATH"),
			"HOME="+origHome,
			"TILLR_AGY_HOME="+workerHome,
		)

		const workers = 6
		errs := make(chan error, workers)
		var wg sync.WaitGroup
		for i := 0; i < workers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				cmd := exec.Command(adapter, "--backend", "agy", "--model", "gemini-flash-low", "--brief", brief)
				cmd.Dir = workDir
				cmd.Env = env
				if out, err := cmd.CombinedOutput(); err != nil {
					errs <- err
					t.Logf("worker out: %s", out)
				}
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatalf("concurrent run-agy failed: %v", err)
		}
	})
}
