package drain

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestJudgeDefectiveRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, step, detail string
		evidence           []string
		landingClaim       bool
	}{
		{"diff", "judge-defective-evidence-mismatch", "diff:candidate.diff", []string{"diff:candidate.diff"}, false},
		{"changed-path", "judge-defective-evidence-mismatch", "file:tools/item-a/result.txt:1", []string{"file:tools/item-a/result.txt:1"}, false},
		{"bare-path", "judge-defective-evidence-mismatch", "tools/item-a/result.txt:1", []string{"tools/item-a/result.txt:1"}, false},
		{"close-refused", "judge-defective-close-refused", `item "item-a" is being landed by run concurrent-landing`, []string{"criterion:c1", "diff:candidate.diff"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, l, s := judgeRouteFixture(t, "pass")
			s.entries = []item.JudgeEntry{{
				CriterionID: "c1", CriterionHash: item.CriterionHash("the first criterion of item-a"),
				Verdict: item.VerdictDefective, ClaimClass: item.ClaimVerification,
				Reason: "the first judge reason", Evidence: tc.evidence,
			}}
			if tc.landingClaim {
				// A historical landing does not bar a later close; an active claim does.
				tip := runGit(t, f.root, "rev-parse", "HEAD")
				s.afterJudge = func() {
					fixtureWrite(t, f, func(tx *store.Tx) error {
						_, err := tx.Exec(`INSERT INTO landing_claims(run_id,item_id,base_ref,head_sha,commit_sha,trunk_before,claimed_at)
 VALUES('concurrent-landing','item-a','refs/heads/main',?,?,?,?)`, tip, tip, tip, l.cfg.Now().UnixMilli())
						return err
					})
				}
			}
			result := &LoopResult{}
			for i := 0; i < 4; i++ {
				if _, err := l.pass(context.Background(), result); err != nil {
					t.Fatal(err)
				}
				drainOwned(t, l, result)
			}
			if !reflect.DeepEqual(s.order, []string{"worker", "judge"}) || !reflect.DeepEqual(result.RefusedSteps, map[string]int{tc.step: 1}) {
				t.Errorf("order %v and refusals %v; want one judge hold %s", s.order, result.RefusedSteps, tc.step)
			}
			judge := s.runs[1].RunID
			fixtureRead(t, f, func(r *store.Reader) error {
				var state, lane string
				var verdicts int
				if err := r.QueryRow(`SELECT state, (SELECT state FROM lanes WHERE lane_id='lane-1'),
 (SELECT COUNT(*) FROM events WHERE kind='item.verdict') FROM items WHERE item_id='item-a'`).Scan(&state, &lane, &verdicts); err != nil {
					return err
				}
				if state != StateInQueue || lane != "idle" || verdicts != 0 {
					t.Errorf("state=%s lane=%s recorded verdicts=%d; want queued, idle, and no verdicts", state, lane, verdicts)
				}
				var detail string
				if err := r.QueryRow(`SELECT json_extract(payload,'$.detail') FROM events
 WHERE kind='drain.refusal' AND object_id=? AND json_extract(payload,'$.step')=?`, judge, tc.step).Scan(&detail); err != nil {
					return err
				}
				if !strings.Contains(detail, judge) || !strings.Contains(detail, tc.detail) ||
					(!tc.landingClaim && !strings.Contains(detail, "not-done")) {
					t.Errorf("refusal detail %q must explain %q and name %s", detail, tc.detail, judge)
				}
				answer, err := Why(r, Pass{Now: l.cfg.Now().Format(time.RFC3339), Build: l.plannerBuild(), BriefTemplate: &l.cfg.Stage.(*LaneStager).Template}, l.cfg.Policy, &VantageQuestions{Root: f.root})
				if err != nil {
					return err
				}
				for _, row := range answer.Rows {
					if row.ItemID == "item-a" && row.Reason == tc.step && strings.Contains(row.Why, detail) {
						return nil
					}
				}
				t.Errorf("waiting view omitted %s and its detail: %+v", tc.step, answer.Rows)
				return nil
			})
		})
	}
}

