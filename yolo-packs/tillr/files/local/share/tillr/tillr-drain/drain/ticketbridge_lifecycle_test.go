package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	plannerpkg "github.com/mschulkind-oss/tillr-drain/internal/planner"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func seedTicketLinkForDrainTest(t *testing.T, f refusalLoopFixture, itemID, bridgeName, extID string) {
	t.Helper()
	now := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC).UnixMilli()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO external_ticket_links (
				link_id, item_id, bridge_name, direction, external_id, reply_to_id, active, created_at, updated_at
			) VALUES (?, ?, ?, 'inbound', ?, 'c-root', 1, ?, ?)`,
			"link-"+itemID, itemID, bridgeName, extID, now, now,
		)
		return err
	})
}

func readOutboxStatusesAndPayloads(t *testing.T, f refusalLoopFixture, itemID string) ([]string, []map[string]any) {
	t.Helper()
	var statuses []string
	var payloads []map[string]any
	fixtureRead(t, f, func(r *store.Reader) error {
		rows, err := r.Query(`SELECT payload_json FROM external_ticket_outbox WHERE item_id = ? ORDER BY outbox_id ASC`, itemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			var m map[string]any
			if err := json.Unmarshal([]byte(raw), &m); err != nil {
				return err
			}
			status, _ := m["status"].(string)
			statuses = append(statuses, status)
			payloads = append(payloads, m)
		}
		return rows.Err()
	})
	return statuses, payloads
}

func TestTicketBridgeDrainLifecycleWiring(t *testing.T) {
	ctx := context.Background()
	f, l := passFixture(t, "item-a")
	seedTicketLinkForDrainTest(t, f, "item-a", "fb", "FB-42")
	toml := `[[tickets.bridge]]
