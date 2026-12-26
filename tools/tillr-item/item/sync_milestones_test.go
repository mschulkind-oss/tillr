package item_test

import (
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// milestoneRoadmap is a roadmap with two milestones. Each carries an ms- ID on the first non-blank
// line under its heading. The headings are on lines 3 and 9.
func milestoneRoadmap(first, second string) string {
	return "# Roadmap\n\n## " + first + "\n\n<a id=\"ms-ticket-zero\"></a>\n\nProse.\n\n" +
		"## " + second + "\n\n<a id=\"ms-reliable-landing\"></a>\n\nMore prose.\n"
}

// syncErr runs one sync of docs into s and answers its error, without failing the test.
func syncErr(s *store.Store, docs ...item.SyncDocument) error {
	return s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{Documents: docs, At: syncAt})
		return err
	})
}

// milestoneRows answers each stored roadmap milestone as "file|position|heading|id|line".
func milestoneRows(t *testing.T, s *store.Store) []string {
	t.Helper()
	var out []string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='roadmap_milestones')`).Scan(&exists); err != nil || !exists {
			return err
		}
		rows, err := r.Query(`SELECT roadmap_file, position, heading, milestone_id, line FROM roadmap_milestones ORDER BY roadmap_file, position`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var file, heading, id string
			var position, line int
			if err := rows.Scan(&file, &position, &heading, &id, &line); err != nil {
				return err
			}
			out = append(out, strings.Join([]string{file, strconv.Itoa(position), heading, id, strconv.Itoa(line)}, "|"))
		}
		return rows.Err()
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRoadmapSyncStoresMilestoneIDsAndPositions(t *testing.T) {
	s := syncStore(t)
	if err := syncErr(s, doc("docs/roadmap.md", milestoneRoadmap("Milestone 1 — Ticket zero", "Milestone 2 — Reliable landing"))); err != nil {
		t.Fatal(err)
	}
	got := milestoneRows(t, s)
	want := []string{
		"docs/roadmap.md|1|Milestone 1 — Ticket zero|ms-ticket-zero|3",
		"docs/roadmap.md|2|Milestone 2 — Reliable landing|ms-reliable-landing|9",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("milestone rows =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestRoadmapSyncRefusesMilestoneIDUsedTwice(t *testing.T) {
	t.Run("across roadmaps", func(t *testing.T) {
		s := syncStore(t)
		err := syncErr(s,
			doc("docs/a/roadmap.md", milestoneRoadmap("Milestone 1 — One", "Milestone 2 — Two")),
			doc("docs/b/roadmap.md", "## Milestone 1 — Other\n\n<a id=\"ms-ticket-zero\"></a>\n"),
		)
		assertSharedMilestoneID(t, err, "docs/a/roadmap.md:3", "docs/b/roadmap.md:1")
		if n := len(milestoneRows(t, s)); n != 0 {
			t.Fatalf("refused sync stored %d milestone rows", n)
		}
	})
	t.Run("within one roadmap", func(t *testing.T) {
		s := syncStore(t)
		err := syncErr(s, doc("docs/roadmap.md", milestoneRoadmap("Milestone 1 — One", "Milestone 2 — Two")+"\n## Milestone 3 — Three\n\n<a id=\"ms-ticket-zero\"></a>\n"))
		assertSharedMilestoneID(t, err, "docs/roadmap.md:3", "docs/roadmap.md:15")
	})
}

func assertSharedMilestoneID(t *testing.T, err error, places ...string) {
	t.Helper()
	if err == nil {
		t.Fatal("sync accepted a milestone ID used twice; want a refusal")
	}
	for _, place := range places {
		if !strings.Contains(err.Error(), place) {
			t.Fatalf("refusal %q does not name %s", err.Error(), place)
		}
	}
}

func TestRoadmapRenameKeepsMilestoneIDAndPosition(t *testing.T) {
	s := syncStore(t)
	if err := syncErr(s, doc("docs/roadmap.md", milestoneRoadmap("Milestone 1 — Ticket zero", "Milestone 2 — Reliable landing"))); err != nil {
		t.Fatal(err)
	}
	if err := syncErr(s, doc("docs/roadmap.md", milestoneRoadmap("Milestone 1 — Ticket zero", "Milestone 7 — Dependable landing"))); err != nil {
		t.Fatal(err)
	}
	got := milestoneRows(t, s)
	want := "docs/roadmap.md|2|Milestone 7 — Dependable landing|ms-reliable-landing|9"
	if len(got) != 2 || got[1] != want {
		t.Fatalf("after rename rows = %q, want second row %q", got, want)
	}
}

func TestStoredCutoffByHeadingGainsMilestoneIDOnSync(t *testing.T) {
	s := syncStore(t)
	const legacy = `{"target":"Milestone 2","kind":"milestone","rank":"r-00020","item_id":"item-x","milestone":"Milestone 2 — Reliable landing"}`
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL, updated_at TEXT NOT NULL, updated_by TEXT NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO drain_runtime_config(key, value_json, source, updated_at, updated_by) VALUES('release_cutoff', ?, 'operator', '2026-12-01T00:00:00Z', 'alice')`, legacy)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// A heading with no ID leaves the stored cutoff as it was.
	if err := syncErr(s, doc("docs/roadmap.md", "## Milestone 2 — Reliable landing\n\nProse.\n")); err != nil {
		t.Fatal(err)
	}
	if got := column(t, s, `SELECT value_json FROM drain_runtime_config WHERE key='release_cutoff'`); got != legacy {
		t.Fatalf("cutoff changed before its heading had an ID:\n%s", got)
	}

	// The first sync that finds the ID stores it, with the place the milestone now has.
	if err := syncErr(s, doc("docs/roadmap.md", milestoneRoadmap("Milestone 1 — Ticket zero", "Milestone 2 — Reliable landing"))); err != nil {
		t.Fatal(err)
	}
	got := column(t, s, `SELECT value_json FROM drain_runtime_config WHERE key='release_cutoff'`)
	for _, want := range []string{`"milestone_id":"ms-reliable-landing"`, `"roadmap_file":"docs/roadmap.md"`, `"position":2`, `"item_id":"item-x"`} {
		if !strings.Contains(got, want) {
			t.Fatalf("cutoff after sync = %s; want it to contain %s", got, want)
		}
	}
}
