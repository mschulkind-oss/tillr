package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func shimEnv(t *testing.T, loopDir, runID string, extra ...string) []string {
	t.Helper()
	shimPath, err := filepath.Abs("bash-shim.sh")
	if err != nil {
		t.Fatalf("abs bash-shim.sh: %v", err)
	}
	base := make([]string, 0, len(os.Environ())+5+len(extra))
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "BASH_ENV=") ||
			strings.HasPrefix(kv, "TILLR_TRACE_DIR=") ||
			strings.HasPrefix(kv, "TILLR_RUN_ID=") ||
			strings.HasPrefix(kv, "TILLR_LANE_ID=") ||
			strings.HasPrefix(kv, "TILLR_REPO_ROOT=") ||
			strings.HasPrefix(kv, "TILLR_SEAT_BASH_ENV=") {
			continue
		}
		base = append(base, kv)
	}
	base = append(base,
		"BASH_ENV="+shimPath,
		"TILLR_TRACE_DIR="+loopDir,
		"TILLR_RUN_ID="+runID,
		"TILLR_LANE_ID=lane-1",
	)
	base = append(base, extra...)
	return base
}

func shimRows(t *testing.T, loopDir string) []map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(loopDir, "proc-exec.jsonl"))
	if err != nil {
		t.Fatalf("read proc-exec.jsonl: %v", err)
	}
	var out []map[string]any
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatalf("unmarshal proc-exec row %q: %v", line, err)
		}
		out = append(out, row)
	}
	return out
}

func runBash(t *testing.T, cwd string, env []string, args ...string) cliResult {
	t.Helper()
	cmd := exec.Command("bash", args...)
	if cwd != "" {
		cmd.Dir = cwd
	}
	if env != nil {
		cmd.Env = env
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			code = exitErr.ExitCode()
		} else {
			t.Fatalf("bash %v: %v", args, err)
		}
	}
	return cliResult{code: code, stdout: stdout.String(), stderr: stderr.String()}
}