func TestJudgeFailingDispositions(t *testing.T) {
	if testing.Short() {
		t.Skip("heavy multi-lane/integration stress test; run without -short")
	}
	t.Parallel()
	cases := []struct {
		name     string
		verdicts []string
		outcome  string
	}{
		{"blocked", []string{item.VerdictBlocked}, item.VerdictBlocked},
		{"defective", []string{item.VerdictDefective}, item.VerdictDefective},
		{"done-defective", []string{item.VerdictDone, item.VerdictDefective}, item.VerdictDefective},
		{"done-blocked", []string{item.VerdictDone, item.VerdictBlocked}, item.VerdictBlocked},
		{"not-done-defective", []string{item.VerdictNotDone, item.VerdictDefective}, item.VerdictDefective},
		{"blocked-defective", []string{item.VerdictBlocked, item.VerdictDefective}, item.VerdictDefective},
		{"not-done-blocked", []string{item.VerdictNotDone, item.VerdictBlocked}, item.VerdictBlocked},
	}
	for _, tc := range cases {
		// Exercise both file orders: the first failing entry need not be the controlling kind.
		for _, reverse := range []bool{false, true} {
			name := tc.name
			if reverse {
				name += "-reversed"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f, l, s := judgeRouteFixture(t, "pass")
				l.cfg.Policy.Seats["design"] = "reviewer"
				trunk := runGit(t, f.root, "rev-parse", "HEAD")
				verdicts := append([]string(nil), tc.verdicts...)
				if reverse {
					for i, j := 0, len(verdicts)-1; i < j; i, j = i+1, j-1 {
						verdicts[i], verdicts[j] = verdicts[j], verdicts[i]
					}
				}
				fixtureWrite(t, f, func(tx *store.Tx) error {
					if len(verdicts) > 1 {
						_, err := tx.Exec(`INSERT INTO item_criteria(item_id,criterion_id,text,state,claim_class) VALUES('item-a','c2','second criterion','not-done','verification-only')`)
						return err
					}
					return nil
				})
				controlling := ""
				var checkedFindings []verifyFindingRecord
				for i, verdict := range verdicts {
					id, text := "c1", "the first criterion of item-a"
					if i == 1 {
						id, text = "c2", "second criterion"
					}
					reason := id + " judge reason"
					evidence := []string{"diff:candidate.diff"}
					if verdict == item.VerdictDefective {
						evidence = []string{"criterion:" + id}
					}
					entry := item.JudgeEntry{CriterionID: id, CriterionHash: item.CriterionHash(text), Verdict: verdict, ClaimClass: item.ClaimVerification, Reason: reason, Evidence: evidence, WaitingOn: json.RawMessage(`{"waiter":"plan","reason":"nested reason does not override the entry"}`)}
					if verdict == item.VerdictNotDone {
						entry.Findings = item.VerdictFindings{{Kind: "regression", Case: "The tested behavior previously passed.", Paths: []string{"file:tools/item-a/result.txt"}}}
						checkedFindings = append(checkedFindings, verifyFindingRecord{Criterion: id, Reason: reason, Findings: entry.Findings})
					}
					s.entries = append(s.entries, entry)
					if verdict == tc.outcome {
						controlling = id
					}
				}
				result := &LoopResult{}
				passes := 4
				if tc.outcome == item.VerdictDefective {
					// Pass 1 runs the worker and its judge; a defective verdict reopens the
					// item and raises a conflict waiting on design, so pass 2 dispatches the
					// design seat rather than holding idle.
					passes = 1
				}
				for i := 0; i < passes; i++ {
					if _, err := l.pass(context.Background(), result); err != nil {
						t.Fatal(err)
					}
					drainOwned(t, l, result)
				}
				if !reflect.DeepEqual(s.order, []string{"worker", "judge"}) {
					t.Fatalf("gate or landing ran: %v", s.order)
				}
				if tc.outcome == item.VerdictDefective {
					next := mustPlan(t, l)[0].decision
					if next.Action != ActionDispatch || next.Seat != "design" || next.Reason != ReasonConflictDesign {
						t.Fatalf("next plan after defective verdict = %+v, want design dispatch (%s)", next, ReasonConflictDesign)
					}
				}
				if got := runGit(t, f.root, "rev-parse", "HEAD"); got != trunk {
					t.Errorf("trunk moved: %s -> %s", trunk, got)
				}
				fixtureRead(t, f, func(r *store.Reader) error {
					var state, reason, by, waiting string
					if err := r.QueryRow(`SELECT state,close_reason,closed_by,waiting_on FROM items WHERE item_id='item-a'`).Scan(&state, &reason, &by, &waiting); err != nil {
						return err
					}
					var n int
					if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind='item.verdict'`).Scan(&n); err != nil {
						return err
					}
					var raw []byte
					if err := r.QueryRow(`SELECT payload FROM events WHERE kind='drain.refusal' AND object_id=?`, s.runs[1].RunID).Scan(&raw); err != nil {
						return err
					}
					var refusal refusalPayload
					if err := json.Unmarshal(raw, &refusal); err != nil {
						return err
					}
					if tc.outcome == item.VerdictDefective {
						if refusal.VerifyFeedback != nil {
							t.Errorf("already recorded findings duplicated in refusal: %s", raw)
						}
						// The defective close is routed to the design seat: the item is reopened and
						// raised as a conflict waiting on design, with the reason and frozen text.
						if state == "closed" || reason != "defective: "+controlling+": "+controlling+" judge reason" || !strings.Contains(by, "-judge;") {
							t.Errorf("closure %s / %s / %s", state, reason, by)
						}
						var conflict string
						if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id='item-a' ORDER BY seq LIMIT 1`, item.ConflictKind).Scan(&conflict); err != nil {
							return err
						}
						if !strings.Contains(conflict, `"waiting_on":"design"`) || !strings.Contains(conflict, controlling+" judge reason") {
							t.Errorf("defective close did not raise a design conflict with the verdict reason: %s", conflict)
						}
						if n != len(verdicts) {
							t.Errorf("intake recorded %d verdicts, want %d", n, len(verdicts))
						}
						for _, entry := range s.entries {
							var criterionState, payload string
							if err := r.QueryRow(`SELECT state FROM item_criteria WHERE item_id='item-a' AND criterion_id=?`, entry.CriterionID).Scan(&criterionState); err != nil {
								return err
							}
							if criterionState != entry.Verdict {
								t.Errorf("criterion %s state %s, want %s", entry.CriterionID, criterionState, entry.Verdict)
							}
							if err := r.QueryRow(`SELECT payload FROM events WHERE kind='item.verdict' AND json_extract(payload,'$.criterion_id')=?`, entry.CriterionID).Scan(&payload); err != nil {
								return err
							}
							if !strings.Contains(payload, `"actor_kind":"agent"`) || !strings.Contains(payload, s.workerHead) {
								t.Errorf("unbound intake %s", payload)
							}
							var recorded struct {
								Findings item.VerdictFindings `json:"findings"`
							}
							if err := json.Unmarshal([]byte(payload), &recorded); err != nil {
								return err
							}
							if !reflect.DeepEqual(recorded.Findings, entry.Findings) {
								t.Errorf("wrong findings in recorded verdict: %s", payload)
							}
						}
					} else {
						var want *verifyFeedback
						if len(checkedFindings) > 0 {
							want = &verifyFeedback{Findings: checkedFindings}
						}
						if refusal.Step != ReasonJudgeBlocked || refusal.Detail != controlling+" judge reason" || refusal.Evidence != "" || !reflect.DeepEqual(refusal.VerifyFeedback, want) {
							t.Errorf("blocked refusal lost disposition or findings: %s", raw)
						}
						var got item.WaitingOn
						if err := json.Unmarshal([]byte(waiting), &got); err != nil {
							t.Fatal(err)
						}
						if state != StateBlocked || got.Waiter != "plan" || got.Reason != controlling+" judge reason" {
							t.Errorf("block %s / %+v", state, got)
						}
						if n != 0 {
							t.Errorf("blocked intake recorded %d verdicts", n)
						}
						answer, err := Why(r, Pass{Now: l.cfg.Now().Format(time.RFC3339), Build: l.plannerBuild(), BriefTemplate: &l.cfg.Stage.(*LaneStager).Template}, l.cfg.Policy, &VantageQuestions{Root: f.root})
						if err != nil {
							return err
						}
						found := false
						for _, row := range answer.Rows {
							if row.ItemID == "item-a" {
								found = true
								if row.Class != "waits on work" || row.Mover != "design seat; resolve the recorded planning hold" || row.Why != got.Reason {
									t.Errorf("live waiting hides judge blocker: %+v", row)
								}
							}
						}
						if !found {
							t.Error("live waiting lost blocked item")
						}
					}
					var laneState string
					if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id='lane-1'`).Scan(&laneState); err != nil {
						return err
					}
					if laneState != "idle" {
						t.Errorf("lane not freed: %s", laneState)
					}
					return nil
				})
				if s.mechanical != 0 || result.Landed != 0 {
					t.Errorf("unexpected retirement: %d / %+v", s.mechanical, result)
				}
			})
		}
	}
}
