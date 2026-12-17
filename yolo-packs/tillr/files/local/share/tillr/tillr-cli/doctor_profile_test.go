package main_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// runDoctorWithConfigDir runs the doctor wrapper with TILLR_CONFIG_DIR pointing at configDir,
// so per-user profile lookup never touches the real home directory.
func runDoctorWithConfigDir(t *testing.T, configDir string, args ...string) (int, string, string) {
	t.Helper()
	cmd := exec.Command(wrapperBin.Path(t), append([]string{"doctor"}, args...)...)
	cmd.Env = append(os.Environ(), "TILLR_CONFIG_DIR="+configDir)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return 0, stdout.String(), stderr.String()
	}
	exit, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("run doctor: %v", err)
	}
	return exit.ExitCode(), stdout.String(), stderr.String()
}

// removeRepoPolicy deletes the fixture's repo-local config/tillr/backend-policy.json so doctor
// must find its policy elsewhere.
func removeRepoPolicy(t *testing.T, root string) {
	t.Helper()
	if err := os.Remove(filepath.Join(root, "config", "tillr", "backend-policy.json")); err != nil {
		t.Fatal(err)
	}
}

// writeUserProfile writes a per-user profile file that names the fixture's adapter.
func writeUserProfile(t *testing.T, configDir, name string) string {
	t.Helper()
	if err := os.MkdirAll(configDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body := `{
  "default_backend": "fixture",
  "seats": {"build": "fixture"},
  "backends": {
    "fixture": {
      "adapter": "bin/run-fixture",
      "model": "example/model"
    }
  }
}`
	path := filepath.Join(configDir, "backend-policy."+name+".json")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDoctorProfileFlagLoadsNamedUserProfile(t *testing.T) {
	t.Parallel()
	root := buildDoctorFixture(t)
	removeRepoPolicy(t, root)
	configDir := filepath.Join(t.TempDir(), "tillr")
	profilePath := writeUserProfile(t, configDir, "copilot-floor")
	briefPath := filepath.Join(root, "brief-template.md")

	code, stdout, stderr := runDoctorWithConfigDir(t, configDir, "--root", root, "--brief-template", briefPath, "--profile", "copilot-floor")
	if code != 0 {
		t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
	}
	lines := doctorLines(t, stdout)
	want := "ok   policy: " + profilePath + " (1 backend(s), all adapters executable)"
	if len(lines) < 3 || lines[2] != want {
		t.Fatalf("policy line = %q, want %q\n%s", lines[2:3], want, stdout)
	}
}

func TestDoctorProfileFlagRefusesInvalidAndConflictingInput(t *testing.T) {
	t.Parallel()
	root := buildDoctorFixture(t)
	configDir := filepath.Join(t.TempDir(), "tillr")

	code, stdout, stderr := runDoctorWithConfigDir(t, configDir, "--root", root, "--profile", "Bad/Name")
	if code != 2 || stdout != "" || !strings.Contains(stderr, "invalid profile name") {
		t.Errorf("invalid name: exit=%d stdout=%q stderr=%q, want exit 2 naming the invalid profile name", code, stdout, stderr)
	}

	code, stdout, stderr = runDoctorWithConfigDir(t, configDir, "--root", root, "--profile", "copilot-floor", "--policy", filepath.Join(root, "config", "tillr", "backend-policy.json"))
	if code != 2 || stdout != "" || !strings.Contains(stderr, "mutually exclusive") {
		t.Errorf("--policy with --profile: exit=%d stdout=%q stderr=%q, want exit 2 mutually exclusive", code, stdout, stderr)
	}
}

func TestDoctorFallsBackToUserProfileWhenRepoPolicyAbsent(t *testing.T) {
	t.Parallel()

	t.Run("sole profile", func(t *testing.T) {
		t.Parallel()
		root := buildDoctorFixture(t)
		removeRepoPolicy(t, root)
		configDir := filepath.Join(t.TempDir(), "tillr")
		profilePath := writeUserProfile(t, configDir, "copilot-floor")
		briefPath := filepath.Join(root, "brief-template.md")

		code, stdout, stderr := runDoctorWithConfigDir(t, configDir, "--root", root, "--brief-template", briefPath)
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "ok   policy: "+profilePath+" ") {
			t.Errorf("stdout = %q, want policy resolved to %s", stdout, profilePath)
		}
	})

	t.Run("drain.json names the profile", func(t *testing.T) {
		t.Parallel()
		root := buildDoctorFixture(t)
		removeRepoPolicy(t, root)
		configDir := filepath.Join(t.TempDir(), "tillr")
		writeUserProfile(t, configDir, "alpha")
		betaPath := writeUserProfile(t, configDir, "beta")
		if err := os.WriteFile(filepath.Join(configDir, "drain.json"), []byte(`{"profile": "beta"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		briefPath := filepath.Join(root, "brief-template.md")

		code, stdout, stderr := runDoctorWithConfigDir(t, configDir, "--root", root, "--brief-template", briefPath)
		if code != 0 {
			t.Fatalf("exit code = %d, want 0 (stdout=%q stderr=%q)", code, stdout, stderr)
		}
		if !strings.Contains(stdout, "ok   policy: "+betaPath+" ") {
			t.Errorf("stdout = %q, want policy resolved to %s", stdout, betaPath)
		}
	})

	t.Run("ambiguous profiles keep the repo-local refusal", func(t *testing.T) {
		t.Parallel()
		root := buildDoctorFixture(t)
		removeRepoPolicy(t, root)
		configDir := filepath.Join(t.TempDir(), "tillr")
		writeUserProfile(t, configDir, "alpha")
		writeUserProfile(t, configDir, "beta")

		code, stdout, _ := runDoctorWithConfigDir(t, configDir, "--root", root)
		if code != 1 || !strings.Contains(stdout, "FAIL policy: "+filepath.Join(root, "config", "tillr", "backend-policy.json")) {
			t.Errorf("exit=%d stdout=%q, want exit 1 with repo-local policy FAIL", code, stdout)
		}
	})
}
