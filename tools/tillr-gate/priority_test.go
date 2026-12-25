package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/testbin"
)

func TestGatePriorityPolicyDefaultsAndOverrides(t *testing.T) {
	t.Run("defaults to nice 10 and best-effort lowest io", func(t *testing.T) {
		t.Setenv(gateNiceEnv, "")
		t.Setenv(procgroup.SubprocessNiceEnv, "")
		t.Setenv(gateIONiceEnv, "")
		t.Setenv(procgroup.SubprocessIONiceEnv, "")

		pol := gatePriorityPolicy()
		if pol.NiceDisabled || pol.NiceLevel != 10 {
			t.Fatalf("Nice = (%d, disabled=%v), want (10, false)", pol.NiceLevel, pol.NiceDisabled)
		}
		if pol.IONiceClass != procgroup.IONiceClassBestEffort || pol.IONiceLevel != 7 {
			t.Fatalf("IONice = (%d, %d), want (2, 7)", pol.IONiceClass, pol.IONiceLevel)
		}
	})

	t.Run("env overrides disable nice and ionice", func(t *testing.T) {
		t.Setenv(gateNiceEnv, "off")
		t.Setenv(gateIONiceEnv, "off")

		pol := gatePriorityPolicy()
		if !pol.NiceDisabled {
			t.Fatalf("NiceDisabled = false, want true")
		}
		if pol.IONiceClass != procgroup.IONiceClassOff {
			t.Fatalf("IONiceClass = %d, want 0", pol.IONiceClass)
		}
	})

	t.Run("TILLR_GATE_NICE overrides TILLR_SUBPROCESS_NICE", func(t *testing.T) {
		t.Setenv(gateNiceEnv, "15")
		t.Setenv(procgroup.SubprocessNiceEnv, "5")

		pol := gatePriorityPolicy()
		if pol.NiceDisabled || pol.NiceLevel != 15 {
			t.Fatalf("Nice = (%d, disabled=%v), want (15, false)", pol.NiceLevel, pol.NiceDisabled)
		}
	})
}

func TestHeavyGatePriorityPreservesInheritedNiceTarget(t *testing.T) {
	t.Setenv(gateNiceEnv, "")
	t.Setenv(procgroup.SubprocessNiceEnv, "")

	if got := effectiveGatePriorityPolicy(5, true); got.NiceDisabled || got.NiceLevel != 5 {
		t.Fatalf("heavy inherited nice = (%d, disabled=%v), want (5, false)", got.NiceLevel, got.NiceDisabled)
	}
	if got := effectiveGatePriorityPolicy(5, false); got.NiceDisabled || got.NiceLevel != 10 {
		t.Fatalf("ordinary inherited nice = (%d, disabled=%v), want default (10, false)", got.NiceLevel, got.NiceDisabled)
	}

	t.Setenv(gateNiceEnv, "15")
	if got := effectiveGatePriorityPolicy(5, true); got.NiceDisabled || got.NiceLevel != 15 {
		t.Fatalf("explicit heavy nice = (%d, disabled=%v), want override (15, false)", got.NiceLevel, got.NiceDisabled)
	}
}

func TestShouldLowerGateProcessPriority(t *testing.T) {
	t.Parallel()
	for _, face := range []string{"run", "checks", "change-gate", "tree-check", "shadow", "shards", "go-affected"} {
		if !shouldLowerGateProcessPriority(face) {
			t.Errorf("shouldLowerGateProcessPriority(%q) = false, want true", face)
		}
	}
	for _, face := range []string{"plan", "change", "classify", "enable", "forget"} {
		if shouldLowerGateProcessPriority(face) {
			t.Errorf("shouldLowerGateProcessPriority(%q) = true, want false", face)
		}
	}
}

func TestGateRunLowersSubprocessNiceByDefaultAndRespectsOptOut(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("live nice check via /proc/self/stat is Linux-specific")
	}
	t.Setenv("TILLR_HEAVY_LOCK_FD", "")
	baseNice := procgroup.CurrentProcessNice()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	bin := testbin.New("tillr-gate", wd, ".").Path(t)
	root := t.TempDir()

	// Gate lowers the check PID after Start. Poll that PID's nice value rather
	// than forking a separate `nice` process that can inherit the old value.
	const readCheckNice = `
output=$1
want=$2
i=0
while :; do
	IFS= read -r stat < "/proc/$$/stat" || exit 1
	# Drop pid and (comm); nice is field 19 of the original record.
	set -- ${stat##*) }
	ni=${17}
	if [ "$ni" -ge "$want" ] || [ "$i" -ge 100 ]; then
		printf '%s\n' "$ni" > "$output"
		exit
	fi
	i=$((i + 1))
	sleep 0.02
done`
	runWithEnv := func(t *testing.T, wantNice int, extraEnv ...string) int {
		t.Helper()
		dir := t.TempDir()
		outPath := filepath.Join(dir, "nice.txt")
		planPath := filepath.Join(dir, "plan.json")
		verdictPath := filepath.Join(dir, "verdict.json")
		planRaw, err := json.Marshal(map[string]any{
			"record_version": 1,
			"kind":           "gate.plan",
			"id":             "p-nice-1",
			"producer":       map[string]string{"system": "tillr", "utility": "gate", "version": "0.1.0"},
			"created_at":     "2026-11-10T00:00:00Z",
			"payload": map[string]any{
				"plan_id":         "p-nice-1",
				"base_sha":        "abc",
				"tree_sha":        "def",
				"registry_digest": "d-1",
				"checks": []map[string]any{
					{
						"check_id":   "nice-check",
						"tier":       "fast",
						"budget_ms":  10000,
						"timeout_ms": 10000,
						"command":    []string{"/bin/sh", "-c", readCheckNice, "nice-check", outPath, strconv.Itoa(wantNice)},
					},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(planPath, planRaw, 0o644); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(bin, "run", "--input", planPath, "--worktree", root, "--output", verdictPath)
		cmd.Env = append(os.Environ(), extraEnv...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("tillr-gate run failed: %v\n%s", err, out)
		}
		raw, err := os.ReadFile(outPath)
		if err != nil {
			t.Fatal(err)
		}
		got, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil {
			t.Fatalf("parse nice output %q: %v", string(raw), err)
		}
		return got
	}

	wantDefault := procgroup.ClampNice(max(baseNice, 10))
	gotDefault := runWithEnv(t, wantDefault, gateNiceEnv+"=", procgroup.SubprocessNiceEnv+"=")
	if gotDefault != wantDefault {
		t.Fatalf("default gate check nice = %d, want %d", gotDefault, wantDefault)
	}

	wantCustom := procgroup.ClampNice(max(baseNice, 15))
	gotCustom := runWithEnv(t, wantCustom, gateNiceEnv+"=15")
	if gotCustom != wantCustom {
		t.Fatalf("custom gate check nice = %d, want %d", gotCustom, wantCustom)
	}

	gotOff := runWithEnv(t, baseNice, gateNiceEnv+"=off")
	if gotOff != baseNice {
		t.Fatalf("opt-out gate check nice = %d, want inherited %d", gotOff, baseNice)
	}
}