func TestBashShimRecordsACommandAndKeepsTheExitCode(t *testing.T) {
	work := t.TempDir()
	runID := "run-shim-1"
	store := filepath.Join(work, "shim-repo", ".tillr", "state.db")
	loopDir := filepath.Join(filepath.Dir(store), "loop", runID)
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatalf("mkdir loopDir: %v", err)
	}
	makeStore(t, store, []storeRunSeed{{runID: runID, itemID: "574", laneID: "lane-1"}})

	env := shimEnv(t, loopDir, runID, "TILLR_REPO_ROOT="+testRepoRoot)
	res := runBash(t, testRepoRoot, env, "-c", "cd tools/tillr-store && env false; env echo after")
	if res.code != 0 || res.stdout != "after\n" || res.stderr != "" {
		t.Fatalf("unexpected bash result: %+v", res)
	}

	raw, err := os.ReadFile(filepath.Join(loopDir, "proc-exec.jsonl"))
	if err != nil {
		t.Fatalf("read proc-exec.jsonl: %v", err)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	for i, l := range lines {
		if len(l) >= 2048 {
			t.Fatalf("line %d len = %d >= 2048", i, len(l))
		}
	}
	rows := shimRows(t, loopDir)
	var cmds []string
	for _, r := range rows {
		cmds = append(cmds, r["cmd"].(string))
	}
	wantCmds := []string{"env false", "env echo after"}
	if !slices.Equal(cmds, wantCmds) {
		t.Fatalf("commands = %v, want %v", cmds, wantCmds)
	}
	failed := rows[0]
	if failed["exit_code"] != float64(1) {
		t.Fatalf("failed exit_code = %v, want 1", failed["exit_code"])
	}
	if failed["repo_rel_cwd"] != "tools/tillr-store" {
		t.Fatalf("repo_rel_cwd = %v, want tools/tillr-store", failed["repo_rel_cwd"])
	}
	if failed["cwd"] != filepath.Join(testRepoRoot, "tools/tillr-store") {
		t.Fatalf("cwd = %v, want %s", failed["cwd"], filepath.Join(testRepoRoot, "tools/tillr-store"))
	}
	if failed["run_id"] != runID || failed["lane_id"] != "lane-1" {
		t.Fatalf("run/lane = %v/%v", failed["run_id"], failed["lane_id"])
	}
	if !strings.HasPrefix(failed["span_id"].(string), "sh-") {
		t.Fatalf("span_id = %v", failed["span_id"])
	}

	notADir := filepath.Join(work, "not-a-directory")
	if err := os.WriteFile(notADir, []byte("a file, not a directory\n"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}
	brokenEnv := shimEnv(t, notADir, runID, "TILLR_REPO_ROOT="+testRepoRoot)
	broken := runBash(t, testRepoRoot, brokenEnv, "-c", "echo still-ok; exit 5")
	if broken.code != 5 || broken.stdout != "still-ok\n" || broken.stderr != "" {
		t.Fatalf("broken fail-open result = %+v", broken)
	}
}

func TestShimStampsUTCInAnyHostZone(t *testing.T) {
	work := t.TempDir()
	for _, zone := range []string{"America/New_York", "Asia/Tokyo"} {
		loopDir := filepath.Join(work, "tz-loop-"+strings.ReplaceAll(zone, "/", "-"))
		if err := os.MkdirAll(loopDir, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		before := float64(time.Now().UnixNano()) / 1e9
		// Bash 5+ reads its builtin clock even with EPOCHREALTIME in the
		// environment. Older shells use this sample of the same UTC clock.
		env := shimEnv(t, loopDir, "run-shell-1", "TZ="+zone, fmt.Sprintf("EPOCHREALTIME=%.6f", before))
		res := runBash(t, "", env, "-c", "env true")
		if res.code != 0 {
			t.Fatalf("TZ=%s failed (%d): %s", zone, res.code, res.stderr)
		}
		rows := shimRows(t, loopDir)
		if len(rows) != 1 {
			t.Fatalf("TZ=%s got %d rows, want 1", zone, len(rows))
		}
		ts := rows[0]["ts"].(string)
		if !strings.HasSuffix(ts, "Z") {
			t.Fatalf("TZ=%s ts %q does not end with Z", zone, ts)
		}
		parsed, err := time.Parse("2006-01-02T15:04:05.999999999Z", ts)
		if err != nil {
			t.Fatalf("TZ=%s parse ts %q: %v", zone, ts, err)
		}
		skew := float64(parsed.UnixNano())/1e9 - before
		if math.Abs(skew) >= 5 {
			t.Fatalf("TZ=%s row ts %s is %.0fs from real UTC clock", zone, ts, skew)
		}
	}
}

func TestShimStampIsUTCAcrossTheDateBoundaries(t *testing.T) {
	work := t.TempDir()
	bodyBytes, err := os.ReadFile("bash-shim.sh")
	if err != nil {
		t.Fatalf("read bash-shim.sh: %v", err)
	}
	body := string(bodyBytes)
	start := strings.Index(body, "__tillr_proc_iso() {")
	if start < 0 {
		t.Fatalf("missing __tillr_proc_iso in bash-shim.sh")
	}
	endRel := strings.Index(body[start:], "\n}\n")
	if endRel < 0 {
		t.Fatalf("missing closing brace of __tillr_proc_iso")
	}
	fnBody := body[start : start+endRel+3]

	epochs := []int64{0, 59, 86399, 86400, 951782400, 1709164800, 1709168400, 4102444800, 1794550017}
	var script strings.Builder
	script.WriteString(fnBody)
	for _, ep := range epochs {
		fmt.Fprintf(&script, "__tillr_proc_iso \"%d.500000\"\nprintf \"%%s %%s\\n\" \"%d\" \"$__tillr_proc_ts\"\n", ep, ep)
	}
	scriptPath := filepath.Join(work, "iso-boundaries.sh")
	if err := os.WriteFile(scriptPath, []byte(script.String()), 0o644); err != nil {
		t.Fatalf("write script: %v", err)
	}

	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "BASH_ENV=") {
			env = append(env, kv)
		}
	}
	res := runBash(t, "", env, scriptPath)
	if res.code != 0 {
		t.Fatalf("iso-boundaries.sh failed (%d): %s", res.code, res.stderr)
	}
	lines := strings.Split(strings.TrimSuffix(res.stdout, "\n"), "\n")
	if len(lines) != len(epochs) {
		t.Fatalf("got %d lines, want %d: %v", len(lines), len(epochs), lines)
	}
	for _, line := range lines {
		parts := strings.Fields(line)
		ep, _ := strconv.ParseInt(parts[0], 10, 64)
		stamp := parts[1]
		want := time.Unix(ep, 0).UTC().Format("2006-01-02T15:04:05") + ".500Z"
		if stamp != want {
			t.Fatalf("epoch %d: got %q, want %q", ep, stamp, want)
		}
	}
}

