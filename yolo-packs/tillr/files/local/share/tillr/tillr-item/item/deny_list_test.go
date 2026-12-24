package item_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func writeDenyList(t *testing.T, root, body string) {
	t.Helper()
	dir := filepath.Join(root, "config", "tillr")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "deny-list.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func openDenyListStore(t *testing.T) *store.Store {
	t.Helper()
	return openTemplateStore(t, filepath.Join(scratch(t), "state.db"))
}

func makeItemEnvelope(t *testing.T, id, title string, allowedPaths []string) record.Envelope {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"item_id":       id,
		"title":         title,
		"task":          "Do not touch vendor/legacy/ or .tillr/ while updating the handler.",
		"state":         "in-queue",
		"allowed_paths": allowedPaths,
		"criteria": []map[string]any{
			{"criterion_id": "c1", "text": "Handler updated without editing vendor/legacy/."},
		},
		"blocked_by": []string{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          item.RecordKind,
		ID:            "rec-" + id,
		Producer:      record.Producer{System: record.System, Utility: item.Utility, Version: item.Version},
		CreatedAt:     triageAt,
		Payload:       payload,
	}
}

func assertStoreEmpty(t *testing.T, s *store.Store) {
	t.Helper()
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var items, events int
		if err := r.QueryRow(`SELECT count(*) FROM items`).Scan(&items); err != nil {
			return err
		}
		if err := r.QueryRow(`SELECT count(*) FROM events`).Scan(&events); err != nil {
			return err
		}
		if items != 0 || events != 0 {
			t.Fatalf("store changed on refused filing: items=%d events=%d", items, events)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestFilingRefusesDeclaredPathUnderDenyListWithEntryReason(t *testing.T) {
	const legacyReason = "generated upstream snapshot; edit the generator instead"
	const tillrReason = "the store and lane state belong to the loop"

	root := requestRoot(t)
	writeDenyList(t, root, `{
  "entries": [
    {"path": "vendor/legacy", "reason": "`+legacyReason+`"},
    {"path": ".tillr", "reason": "`+tillrReason+`"},
    {"content": "item-declaration", "reason": "item declarations cannot be edited or removed"}
  ]
}`)
	denyList, err := item.ReadDenyList(root)
	if err != nil {
		t.Fatalf("ReadDenyList: %v", err)
	}

	t.Run("apply intake record", func(t *testing.T) {
		s := openDenyListStore(t)
		for _, declared := range []string{"vendor/legacy", "vendor/legacy/", "vendor/legacy/client.go"} {
			env := makeItemEnvelope(t, "item-denied", "Edit denied directory", []string{declared})
			err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
				_, err := item.ApplyWithReceipt(context.Background(), tx, env, item.MoveReceipt{DenyList: denyList})
				return err
			})
			rej, ok := item.RejectionOf(err)
			if !ok || rej.Rule != "denied-path" || rej.ItemID != "item-denied" {
				t.Fatalf("declared %q: got err=%v (rej=%+v), want denied-path rejection on item-denied", declared, err, rej)
			}
			if !strings.Contains(rej.Msg, legacyReason) {
				t.Fatalf("declared %q: rejection %q does not carry deny-list reason %q", declared, rej.Msg, legacyReason)
			}
			assertStoreEmpty(t, s)
		}
	})

	t.Run("request filing", func(t *testing.T) {
		s := openDenyListStore(t)
		for _, declared := range []string{".tillr", ".tillr/state.db", "./.tillr/lanes/x"} {
			_, err := fileRequest(t, s, root, item.RequestFiling{
				Words:    []byte("Inspect state handling.\n"),
				Title:    "Touch denied directory",
				Paths:    []string{declared},
				DenyList: denyList,
			})
			rej, ok := item.RejectionOf(err)
			if !ok || rej.Rule != "denied-path" {
				t.Fatalf("declared %q: got err=%v (rej=%+v), want denied-path rejection", declared, err, rej)
			}
			if !strings.Contains(rej.Msg, tillrReason) {
				t.Fatalf("declared %q: rejection %q does not carry deny-list reason %q", declared, rej.Msg, tillrReason)
			}
			assertStoreEmpty(t, s)
		}
	})
}

