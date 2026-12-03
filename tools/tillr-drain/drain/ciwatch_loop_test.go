package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/ciwatch"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

func readDrainCIRunEvents(t *testing.T, storePath, target string) []ciwatch.CIRunPayload {
	t.Helper()
	s, err := store.Open(context.Background(), storePath, false)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer s.Close()
	var out []ciwatch.CIRunPayload
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		evs, err := r.EventsForObjects(0, []string{target}, ciwatch.EventCIRun)
		if err != nil {
			return err
		}
		for _, ev := range evs {
			var p ciwatch.CIRunPayload
			if err := json.Unmarshal(ev.Payload, &p); err != nil {
				return err
			}
			out = append(out, p)
		}
		return nil
	}); err != nil {
		t.Fatalf("readDrainCIRunEvents: %v", err)
	}
	return out
}

func waitForDrainCondition(t *testing.T, desc string, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Minute)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", desc)
}

func TestCIWatchLoopStartupAndIdleZeroInvocation(t *testing.T) {
	h := newRestartHarness(t, []byte("build"), func(context.Context, string) error { return nil }, "")
	root := h.f.root
	invocations := filepath.Join(root, "ci-invocations.log")
	probe := filepath.Join(root, "probe.sh")
	if err := os.WriteFile(probe, []byte(fmt.Sprintf(`#!/bin/sh
echo "$TILLR_CI_COMMIT" >> %q
echo '{"runs":[{"run_id":"r1","workflow":"ci.yml","status":"completed","conclusion":"success"}]}'
`, invocations)), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// 1. [ci] absent: zero invocations, zero store events.
	stop := h.l.startCIWatchActor(ctx, &LoopResult{})
	waitForDrainCondition(t, "initial ci-watch step", func() bool {
		return h.l.actors.CIWatch.Runs.Load() >= 1
	})
	stop()
	if _, err := os.Stat(invocations); !os.IsNotExist(err) {
		t.Fatalf("expected zero probe invocations when [ci] is absent")
	}

	// 2. [ci] configured with unsettled published_ref tip -> seeded on startup and settled.
	tip := heavyGit(t, root, "rev-parse", "HEAD")
	heavyGit(t, root, "update-ref", "refs/tillr/published/origin/main", tip)
	h.l.cfg.PostLanding.CI = settings.CI{
		Targets: []settings.CITarget{{
			Name:         "trunk",
			PublishedRef: "refs/tillr/published/origin/main",
			Command:      []string{probe},
		}},
	}
	stop = h.l.startCIWatchActor(ctx, &LoopResult{})
	waitForDrainCondition(t, "startup seeded commit to settle", func() bool {
		return len(readDrainCIRunEvents(t, h.f.storePath, "trunk")) == 1
	})
	stop()

	// 3. Restarting actor with already-settled tip runs zero probe commands.
	if err := os.Remove(invocations); err != nil {
		t.Fatal(err)
	}
	runsBefore := h.l.actors.CIWatch.Runs.Load()
	stop = h.l.startCIWatchActor(ctx, &LoopResult{})
	waitForDrainCondition(t, "second ci-watch startup step", func() bool {
		return h.l.actors.CIWatch.Runs.Load() > runsBefore
	})
	stop()
	if _, err := os.Stat(invocations); !os.IsNotExist(err) {
		t.Fatalf("expected zero probe invocations when published commit is already settled")
	}
}

func TestCIWatchLoopWokenOnHotReloadAndPush(t *testing.T) {
	h := newRestartHarness(t, []byte("build"), func(context.Context, string) error { return nil }, "")
	h.l.cfg.Report = &strings.Builder{}
	root := h.f.root

	probe := filepath.Join(root, "probe.sh")
	if err := os.WriteFile(probe, []byte(`#!/bin/sh
echo '{"runs":[{"run_id":"r-'$TILLR_CI_COMMIT'","workflow":"ci.yml","status":"completed","conclusion":"success"}]}'
`), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := h.l.startCIWatchActor(ctx, &LoopResult{})
	defer stop()

	waitForDrainCondition(t, "initial idle step", func() bool {
		return h.l.actors.CIWatch.Runs.Load() >= 1
	})

	// Commit a .tillr.toml adding [[ci.target]] and hot-reload via reloadSettingsOnLanding.
	tomlBody := fmt.Sprintf(`[[ci.target]]
name = "trunk"
published_ref = "refs/tillr/published/origin/main"
command = [%q]
`, probe)
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(tomlBody), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, root, "add", ".tillr.toml")
	runGit(t, root, "commit", "-m", "enable ci target")
	tip := heavyGit(t, root, "rev-parse", "HEAD")
	heavyGit(t, root, "update-ref", "refs/tillr/published/origin/main", tip)

	h.l.reloadSettingsOnLanding(ctx, tip)

	waitForDrainCondition(t, "ci-watch woken by hot reload", func() bool {
		runs := readDrainCIRunEvents(t, h.f.storePath, "trunk")
		return len(runs) == 1 && runs[0].CommitSHA == tip
	})

	// Advance published_ref and wake via recordPush.
	tip2 := heavyCommit(t, root, "next-published")
	heavyGit(t, root, "update-ref", "refs/tillr/published/origin/main", tip2)
	if _, err := h.l.recordPush(ctx, settings.PushAfterPostGate, tip2, nil); err != nil {
		t.Fatalf("recordPush: %v", err)
	}
	waitForDrainCondition(t, "ci-watch woken by recordPush", func() bool {
		runs := readDrainCIRunEvents(t, h.f.storePath, "trunk")
		return len(runs) == 2 && runs[1].CommitSHA == tip2
	})
}

func TestCIWatchLoopNonBlockingRestartCancellation(t *testing.T) {
	h := newRestartHarness(t, []byte("next build"), func(context.Context, string) error { return nil }, "")
	h.l.cfg.Report = &strings.Builder{}
	root := h.f.root

	startedFile := filepath.Join(root, "probe-started")
	probe := filepath.Join(root, "slow-probe.sh")
	if err := os.WriteFile(probe, []byte(fmt.Sprintf(`#!/bin/sh
touch %q
sleep 30
`, startedFile)), 0o755); err != nil {
		t.Fatal(err)
	}

	tip := heavyGit(t, root, "rev-parse", "HEAD")
	heavyGit(t, root, "update-ref", "refs/tillr/published/origin/main", tip)
	h.l.cfg.PostLanding.CI = settings.CI{
		Targets: []settings.CITarget{{
			Name:                "trunk",
			PublishedRef:        "refs/tillr/published/origin/main",
			Command:             []string{probe},
			ProbeTimeoutSeconds: 30,
		}},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	stop := h.l.startCIWatchActor(ctx, &LoopResult{})
	defer stop()

	waitForDrainCondition(t, "slow probe to start", func() bool {
		_, err := os.Stat(startedFile)
		return err == nil
	})

	// Pending restart must NOT be blocked or deferred by the in-flight CI probe.
	_ = h.request(t, 1)
	handled, stopReason, err := h.l.gateRestart(ctx, &LoopResult{})
	if !handled || stopReason != StopRestarted || err != nil {
		t.Fatalf("gateRestart during in-flight CI probe = %v, %q, %v; want immediate replacement", handled, stopReason, err)
	}
}