func TestShimScriptKeepsRepeatedCommandsWithoutAClock(t *testing.T) {
	loopDir := t.TempDir()
	script := filepath.Join(loopDir, "repeat.sh")
	// At EOF the DEBUG trap can see the last command again on entry to EXIT.
	// Unlike bash -c, a script file reproduces this even on Bash 5.
	if err := os.WriteFile(script, []byte("unset EPOCHREALTIME\nenv false; env false\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := runBash(t, "", shimEnv(t, loopDir, "run-repeat"), script)
	if res.code != 1 || res.stdout != "" || res.stderr != "" {
		t.Fatalf("script result = %+v", res)
	}
	rows := shimRows(t, loopDir)
	if len(rows) != 2 {
		t.Fatalf("want two failures (unset filtered), got %v", rows)
	}
	for _, row := range rows {
		if row["cmd"] != "env false" || row["exit_code"] != float64(1) || row["ts"] != "" || row["ts_end"] != "" || row["duration_ms"] != nil {
			t.Fatalf("unexpected clockless command: %v", row)
		}
	}
}

func TestShimWritesOneRowPerCommandIncludingTheLast(t *testing.T) {
	work := t.TempDir()
	loopDir := filepath.Join(work, "exitrow-loop")
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	plain := filepath.Join(work, "exitrow-plain.sh")
	_ = os.WriteFile(plain, []byte("set -euo pipefail\nenv echo one\nexit 0\n"), 0o644)
	seven := filepath.Join(work, "exitrow-seven.sh")
	_ = os.WriteFile(seven, []byte("env echo out\nenv echo err >&2\nsh -c 'exit 7'\n"), 0o644)

	ok := runBash(t, "", shimEnv(t, loopDir, "run-shell-1"), plain)
	if ok.code != 0 || ok.stdout != "one\n" || ok.stderr != "" {
		t.Fatalf("plain result = %+v", ok)
	}

	failed := runBash(t, "", shimEnv(t, loopDir, "run-shell-1"), seven)
	if failed.code != 7 || failed.stdout != "out\n" || failed.stderr != "err\n" {
		t.Fatalf("seven result = %+v", failed)
	}

	rows := shimRows(t, loopDir)
	var cmds []string
	var codes []int
	for _, r := range rows {
		cmds = append(cmds, r["cmd"].(string))
		codes = append(codes, int(r["exit_code"].(float64)))
	}
	wantCmds := []string{"env echo one", "env echo out", "env echo err 1>&2", "sh -c 'exit 7'"}
	wantCodes := []int{0, 0, 0, 7}
	if !slices.Equal(cmds, wantCmds) {
		t.Fatalf("cmds = %v, want %v", cmds, wantCmds)
	}
	if !slices.Equal(codes, wantCodes) {
		t.Fatalf("codes = %v, want %v", codes, wantCodes)
	}
}

func TestShimStrictModeAndFunctraceStaySafeAndTraceRealCommands(t *testing.T) {
	work := t.TempDir()
	loopDir := filepath.Join(work, "strict-loop")
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatal(err)
	}

	wrapper := filepath.Join(work, "nix-wrapper.sh")
	wrapperBody := `#!/usr/bin/env bash
set -Eeuo pipefail
strict_wrapper() {
    local required=${1:?}
    printf 'wrapped:%s\n' "$required"
    if false; then
        printf 'unreachable\n'
    fi
}
strict_wrapper "${1:?missing argument}"
bash -c 'set -Eeuo pipefail; printf "nested:%s\n" "${1:?missing nested}"' bash nested
exit 7
`
	if err := os.WriteFile(wrapper, []byte(wrapperBody), 0o755); err != nil {
		t.Fatal(err)
	}

	res := runBash(t, work, shimEnv(t, loopDir, "run-strict"), wrapper, "argument")
	if res.code != 7 {
		t.Fatalf("strict/Nix wrapper exit = %d, want 7; stdout=%q stderr=%q", res.code, res.stdout, res.stderr)
	}
	if res.stdout != "wrapped:argument\nnested:nested\n" {
		t.Fatalf("strict/Nix wrapper stdout = %q", res.stdout)
	}
	if res.stderr != "" {
		t.Fatalf("strict/Nix wrapper stderr = %q, want empty", res.stderr)
	}

	rows := shimRows(t, loopDir)
	var cmds []string
	for _, row := range rows {
		cmds = append(cmds, row["cmd"].(string))
		cmd, _ := row["cmd"].(string)
		if strings.Contains(cmd, "__tillr_proc_") || strings.Contains(cmd, "__TILLR_PROC_") {
			t.Fatalf("shim internals leaked into proc-exec: %v", rows)
		}
	}
	if !slices.Contains(cmds, `strict_wrapper "${1:?missing argument}"`) &&
		!slices.Contains(cmds, "strict_wrapper ${1:?missing argument}") {
		// Keep this test focused on real wrapper work rather than Bash quoting
		// differences across wrapper versions.
		found := false
		for _, cmd := range cmds {
			if strings.Contains(cmd, "strict_wrapper") {
				found = true
			}
		}
		if !found {
			t.Fatalf("missing wrapper command trace: %v", cmds)
		}
	}
	foundNested := false
	for _, cmd := range cmds {
		if strings.Contains(cmd, "nested:") || strings.Contains(cmd, "bash -c") {
			foundNested = true
		}
	}
	if !foundNested {
		t.Fatalf("missing nested shell trace: %v", cmds)
	}

	// A strict shell may observe a negative command inside an if/! and must
	// continue.  The shim's own functions must not turn that negative status
	// into a set -e exit or a reported shim command.
	successDir := filepath.Join(work, "strict-success-loop")
	if err := os.MkdirAll(successDir, 0o755); err != nil {
		t.Fatal(err)
	}
	success := runBash(t, "", shimEnv(t, successDir, "run-strict-success"), "-c",
		`set -Eeuo pipefail
if false; then echo unreachable; fi
printf 'ok:%s\n' "${VALUE:-safe}"
printf 'pipe:%s\n' "$(printf x | cat)"
env true
`)
	if success.code != 0 || success.stdout != "ok:safe\npipe:x\n" || success.stderr != "" {
		t.Fatalf("strict success result = %+v", success)
	}
	for _, row := range shimRows(t, successDir) {
		if strings.Contains(row["cmd"].(string), "__tillr_proc_") {
			t.Fatalf("shim internals traced: %v", row)
		}
	}
}

func TestShimAddsNoTraceLinesToAnXShell(t *testing.T) {
	work := t.TempDir()
	loopDir := filepath.Join(work, "xtrace-loop")
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}

	xtrace := func(script string) cliResult {
		res := runBash(t, "", shimEnv(t, loopDir, "run-shell-1"), "-x", "-c", script)
		if res.code != 0 {
			t.Fatalf("bash -x -c %q failed (%d): %s", script, res.code, res.stderr)
		}
		return res
	}

	one := xtrace("env true")
	two := xtrace("env true; env true")
	oneLines := strings.Split(strings.TrimSuffix(one.stderr, "\n"), "\n")
	twoLines := strings.Split(strings.TrimSuffix(two.stderr, "\n"), "\n")
	if len(twoLines)-len(oneLines) != 1 {
		t.Fatalf("expected 1 extra line in xtrace, got %d vs %d\none:\n%s\ntwo:\n%s",
			len(oneLines), len(twoLines), one.stderr, two.stderr)
	}

	noisy := xtrace("env echo keep-this >&2")
	noisyLines := strings.Split(strings.TrimSuffix(noisy.stderr, "\n"), "\n")
	if noisyLines[len(noisyLines)-1] != "keep-this" {
		t.Fatalf("last line of noisy stderr = %q, want keep-this", noisyLines[len(noisyLines)-1])
	}

	var cmds []string
	for _, r := range shimRows(t, loopDir) {
		cmds = append(cmds, r["cmd"].(string))
	}
	wantCmds := []string{"env true", "env true", "env true", "env echo keep-this 1>&2"}
	if !slices.Equal(cmds, wantCmds) {
		t.Fatalf("cmds = %v, want %v", cmds, wantCmds)
	}
}

