package run

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stagedMechanicShims(t *testing.T, seat string) (repoRoot, storeDir string, env []string) {
	t.Helper()
	baseDir := t.TempDir()
	durable := filepath.Join(baseDir, "scratch")
	logDir := filepath.Join(baseDir, "loop")
	realBin := filepath.Join(baseDir, "realbin")
	repoRoot = filepath.Join(baseDir, "repo")
	storeDir = filepath.Join(repoRoot, ".tillr")
	for _, d := range []string{durable, realBin, repoRoot, storeDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Stub real executables so forwarded commands succeed cleanly.
	for _, tool := range []string{
		"gh", "git", "sqlite3", "tillr", "tillr-gate", "tillr-item", "tillr-drain", "tillr-view", "tillr-store", "tillr-watch", "tillr-trace",
	} {
		script := "#!/bin/sh\necho \"forwarded:$0:$*\"\n"
		if tool == "git" {
			// Real git may be needed for rev-parse if called; stub suffices for non-landing check.
			script = "#!/bin/sh\necho \"forwarded:git:$*\"\n"
		}
		if err := os.WriteFile(filepath.Join(realBin, tool), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	baseEnv := []string{
		"PATH=" + realBin + ":/usr/bin:/bin",
		"HOME=" + baseDir,
		"TILLR_RUN_ID=run-mech-1",
		"TILLR_LANE_ID=lane-mech-1",
		"TILLR_ITEM_ID=item-mech-1",
	}
	env, err := InstallLaneShims(LaneShimSpec{
		DurableDir:  durable,
		RepoRoot:    repoRoot,
		LaneRoot:    filepath.Join(storeDir, "lanes"),
		TargetDir:   repoRoot,
		StoreDir:    storeDir,
		ExecID:      "exec-mech-1",
		LogDir:      logDir,
		Seat:        seat,
		TillrRunBin: internalTillrRunBin.Path(t),
	}, baseEnv)
	if err != nil {
		t.Fatal(err)
	}
	return repoRoot, storeDir, env
}

func TestInstallLaneShimsPinsSeatInConfigEnv(t *testing.T) {
	for _, seat := range []string{"", "build", "mechanic"} {
		baseDir := t.TempDir()
		durable := filepath.Join(baseDir, "scratch")
		env, err := InstallLaneShims(LaneShimSpec{
			DurableDir: durable,
			ExecID:     "exec-seat",
			Seat:       seat,
		}, []string{"PATH=/usr/bin:/bin"})
		if err != nil {
			t.Fatal(err)
		}
		cfgPath := filepath.Join(canonicalPath(durable), "shims", "config.env")
		info, err := os.Stat(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o444 {
			t.Fatalf("config.env mode = %v, want 0444", info.Mode().Perm())
		}
		data, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatal(err)
		}
		want := "export TILLR_SEAT='" + seat + "'"
		if !strings.Contains(string(data), want) {
			t.Fatalf("config.env missing %q:\n%s", want, data)
		}
		// Even if the caller tries to spoof TILLR_SEAT=mechanic in shell env, sourcing
		// lane-bash-env.sh resets TILLR_SEAT to the pinned config.env value.
		if seat != "mechanic" {
			out, _, code := runIn(t, env, []string{"TILLR_SEAT=mechanic"}, "bash", "-c", `printf '%s' "$TILLR_SEAT"`)
			if code != 0 || out != seat {
				t.Fatalf("spoofed TILLR_SEAT under bash -c = (%q, code=%d), want %q", out, code, seat)
			}
		}
	}
}

func TestMechanicShimsRefuseAcrossBashAndSh(t *testing.T) {
	repoRoot, storeDir, env := stagedMechanicShims(t, "mechanic")
	liveDB := filepath.Join(storeDir, "state.db")

	refused := []struct {
		name string
		cmd  string
	}{
		{"gh pr create", "gh pr create --title x --body y"},
		{"gh issue create", "gh issue create --title x"},
		{"gh release create", "gh release create v1.0"},
		{"gh repo delete", "gh repo delete owner/repo"},
		{"gh api POST", "gh api -X POST /repos/a/b/issues"},
		{"gh api field implicit POST", "gh api -f title=hi /repos/a/b/issues"},
		{"git commit --no-verify", "git commit --no-verify -m msg"},
		{"git commit -n", "git commit -n -m msg"},
		{"git -c core.hooksPath", "git -c core.hooksPath=/tmp/hooks status"},
		{"git config core.hooksPath", "git config core.hooksPath /tmp/hooks"},
		{"git push", "git push origin main"},
		{"git remote set-url", "git remote set-url origin https://example.com/r.git"},
		{"sqlite3 live store", "sqlite3 " + liveDB + " 'SELECT 1'"},
		{"tillr-gate enable", "tillr-gate --root " + repoRoot + " enable"},
		{"tillr item state", "tillr --root " + repoRoot + " item state item-1 done"},
		{"tillr item apply", "tillr --root " + repoRoot + " item apply --input x.json"},
		{"tillr item dep --remove", "tillr --root " + repoRoot + " item dep item-1 --remove item-2"},
		{"tillr drain loop", "tillr --root " + repoRoot + " drain loop"},
		{"tillr-drain set-aside", "tillr-drain --root " + repoRoot + " set-aside --item item-1 --run run-1"},
		{"tillr drain clear-fault", "tillr --root " + repoRoot + " drain clear-fault --item item-1"},
		{"tillr-drain retry", "tillr-drain --root " + repoRoot + " retry --item item-1 --run run-1"},
	}

	// Even with bypass env vars set, every mechanic prohibition must stay refused.
	bypassEnv := []string{
		"TILLR_SHIM_BYPASS_GH_GH_WRITE=trying to bypass",
		"TILLR_SHIM_BYPASS_GIT_NO_VERIFY=trying to bypass",
		"TILLR_SHIM_BYPASS_GIT_HOOKS_BYPASS=trying to bypass",
		"TILLR_SHIM_BYPASS_SQLITE3_LIVE_STORE=trying to bypass",
		"TILLR_SHIM_BYPASS_TILLR_LIVE_STORE=trying to bypass",
		"TILLR_SHIM_BYPASS_TILLR_GATE_LIVE_STORE=trying to bypass",
	}

	for _, shell := range []string{"bash", "/bin/sh"} {
		for _, tc := range refused {
			t.Run(shell+"/"+tc.name, func(t *testing.T) {
				_, stderr, code := runIn(t, env, bypassEnv, shell, "-c", tc.cmd)
				if code == 0 {
					t.Fatalf("%s -c %q unexpectedly succeeded (expected refusal)", shell, tc.cmd)
				}
				if !strings.Contains(stderr, "tillr-shim") {
					t.Fatalf("%s -c %q stderr = %q, want tillr-shim refusal", shell, tc.cmd, stderr)
				}
			})
		}
	}
}

func TestMechanicShimsAllowMediatedAndReadOnlyFaces(t *testing.T) {
	repoRoot, _, env := stagedMechanicShims(t, "mechanic")

	allowed := []string{
		"gh pr view 1",
		"gh issue list",
		"gh api -X GET /repos/a/b",
		"tillr --root " + repoRoot + " drain why",
		"tillr --root " + repoRoot + " drain mechanic-logs --item x",
		"tillr --root " + repoRoot + " drain mechanic-suite --item x",
		"tillr --root " + repoRoot + " drain mechanic-revert --landing abc",
		"tillr --root " + repoRoot + " drain mechanic-pause --target-check c --until-item i --reason r",
		"tillr --root " + repoRoot + " drain split --item x",
		"tillr --root " + repoRoot + " drain split-call --by mechanic",
		"tillr --root " + repoRoot + " drain restart --role drain --by mechanic --reason r",
		"tillr-drain --root " + repoRoot + " restage-lane --item item-1 --run run-1",
		"tillr-drain --root " + repoRoot + " restage-lane --item item-1 --run run-1 --head abc --item-base def --trunk 123 --why r --by mechanic",
		"tillr --root " + repoRoot + " drain restage-lane --item item-1 --run run-1 --by mechanic",
		"tillr --root " + repoRoot + " item show --item x",
		"tillr --root " + repoRoot + " item request --filed-by mechanic --dedup-key k",
		"tillr --root " + repoRoot + " item dep item-1 --add item-2",
		"tillr --root " + repoRoot + " view waiting",
		"tillr --root " + repoRoot + " store events",
	}

	for _, shell := range []string{"bash", "/bin/sh"} {
		for _, cmd := range allowed {
			stdout, stderr, code := runIn(t, env, nil, shell, "-c", cmd)
			if code != 0 {
				t.Fatalf("%s -c %q failed (code=%d): stderr=%q stdout=%q", shell, cmd, code, stderr, stdout)
			}
			if !strings.Contains(stdout, "forwarded:") {
				t.Fatalf("%s -c %q did not forward: stdout=%q", shell, cmd, stdout)
			}
		}
	}
}

func TestTriageShimsAllowRecordTriageAndRefuseMutations(t *testing.T) {
	repoRoot, storeDir, env := stagedMechanicShims(t, "triage")
	liveDB := filepath.Join(storeDir, "state.db")

	allowed := []string{
		"tillr watch record-triage --store " + liveDB + " alrt-1",
		"tillr-watch record-triage --store " + liveDB + " alrt-1",
		"tillr item request --store " + liveDB + " --title x",
		"tillr store events --store " + liveDB,
		"tillr item list --store " + liveDB,
		"tillr view status --root " + repoRoot,
	}
	for _, shell := range []string{"bash", "/bin/sh"} {
		for _, cmd := range allowed {
			stdout, stderr, code := runIn(t, env, nil, shell, "-c", cmd)
			if code != 0 {
				t.Fatalf("%s -c %q failed (code=%d): stderr=%q stdout=%q", shell, cmd, code, stderr, stdout)
			}
			if !strings.Contains(stdout, "forwarded:") {
				t.Fatalf("%s -c %q did not forward: stdout=%q", shell, cmd, stdout)
			}
		}
	}

	refused := []string{
		"tillr item close --store " + liveDB + " item-1",
		"tillr drain pause --store " + liveDB,
		"tillr view serve --root " + repoRoot,
	}
	for _, shell := range []string{"bash", "/bin/sh"} {
		for _, cmd := range refused {
			_, stderr, code := runIn(t, env, nil, shell, "-c", cmd)
			if code != 1 {
				t.Fatalf("%s -c %q exited %d, want 1", shell, cmd, code)
			}
			if !strings.Contains(stderr, "tillr-shim") || !strings.Contains(stderr, "triage-live-store") {
				t.Fatalf("%s -c %q stderr = %q, want tillr-shim triage-live-store refusal", shell, cmd, stderr)
			}
		}
	}
}
