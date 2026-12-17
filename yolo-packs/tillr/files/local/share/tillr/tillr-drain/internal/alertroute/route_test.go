package alertroute

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func seedEpisode(t *testing.T, s *store.Store, id, rule, state, settlement string, seq int) {
	t.Helper()
	err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, episode_num, state, severity, condition_fingerprint, opened_seq, opened_at, last_observed_seq, last_observed_at, bundle_json, settlement_state)
			VALUES (?, ?, 'global', 1, ?, 'warning', 'fp', ?, 1, ?, 1, '{}', ?)`, id, rule, state, seq, seq, settlement)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestRouteAlertItemInheritsSubjectTopicsAndRuleFamily(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const subject = "item-subject"
	var createdID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words: []byte("subject"), Title: "Subject", Topics: []string{"explicit-topic"},
			Destination: item.Destination{To: "last"}, At: time.Now().UTC(), By: "owner",
		})
		if err != nil {
			return err
		}
		var payload struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return err
		}
		createdID = payload.ItemID
		_, err = tx.Exec(`INSERT INTO alert_episodes(alert_id,rule_id,subject_key,episode_num,state,severity,condition_fingerprint,opened_seq,opened_at,last_observed_seq,last_observed_at,bundle_json,settlement_state) VALUES('alrt-topic','retry-loop',?,1,'resolved','warning','fp',1,1,1,1,'{}','uninvestigated')`, createdID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	filed, err := Route(ctx, s, time.Now().UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(filed) != 1 {
		t.Fatalf("filed = %+v", filed)
	}
	var topics []string
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		topics, err = item.ItemTopics(rd, filed[0].ItemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(topics, ","); got != "explicit-topic,retry-loop" {
		t.Fatalf("alert topics = %q", got)
	}

	// A non-item subject has no inherited tags, but still carries the alert's rule family.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes(alert_id,rule_id,subject_key,episode_num,state,severity,condition_fingerprint,opened_seq,opened_at,last_observed_seq,last_observed_at,bundle_json,settlement_state) VALUES('alrt-untagged','gate-timing','global',1,'resolved','warning','fp',2,2,2,2,'{}','uninvestigated')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	filed, err = Route(ctx, s, time.Now().UTC(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(filed) != 1 {
		t.Fatalf("untagged filed = %+v", filed)
	}
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		var err error
		topics, err = item.ItemTopics(rd, filed[0].ItemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(topics, ","); got != "gate-timing" {
		t.Fatalf("rule-only alert topics = %q", got)
	}
}

func TestRouteFilesDeduplicatedItemsForUninvestigatedResolvedAlerts(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	seedEpisode(t, s, "alrt-routed", "rule-a", "resolved", "uninvestigated", 1)
	seedEpisode(t, s, "alrt-skipped-rule", "rule-triage", "resolved", "uninvestigated", 2)
	seedEpisode(t, s, "alrt-open", "rule-a", "open", "uninvestigated", 3)
	seedEpisode(t, s, "alrt-investigated", "rule-a", "resolved", "investigated", 4)
	seedEpisode(t, s, "alrt-settled", "rule-a", "resolved", "settled", 5)

	filed, err := Route(ctx, s, now, map[string]bool{"rule-triage": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(filed) != 1 || filed[0].AlertID != "alrt-routed" || filed[0].ItemID == "" {
		t.Fatalf("filed = %+v, want one item for alrt-routed", filed)
	}

	var linked int
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COUNT(*) FROM alert_item_links WHERE alert_id='alrt-routed' AND item_id=? AND relation='filed'`, filed[0].ItemID).Scan(&linked)
	}); err != nil {
		t.Fatal(err)
	}
	if linked != 1 {
		t.Fatalf("alert link rows = %d, want 1", linked)
	}

	// The linked alert drops out of the next read, so a second pass files nothing.
	again, err := Route(ctx, s, now.Add(time.Minute), map[string]bool{"rule-triage": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Fatalf("second pass filed %+v, want none", again)
	}
	var items int
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COUNT(*) FROM items`).Scan(&items)
	}); err != nil {
		t.Fatal(err)
	}
	if items != 1 {
		t.Fatalf("items = %d, want 1", items)
	}
}

func routeStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func TestRouteFilesOneOpenItemPerRule(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s := routeStore(t)
	for i := 1; i <= 5; i++ {
		seedEpisode(t, s, fmt.Sprintf("alrt-a%d", i), "rule-a", "resolved", "uninvestigated", i)
	}
	seedEpisode(t, s, "alrt-b1", "rule-b", "resolved", "uninvestigated", 6)
	filed, err := Route(ctx, s, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(filed) != 2 {
		t.Fatalf("filed = %+v, want one item per rule", filed)
	}
	var links int
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		return rd.QueryRow(`SELECT COUNT(*) FROM alert_item_links WHERE relation='filed' AND alert_id LIKE 'alrt-a%'`).Scan(&links)
	}); err != nil {
		t.Fatal(err)
	}
	if links != 5 {
		t.Fatalf("rule-a episodes linked = %d, want all 5 on the one item", links)
	}
	// A new resolved episode for a rule with an open item files nothing.
	seedEpisode(t, s, "alrt-a6", "rule-a", "resolved", "uninvestigated", 7)
	again, err := Route(ctx, s, now.Add(time.Minute), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(again) != 0 {
		t.Fatalf("filed %+v while rule-a had an open item", again)
	}
	// Once the item lands, the rule may file again.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='landed' WHERE item_id=?`, filed[0].ItemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	after, err := Route(ctx, s, now.Add(2*time.Minute), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 1 || after[0].AlertID != "alrt-a6" {
		t.Fatalf("after landing filed %+v, want one item for alrt-a6", after)
	}
}

func TestRouteFilesAgainAfterInvestigationItemClosed(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s := routeStore(t)
	seedEpisode(t, s, "alrt-a1", "rule-a", "resolved", "uninvestigated", 1)
	filed, err := Route(ctx, s, now, nil)
	if err != nil || len(filed) != 1 {
		t.Fatalf("first pass filed %+v, err %v; want one item", filed, err)
	}
	seedEpisode(t, s, "alrt-a2", "rule-a", "resolved", "uninvestigated", 2)
	if held, err := Route(ctx, s, now.Add(time.Minute), nil); err != nil || len(held) != 0 {
		t.Fatalf("filed %+v (err %v) while the item was open", held, err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`UPDATE items SET state='closed' WHERE item_id=?`, filed[0].ItemID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	after, err := Route(ctx, s, now.Add(2*time.Minute), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 1 || after[0].AlertID != "alrt-a2" {
		t.Fatalf("after closing filed %+v, want one item for alrt-a2", after)
	}
}

func TestRouteBoundsHistoricalBackfillPerRule(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s := routeStore(t)
	total := MaxEpisodesPerRule + 15
	for i := 1; i <= total; i++ {
		seedEpisode(t, s, fmt.Sprintf("alrt-%03d", i), "rule-a", "resolved", "uninvestigated", i)
	}
	filed, err := Route(ctx, s, now, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(filed) != 1 || filed[0].AlertID != fmt.Sprintf("alrt-%03d", total) {
		t.Fatalf("filed = %+v, want one item keyed on the newest episode", filed)
	}
	var links, oldest int
	if err := s.ReadTx(ctx, func(rd *store.Reader) error {
		if err := rd.QueryRow(`SELECT COUNT(*) FROM alert_item_links WHERE relation='filed'`).Scan(&links); err != nil {
			return err
		}
		return rd.QueryRow(`SELECT COUNT(*) FROM alert_item_links WHERE alert_id='alrt-001'`).Scan(&oldest)
	}); err != nil {
		t.Fatal(err)
	}
	if links != MaxEpisodesPerRule || oldest != 0 {
		t.Fatalf("linked %d episodes (oldest linked=%d), want the newest %d only", links, oldest, MaxEpisodesPerRule)
	}
}

func TestRouteDoesNotRefileAfterExplicitOperatorOrWhaleClosure(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)

	for _, actor := range []string{"whale", "operator", "operator-session", "owner", "Whale"} {
		t.Run(actor, func(t *testing.T) {
			s := routeStore(t)
			// Seed more than MaxEpisodesPerRule episodes so unlinked episodes remain after filing.
			for i := 1; i <= MaxEpisodesPerRule+2; i++ {
				seedEpisode(t, s, fmt.Sprintf("alrt-%02d", i), "rule-a", "resolved", "uninvestigated", i)
			}
			filed, err := Route(ctx, s, now, nil)
			if err != nil || len(filed) != 1 {
				t.Fatalf("first pass filed %+v, err %v; want one item", filed, err)
			}
			// Explicitly close the filed investigation item via item.Close as the actor.
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := item.Close(ctx, tx, filed[0].ItemID, "not investigating", actor, now.Add(time.Minute))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			// A new resolved episode for the same rule also arrives.
			seedEpisode(t, s, "alrt-new", "rule-a", "resolved", "uninvestigated", MaxEpisodesPerRule+3)

			// Subsequent Route passes must not immediately re-file for rule-a.
			after, err := Route(ctx, s, now.Add(2*time.Minute), nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(after) != 0 {
				t.Fatalf("after %s closed item, Route re-filed %+v; want none", actor, after)
			}
		})
	}
}

func TestRouteDoesNotRefileAfterOperatorClosureLeavesOtherRulesAlone(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	s := routeStore(t)

	seedEpisode(t, s, "alrt-a1", "rule-a", "resolved", "uninvestigated", 1)
	filed, err := Route(ctx, s, now, nil)
	if err != nil || len(filed) != 1 {
		t.Fatalf("first pass filed %+v, err %v; want one item", filed, err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, filed[0].ItemID, "superseded", "whale", now.Add(time.Minute))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	seedEpisode(t, s, "alrt-a2", "rule-a", "resolved", "uninvestigated", 2)
	seedEpisode(t, s, "alrt-b1", "rule-b", "resolved", "uninvestigated", 3)

	after, err := Route(ctx, s, now.Add(2*time.Minute), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 1 || after[0].AlertID != "alrt-b1" {
		t.Fatalf("after whale closed rule-a, Route filed %+v; want only alrt-b1", after)
	}
}

func TestWordsAskForInvestigationOnTheAlert(t *testing.T) {
	w := Words(watch.UnroutedEpisode{AlertID: "alrt-1", RuleID: "r", SubjectKey: "k", Severity: "warning"})
	if !strings.Contains(w, "alrt-1") || !strings.Contains(w, "root-cause finding") {
		t.Fatalf("words do not ask for an investigation finding:\n%s", w)
	}
	dl := item.DenyList{
		Entries: []item.DenyEntry{
			{Path: ".tillr", Reason: "the store and lane state belong to the loop"},
			{Path: ".forks", Reason: "fork checkouts and the shared cache are not trunk deliverables"},
			{Content: "item-declaration", Reason: "item declarations cannot be edited or removed; only idea intake and document triage may add them"},
		},
	}
	if err := dl.CheckRequestBoilerplate("", []byte(w), nil); err != nil {
		t.Fatalf("Words failed deny-list boilerplate validation: %v\n%s", err, w)
	}
}

func TestRouteWithOptionsSkipsCoreAndShippedRulesInConsumerRepos(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)

	shippedFS := fstest.MapFS{
		"drain-backend-closed.toml": &fstest.MapFile{Data: []byte(`
[[rule]]
id = "drain-backend-closed"
scope = "core"
severity = "high"

[rule.reads]
events = ["item.conflict"]

[rule.when]
pattern = "consecutive_count"
group_by = "global"
match = "1 == 1"
threshold = 1
window = "1h"

[rule.guidance]
summary = "backend closed"
check = ["check"]
do = ["do"]

[rule.delivery]
remediation = "auto-item"
receiver = "operator-session"
`)},
		"trunk-proof-lag.toml": &fstest.MapFile{Data: []byte(`
[[rule]]
id = "trunk-proof-lag"
scope = "charter:custom"
severity = "warning"

[rule.reads]
events = ["item.conflict"]

[rule.when]
pattern = "consecutive_count"
group_by = "global"
match = "1 == 1"
threshold = 1
window = "1h"

[rule.guidance]
summary = "trunk proof lag"
check = ["check"]
do = ["do"]

[rule.delivery]
remediation = "auto-item"
receiver = "operator-session"
`)},
	}

	repoDir := filepath.Join(t.TempDir(), "config", "tillr", "watch")
	if err := os.MkdirAll(repoDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "repo-custom.toml"), []byte(`
[[rule]]
id = "repo-custom"
severity = "warning"

[rule.reads]
events = ["repo.custom"]

[rule.when]
pattern = "consecutive_count"
group_by = "global"
match = "1 == 1"
threshold = 1
window = "1h"

[rule.guidance]
summary = "repo custom"
check = ["check"]
do = ["do"]

[rule.delivery]
remediation = "auto-item"
receiver = "operator-session"
`), 0o644); err != nil {
		t.Fatal(err)
	}

	rules, err := watch.LoadRuleLayersWithOptions(shippedFS, repoDir, watch.RuleLoadOptions{AllowUnregisteredKinds: true})
	if err != nil {
		t.Fatal(err)
	}
	// Include an in-memory/store-origin core rule not defined in config/tillr/watch/.
	rules = append(rules, watch.Rule{ID: "drain-item-fifth-attempt", Scope: "core"})

	t.Run("consumer repo filters core and shipped rules", func(t *testing.T) {
		s := routeStore(t)
		seedEpisode(t, s, "alrt-core", "drain-backend-closed", "resolved", "uninvestigated", 1)
		seedEpisode(t, s, "alrt-charter", "trunk-proof-lag", "resolved", "uninvestigated", 2)
		seedEpisode(t, s, "alrt-store-core", "drain-item-fifth-attempt", "resolved", "uninvestigated", 3)
		seedEpisode(t, s, "alrt-repo", "repo-custom", "resolved", "uninvestigated", 4)

		filed, err := RouteWithOptions(ctx, s, now, Options{
			ConsumerRepo: true,
			Rules:        rules,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(filed) != 1 || filed[0].AlertID != "alrt-repo" {
			t.Fatalf("filed = %+v, want only repo-custom alrt-repo", filed)
		}
	})

	t.Run("consumer repo fails closed when rules are empty or rule is unknown", func(t *testing.T) {
		s := routeStore(t)
		seedEpisode(t, s, "alrt-unloaded", "drain-loop-no-pass", "resolved", "uninvestigated", 1)

		filed, err := RouteWithOptions(ctx, s, now, Options{
			ConsumerRepo: true,
			Rules:        nil,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(filed) != 0 {
			t.Fatalf("filed = %+v, want 0 items when consumer repo has no loaded rules", filed)
		}
	})

	t.Run("consumer repo skips overridden core rule with file origin", func(t *testing.T) {
		overrideDir := filepath.Join(t.TempDir(), "config", "tillr", "watch")
		if err := os.MkdirAll(overrideDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(overrideDir, "override.toml"), []byte(`
[[override]]
id = "drain-backend-closed"
severity = "info"
`), 0o644); err != nil {
			t.Fatal(err)
		}
		rulesWithOverride, err := watch.LoadRuleLayersWithOptions(shippedFS, overrideDir, watch.RuleLoadOptions{AllowUnregisteredKinds: true})
		if err != nil {
			t.Fatal(err)
		}

		s := routeStore(t)
		seedEpisode(t, s, "alrt-overridden-core", "drain-backend-closed", "resolved", "uninvestigated", 1)

		filed, err := RouteWithOptions(ctx, s, now, Options{
			ConsumerRepo: true,
			Rules:        rulesWithOverride,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(filed) != 0 {
			t.Fatalf("filed = %+v, want 0 items for overridden core rule in consumer repo", filed)
		}
	})

	t.Run("tillr source repo keeps core and shipped rules", func(t *testing.T) {
		s := routeStore(t)
		seedEpisode(t, s, "alrt-core", "drain-backend-closed", "resolved", "uninvestigated", 1)
		seedEpisode(t, s, "alrt-charter", "trunk-proof-lag", "resolved", "uninvestigated", 2)
		seedEpisode(t, s, "alrt-repo", "repo-custom", "resolved", "uninvestigated", 3)

		filed, err := RouteWithOptions(ctx, s, now, Options{
			ConsumerRepo: false,
			Rules:        rules,
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(filed) != 3 {
			t.Fatalf("filed = %+v, want all 3 rules routed in tillr source repo", filed)
		}
	})
}

func TestRouteWithOptionsStampsIntakeSourceAlertTriage(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 8, 5, 0, 0, 0, time.UTC)
	s := routeStore(t)
	seedEpisode(t, s, "alrt-stamp-1", "repo-custom", "resolved", "uninvestigated", 1)

	filed, err := RouteWithOptions(ctx, s, now, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(filed) != 1 {
		t.Fatalf("filed = %+v, want 1 item", filed)
	}
	var got string
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		return r.QueryRow(`SELECT intake_source FROM items WHERE item_id = ?`, filed[0].ItemID).Scan(&got)
	}); err != nil {
		t.Fatal(err)
	}
	if got != item.IntakeSourceAlertTriage {
		t.Fatalf("alertroute intake_source = %q, want %q", got, item.IntakeSourceAlertTriage)
	}
}