func TestBashShimSourcesSeatBashEnv(t *testing.T) {
	work := t.TempDir()
	seatEnv := filepath.Join(work, "seat-bash-env.sh")
	if err := os.WriteFile(seatEnv, []byte("SEAT_ENV_LOADED=yes\nkill() { printf 'triage boundary: kill refused\\n' >&2; return 2; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	shimPath, err := filepath.Abs("bash-shim.sh")
	if err != nil {
		t.Fatal(err)
	}

	// 1. With TILLR_TRACE_DIR unset.
	res := runBash(t, "", []string{
		"BASH_ENV=" + shimPath,
		"TILLR_SEAT_BASH_ENV=" + seatEnv,
	}, "-c", "printf '%s\\n' \"$SEAT_ENV_LOADED\"; kill -0 $$")
	if res.code != 2 || res.stdout != "yes\n" || !strings.Contains(res.stderr, "triage boundary") {
		t.Fatalf("without TILLR_TRACE_DIR: got %+v", res)
	}

	// 2. With TILLR_TRACE_DIR set.
	loopDir := filepath.Join(work, "trace-loop")
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatal(err)
	}
	env := append(shimEnv(t, loopDir, "run-seat-1"), "TILLR_SEAT_BASH_ENV="+seatEnv)
	res = runBash(t, "", env, "-c", "printf '%s\\n' \"$SEAT_ENV_LOADED\"; kill -0 $$")
	if res.code != 2 || res.stdout != "yes\n" || !strings.Contains(res.stderr, "triage boundary") {
		t.Fatalf("with TILLR_TRACE_DIR: got %+v", res)
	}
}

func writeShimLog(t *testing.T, loopDir, runID string, lines ...string) {
	t.Helper()
	dir := filepath.Join(loopDir, runID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "shim-refusals.jsonl"), []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestRefusalsReportsCountsAndBypasses(t *testing.T) {
	loop := t.TempDir()
	writeShimLog(t, loop, "run-a",
		`{"kind":"shim.refusal","run_id":"run-a","lane_id":"l1","item_id":"i1","tool":"git","rule":"shared-ref-write"}`,
		`{"kind":"shim.refusal","run_id":"run-a","lane_id":"l1","item_id":"i1","tool":"git","rule":"shared-ref-write"}`,
		`{"kind":"shim.bypass","run_id":"run-a","lane_id":"l1","item_id":"i1","tool":"git","rule":"shared-ref-write","reason":"scratch ref"}`)
	writeShimLog(t, loop, "run-b",
		`{"kind":"shim.refusal","lane_id":"l2","item_id":"i2","tool":"git","rule":"shared-ref-write"}`,
		`not json`)
	rep := qRefusals(loop, 0)
	if rep.RunsScanned != 2 || len(rep.Refusals) != 1 || rep.Refusals[0].Count != 3 {
		t.Fatalf("report = %+v", rep)
	}
	g := rep.Refusals[0]
	if len(g.Lanes) != 2 || len(g.Runs) != 2 {
		t.Fatalf("group = %+v", g)
	}
	if len(rep.Bypasses) != 1 || rep.Bypasses[0].Reason != "scratch ref" {
		t.Fatalf("bypasses = %+v", rep.Bypasses)
	}
	if got := qRefusals(loop, 1); got.RunsScanned != 1 {
		t.Fatalf("limit not applied: %+v", got)
	}
}

func TestRunDocumentCarriesShimRecords(t *testing.T) {
	loop := t.TempDir()
	writeShimLog(t, loop, "run-x",
		`{"kind":"shim.refusal","lane_id":"l","tool":"rm","rule":"protected-path"}`,
		`{"kind":"shim.bypass","tool":"rm","rule":"protected-path","reason":"cleanup"}`)
	refs, byps := runShimRecords("run-x", []string{filepath.Join(loop, "run-x")})
	if len(refs) != 1 || len(byps) != 1 || refs[0].RunID != "run-x" || byps[0].Reason != "cleanup" {
		t.Fatalf("refs=%+v byps=%+v", refs, byps)
	}
	refs, byps = runShimRecords("run-none", []string{filepath.Join(loop, "run-none")})
	if refs == nil || byps == nil || len(refs)+len(byps) != 0 {
		t.Fatalf("absent log must give empty non-nil lists")
	}
	lines := strings.Join(renderShimLines(runShimRecords("run-x", []string{filepath.Join(loop, "run-x")})), "\n")
	if !strings.Contains(lines, "rm/protected-path") || !strings.Contains(lines, "cleanup") {
		t.Fatalf("lines = %q", lines)
	}
}

func TestRefusalsCLINoStoreNeeded(t *testing.T) {
	loop := t.TempDir()
	writeShimLog(t, loop, "run-a", `{"kind":"shim.refusal","tool":"go","rule":"whole-suite"}`)
	if rc := runCLI([]string{"refusals", "--loop-dir", loop, "--json"}); rc != 0 {
		t.Fatalf("rc=%d", rc)
	}
	if rc := runCLI([]string{"refusals", "--bogus"}); rc != 2 {
		t.Fatalf("rc=%d", rc)
	}
}

func TestShimEscapesControlCharsAndCapsAt512Bytes(t *testing.T) {
	work := t.TempDir()
	loopDir := filepath.Join(work, "escape-loop")
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatalf("mkdir loopDir: %v", err)
	}

	// Exercise tab, newline, carriage return, ANSI escape (0x1b), backspace, form feed,
	// quotes, backslashes, and 512-byte boundary-length escape sequences in commands.
	pad511 := strings.Repeat("a", 511)
	pad510 := strings.Repeat("b", 510)
	pad509 := strings.Repeat("c", 509)
	script := strings.Join([]string{
		"env true \"tab:\t\" 'quote:\"and\\slash'",
		"env true \"multi\nline\rcarriage\"",
		"env true $'ansi:\\x1b[31mred\\x1b[0m\\x08\\x0c\\x01'",
		"env true '" + pad511 + "\n' # split \\n at 512",
		"env true '" + pad511 + "\"' # split \\\" at 512",
		"env true '" + pad511 + "\\' # split \\\\ at 512",
		"env true '" + pad510 + "\\' # even \\\\ at 512",
		"env true '" + pad509 + "\\\n' # odd \\\\\\n at 512",
	}, "\n") + "\n"

	// `env true '` is 10 bytes, so 501/500/499 filler bytes hit the exact 512-byte boundary.
	b501 := strings.Repeat("x", 501)
	b500 := strings.Repeat("y", 500)
	b499 := strings.Repeat("z", 499)
	script += strings.Join([]string{
		"env true '" + b501 + "\n'",
		"env true '" + b501 + "\"'",
		"env true '" + b501 + "\\'",
		"env true '" + b500 + "\\'",
		"env true '" + b499 + "\\\n'",
	}, "\n") + "\n"

	// Also exercise control characters, quotes, and backslashes in run_id, lane_id, and cwd.
	weirdRoot := filepath.Join(work, "root\"with\\slash")
	weirdCwd := filepath.Join(weirdRoot, "sub\tdir\x1bname")
	if err := os.MkdirAll(weirdCwd, 0o755); err != nil {
		t.Fatalf("mkdir weirdCwd: %v", err)
	}
	weirdRunID := "run-\"1\"\t\n\x1b\\"
	weirdLaneID := "lane-\"1\"\r\x1b\\"

	env := shimEnv(t, loopDir, weirdRunID,
		"TILLR_LANE_ID="+weirdLaneID,
		"TILLR_REPO_ROOT="+weirdRoot,
	)
	for i, kv := range env {
		if strings.HasPrefix(kv, "TILLR_LANE_ID=lane-1") {
			env[i] = "TILLR_LANE_ID=" + weirdLaneID
			break
		}
	}

	res := runBash(t, weirdCwd, env, "-c", script)
	if res.code != 0 || res.stderr != "" {
		t.Fatalf("bash failed: %+v", res)
	}

	procPath := filepath.Join(loopDir, "proc-exec.jsonl")
	raw, err := os.ReadFile(procPath)
	if err != nil {
		t.Fatalf("read proc-exec.jsonl: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) == 0 {
		t.Fatalf("expected proc-exec.jsonl rows, got 0")
	}
	for i, line := range lines {
		if !json.Valid([]byte(line)) {
			t.Fatalf("line %d is invalid JSON: %q", i, line)
		}
	}

	parsed := parseProcExec(procPath, &TraceContext{RunID: weirdRunID})
	if parsed.State != "ok" {
		t.Fatalf("parseProcExec state = %q (%s), want ok", parsed.State, parsed.Detail)
	}
	if len(parsed.Rows.Rows) != len(lines) {
		t.Fatalf("parsed %d rows, want %d", len(parsed.Rows.Rows), len(lines))
	}
}

func TestShimFiltersBuiltinsConditionalsAndAssignments(t *testing.T) {
	work := t.TempDir()
	loopDir := filepath.Join(work, "filter-loop")
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatalf("mkdir loopDir: %v", err)
	}
	sourced := filepath.Join(work, "sourced.sh")
	if err := os.WriteFile(sourced, []byte("SOURCED_VAR=ok\n"), 0o644); err != nil {
		t.Fatalf("write sourced.sh: %v", err)
	}

	script := filepath.Join(work, "wrapper.sh")
	scriptBody := fmt.Sprintf(`#!/usr/bin/env bash
set -euo pipefail
x=1
y="hello world"
arr=(a b c)
arr[0]=z
x+=2
A=1 B="two three"
export EXPORTED=yes
local_helper() {
    local inner=1
    printf '%%s' "$inner" >/dev/null
}
local_helper
source %q
. %q
if [[ -n "$y" ]] && [ -n "$x" ] && test -n "$EXPORTED"; then
    :
fi
case "$x" in
    12) echo twelve >/dev/null ;;
    *) true ;;
esac
item_count=0
for item in "${arr[@]}"; do
    (( item_count = item_count + 1 )) || true
done
for ((i=0; i<200; i++)); do
    z=$i
    [[ $i -lt 200 ]]
done
# External command after non-zero exit must keep the external exit code even when
# followed by filtered builtins/assignments.
env false || true
FOO="a b" BAR='c d' env true
FOO=$(echo subshell >/dev/null) env true
env echo done >/dev/null
`, sourced, sourced)
	if err := os.WriteFile(script, []byte(scriptBody), 0o755); err != nil {
		t.Fatalf("write wrapper.sh: %v", err)
	}

	res := runBash(t, work, shimEnv(t, loopDir, "run-filter"), script)
	if res.code != 0 || res.stderr != "" {
		t.Fatalf("wrapper.sh failed: %+v", res)
	}

	rows := shimRows(t, loopDir)
	var cmds []string
	var codes []int
	for _, r := range rows {
		cmds = append(cmds, r["cmd"].(string))
		codes = append(codes, int(r["exit_code"].(float64)))
	}
	wantCmds := []string{
		"local_helper",
		"env false",
		`FOO="a b" BAR='c d' env true`,
		"FOO=$(echo subshell >/dev/null) env true",
		"env echo done >/dev/null",
	}
	// Accept either bash's quoted or unquoted rendering for redirections if it varies.
	if len(cmds) != len(wantCmds) {
		t.Fatalf("got %d rows, want %d:\ngot:  %v\nwant: %v", len(cmds), len(wantCmds), cmds, wantCmds)
	}
	for i := range wantCmds {
		if i < 3 && cmds[i] != wantCmds[i] {
			t.Fatalf("cmds[%d] = %q, want %q (all: %v)", i, cmds[i], wantCmds[i], cmds)
		}
	}
	if !strings.Contains(cmds[3], "env true") || !strings.Contains(cmds[4], "env echo done") {
		t.Fatalf("unexpected trailing cmds: %v", cmds[3:])
	}
	wantCodes := []int{0, 1, 0, 0, 0}
	if !slices.Equal(codes, wantCodes) {
		t.Fatalf("codes = %v, want %v (cmds: %v)", codes, wantCodes, cmds)
	}
}

func TestShimSkipsNixStoreWrappersWhileKeepingSeatEnvAndBash(t *testing.T) {
	work := t.TempDir()
	loopDir := filepath.Join(work, "nix-loop")
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatalf("mkdir loopDir: %v", err)
	}

	nixStore := filepath.Join(work, "nix-store")
	wrapperBinDir := filepath.Join(nixStore, "abc-gcc-wrapper", "bin")
	if err := os.MkdirAll(wrapperBinDir, 0o755); err != nil {
		t.Fatalf("mkdir wrapperBinDir: %v", err)
	}
	wrapper := filepath.Join(wrapperBinDir, "gcc")
	wrapperBody := `#!/usr/bin/env bash
set -euo pipefail
env echo "wrapped-gcc:${SEAT_ENV_APPLIED:-no}"
exit 3
`
	if err := os.WriteFile(wrapper, []byte(wrapperBody), 0o755); err != nil {
		t.Fatalf("write wrapper: %v", err)
	}

	linkDir := filepath.Join(work, "bin")
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatalf("mkdir linkDir: %v", err)
	}
	wrapperLink := filepath.Join(linkDir, "gcc")
	if err := os.Symlink(wrapper, wrapperLink); err != nil {
		t.Fatalf("symlink wrapper: %v", err)
	}

	seatEnv := filepath.Join(work, "seat-bash-env.sh")
	if err := os.WriteFile(seatEnv, []byte("SEAT_ENV_APPLIED=yes\n"), 0o644); err != nil {
		t.Fatalf("write seatEnv: %v", err)
	}

	env := shimEnv(t, loopDir, "run-nix-1",
		"NIX_STORE="+nixStore,
		"TILLR_SEAT_BASH_ENV="+seatEnv,
	)

	for _, target := range []string{wrapper, wrapperLink} {
		res := runBash(t, work, env, target)
		if res.code != 3 || res.stdout != "wrapped-gcc:yes\n" || res.stderr != "" {
			t.Fatalf("wrapper %s result = %+v", target, res)
		}
	}

	procPath := filepath.Join(loopDir, "proc-exec.jsonl")
	if _, err := os.Stat(procPath); !os.IsNotExist(err) {
		raw, _ := os.ReadFile(procPath)
		t.Fatalf("expected no proc-exec.jsonl for Nix wrappers, got:\n%s", raw)
	}

	// A bash binary living inside NIX_STORE must still trace commands it executes.
	realBash, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("LookPath bash: %v", err)
	}
	nixBashDir := filepath.Join(nixStore, "xyz-bash", "bin")
	if err := os.MkdirAll(nixBashDir, 0o755); err != nil {
		t.Fatalf("mkdir nixBashDir: %v", err)
	}
	nixBash := filepath.Join(nixBashDir, "bash")
	if err := os.Symlink(realBash, nixBash); err != nil {
		t.Fatalf("symlink bash: %v", err)
	}

	cmd := exec.Command(nixBash, "-c", "env echo from-nix-bash")
	cmd.Dir = work
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("nixBash failed: %v\n%s", err, out)
	}
	if string(out) != "from-nix-bash\n" {
		t.Fatalf("nixBash output = %q", out)
	}
	rows := shimRows(t, loopDir)
	if len(rows) != 1 || rows[0]["cmd"] != "env echo from-nix-bash" {
		t.Fatalf("expected 1 traced command from nixBash, got: %v", rows)
	}
}