name = "fb"
adapter = ["tillr-bridge-fake"]
mode = "bidirectional"
actor = "project:tillr/agent"
sync_in_progress = true
`
	if err := os.WriteFile(filepath.Join(f.root, ".tillr.toml"), []byte(toml), 0o644); err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 7, 16, 0, 0, 0, time.UTC)

	// 1. recordDispatchStaged enqueues in_progress when sync_in_progress = true.
	l.cfg.Lanes = []string{"lane-1"}
	plan := mustPlan(t, l)[0]
	base := runGit(t, f.root, "rev-parse", TrunkRef)
	ok, work, err := l.applyPlan(ctx, plan, base, now)
	if !ok || err != nil || work == nil {
		t.Fatalf("applyPlan: ok=%v work=%+v err=%v", ok, work, err)
	}
	d := work.Decision
	committed, err := l.recordDispatchStaged(ctx, d, base, filepath.Join(f.root, "req.json"), now)
	if err != nil || !committed {
		t.Fatalf("recordDispatchStaged = (%v, %v), want (true, nil)", committed, err)
	}

	// 2. recordObstacleHold (ObstacleOwner) enqueues needs_info with internal paths stripped.
	obs := parseObstacle("RESULT: blocked\nOBSTACLE: owner\nQUESTION: Check /workspace/.tillr/lanes/item-a/worktree/main.go — which port?\n")
	if err := l.recordObstacleHold(ctx, d, obs); err != nil {
		t.Fatalf("recordObstacleHold: %v", err)
	}

	// 3. plannerpkg.RecordPassDecision (ActionHold + ReasonQuestionOpen) enqueues needs_info.
	fixtureWrite(t, f, func(tx *store.Tx) error {
		return plannerpkg.RecordPassDecision(tx, plannerpkg.Decision{
			DecisionID:   "dec-oq-1",
			ItemID:       "item-a",
			Action:       drainmodel.ActionHold,
			Reason:       drainmodel.ReasonQuestionOpen,
			QuestionRefs: []string{"Q-1"},
		}, now.Add(time.Second))
	})

	// 4. saveBlockConflictWithQuota (WaitingOn=owner, Status=owner) enqueues needs_info.
	if err := l.saveBlockConflictWithQuota(ctx, item.Conflict{
		ConflictID: "conf-1",
		ItemID:     "item-a",
		RunID:      "run-conflict-1",
		BodyRef:    "docs/design/test.md",
		WaitingOn:  "owner",
		Status:     "owner",
		Text:       "Which option should apply?",
	}, ""); err != nil {
		t.Fatalf("saveBlockConflictWithQuota: %v", err)
	}

	statuses, payloads := readOutboxStatusesAndPayloads(t, f, "item-a")
	wantStatuses := []string{"in_progress", "needs_info", "needs_info", "needs_info"}
	if len(statuses) != len(wantStatuses) {
		t.Fatalf("outbox statuses = %v, want %v", statuses, wantStatuses)
	}
	for i, w := range wantStatuses {
		if statuses[i] != w {
			t.Fatalf("status[%d] = %q, want %q", i, statuses[i], w)
		}
	}
	if comment, _ := payloads[1]["comment"].(string); strings.Contains(comment, ".tillr/lanes") {
		t.Fatalf("recordObstacleHold leaked internal path: %q", comment)
	}
}

func TestTicketBridgeCompleteItemJudgeAndStateLandedPropagateTrunkAfter(t *testing.T) {
	ctx := context.Background()

	// Judge branch via completeItem -> recordLandedJudge.
	f, l, _, c := prepareJudgeCandidate(t, "pass")
	seedTicketLinkForDrainTest(t, f, c.ItemID, "fb", "FB-100")
	judged, accepted, err := l.judgeCandidate(ctx, c, &LoopResult{})
	if err != nil || !accepted {
		t.Fatalf("judgeCandidate = (%v, %v), want (true, nil)", accepted, err)
	}
	checkedReceipt, err := l.checkJudgeForLanding(ctx, judged)
	if err != nil {
		t.Fatalf("checkJudgeForLanding: %v", err)
	}
	const landedSHA = "cafebabe1234567890"
	checkedReceipt.Options.Landed = landedSHA
	judged.Judge = checkedReceipt
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`
			INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq)
			VALUES(?,?,?,'fixture-verdict','landed',?,?,?,?,1)`,
			"landing-"+judged.RunID, judged.ItemID, judged.RunID, judged.BaseSHA, judged.HeadSHA, judged.BaseSHA, landedSHA)
		return err
	})
	if err := l.completeItem(ctx, judged); err != nil {
		t.Fatalf("completeItem (judge branch): %v", err)
	}
	statuses, payloads := readOutboxStatusesAndPayloads(t, f, judged.ItemID)
	if len(statuses) != 1 || statuses[0] != "resolved" {
		t.Fatalf("judge branch outbox statuses = %v, want [resolved]", statuses)
	}
	if gotSHA, _ := payloads[0]["commit_sha"].(string); gotSHA != landedSHA {
		t.Fatalf("judge branch resolved commit_sha = %q, want %q", gotSHA, landedSHA)
	}

	// Direct StateLanded branch (used by ProcessSteps.ItemState -> tillr-item state --state landed).
	f2, _ := passFixture(t, "item-b")
	seedTicketLinkForDrainTest(t, f2, "item-b", "fb", "FB-200")
	const directSHA = "deadbeef0987654321"
	fixtureWrite(t, f2, func(tx *store.Tx) error {
		if _, err := tx.Exec(`
			INSERT INTO landings(landing_id,item_id,run_id,verdict_id,result,base_sha,head_sha,trunk_before,trunk_after,event_seq)
			VALUES('landing-b','item-b','run-b','v-b','landed','aaa','bbb','aaa',?,1)`,
			directSHA); err != nil {
			return err
		}
		_, err := item.SetStateWithReceipt(ctx, tx, "item-b", StateLanded, time.Date(2026, 12, 7, 17, 0, 0, 0, time.UTC), item.MoveReceipt{
			FinishExistingLanding: true,
			ResolvesVia:           "commit:" + directSHA,
			Reason:                "landed",
			By:                    "test",
		})
		return err
	})
	statuses2, payloads2 := readOutboxStatusesAndPayloads(t, f2, "item-b")
	if len(statuses2) != 1 || statuses2[0] != "resolved" {
		t.Fatalf("SetState(landed) outbox statuses = %v, want [resolved]", statuses2)
	}
	if gotSHA, _ := payloads2[0]["commit_sha"].(string); gotSHA != directSHA {
		t.Fatalf("SetState(landed) resolved commit_sha = %q, want %q", gotSHA, directSHA)
	}
}
