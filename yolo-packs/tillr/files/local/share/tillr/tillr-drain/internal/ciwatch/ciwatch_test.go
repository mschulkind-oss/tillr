package ciwatch_test

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/ciwatch"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func TestScrubSecretsAndBoundLog(t *testing.T) {
	t.Parallel()
	raw := strings.Join([]string{
		"Authorization: Bearer super-secret-bearer-value",
		"x-access-token: secret-header-val",
		"Bearer another_secret_token_12345",
		"ghp_1234567890abcdef1234567890abcdef1234",
		"gho_abcdef1234567890abcdef1234567890abcd",
		"github_pat_11ABCDEF0123456789_abcdef0123456789",
		"https://oauth2:my-secret-pass@github.com/org/repo.git",
		"https://x-access-token@github.com/org/repo.git",
		"url=https://host/cb?access_token=oauth-val-999&ok=1",
		`{"refresh_token": "refresh-secret-xyz", "status": "ok"}`,
	}, "\n")

	scrubbed := ciwatch.ScrubSecrets(raw)
	for _, secret := range []string{
		"super-secret-bearer-value",
		"secret-header-val",
		"another_secret_token_12345",
		"ghp_1234567890",
		"gho_abcdef1234",
		"github_pat_11ABCDEF",
		"my-secret-pass",
		"x-access-token@",
		"oauth-val-999",
		"refresh-secret-xyz",
	} {
		if strings.Contains(scrubbed, secret) {
			t.Fatalf("scrubbed output still contains secret %q:\n%s", secret, scrubbed)
		}
	}
	if !strings.Contains(scrubbed, `"status": "ok"`) {
		t.Fatalf("scrubbed output lost non-secret field:\n%s", scrubbed)
	}

	longLog := strings.Repeat("line\n", 200) + "--- FAIL: TestImportant\n" + strings.Repeat("tail\n", 200)
	bounded := ciwatch.BoundLog(longLog, 300)
	if len(bounded) > 300 {
		t.Fatalf("BoundLog length = %d, want <= 300", len(bounded))
	}
	if !strings.Contains(bounded, "truncated") {
		t.Fatalf("BoundLog missing truncation marker:\n%s", bounded)
	}
}

func TestExtractFailureSignatureDeterministic(t *testing.T) {
	t.Parallel()
	logA := "\x1b[31m2026-11-30T10:00:01Z\x1b[0m /home/runner/work/tillr/tillr/tools/tillr/foo.go:42:5: undefined: Bar\n--- FAIL: TestFoo (0.12s)\nFAIL\tgithub.com/mschulkind-oss/tillr/pkg\t0.45s\n"
	logB := "2026-11-30T11:22:33Z /github/workspace/tools/tillr/foo.go:99:1: undefined: Bar\n--- FAIL: TestFoo (9.87s)\nFAIL\tgithub.com/mschulkind-oss/tillr/pkg\t1.23s\n"

	sigA, keysA := ciwatch.ExtractFailureSignature("ci", "check", "run", "failure", nil, logA)
	sigB, keysB := ciwatch.ExtractFailureSignature("ci", "check", "run", "failure", nil, logB)
	if sigA == "" || sigA != sigB {
		t.Fatalf("signatures differ: %q vs %q (keysA=%v keysB=%v)", sigA, sigB, keysA, keysB)
	}
	if len(keysA) == 0 {
		t.Fatal("expected non-empty failure_keys")
	}
}

