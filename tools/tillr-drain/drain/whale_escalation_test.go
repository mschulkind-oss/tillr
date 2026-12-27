package drain

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/watch"
)

func TestLoopPassAdoptsLegacyConflictWhale(t *testing.T) {
	for _, existingWatchRoute := range []bool{false, true} {
		name := "missing-route"
		if existingWatchRoute {
			name = "working-watch-route"
		}
		t.Run(name, func(t *testing.T) {
			ctx := t.Context()
			const id = "legacy-item"
			f, l := passFixture(t, id)
			at := l.cfg.Now()
			watchState, watchStore, err := watch.OpenSidecar(ctx, f.storePath)
			if err != nil {
				t.Fatal(err)
			}
			defer watchStore.Close()
			defer watchState.Close()
			watchNow := at
			watchSource := watch.NewTillrStoreSource(watchStore)
			watchSource.Clock = func() time.Time { return watchNow }
			watcher := watch.Evaluator{State: watchState, Source: watchSource, Rules: []watch.Rule{
				loadShippedWatchRule(t, "drain-conflict-whale"), loadShippedWatchRule(t, "whale-escalation"),
			}, Clock: func() time.Time { return watchNow }}
			notices := func() []watch.Notice {
				t.Helper()
				results, err := watcher.EvaluateRules(ctx)
				if err != nil {
					t.Fatal(err)
				}
				for _, result := range results {
					if result.Diagnostic() != "" || result.Disabled || result.Skipped != 0 {
						t.Fatalf("watch evaluation: %+v", result)
					}
				}
				got, err := watcher.Pending(ctx, "operator-session")
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
			// Establish the rules' baseline before the historical conflict enters the store.
			notices()
			c := item.Conflict{
				ConflictID: "legacy-conflict", ItemID: id, RunID: "legacy-run",
				Status: "whale", WaitingOn: "whale", BodyRef: "docs/work.md#legacy",
				Text: "Repeated contradiction\nEVIDENCE: original report", FiledBy: "whale",
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				return item.RecordConflict(tx, c, at.Add(-time.Hour))
			})
			original, err := json.Marshal(c)
			if err != nil {
				t.Fatal(err)
			}
			if existingWatchRoute {
				if got := notices(); len(got) != 1 || got[0].Bundle.RuleID != "drain-conflict-whale" {
					t.Fatalf("fixture did not open a legacy watch route: %+v", got)
				}
			}
			for pass := 1; pass <= 2; pass++ {
				if pass == 2 {
					l = f.loop(t, &recordingSteps{}, &itemContentStager{})
					l.cfg.TmpUsagePath = t.TempDir()
					l.cfg.Now = func() time.Time { return at.Add(time.Minute) }
				}
				if _, err := l.pass(ctx, &LoopResult{}); err != nil {
					t.Fatalf("pass %d: %v", pass, err)
				}
				fixtureRead(t, f, func(r *store.Reader) error {
					var records int
					var raw []byte
					if err := r.QueryRow(`SELECT count(*), MIN(payload) FROM events WHERE kind=? AND object_id=?`, item.ConflictKind, id).Scan(&records, &raw); err != nil {
						return err
					}
					if records != 1 || !bytes.Equal(raw, original) {
						t.Fatalf("pass %d changed conflict history: %d events, payload %s", pass, records, raw)
					}
					var n int
					var payload string
					if err := r.QueryRow(`SELECT count(*), COALESCE(MIN(payload),'') FROM whale_escalations WHERE item_id=? AND closed_at IS NULL`, id).Scan(&n, &payload); err != nil {
						return err
					}
					if existingWatchRoute {
						if n != 0 {
							t.Fatalf("pass %d duplicated the working watch route: %s", pass, payload)
						}
						return nil
					}
					var duty whaleEscalation
					if n != 1 || json.Unmarshal([]byte(payload), &duty) != nil || duty.Status != "open" ||
						duty.ConflictID != c.ConflictID || duty.RunID != c.RunID || duty.BodyRef != c.BodyRef || duty.Evidence != c.Text ||
						!strings.HasPrefix(duty.Remediation, "tillr item close --item "+id) {
						t.Fatalf("pass %d: want one executable duty retaining source evidence, got %d: %s", pass, n, payload)
					}
					return nil
				})
				if got := readItemWaiter(t, f, id); got != "whale" {
					t.Fatalf("pass %d: waiter = %q, want whale", pass, got)
				}
			}
			watchNow = at.Add(time.Minute)
			if existingWatchRoute {
				if got := notices(); len(got) != 1 || got[0].Bundle.RuleID != "drain-conflict-whale" {
					t.Fatalf("restart did not preserve the working legacy route: %+v", got)
				}
				return
			}
			if got := notices(); len(got) != 1 || got[0].Bundle.RuleID != "whale-escalation" {
				t.Fatalf("want only the adopted whale notice, got %+v", got)
			}
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := item.Close(ctx, tx, id, "superseded", "whale", at.Add(time.Minute))
				return err
			})
			if _, err := l.pass(ctx, &LoopResult{}); err != nil {
				t.Fatal(err)
			}
			fixtureRead(t, f, func(r *store.Reader) error {
				var all, active int
				if err := r.QueryRow(`SELECT count(*), count(*) FILTER (WHERE closed_at IS NULL) FROM whale_escalations WHERE item_id=?`, id).Scan(&all, &active); err != nil {
					return err
				}
				if all != 1 || active != 0 {
					t.Fatalf("closing item did not settle the only duty: all=%d active=%d", all, active)
				}
				return nil
			})
		})
	}
}
