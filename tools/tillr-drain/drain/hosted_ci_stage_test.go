package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watchlinks"
)

// stageHostedCIItem stages item-a on a fixture whose store holds one failing hosted CI
// run, linked to the item by link ("alert" or "dedup-key"), and answers the staged brief
// and the run's durable directory.
func stageHostedCIItem(t *testing.T, link string, logBody string) (brief, durableDir string, f refusalLoopFixture) {
	t.Helper()
	f = newRefusalLoopFixture(t, "item-a")
	logPath := filepath.Join(t.TempDir(), "hosted.log")
	if logBody != "" {
		if err := os.WriteFile(logPath, []byte(logBody), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	payload, err := json.Marshal(map[string]any{
		"target": "trunk", "workflow": "ci", "commit_sha": "deadbeef0001", "run_id": "77", "conclusion": "failure",
		"url": "https://ci.example/run/77", "failing_job": "check", "failing_step": "Run just check-ci",
		"failure_summary": "gofmt drift in tools/x", "log_path": logPath, "failure_signature": "TestA",
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	fixtureWrite(t, f, func(tx *store.Tx) error {
		target := "trunk"
		if _, err := tx.Append(event.Event{Kind: "drain.ci-run", ObjectType: "ci-target", ObjectID: &target, Payload: payload, At: now}); err != nil {
			return err
		}
		switch link {
		case "alert":
			if _, err := tx.Exec(`INSERT INTO alert_episodes (alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, settlement_state)
				VALUES ('alrt-ci-1', 'ci-run-failed', 'trunk/ci/TestA', 1, 'open', 'warning', 'fp', 1, ?, 1, ?, '{}', 'uninvestigated')`, now.UnixMilli(), now.UnixMilli()); err != nil {
				return err
			}
			return watchlinks.LinkAlertItemInTx(tx, "alrt-ci-1", "item-a", watchlinks.LinkRelationFiled, "tillr-triage", "", now)
		case "dedup-key":
			_, err := tx.Exec(`INSERT INTO request_words(item_id, words_hash, words, input_hash, filed_by, dedup_key) VALUES ('item-a', 'h', x'00', 'i', 'tillr-triage', 'ci:trunk:ci:TestA')`)
			return err
		}
		return nil
	})
	stager := &LaneStager{Root: f.root, LaneRoot: f.laneRoot, Store: f.storePath, Template: filepath.Join("..", "..", "tillr-run", "backends", "brief-template.md")}
	l := f.loop(t, &continuationSteps{}, stager)
	d := f.decisions()[0]
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	staged, err := l.stageDispatches(context.Background(), []Decision{d}, base, &LoopResult{})
	if err != nil || len(staged) != 1 {
		t.Fatalf("stage: %v %v", staged, err)
	}
	raw, err := os.ReadFile(filepath.Join(l.laneDirPath(d.LaneID), BriefFile))
	if err != nil {
		t.Fatal(err)
	}
	durableDir, err = filepath.Abs(filepath.Join(l.laneDirPath(d.LaneID), "scratch", d.RunRequest.RunID))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw), durableDir, f
}

func TestStageCopiesLinkedHostedCILogIntoDurableDirAndBrief(t *testing.T) {
	for _, link := range []string{"alert", "dedup-key"} {
		t.Run(link, func(t *testing.T) {
			brief, durable, _ := stageHostedCIItem(t, link, "step failed\ntoken ghp_abcdefghijklmnopqrstuvwxyz0123456789ab leaked\n")
			copied := filepath.Join(durable, "ci.logs", "deadbeef0001-77.log")
			body, err := os.ReadFile(copied)
			if err != nil {
				t.Fatalf("hosted log not copied to %s: %v", copied, err)
			}
			if !strings.Contains(string(body), "step failed") || strings.Contains(string(body), "ghp_abcdefghijklmnopqrstuvwxyz0123456789ab") {
				t.Fatalf("copied log must be the scrubbed log: %q", body)
			}
			for _, want := range []string{
				"Hosted CI failure",
				"Target: trunk",
				"Workflow: ci",
				"Failing job and step: check / Run just check-ci",
				"Failure summary: gofmt drift in tools/x",
				"Scrubbed failure log (read it here; do not read .tillr/): " + copied,
				"compare tool and language versions",
			} {
				if !strings.Contains(brief, want) {
					t.Fatalf("brief lacks %q:\n%s", want, brief)
				}
			}
			if strings.Contains(brief, ".tillr/loop/ci-logs") {
				t.Fatalf("the brief must name only the run-local copy, never the store-side path:\n%s", brief)
			}
		})
	}
}

func TestStageStatesMissingHostedCILogAndSkipsUnlinkedItems(t *testing.T) {
	brief, durable, _ := stageHostedCIItem(t, "alert", "")
	if !strings.Contains(brief, "none was readable when this run was staged") {
		t.Fatalf("brief must say the log was unreadable:\n%s", brief)
	}
	if _, err := os.Stat(filepath.Join(durable, "ci.logs")); !os.IsNotExist(err) {
		t.Fatalf("no ci.logs directory without a readable log: %v", err)
	}
	brief, durable, _ = stageHostedCIItem(t, "none", "x\n")
	if strings.Contains(brief, "Hosted CI failure") {
		t.Fatalf("an unlinked item must carry no hosted CI section:\n%s", brief)
	}
	if _, err := os.Stat(filepath.Join(durable, "ci.logs")); !os.IsNotExist(err) {
		t.Fatalf("an unlinked item must stage no ci.logs: %v", err)
	}
}
