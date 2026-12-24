package drain

import (
	"context"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func scoutOutcome(t *testing.T, f refusalLoopFixture, itemID string) (outcome string, consumed, retries int) {
	t.Helper()
	fixtureRead(t, f, func(r *store.Reader) error {
		if err := r.QueryRow(`SELECT outcome FROM node_runs WHERE item_id=? AND attempt=1 AND node_id='scout2'`, itemID).Scan(&outcome); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT COUNT(*) FROM events WHERE kind=? AND json_extract(payload,'$.item_id')=?`, nodeAnswerConsumedKind, itemID).Scan(&consumed); err != nil {
			return err
		}
		return r.QueryRow(`SELECT COUNT(*) FROM retries WHERE item_id=?`, itemID).Scan(&retries)
	})
	return outcome, consumed, retries
}

// An item that reached any terminal state keeps its recorded outcome: a retry never
// re-opens it, so its readable answer is not the drain's to consume.
func TestUnreadReaderAnswerOfTerminalItemIsLeftAlone(t *testing.T) {
	for _, state := range []string{"landed", "closed", "resolved-elsewhere"} {
		t.Run(state, func(t *testing.T) {
			f, l, _ := legacyUnreadReader(t)
			var report strings.Builder
			l.cfg.Report = &report
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`UPDATE items SET state=? WHERE item_id='item-a'`, state)
				return err
			})
			s := openWritableFixture(t, f.storePath)
			defer s.Close()
			if n, err := l.consumeUnreadNodeAnswers(context.Background(), s); err != nil || n != 0 {
				t.Fatalf("consumeUnreadNodeAnswers = (%d, %v), want (0, nil)", n, err)
			}
			if outcome, consumed, retries := scoutOutcome(t, f, "item-a"); outcome != "blocked" || consumed != 0 || retries != 0 {
				t.Fatalf("terminal item was changed: outcome=%q consumed=%d retries=%d", outcome, consumed, retries)
			}
			if strings.Contains(report.String(), "node answer") {
				t.Fatalf("terminal item was tried and refused instead of excluded:\n%s", report.String())
			}
		})
	}
}

// cloneUnreadItem copies item-a's rows under another item id, giving the store a second
// item with the same readable, unconsumed answer. The runs table admits a row only in an
// initial state, so the fixture drops its insert guards to copy finished runs whole.
func cloneUnreadItem(t *testing.T, f refusalLoopFixture, itemID string) {
	t.Helper()
	fixtureWrite(t, f, func(tx *store.Tx) error {
		guards, err := tx.Query(`SELECT name FROM sqlite_master WHERE type='trigger' AND tbl_name='runs' AND sql LIKE '%BEFORE INSERT%'`)
		if err != nil {
			return err
		}
		var names []string
		for guards.Next() {
			var name string
			if err := guards.Scan(&name); err != nil {
				guards.Close()
				return err
			}
			names = append(names, name)
		}
		if err := guards.Close(); err != nil {
			return err
		}
		for _, name := range names {
			if _, err := tx.Exec(`DROP TRIGGER "` + name + `"`); err != nil {
				return err
			}
		}
		for _, table := range []string{"items", "runs", "node_runs"} {
			rows, err := tx.Query(`SELECT name FROM pragma_table_info(?)`, table)
			if err != nil {
				return err
			}
			var cols, vals []string
			var args []any
			for rows.Next() {
				var name string
				if err := rows.Scan(&name); err != nil {
					rows.Close()
					return err
				}
				cols = append(cols, name)
				switch name {
				case "item_id", "run_id":
					vals = append(vals, "replace("+name+",'item-a',?)")
					args = append(args, itemID)
				default:
					vals = append(vals, name)
				}
			}
			if err := rows.Close(); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO `+table+` (`+strings.Join(cols, ",")+`) SELECT `+strings.Join(vals, ",")+` FROM `+table+` WHERE item_id='item-a'`, args...); err != nil {
				return err
			}
		}
		return nil
	})
}

// One item whose retry cannot be recorded is rolled back alone and reported. The pass
// goes on, and the other item's answer is consumed.
func TestUnreadReaderAnswerFailureIsIsolatedToItsItem(t *testing.T) {
	for _, failing := range []string{"item-a", "item-z"} {
		t.Run(failing, func(t *testing.T) {
			f, l, _ := legacyUnreadReader(t)
			var report strings.Builder
			l.cfg.Report = &report
			cloneUnreadItem(t, f, "item-z")
			healthy := map[string]string{"item-a": "item-z", "item-z": "item-a"}[failing]
			fixtureWrite(t, f, func(tx *store.Tx) error {
				_, err := tx.Exec(`CREATE TRIGGER refuse_retry BEFORE INSERT ON retries WHEN NEW.item_id='` + failing + `' BEGIN SELECT RAISE(ABORT,'retry refused by fixture'); END`)
				return err
			})
			s := openWritableFixture(t, f.storePath)
			defer s.Close()
			if n, err := l.consumeUnreadNodeAnswers(context.Background(), s); err != nil || n != 1 {
				t.Fatalf("consumeUnreadNodeAnswers = (%d, %v), want (1, nil)\n%s", n, err, report.String())
			}
			if outcome, consumed, retries := scoutOutcome(t, f, failing); outcome != "blocked" || consumed != 0 || retries != 0 {
				t.Fatalf("failed item was left half-consumed: outcome=%q consumed=%d retries=%d", outcome, consumed, retries)
			}
			if outcome, consumed, retries := scoutOutcome(t, f, healthy); outcome != "passed" || consumed != 1 || retries != 1 {
				t.Fatalf("healthy item was not consumed: outcome=%q consumed=%d retries=%d", outcome, consumed, retries)
			}
			if got := report.String(); !strings.Contains(got, failing) || !strings.Contains(got, "retry refused by fixture") {
				t.Fatalf("the isolated failure was not reported:\n%s", got)
			}
		})
	}
}