func TestRunProbeValidationAndEnv(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "probe.sh")
	body := `#!/bin/sh
set -eu
case "${MODE:-}" in
  ok)
    if [ "${GIT_TERMINAL_PROMPT:-}" != "0" ]; then echo "missing GIT_TERMINAL_PROMPT=0" >&2; exit 2; fi
    if [ "${TILLR_CI_TARGET:-}" != "trunk" ]; then echo "missing TILLR_CI_TARGET" >&2; exit 2; fi
    if [ "${TILLR_CI_COMMIT:-}" != "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa" ]; then echo "missing TILLR_CI_COMMIT" >&2; exit 2; fi
    echo '{"runs":[{"run_id":"101","workflow":"ci","status":"completed","conclusion":"success"}]}'
    ;;
  unknown-conclusion)
    echo '{"runs":[{"run_id":"102","workflow":"ci","status":"completed","conclusion":"bogus"}]}'
    ;;
  unknown-status)
    echo '{"runs":[{"run_id":"103","workflow":"ci","status":"weird","conclusion":""}]}'
    ;;
  bad-json)
    echo 'not json'
    ;;
  fail-secret)
    echo 'Authorization: Bearer secret-xyz-123456' >&2
    exit 7
    ;;
esac
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	target := settings.CITarget{
		Name:                "trunk",
		PublishedRef:        "refs/tillr/published/origin/main",
		Command:             []string{script},
		ProbeTimeoutSeconds: 5,
		MaxLogBytes:         4096,
	}
	sha := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

	t.Setenv("MODE", "ok")
	out, pErr := ciwatch.RunProbe(context.Background(), dir, target, sha)
	if pErr != nil || len(out.Runs) != 1 || out.Runs[0].Conclusion != "success" {
		t.Fatalf("ok probe = %+v, err=%v", out, pErr)
	}

	for _, mode := range []string{"unknown-conclusion", "unknown-status", "bad-json"} {
		t.Setenv("MODE", mode)
		if _, pErr := ciwatch.RunProbe(context.Background(), dir, target, sha); pErr == nil {
			t.Fatalf("mode %s: expected probe error, got nil", mode)
		}
	}

	t.Setenv("MODE", "fail-secret")
	_, pErr = ciwatch.RunProbe(context.Background(), dir, target, sha)
	if pErr == nil || pErr.ExitCode != 7 {
		t.Fatalf("fail-secret: got %+v, want exit 7", pErr)
	}
	if strings.Contains(pErr.StderrExcerpt, "secret-xyz-123456") {
		t.Fatalf("stderr excerpt leaked secret: %q", pErr.StderrExcerpt)
	}
}

func initGitRepoWithCommit(t *testing.T, dir, ref string) string {
	t.Helper()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init", "-q")
	runGit("config", "user.name", "Test")
	runGit("config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(dir, "README"), []byte("hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README")
	runGit("commit", "-q", "-m", "init")
	sha := runGit("rev-parse", "HEAD")
	runGit("update-ref", ref, sha)
	return sha
}

func TestCheckStatusTransitionsAndIdempotence(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	forkDir := filepath.Join(root, ".forks", "pi")
	if err := os.MkdirAll(forkDir, 0o755); err != nil {
		t.Fatal(err)
	}
	trunkRef := "refs/tillr/published/origin/main"
	forkRef := "refs/published/patch/pi"
	trunkSHA := initGitRepoWithCommit(t, root, trunkRef)
	forkSHA := initGitRepoWithCommit(t, forkDir, forkRef)

	storePath := filepath.Join(root, ".tillr", "state.db")
	s, err := store.Open(context.Background(), storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	stateFile := filepath.Join(root, "probe-mode.txt")
	probeScript := filepath.Join(root, "probe.sh")
	probeBody := `#!/bin/sh
set -eu
mode=$(cat "` + stateFile + `")
case "$mode" in
  success)
    echo '{"runs":[{"run_id":"r1","workflow":"ci","status":"completed","conclusion":"success"}]}'
    ;;
  failure)
    echo '{"runs":[{"run_id":"r2","workflow":"ci","status":"completed","conclusion":"failure","failing_job":"check","failing_step":"Run"}]}'
    ;;
  in_progress)
    echo '{"runs":[{"run_id":"r3","workflow":"ci","status":"in_progress","conclusion":""}]}'
    ;;
  no-run)
    echo '{"runs":[]}'
    ;;
  error)
    echo 'gh: network unreachable' >&2
    exit 1
    ;;
esac
`
	logScript := filepath.Join(root, "log.sh")
	logBody := `#!/bin/sh