// shimWrapperFixture builds a Nix-style store with one wrapper script, a symlink to it
// elsewhere (a wrapper reached through a link), and a symlinked alias of the store
// directory (the macOS /var -> /private/var shape).
func shimWrapperFixture(t *testing.T) (work, nixStore, alias, wrapper, wrapperLink string) {
	t.Helper()
	work = t.TempDir()
	nixStore = filepath.Join(work, "nix-store")
	wrapperBinDir := filepath.Join(nixStore, "abc-gcc-wrapper", "bin")
	if err := os.MkdirAll(wrapperBinDir, 0o755); err != nil {
		t.Fatalf("mkdir wrapperBinDir: %v", err)
	}
	wrapper = filepath.Join(wrapperBinDir, "gcc")
	body := "#!/usr/bin/env bash\nset -euo pipefail\nenv echo \"wrapped-gcc:${SEAT_ENV_APPLIED:-no}\"\nexit 3\n"
	if err := os.WriteFile(wrapper, []byte(body), 0o755); err != nil {
		t.Fatalf("write wrapper: %v", err)
	}
	linkDir := filepath.Join(work, "bin")
	if err := os.MkdirAll(linkDir, 0o755); err != nil {
		t.Fatalf("mkdir linkDir: %v", err)
	}
	wrapperLink = filepath.Join(linkDir, "gcc")
	if err := os.Symlink(wrapper, wrapperLink); err != nil {
		t.Fatalf("symlink wrapper: %v", err)
	}
	alias = filepath.Join(work, "store-alias")
	if err := os.Symlink(nixStore, alias); err != nil {
		t.Fatalf("symlink store alias: %v", err)
	}
	return work, nixStore, alias, wrapper, wrapperLink
}

