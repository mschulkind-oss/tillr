package main_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestPassRefusesAnItemClosedAfterItsGate(t *testing.T) {
	t.Parallel()
	for _, disposition := range []string{"closed", "resolved-elsewhere"} {
		t.Run(disposition, func(t *testing.T) {
			f := newFixture(t)
			db := filepath.Join(scratch(t, "lifecycle-store"), "state.db")
			allowApplyInCharter(t, db)
			itemExe := itemBin.Path(t)
			itemRun := func(args ...string) {
				t.Helper()
				if out, err := exec.Command(itemExe, args...).CombinedOutput(); err != nil {
					t.Fatalf("item %v: %v %s", args, err, out)
				}
			}
			record := input(t, envelope(t, "item.record", "item-record", map[string]any{"item_id": "item_042", "title": "an item", "state": "in-queue", "criteria": []any{}, "blocked_by": []any{}}))
			itemRun("apply", "--store", db, "--input", record, "--now", "2026-11-16T11:00:00Z")
			verdict := f.verdictFile(t, "pass") // The candidate has passed its gate before the owner acts.
			if disposition == "closed" {
				itemRun("close", "--store", db, "--item", "item_042", "--reason", "not wanted", "--by", "owner")
			} else {
				itemRun("state", "--store", db, "--item", "item_042", "--state", disposition, "--resolves-via", "doc:docs/elsewhere.md", "--now", "2026-11-16T12:00:00Z")
			}
			code, out := run(t, "pass", "--store", db, "--repo", f.dir, "--item", "item_042", "--run", "run-closed", "--base", f.baseSHA, "--head", f.headSHA, "--verdict", verdict, "--now", "2026-11-16T13:00:00Z")
			got := decodeLanding(t, out)
			if code != 1 || got.Payload.Result != "refused" || got.Payload.Reason != "item-not-landable" {
				t.Fatalf("pass: %d %s", code, out)
			}
			if f.trunk(t) != f.baseSHA || got.Payload.TrunkAfter != f.baseSHA {
				t.Fatalf("refused landing moved trunk: %s", out)
			}
			s, err := store.OpenRead(context.Background(), db)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			var state string
			if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
				return r.QueryRow(`SELECT state FROM items WHERE item_id = 'item_042'`).Scan(&state)
			}); err != nil {
				t.Fatal(err)
			}
			if state != disposition {
				t.Fatalf("lander changed disposition: %s", state)
			}
		})
	}
}

func allowApplyInCharter(t *testing.T, db string) {
	t.Helper()
	s, err := store.Open(context.Background(), db, true)
	if err != nil {
		t.Fatalf("open store for charter: %v", err)
	}
	defer s.Close()
	const charterJSON = `{"definition":"test-landing","version":1,"states":["not-started","blocked","in-queue","landed","resolved-elsewhere","closed"],"ready":"in-queue","blocked":"blocked","closed":"closed","finished":["landed","resolved-elsewhere","closed"],"transitions":[{"from":"not-started","to":"in-queue"},{"from":"in-queue","to":"landed"},{"from":"in-queue","to":"resolved-elsewhere"},{"from":"in-queue","to":"closed"},{"from":"landed","to":"in-queue"}],"prerequisites":[],"completes":"landing"}`
	recBytes, err := json.Marshal(struct {
		Definition string `json:"definition"`
		Version    int    `json:"version"`
		Content    string `json:"content"`
		SHA256     string `json:"sha256"`
		Default    bool   `json:"default"`
	}{
		Definition: "test-landing",
		Version:    1,
		Content:    charterJSON,
		SHA256:     fmt.Sprintf("%x", sha256.Sum256([]byte(charterJSON))),
		Default:    false,
	})
	if err != nil {
		t.Fatalf("marshal charter record: %v", err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('store.definition', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`, string(recBytes))
		return err
	}); err != nil {
		t.Fatalf("set charter: %v", err)
	}
}