func TestFilingLeavesItemUnchangedWhenNoDeclaredPathMatchesDenyList(t *testing.T) {
	root := requestRoot(t)
	writeDenyList(t, root, `{
  "entries": [
    {"path": "vendor/legacy", "reason": "generated upstream snapshot; edit the generator instead"},
    {"path": ".tillr", "reason": "the store and lane state belong to the loop"},
    {"path": ".forks", "reason": "fork checkouts and the shared cache are not trunk deliverables"},
    {"content": "item-declaration", "reason": "item declarations cannot be edited or removed"}
  ]
}`)
	denyList, err := item.ReadDenyList(root)
	if err != nil {
		t.Fatalf("ReadDenyList: %v", err)
	}

	t.Run("apply intake record with allowed path and negative prose mention", func(t *testing.T) {
		s := openDenyListStore(t)
		wantPaths := []string{"tools/tillr-item/", ".forks/lanes/lane-1/pi/src/"}
		env := makeItemEnvelope(t, "item-clean", "Update handler and do not touch vendor/legacy", wantPaths)
		if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
			_, err := item.ApplyWithReceipt(context.Background(), tx, env, item.MoveReceipt{DenyList: denyList})
			return err
		}); err != nil {
			t.Fatalf("ApplyWithReceipt: %v", err)
		}
		var shown struct {
			ItemID       string   `json:"item_id"`
			Title        string   `json:"title"`
			Task         string   `json:"task"`
			State        string   `json:"state"`
			AllowedPaths []string `json:"allowed_paths"`
		}
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			stored, err := item.Show(r, "item-clean", root)
			if err != nil {
				return err
			}
			return json.Unmarshal(stored.Payload, &shown)
		}); err != nil {
			t.Fatalf("Show: %v", err)
		}
		if shown.ItemID != "item-clean" || shown.State != "in-queue" || shown.Title != "Update handler and do not touch vendor/legacy" {
			t.Fatalf("unexpected stored item: %+v", shown)
		}
		if !reflect.DeepEqual(shown.AllowedPaths, wantPaths) {
			t.Fatalf("AllowedPaths = %v, want %v", shown.AllowedPaths, wantPaths)
		}
	})

	t.Run("request filing with non-denied path and negative prose mention", func(t *testing.T) {
		s := openDenyListStore(t)
		const words = "Update tools/tillr-item; do not touch vendor/legacy or .tillr/ under any circumstances.\n"
		filed, err := fileRequest(t, s, root, item.RequestFiling{
			Words:    []byte(words),
			Title:    "Update filing without touching vendor/legacy",
			Paths:    []string{"tools/tillr-item/"},
			Criteria: []string{"Leaves vendor/legacy and .tillr/ untouched."},
			DenyList: denyList,
		})
		if err != nil {
			t.Fatalf("fileRequest: %v", err)
		}
		var ans struct {
			ItemID string `json:"item_id"`
			Place  int    `json:"place"`
		}
		if err := json.Unmarshal(filed.Payload, &ans); err != nil {
			t.Fatal(err)
		}
		if ans.ItemID != requestID(words, "Update filing without touching vendor/legacy") || ans.Place != 1 {
			t.Fatalf("unexpected request answer: %+v", ans)
		}
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			stored, err := item.Show(r, ans.ItemID, root)
			if err != nil {
				return err
			}
			var payload struct {
				State        string   `json:"state"`
				AllowedPaths []string `json:"allowed_paths"`
				RequestWords string   `json:"request_words"`
			}
			if err := json.Unmarshal(stored.Payload, &payload); err != nil {
				return err
			}
			if payload.State != "in-queue" || len(payload.AllowedPaths) != 0 || payload.RequestWords != words {
				t.Fatalf("stored request changed: %+v", payload)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestDenyListEdgeCases(t *testing.T) {
	emptyRoot := scratch(t)
	absent, err := item.ReadDenyList(emptyRoot)
	if err != nil || len(absent.Entries) != 0 {
		t.Fatalf("absent deny-list: got (%+v, %v), want empty nil", absent, err)
	}

	badRoot := scratch(t)
	writeDenyList(t, badRoot, `{"entries": [{"path": "vendor/legacy"}]}`)
	if _, err := item.ReadDenyList(badRoot); item.ExitCode(err) != record.ExitUsage {
		t.Fatalf("entry missing reason: got %v (code %d), want exit %d", err, item.ExitCode(err), record.ExitUsage)
	}

	// An item stored before a path was added to deny-list.json may still update non-path
	// fields, while adding a new denied path on update is refused.
	s := openDenyListStore(t)
	initial := makeItemEnvelope(t, "item-legacy", "Legacy item", []string{"vendor/legacy/"})
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.ApplyWithReceipt(context.Background(), tx, initial, item.MoveReceipt{})
		return err
	}); err != nil {
		t.Fatalf("initial apply: %v", err)
	}
	denyList := item.DenyList{Entries: []item.DenyEntry{
		{Path: "vendor/legacy", Reason: "frozen after initial filing"},
		{Path: ".tillr", Reason: "loop state"},
	}}
	renamed := makeItemEnvelope(t, "item-legacy", "Legacy item retitled", []string{"vendor/legacy/"})
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.ApplyWithReceipt(context.Background(), tx, renamed, item.MoveReceipt{DenyList: denyList})
		return err
	}); err != nil {
		t.Fatalf("updating non-path field on pre-existing item: %v", err)
	}
	addedDenied := makeItemEnvelope(t, "item-legacy", "Legacy item widened", []string{"vendor/legacy/", ".tillr/state.db"})
	err = s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.ApplyWithReceipt(context.Background(), tx, addedDenied, item.MoveReceipt{DenyList: denyList})
		return err
	})
	if rej, ok := item.RejectionOf(err); !ok || rej.Rule != "denied-path" || !strings.Contains(rej.Msg, "loop state") {
		t.Fatalf("adding denied path to existing item: got %v (rej=%+v), want denied-path with reason", err, rej)
	}
}