func TestShimSkipsNixWrappersThroughASymlinkedStoreAlias(t *testing.T) {
	work, nixStore, alias, wrapper, wrapperLink := shimWrapperFixture(t)
	seatEnv := filepath.Join(work, "seat-bash-env.sh")
	if err := os.WriteFile(seatEnv, []byte("SEAT_ENV_APPLIED=yes\n"), 0o644); err != nil {
		t.Fatalf("write seatEnv: %v", err)
	}
	aliasWrapper := filepath.Join(alias, "abc-gcc-wrapper", "bin", "gcc")

	// NIX_STORE named through the alias with the wrapper reached by its real, linked and
	// aliased paths; and NIX_STORE named by its real path with the wrapper via the alias.
	cases := []struct {
		store  string
		target string
	}{
		{alias, wrapper},
		{alias, wrapperLink},
		{alias, aliasWrapper},
		{nixStore, aliasWrapper},
	}
	for i, c := range cases {
		loopDir := filepath.Join(work, fmt.Sprintf("alias-loop-%d", i))
		if err := os.MkdirAll(loopDir, 0o755); err != nil {
			t.Fatalf("mkdir loopDir: %v", err)
		}
		env := shimEnv(t, loopDir, "run-alias-1",
			"NIX_STORE="+c.store,
			"TILLR_SEAT_BASH_ENV="+seatEnv,
		)
		res := runBash(t, work, env, c.target)
		if res.code != 3 || res.stdout != "wrapped-gcc:yes\n" || res.stderr != "" {
			t.Fatalf("store %s target %s result = %+v", c.store, c.target, res)
		}
		if _, err := os.Stat(filepath.Join(loopDir, "proc-exec.jsonl")); !os.IsNotExist(err) {
			raw, _ := os.ReadFile(filepath.Join(loopDir, "proc-exec.jsonl"))
			t.Fatalf("store %s target %s: expected no proc-exec.jsonl, got:\n%s", c.store, c.target, raw)
		}
	}
}

