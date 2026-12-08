package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPrepareTrunkFixerFacts_CrossFixerBriefAndNarrowRepro(t *testing.T) {
	ctx := context.Background()

	t.Run("zero matches omits cross-fixer section while emitting narrow repro and tip summary", func(t *testing.T) {
		f, l, _, red := fixerRoutingFixture(t)
		sel := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestZeroMatch"
		fixerID := TrunkFixerID(red)
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE item_criteria SET text=? WHERE item_id=? AND criterion_id='trunk-green'`,
				"the full gate is green at "+shortSHA(red)+" (red: "+sel+")", fixerID); err != nil {
				return err
			}
			return appendEffectOn(tx, FixerLogsKind, "item", fixerID, map[string]any{
				"fixer_item": fixerID,
				"tip_check": fixer.TipCheckPayload{
					CheckedTip: red,
					Failed:     []string{sel},
				},
			}, l.cfg.Now())
		})

		stager := &LaneStager{Root: f.root, Store: f.storePath, Now: l.cfg.Now}
		facts, _, err := stager.prepareTrunkFixerFacts(ctx, stagedItem{ItemID: fixerID}, StageSpec{ItemID: fixerID, RunID: "run-zero-1"})
		if err != nil {
			t.Fatalf("prepareTrunkFixerFacts: %v", err)
		}
		if strings.Contains(facts, "Earlier fixers on this check or package:") {
			t.Fatalf("expected cross-fixer section to be omitted when zero matches exist, got:\n%s", facts)
		}
		for _, want := range []string{
			"confirmed failing on tip: " + sel,
			"go -C tools/tillr-drain test github.com/mschulkind-oss/tillr-drain/drain -count=1 -run '^TestZeroMatch$'",
			"forbidden",
			"tillr-gate shards",
		} {
			if !strings.Contains(facts, want) {
				t.Fatalf("facts missing %q:\n%s", want, facts)
			}
		}
	})

	t.Run("overlapping landed closed held refused and diff-tree fallback are projected read-only", func(t *testing.T) {
		f, l, _, red := fixerRoutingFixture(t)
		selCur := "go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestTargetCur"
		fixerID := TrunkFixerID(red)

		// Commit a landed fix in git so git diff-tree succeeds for it.
		if err := os.MkdirAll(filepath.Join(f.root, "tools/tillr-drain/drain"), 0o755); err != nil {
			t.Fatal(err)
		}
		writeForkFile(t, filepath.Join(f.root, "tools/tillr-drain/drain/repaired.go"), "package drain\n")
		runGit(t, f.root, "add", "tools/tillr-drain/drain/repaired.go")
		runGit(t, f.root, "commit", "-m", "fix(drain): repair shared helper")
		landedSHA := strings.TrimSpace(runGit(t, f.root, "rev-parse", "HEAD"))

		now := l.cfg.Now()
		landedID := "fixer-main-landed111111"
		missingID := "fixer-main-missing11111"
		heldID := "fixer-main-held11111111"

		var eventsBefore int
		fixtureWrite(t, f, func(tx *store.Tx) error {
			if _, err := tx.Exec(`UPDATE item_criteria SET text=? WHERE item_id=? AND criterion_id='trunk-green'`,
				"the full gate is green at "+shortSHA(red)+" (red: "+selCur+")", fixerID); err != nil {
				return err
			}
			insert := func(id, state, crit, waitingOn, closeReason string, at time.Time) error {
				if _, err := tx.Exec(
					`INSERT INTO items(item_id, title, state, allowed_paths, waiting_on, close_reason, updated_at, seat)
					 VALUES(?, 'fix trunk', 'in-queue', '["tools/tillr-drain/drain/"]', ?, ?, ?, 'build')`,
					id, waitingOn, closeReason, at.UnixMilli(),
				); err != nil {
					return err
				}
				if state != "in-queue" {
					if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, id); err != nil {
						return err
					}
				}
				_, err := tx.Exec(
					`INSERT INTO item_criteria(item_id, criterion_id, text, state, claim_class)
					 VALUES(?, 'trunk-green', ?, 'not-done', 'verification-only')`,
					id, crit,
				)
				return err
			}
			if err := insert(landedID, "landed",
				"the full gate is green at "+shortSHA(red)+" (red: go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestEarlierA)",
				"", "", now.Add(-5*time.Minute)); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO landings(event_seq, item_id, run_id, base_sha, head_sha, trunk_before, trunk_after, gated_tree, landed_tree, verdict_id, result)
				 VALUES(901, ?, 'run-l901', ?, ?, ?, ?, 'gt', 'lt', 'v901', 'landed')`,
				landedID, red, landedSHA, red, landedSHA,
			); err != nil {
				return err
			}
			if err := insert(missingID, "landed",
				"the full gate is green at "+shortSHA(red)+" (red: go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestEarlierB)",
				"", "", now.Add(-10*time.Minute)); err != nil {
				return err
			}
			if _, err := tx.Exec(
				`INSERT INTO landings(event_seq, item_id, run_id, base_sha, head_sha, trunk_before, trunk_after, gated_tree, landed_tree, verdict_id, result)
				 VALUES(902, ?, 'run-l902', ?, 'deadbeef', ?, 'deadbeefdeadbeefdeadbeefdeadbeefdeadbeef', 'gt', 'lt', 'v902', 'landed')`,
				missingID, red, red,
			); err != nil {
				return err
			}
			if err := insert(heldID, "blocked",
				"the full gate is green at "+shortSHA(red)+" (red: go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain:TestEarlierC)",
				"owner", "", now.Add(-15*time.Minute)); err != nil {
				return err
			}
			refusalRaw, _ := json.Marshal(map[string]any{
				"item_id":        heldID,
				"step":           "gate",
				"failing_checks": []string{"go-test-drain"},
				"checks": []map[string]any{
					{
						"check_id": "go-test-drain",
						"failing": []map[string]any{
							{
								"id":    "go-test-drain",
								"cases": []map[string]any{{"name": "TestEarlierC"}},
							},
						},
					},
				},
			})
			if _, err := tx.Exec(`INSERT INTO events(kind, ts, actor, object_type, object_id, payload) VALUES('drain.refusal', ?, 'drain', 'run', 'run-h1', ?)`,
				now.Add(-14*time.Minute).UnixMilli(), string(refusalRaw)); err != nil {
				return err
			}
			return nil
		})

		s, err := store.OpenRead(ctx, f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&eventsBefore)
		}); err != nil {
			s.Close()
			t.Fatal(err)
		}
		s.Close()

		stager := &LaneStager{Root: f.root, Store: f.storePath, Now: l.cfg.Now}
		facts, _, err := stager.prepareTrunkFixerFacts(ctx, stagedItem{ItemID: fixerID}, StageSpec{ItemID: fixerID, RunID: "run-overlap-1"})
		if err != nil {
			t.Fatalf("prepareTrunkFixerFacts: %v", err)
		}

		for _, want := range []string{
			"Earlier fixers on this check or package:",
			landedID,
			"fix(drain): repair shared helper",
			"tools/tillr-drain/drain/repaired.go",
			missingID,
			"(paths unavailable)",
			heldID,
			"refusal(gate): go-test-drain(TestEarlierC)",
			"go -C tools/tillr-drain test github.com/mschulkind-oss/tillr-drain/drain -count=1 -run '^TestTargetCur$'",
		} {
			if !strings.Contains(facts, want) {
				t.Fatalf("facts missing %q:\n%s", want, facts)
			}
		}

		// Verify read-only projection wrote no store events.
		s2, err := store.OpenRead(ctx, f.storePath)
		if err != nil {
			t.Fatal(err)
		}
		defer s2.Close()
		var eventsAfter int
		if err := s2.ReadTx(ctx, func(r *store.Reader) error {
			return r.QueryRow(`SELECT COUNT(*) FROM events`).Scan(&eventsAfter)
		}); err != nil {
			t.Fatal(err)
		}
		if eventsAfter != eventsBefore {
			t.Fatalf("events count changed from %d to %d during read-only projection", eventsBefore, eventsAfter)
		}
	})
}