func TestFileRequestRejectsDenyListBoilerplate(t *testing.T) {
	ctx := context.Background()
	root := scratch(t)
	writeDenyList(t, root, `{
  "entries": [
    {"path": ".tillr", "reason": "the store and lane state belong to the loop"},
    {"path": ".forks", "reason": "fork checkouts and the shared cache are not trunk deliverables"},
    {"content": "item-declaration", "reason": "item declarations cannot be edited or removed; only idea intake and document triage may add them"}
  ]
}`)
	denyList, err := item.ReadDenyList(root)
	if err != nil {
		t.Fatalf("ReadDenyList: %v", err)
	}

	rejected := []struct {
		name       string
		words      string
		criteria   []string
		checklists []item.Checklist
		wantSub    string
	}{
		{
			name:    "watch-investigate-without-store",
			words:   "Investigate alert:\n\n    tillr watch investigate alrt-1 --by <you> --cause <cause> --evidence <evidence>\n",
			wantSub: "--store",
		},
		{
			name:    "watch-investigate-with-denied-store-path",
			words:   "Run `tillr watch investigate alrt-1 --store .tillr/state.db --by me --cause c --evidence e`.\n",
			wantSub: ".tillr",
		},
		{
			name:       "checklist-step-watch-investigate-without-store",
			words:      "Investigate alert.\n",
			checklists: []item.Checklist{{Checklist: "denied-step", Version: 1, Steps: []item.ChecklistStep{{Text: "Runs `tillr watch investigate alrt-1 --by me`."}}}},
			wantSub:    "--store",
		},
		{
			name:     "criterion-watch-investigate-without-store",
			words:    "Investigate alert.\n",
			criteria: []string{"Runs `tillr watch investigate alrt-1 --by me`."},
			wantSub:  "--store",
		},
		{
			name:    "item-declaration-directive",
			words:   "Add block:\n<!-- tillr: item id=\"item-new\" paths=\"tools/\" -->\n",
			wantSub: "item declaration",
		},
	}

	for _, tc := range rejected {
		t.Run(tc.name, func(t *testing.T) {
			s := openDenyListStore(t)
			err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := item.FileRequest(ctx, tx, item.RequestFiling{
					Words:       []byte(tc.words),
					Title:       "Boilerplate test",
					Criteria:    tc.criteria,
					Checklists:  tc.checklists,
					DenyList:    denyList,
					Destination: item.Destination{To: "last"},
					At:          triageAt,
					By:          "operator",
					Via:         "cli",
				})
				return err
			})
			rej, ok := item.RejectionOf(err)
			if !ok || rej.Rule != "denied-boilerplate" {
				t.Fatalf("got (%v, rej=%+v), want denied-boilerplate rejection", err, rej)
			}
			if !strings.Contains(rej.Msg, tc.wantSub) {
				t.Fatalf("rejection message %q does not contain actionable hint %q", rej.Msg, tc.wantSub)
			}
			assertStoreEmpty(t, s)
		})
	}

	accepted := []struct {
		name     string
		words    string
		criteria []string
	}{
		{
			name:     "negative-prose-mention",
			words:    "Fix the alert handler; do not touch .tillr/ or <!-- tillr: item … --> blocks.\n",
			criteria: []string{"Leaves .tillr/ untouched."},
		},
		{
			name:  "watch-investigate-with-external-store",
			words: "Run `tillr watch investigate alrt-1 --store /tmp/external.db --by me --cause c --evidence e`.\n",
		},
	}

	for _, tc := range accepted {
		t.Run(tc.name, func(t *testing.T) {
			s := openDenyListStore(t)
			err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := item.FileRequest(ctx, tx, item.RequestFiling{
					Words:       []byte(tc.words),
					Title:       "Allowed request",
					Criteria:    tc.criteria,
					DenyList:    denyList,
					Destination: item.Destination{To: "last"},
					At:          triageAt,
					By:          "operator",
					Via:         "cli",
				})
				return err
			})
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}