// TestShimDefersTheNixWrapperCheckToTheFirstDebugTrap models macOS /bin/bash 3.2, where
// $0 is still 'bash' while BASH_ENV is sourced and only becomes the script path before the
// first command. BASH_ARGV0 moves $0 the same way on Bash 5.x, so the driver below sets it
// before running the wrapper. The check must then run on the first DEBUG trap, skip the
// wrapper's rows, and remove both DEBUG and EXIT handlers while keeping the exit status.
func TestShimDefersTheNixWrapperCheckToTheFirstDebugTrap(t *testing.T) {
	probe := exec.Command("bash", "-c", "BASH_ARGV0=probe; test \"$0\" = probe")
	if err := probe.Run(); err != nil {
		t.Skip("host bash cannot move $0 with BASH_ARGV0; the deferred check cannot be simulated")
	}

	work, _, alias, wrapper, wrapperLink := shimWrapperFixture(t)
	seatEnv := filepath.Join(work, "seat-bash-env.sh")
	if err := os.WriteFile(seatEnv, []byte("SEAT_ENV_APPLIED=yes\n"), 0o644); err != nil {
		t.Fatalf("write seatEnv: %v", err)
	}
	aliasWrapper := filepath.Join(alias, "abc-gcc-wrapper", "bin", "gcc")

	for i, target := range []string{wrapper, wrapperLink, aliasWrapper} {
		loopDir := filepath.Join(work, fmt.Sprintf("defer-loop-%d", i))
		if err := os.MkdirAll(loopDir, 0o755); err != nil {
			t.Fatalf("mkdir loopDir: %v", err)
		}
		env := shimEnv(t, loopDir, "run-defer-1",
			"NIX_STORE="+alias,
			"TILLR_SEAT_BASH_ENV="+seatEnv,
		)
		// The driver's own first commands run with $0 = 'bash'; the wrapper call is the
		// first command after $0 changes. The trap listing proves both handlers are gone.
		script := "BASH_ARGV0='" + target + "'\n" +
			"\"$0\"\n" +
			"rc=$?\n" +
			"echo \"traps=[$(trap -p DEBUG EXIT)] rc=$rc\"\n" +
			"exit $rc\n"
		res := runBash(t, work, env, "-c", script)
		if res.code != 3 || res.stdout != "wrapped-gcc:yes\ntraps=[] rc=3\n" || res.stderr != "" {
			t.Fatalf("deferred target %s result = %+v", target, res)
		}
		if _, err := os.Stat(filepath.Join(loopDir, "proc-exec.jsonl")); !os.IsNotExist(err) {
			raw, _ := os.ReadFile(filepath.Join(loopDir, "proc-exec.jsonl"))
			t.Fatalf("deferred target %s: expected no proc-exec.jsonl, got:\n%s", target, raw)
		}
	}

	// A non-wrapper script reached the same way keeps tracing its commands.
	control := filepath.Join(work, "plain-control.sh")
	if err := os.WriteFile(control, []byte("#!/usr/bin/env bash\nenv echo plain-control\n"), 0o755); err != nil {
		t.Fatalf("write control: %v", err)
	}
	loopDir := filepath.Join(work, "defer-control")
	if err := os.MkdirAll(loopDir, 0o755); err != nil {
		t.Fatalf("mkdir loopDir: %v", err)
	}
	env := shimEnv(t, loopDir, "run-defer-2", "NIX_STORE="+alias)
	res := runBash(t, work, env, "-c", "BASH_ARGV0='"+control+"'\n\"$0\"\n")
	if res.code != 0 || res.stdout != "plain-control\n" {
		t.Fatalf("control result = %+v", res)
	}
	found := false
	for _, row := range shimRows(t, loopDir) {
		if row["cmd"] == "env echo plain-control" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected the control script's command to be traced, rows: %v", shimRows(t, loopDir))
	}
}
