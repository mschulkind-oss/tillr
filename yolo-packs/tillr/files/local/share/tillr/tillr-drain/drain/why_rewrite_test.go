package drain_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// `why` surfaces an active trunk rewrite in both human and JSON output, but not when
// no rewrite is recorded.
func TestWhyNamesAnActiveTrunkRewrite(t *testing.T) {
	t.Parallel()
	path := fixture(t,
		itemRecordRanked("ready-one", "in-queue", "a"),
		itemRecordRanked("ready-two", "in-queue", "b"),
		itemRecordRanked("blocked", "in-queue", "c", "ready-one"),
		itemRecordRanked("not-due", "in-queue", "d"),
		itemRecordRanked("landed", "landed", "e"),
	)
	ref := policy(t, "true")
	args := []string{"why", "--store", path, "--policy", ref, "--lanes", "lane-1", "--now", "2026-11-16T00:00:00Z"}

	// Negative control: without trunk history, why must continue reporting ordinary readiness.
	if code, out := invoke(t, args...); code != 0 {
		t.Fatalf("without rewrite: code=%d out=%s", code, out)
	} else if strings.Contains(string(out), "trunk-rewritten") {
		t.Fatalf("without rewrite, why names trunk-rewritten: %s", out)
	}

	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS trunk_history(id INTEGER PRIMARY KEY, observed_tip TEXT NOT NULL DEFAULT '', lost_tip TEXT NOT NULL DEFAULT '')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO trunk_history(id, observed_tip, lost_tip) VALUES(1, 'fd525893', '278acda3')`); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE items SET due_at = 1796083200000 WHERE item_id = 'not-due'`)
		return err
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	code, landed := invoke(t, append(append([]string{}, args...), "--json", "landed")...)
	if code != 0 || strings.Contains(string(landed), "trunk-rewritten") {
		t.Fatalf("landed item clobbered by rewrite: code=%d out=%s", code, landed)
	}

	code, human := invoke(t, args...)
	want := "trunk-rewritten: 278acda3 -> fd525893"
	if code != 0 || !strings.Contains(string(human), want) || !strings.Contains(string(human), "could run now 0") {
		t.Fatalf("human why after rewrite: code=%d out=%s", code, human)
	}

	jsonArgs := append(append([]string{}, args...), "--json")
	code, machine := invoke(t, jsonArgs...)
	if code != 0 {
		t.Fatalf("JSON why after rewrite: code=%d out=%s", code, machine)
	}
	var answer struct {
		Rows []struct {
			ItemID string `json:"item_id"`
			Reason string `json:"reason"`
			Why    string `json:"why"`
			Mover  string `json:"mover"`
			Class  string `json:"class"`
		} `json:"rows"`
		Summary struct {
			CouldRun     int            `json:"could_run"`
			Held         map[string]int `json:"held"`
			OwnerWaiting int            `json:"owner_waiting"`
			DrainNext    int            `json:"drain_next"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(machine, &answer); err != nil {
		t.Fatalf("decode JSON why: %v\n%s", err, machine)
	}
	if answer.Summary.CouldRun != 0 || answer.Summary.Held[want] != 2 {
		t.Fatalf("JSON rewrite summary: %+v rows=%+v", answer.Summary, answer.Rows)
	}
	if answer.Summary.OwnerWaiting != 2 || answer.Summary.DrainNext != 1 {
		t.Fatalf("JSON rewrite summary attribution: %+v", answer.Summary)
	}
	wantOpen := map[string]bool{"ready-one": true, "ready-two": true, "blocked": true, "not-due": true}
	gotOpen := map[string]bool{}
	for _, row := range answer.Rows {
		if row.ItemID != "landed" {
			gotOpen[row.ItemID] = true
		}
	}
	if len(gotOpen) != len(wantOpen) {
		t.Fatalf("JSON open row set = %v, want %v", gotOpen, wantOpen)
	}
	for id := range wantOpen {
		if !gotOpen[id] {
			t.Fatalf("JSON open row set = %v, want %v", gotOpen, wantOpen)
		}
	}
	for _, row := range answer.Rows {
		switch row.ItemID {
		case "ready-one", "ready-two":
			if row.Reason != want || !strings.Contains(row.Why, want) {
				t.Fatalf("JSON rewrite row %s: reason=%q why=%q", row.ItemID, row.Reason, row.Why)
			}
			if row.Mover != "owner; the drain files an investigation item that clears this hold when it finishes; restore the trunk's history" {
				t.Fatalf("JSON rewrite mover %s: %q", row.ItemID, row.Mover)
			}
		case "blocked":
			if row.Reason == want || row.Reason != "blocked" {
				t.Fatalf("JSON blocked row %s: reason=%q", row.ItemID, row.Reason)
			}
			if row.Mover != "drain; ready-one" || row.Class != "waits on work" {
				t.Fatalf("JSON blocked row attribution %s: mover=%q class=%q", row.ItemID, row.Mover, row.Class)
			}
		case "not-due":
			if row.Reason != "not-due" {
				t.Fatalf("JSON not-due row %s: reason=%q", row.ItemID, row.Reason)
			}
		case "landed":
			if row.Reason == want {
				t.Fatalf("JSON landed row was clobbered: reason=%q", row.Reason)
			}
		}
	}
}

func TestWhyNamesAnUnmatchedTrunkRewrite(t *testing.T) {
	t.Parallel()
	path := fixture(t, itemRecordRanked("ready", "in-queue", "a"))
	ref := policy(t, "true")
	args := []string{"why", "--store", path, "--policy", ref, "--lanes", "lane-1", "--now", "2026-11-16T00:00:00Z", "--json"}

	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS trunk_history(id INTEGER PRIMARY KEY, observed_tip TEXT NOT NULL DEFAULT '', lost_tip TEXT NOT NULL DEFAULT '')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO trunk_history(id, observed_tip, lost_tip) VALUES(1, 'new-tip', 'lost-tip')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS trunk_rewrite_unmatched(sha TEXT NOT NULL, lost_tip TEXT NOT NULL, PRIMARY KEY(sha, lost_tip))`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT OR REPLACE INTO trunk_rewrite_unmatched(sha, lost_tip) VALUES('aaa111', 'lost-tip')`)
		return err
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}

	code, machine := invoke(t, args...)
	if code != 0 {
		t.Fatalf("JSON why unmatched rewrite: code=%d out=%s", code, machine)
	}
	var answer struct {
		Rows []struct {
			Reason string `json:"reason"`
			Why    string `json:"why"`
		} `json:"rows"`
		NoOrderedWork *struct {
			Idle     bool `json:"idle"`
			Blockers []struct {
				ItemID string `json:"item_id"`
				Kind   string `json:"kind"`
			} `json:"blockers"`
		} `json:"no_ordered_work"`
	}
	if err := json.Unmarshal(machine, &answer); err != nil {
		t.Fatalf("decode unmatched rewrite: %v\n%s", err, machine)
	}
	if len(answer.Rows) != 1 {
		t.Fatalf("unmatched rewrite rows = %d, want 1: %s", len(answer.Rows), machine)
	}
	if answer.NoOrderedWork == nil || !answer.NoOrderedWork.Idle {
		t.Fatalf("unmatched rewrite no_ordered_work: %+v", answer.NoOrderedWork)
	}
	if len(answer.NoOrderedWork.Blockers) != 1 || answer.NoOrderedWork.Blockers[0].ItemID != "ready" || answer.NoOrderedWork.Blockers[0].Kind != "owner-hold" {
		t.Fatalf("unmatched rewrite blockers: %+v", answer.NoOrderedWork.Blockers)
	}
	for _, row := range answer.Rows {
		if row.Reason != "trunk-rewritten: lost-tip -> new-tip (no match on the trunk for aaa111)" || !strings.Contains(row.Why, "no match on the trunk for aaa111") {
			t.Fatalf("unmatched rewrite row: %+v", row)
		}
	}
}

// `why` says in one line that a trunk rewrite was absorbed, when, and how many commits it
// mapped, and says nothing before one is recorded.
func TestWhyNamesAnAbsorbedRewrite(t *testing.T) {
	t.Parallel()
	path := fixture(t, itemRecordRanked("ready", "in-queue", "a"))
	ref := policy(t, "true")
	args := []string{"why", "--store", path, "--policy", ref, "--lanes", "lane-1", "--now", "2026-11-16T00:00:00Z"}
	if code, out := invoke(t, args...); code != 0 || strings.Contains(string(out), "absorbed a rewrite") {
		t.Fatalf("before any rewrite: %d %s", code, out)
	}
	s, err := store.Open(context.Background(), path, true)
	if err != nil {
		t.Fatal(err)
	}
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		for _, pair := range [][2]string{{"aaa", "bbb"}, {"ccc", "ddd"}, {"eee", "fff"}} {
			if _, err := tx.Exec(`INSERT INTO trunk_rewrites(old_sha,new_sha,recorded_at,evidence) VALUES(?,?,?,'test')`, pair[0], pair[1], "2026-11-20T00:07:00-05:00"); err != nil {
				return err
			}
		}
		return nil
	})
	s.Close()
	if err != nil {
		t.Fatal(err)
	}
	code, out := invoke(t, args...)
	want := "trunk: absorbed a rewrite at 2026-11-20T00:07:00-05:00; 3 commits mapped to their new shas"
	if code != 0 || strings.Count(string(out), want) != 1 {
		t.Fatalf("after a rewrite: %d %s", code, out)
	}
}
