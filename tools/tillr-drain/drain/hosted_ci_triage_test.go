package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/ciwatch"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func loadShippedHostedCIRules(t *testing.T) []watch.Rule {
	t.Helper()
	all, err := watch.LoadRules(filepath.Join("..", "..", "tillr-watch", "rules"))
	if err != nil {
		t.Fatalf("LoadRules: %v", err)
	}
	var out []watch.Rule
	for _, r := range all {
		if r.ID == ciwatch.RuleRunFailed || r.ID == ciwatch.RuleWatchUnavailable {
			out = append(out, r)
		}
	}
	if len(out) != 2 {
		t.Fatalf("expected 2 hosted-CI rules, got %d", len(out))
	}
	return out
}

func TestHostedCITriageBriefStagingAndPriority(t *testing.T) {
	rules := loadShippedHostedCIRules(t)
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	l := setupTriageLoop(t, f, &triageSteps{}, rules)
	now := triageTestBaseNow

	s := openWritableFixture(t, f.storePath)
	defer s.Close()

	// Baseline evaluator before emitting events.
	eval := watch.Evaluator{Store: s, Rules: rules, Clock: func() time.Time { return now }}
	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}

	lease, err := watch.AcquireReceiverLease(f.storePath, "triage")
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Close()

	trunkLog := filepath.Join(f.root, ".tillr", "loop", "ci-logs", "trunk", "c0ffee1-101.log")
	forkLog := filepath.Join(f.root, ".tillr", "loop", "ci-logs", "pi-fork", "c0ffee2-202.log")
	for _, lp := range []string{trunkLog, forkLog} {
		if err := os.MkdirAll(filepath.Dir(lp), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(lp, []byte("--- FAIL: TestHosted\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	appendCI := func(kind, target string, payload any) {
		body, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Append(event.Event{Kind: kind, ObjectType: "ci-target", ObjectID: &target, At: now, Payload: body})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 1. trunk failure (default repair_priority = express) + pi-fork failure (default ordinary, delivery_ref set) + probe error.
	appendCI(ciwatch.EventCIRun, "trunk", ciwatch.CIRunPayload{
		Target:           "trunk",
		Workflow:         "ci.yml",
		CommitSHA:        "c0ffee1",
		RunID:            "101",
		Conclusion:       "failure",
		FailingJob:       "check",
		FailingStep:      "Run just check-ci",
		FailureSignature: "TestHostedA",
		LogPath:          trunkLog,
		FailureSummary:   "TestHostedA failed on ubuntu-latest",
	})
	appendCI(ciwatch.EventCIRun, "pi-fork", ciwatch.CIRunPayload{
		Target:           "pi-fork",
		DeliveryRef:      "refs/heads/patch/pi",
		Workflow:         "ci.yml",
		CommitSHA:        "c0ffee2",
		RunID:            "202",
		Conclusion:       "failure",
		FailingJob:       "fork-check",
		FailingStep:      "npm test",
		FailureSignature: "TestForkA",
		LogPath:          forkLog,
		FailureSummary:   "TestForkA failed",
	})
	appendCI(ciwatch.EventCIProbeError, "trunk", ciwatch.CIProbeErrorPayload{
		Target:        "trunk",
		CommitSHA:     "c0ffee1",
		ExitCode:      1,
		Reason:        "broker unreachable",
		StderrExcerpt: "dial tcp: connection refused",
	})

	if _, err := eval.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	var episodes []watch.EligibleTriageEpisode
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		var rErr error
		episodes, rErr = watch.ReadEligibleTriageEpisodes(rd, map[string]bool{
			ciwatch.RuleRunFailed:        true,
			ciwatch.RuleWatchUnavailable: true,
		})
		return rErr
	}); err != nil {
		t.Fatal(err)
	}
	if len(episodes) != 3 {
		t.Fatalf("ReadEligibleTriageEpisodes = %d, want 3", len(episodes))
	}

	l.cfg.PostLanding.CI = settings.CI{
		Targets: []settings.CITarget{
			{Name: "trunk", PublishedRef: "refs/tillr/published/origin/main", Command: []string{"true"}},
			{Name: "pi-fork", PublishedRef: "refs/published/patch/pi", DeliveryRef: "refs/heads/patch/pi", Command: []string{"true"}},
		},
	}

	for i, ep := range episodes {
		slot := "triage-slot"
		runID := "run-ci-triage-" + ep.AlertID
		if err := l.stageTriageBrief(ctx, s, ep, slot, runID, "pi-scout", 60000, l.cfg.Policy); err != nil {
			t.Fatalf("stageTriageBrief[%d] (%s): %v", i, ep.RuleID, err)
		}
		briefBytes, err := os.ReadFile(filepath.Join(l.cfg.LaneRoot, slot, "brief.md"))
		if err != nil {
			t.Fatal(err)
		}
		brief := string(briefBytes)
		switch {
		case ep.RuleID == ciwatch.RuleRunFailed && strings.HasPrefix(ep.SubjectKey, "trunk/"):
			for _, want := range []string{trunkLog, "--dedup-key ci:trunk:ci.yml:TestHostedA", "**repair_priority:** express"} {
				if !strings.Contains(brief, want) {
					t.Fatalf("trunk ci-run-failed brief missing %q:\n%s", want, brief)
				}
			}
			if strings.Contains(brief, "ci:trunk:ci.yml:TestHostedA --ordinary") {
				t.Fatalf("trunk default repair_priority must not pass --ordinary:\n%s", brief)
			}
		case ep.RuleID == ciwatch.RuleRunFailed && strings.HasPrefix(ep.SubjectKey, "pi-fork/"):
			for _, want := range []string{forkLog, "--dedup-key ci:pi-fork:ci.yml:TestForkA --ordinary", "**delivery_ref:** refs/heads/patch/pi", "**repair_priority:** ordinary"} {
				if !strings.Contains(brief, want) {
					t.Fatalf("pi-fork ci-run-failed brief missing %q:\n%s", want, brief)
				}
			}
			// Explicit repair_priority = "express" override on pi-fork omits --ordinary.
			l.cfg.PostLanding.CI.Targets[1].RepairPriority = "express"
			if err := l.stageTriageBrief(ctx, s, ep, slot, runID+"-exp", "pi-scout", 60000, l.cfg.Policy); err != nil {
				t.Fatalf("stageTriageBrief express override: %v", err)
			}
			expBriefBytes, err := os.ReadFile(filepath.Join(l.cfg.LaneRoot, slot, "brief.md"))
			if err != nil {
				t.Fatal(err)
			}
			expBrief := string(expBriefBytes)
			if !strings.Contains(expBrief, "**repair_priority:** express") || strings.Contains(expBrief, "ci:pi-fork:ci.yml:TestForkA --ordinary") {
				t.Fatalf("pi-fork explicit express override should omit --ordinary:\n%s", expBrief)
			}
		case ep.RuleID == ciwatch.RuleWatchUnavailable:
			for _, want := range []string{"dial tcp: connection refused", "broker unreachable", "escalated"} {
				if !strings.Contains(brief, want) {
					t.Fatalf("ci-watch-unavailable brief missing %q:\n%s", want, brief)
				}
			}
		default:
			t.Fatalf("unexpected episode: %+v", ep)
		}
	}
}

func TestHostedCIDedupKeyIdempotenceAcrossCommits(t *testing.T) {
	ctx := context.Background()
	f := newRefusalLoopFixture(t)
	s := openWritableFixture(t, f.storePath)
	defer s.Close()

	dedupKey := ciwatch.DedupKey("trunk", "ci.yml", "TestHostedA")
	var id1 string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env1, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Title:       "Fix hosted CI failure TestHostedA (commit 1)",
			Words:       []byte("Fix TestHostedA failed on ubuntu-latest.\n"),
			Seat:        "build",
			Workflow:    item.SingleWorkerWorkflow,
			FiledBy:     "tillr-triage",
			DedupKey:    dedupKey,
			Destination: item.Destination{To: "last"},
			At:          triageTestBaseNow,
			By:          "tillr-triage",
			Via:         "cli",
		})
		if err != nil {
			return err
		}
		var payload struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env1.Payload, &payload); err != nil {
			return err
		}
		id1 = payload.ItemID
		return nil
	}); err != nil {
		t.Fatalf("first FileRequest: %v", err)
	}
	if id1 == "" {
		t.Fatalf("missing item_id in first FileRequest")
	}

	var id2 string
	var deduped bool
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env2, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Title:       "Fix hosted CI failure TestHostedA (commit 2)",
			Words:       []byte("Fix TestHostedA failed on ubuntu-latest on second commit.\n"),
			Seat:        "build",
			Workflow:    item.SingleWorkerWorkflow,
			FiledBy:     "tillr-triage",
			DedupKey:    dedupKey,
			Destination: item.Destination{To: "last"},
			At:          triageTestBaseNow.Add(time.Minute),
			By:          "tillr-triage",
			Via:         "cli",
		})
		if err != nil {
			return err
		}
		var payload struct {
			ItemID       string `json:"item_id"`
			Deduplicated bool   `json:"deduplicated"`
		}
		if err := json.Unmarshal(env2.Payload, &payload); err != nil {
			return err
		}
		id2 = payload.ItemID
		deduped = payload.Deduplicated
		return nil
	}); err != nil {
		t.Fatalf("second FileRequest: %v", err)
	}
	if !deduped || id2 != id1 {
		t.Fatalf("second FileRequest = (id=%q deduped=%v), want (id=%q deduped=true)", id2, deduped, id1)
	}

	var count int
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT COUNT(*) FROM items WHERE item_id = ?`, id1).Scan(&count)
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("item count = %d, want 1", count)
	}
}

func TestHostedCIRedOrInProgressHoldsZeroRollsOrPushes(t *testing.T) {
	p := newPushFixture(t)
	ctx := context.Background()
	root := p.f.root

	// Record a red drain.ci-run and an open ci-run-failed alert on trunk.
	s := openWritableFixture(t, p.f.storePath)
	defer s.Close()
	target := "trunk"
	body, err := json.Marshal(ciwatch.CIRunPayload{
		Target:           target,
		Workflow:         "ci.yml",
		CommitSHA:        p.local[1],
		RunID:            "901",
		Conclusion:       "failure",
		FailureSignature: "TestHostedRed",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Append(event.Event{Kind: ciwatch.EventCIRun, ObjectType: "ci-target", ObjectID: &target, At: time.Now().UTC(), Payload: body}); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, settlement_state) VALUES ('alrt-red-1', 'ci-run-failed', 'trunk/ci.yml/TestHostedRed', 1, 'open', 'warning', 'fp', 1, 1000, 1, 1000, '{}', 'uninvestigated')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Local proof advances refs/tillr/green to p.local[2]; pushGreen must still push with zero holds (OQ-CI1 Option A).
	runGit(t, root, "update-ref", GreenRef, p.local[2])
	green, err := pushGreen(ctx, root, settings.Push{})
	if err != nil {
		t.Fatalf("pushGreen must not hold on red hosted CI: %v", err)
	}
	if green != p.local[2] {
		t.Fatalf("pushGreen pushed %s, want %s", green, p.local[2])
	}
	if got := optionalCommit(ctx, p.remote, "refs/heads/"+TrunkRef); got != p.local[2] {
		t.Fatalf("remote tip = %s, want %s", got, p.local[2])
	}
	if got := optionalCommit(ctx, root, GreenRef); got != p.local[2] {
		t.Fatalf("refs/tillr/green = %s, want %s (must not revert or hold)", got, p.local[2])
	}
}
