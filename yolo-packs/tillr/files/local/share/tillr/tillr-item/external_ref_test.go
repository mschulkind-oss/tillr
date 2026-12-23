package main_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

// externalLinks reads the inbound links for one item as "bridge:id" strings with active flags.
func externalLinks(t *testing.T, s *store.Store, itemID string) []string {
	t.Helper()
	var out []string
	err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT bridge_name, external_id, active FROM external_ticket_links WHERE item_id = ? AND direction = 'inbound' ORDER BY bridge_name, external_id`, itemID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var b, id string
			var active int
			if err := rows.Scan(&b, &id, &active); err != nil {
				return err
			}
			out = append(out, b+":"+id)
			if active != 1 {
				t.Fatalf("link %s:%s inactive", b, id)
			}
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func itemCount(t *testing.T, s *store.Store) int {
	t.Helper()
	var n int
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT count(*) FROM items`).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	return n
}

func payloadItemID(t *testing.T, out string) string {
	t.Helper()
	var env struct {
		Payload struct {
			ItemID string `json:"item_id"`
		} `json:"payload"`
	}
	if err := json.Unmarshal([]byte(out), &env); err != nil {
		t.Fatalf("unmarshal %q: %v", out, err)
	}
	return env.Payload.ItemID
}

func TestRequestExternalRefInsertsActiveInboundLinks(t *testing.T) {
	path, s := placeFixture(t, "a")
	root := scratch(t, "request-ext-root")
	code, out := requestRun(t, "Triage flapboard tickets.\n", "--store", path, "--root", root, "--title", "Ext refs",
		"--external-ref", "flapboard:TKT-1", "--external-ref", "gh-issues:7:x", "--external-ref", "flapboard:TKT-1")
	if code != 0 {
		t.Fatalf("request failed (%d): %s", code, out)
	}
	id := payloadItemID(t, out)
	got := externalLinks(t, s, id)
	if strings.Join(got, ",") != "flapboard:TKT-1,gh-issues:7:x" {
		t.Fatalf("links %v", got)
	}
}

func TestRequestExternalRefReplayIsIdempotentAndConflictRollsBack(t *testing.T) {
	path, s := placeFixture(t, "a")
	root := scratch(t, "request-ext-replay-root")
	code, out := requestRun(t, "Replay me.\n", "--store", path, "--root", root, "--title", "Replay",
		"--dedup-key", "ext:replay", "--external-ref", "flapboard:TKT-9")
	if code != 0 {
		t.Fatalf("first request failed (%d): %s", code, out)
	}
	id := payloadItemID(t, out)
	code, out = requestRun(t, "Replay me.\n", "--store", path, "--root", root, "--title", "Replay",
		"--dedup-key", "ext:replay", "--external-ref", "flapboard:TKT-9")
	if code != 0 || payloadItemID(t, out) != id {
		t.Fatalf("same-item replay failed (%d): %s", code, out)
	}
	if got := externalLinks(t, s, id); len(got) != 1 {
		t.Fatalf("replay duplicated links: %v", got)
	}

	before := itemCount(t, s)
	code, out = requestRun(t, "Another request.\n", "--store", path, "--root", root, "--title", "Other",
		"--external-ref", "ok:1", "--external-ref", "flapboard:TKT-9")
	if code == 0 || !strings.Contains(out, "external-ref-conflict") {
		t.Fatalf("expected external-ref-conflict, got %d: %s", code, out)
	}
	if after := itemCount(t, s); after != before {
		t.Fatalf("conflict left %d new item(s)", after-before)
	}
}

func TestRequestExternalRefMalformedIsUsageError(t *testing.T) {
	path, s := placeFixture(t, "a")
	root := scratch(t, "request-ext-bad-root")
	before := itemCount(t, s)
	for _, bad := range []string{"flapboard", "Flapboard:1", "flapboard:"} {
		code, out := requestRun(t, "Bad ref.\n", "--store", path, "--root", root, "--title", "Bad", "--external-ref", bad)
		if code == 0 || !strings.Contains(out, "--external-ref") {
			t.Fatalf("%q: expected usage error, got %d: %s", bad, code, out)
		}
	}
	if itemCount(t, s) != before {
		t.Fatal("malformed --external-ref filed an item")
	}
}

func TestIdeaExternalRefInsertsLinksReplaysAndConflicts(t *testing.T) {
	root, path, s := ideaFixture(t)
	words := []byte("Idea linked to tickets\n")
	code, out := ideaRun(t, words, "--root", root, "--store", path, "--after", "0", "--external-ref", "flapboard:IDEA-1", "--external-ref", "flapboard:IDEA-2")
	if code != 0 {
		t.Fatalf("idea failed (%d): %s", code, out)
	}
	var env struct {
		Payload struct {
			ItemID string `json:"item_id"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(out, &env); err != nil {
		t.Fatal(err)
	}
	id := env.Payload.ItemID
	if got := externalLinks(t, s, id); strings.Join(got, ",") != "flapboard:IDEA-1,flapboard:IDEA-2" {
		t.Fatalf("links %v", got)
	}

	code, out = ideaRun(t, words, "--root", root, "--store", path, "--after", "0", "--external-ref", "flapboard:IDEA-1")
	if code != 0 {
		t.Fatalf("idea replay failed (%d): %s", code, out)
	}
	if got := externalLinks(t, s, id); len(got) != 2 {
		t.Fatalf("replay changed links: %v", got)
	}

	before := itemCount(t, s)
	code, out = ideaRun(t, []byte("A different idea\n"), "--root", root, "--store", path, "--after", "0", "--external-ref", "flapboard:IDEA-2")
	if code == 0 || !strings.Contains(string(out), "external-ref-conflict") {
		t.Fatalf("expected conflict, got %d: %s", code, out)
	}
	if itemCount(t, s) != before {
		t.Fatal("conflicting idea left an item behind")
	}
	code, out = ideaRun(t, []byte("Bad idea ref\n"), "--root", root, "--store", path, "--after", "0", "--external-ref", "nocolon")
	if code == 0 || !strings.Contains(string(out), "--external-ref") {
		t.Fatalf("expected usage error, got %d: %s", code, out)
	}
}