echo "2026-11-30T12:00:00Z Authorization: Bearer topsecret12345"
echo "--- FAIL: TestHostedOnly"
`
	if err := os.WriteFile(probeScript, []byte(probeBody), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(logScript, []byte(logBody), 0o755); err != nil {
		t.Fatal(err)
	}

	cfg := settings.CI{
		Targets: []settings.CITarget{
			{
				Name:                     "trunk",
				PublishedRef:             trunkRef,
				Command:                  []string{probeScript},
				LogCommand:               []string{logScript},
				ProbeTimeoutSeconds:      5,
				RegistrationGraceSeconds: 0,
				MaxLogBytes:              4096,
			},
			{
				Name:                     "pi-fork",
				PublishedRef:             forkRef,
				GitDir:                   ".forks/pi",
				DeliveryRef:              "refs/heads/patch/pi",
				Command:                  []string{probeScript},
				ProbeTimeoutSeconds:      5,
				RegistrationGraceSeconds: 0,
				MaxLogBytes:              4096,
			},
		},
	}

	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

	// 1. success (and idempotent repeat)
	if err := os.WriteFile(stateFile, []byte("success"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := ciwatch.CheckStatus(context.Background(), root, storePath, cfg, "", now)
	if err != nil || len(rep.Targets) != 2 {
		t.Fatalf("success CheckStatus = %+v, err=%v", rep, err)
	}
	if rep.Targets[0].CommitSHA != trunkSHA || rep.Targets[1].CommitSHA != forkSHA {
		t.Fatalf("resolved SHAs = (%s, %s), want (%s, %s)", rep.Targets[0].CommitSHA, rep.Targets[1].CommitSHA, trunkSHA, forkSHA)
	}
	if !rep.Targets[0].Runs[0].Recorded {
		t.Fatal("expected first success run to be recorded")
	}
	rep2, err := ciwatch.CheckStatus(context.Background(), root, storePath, cfg, "trunk", now)
	if err != nil || rep2.Targets[0].Runs[0].Recorded {
		t.Fatalf("expected second success run to be idempotent (Recorded=false), got %+v, err=%v", rep2, err)
	}

	// 2. failure -> log written & scrubbed, signature extracted
	if err := os.WriteFile(stateFile, []byte("failure"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err = ciwatch.CheckStatus(context.Background(), root, storePath, cfg, "trunk", now)
	if err != nil {
		t.Fatalf("failure CheckStatus: %v", err)
	}
	run := rep.Targets[0].Runs[0]
	if !run.Recorded || run.LogPath == "" || run.FailureSignature == "" {
		t.Fatalf("expected recorded failure with log_path and signature, got %+v", run)
	}
	logBytes, err := os.ReadFile(run.LogPath)
	if err != nil {
		t.Fatalf("reading log_path %s: %v", run.LogPath, err)
	}
	if strings.Contains(string(logBytes), "topsecret12345") || !strings.Contains(string(logBytes), "TestHostedOnly") {
		t.Fatalf("unexpected log contents:\n%s", string(logBytes))
	}

	// 3. in_progress -> no drain.ci-run recorded
	if err := os.WriteFile(stateFile, []byte("in_progress"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err = ciwatch.CheckStatus(context.Background(), root, storePath, cfg, "trunk", now)
	if err != nil || rep.Targets[0].State != "in-progress" || rep.Targets[0].Runs[0].Recorded {
		t.Fatalf("in_progress CheckStatus = %+v, err=%v", rep, err)
	}

	// 4. no-run -> recorded once
	if err := os.WriteFile(stateFile, []byte("no-run"), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err = ciwatch.CheckStatus(context.Background(), root, storePath, cfg, "trunk", now)
	if err != nil || len(rep.Targets[0].Runs) != 1 || rep.Targets[0].Runs[0].Conclusion != "no-run" || !rep.Targets[0].Runs[0].Recorded {
		t.Fatalf("no-run CheckStatus = %+v, err=%v", rep, err)
	}

	// 5. probe error -> emitted once, suppressed on repeat, probe-ok on recovery
	if err := os.WriteFile(stateFile, []byte("error"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ciwatch.CheckStatus(context.Background(), root, storePath, cfg, "trunk", now); err != nil {
		t.Fatalf("probe error 1: %v", err)
	}
	if _, err := ciwatch.CheckStatus(context.Background(), root, storePath, cfg, "trunk", now); err != nil {
		t.Fatalf("probe error 2: %v", err)
	}
	if err := os.WriteFile(stateFile, []byte("success"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ciwatch.CheckStatus(context.Background(), root, storePath, cfg, "trunk", now); err != nil {
		t.Fatalf("probe recovery: %v", err)
	}

	s, err = store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var probeErrCount, probeOKCount, ciRunCount int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		evs, err := r.EventsOfKind(0, ciwatch.EventCIRun, ciwatch.EventCIProbeError, ciwatch.EventCIProbeOK)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			switch ev.Kind {
			case ciwatch.EventCIProbeError:
				probeErrCount++
			case ciwatch.EventCIProbeOK:
				probeOKCount++
			case ciwatch.EventCIRun:
				var p ciwatch.CIRunPayload
				if err := json.Unmarshal(ev.Payload, &p); err != nil {
					return err
				}
				if p.Target == "trunk" {
					ciRunCount++
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if probeErrCount != 1 || probeOKCount != 1 {
		t.Fatalf("probe transition counts = (err=%d, ok=%d), want (1, 1)", probeErrCount, probeOKCount)
	}
	// trunk had: r1 (success), r2 (failure), "" (no-run) = 3 events.
	if ciRunCount != 3 {
		t.Fatalf("trunk drain.ci-run count = %d, want 3", ciRunCount)
	}
}
