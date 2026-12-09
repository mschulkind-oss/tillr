package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

func TestBlockedByWithEnvDefault(t *testing.T) {
	t.Run("env set adds default", func(t *testing.T) {
		t.Setenv("TILLR_ITEM_ID", "item-lane-1")
		got := blockedByWithEnvDefault(nil, false)
		want := []string{"item-lane-1"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("env set with independent leaves empty", func(t *testing.T) {
		t.Setenv("TILLR_ITEM_ID", "item-lane-1")
		got := blockedByWithEnvDefault(nil, true)
		if len(got) != 0 {
			t.Fatalf("got %v, want empty", got)
		}
	})

	t.Run("env unset leaves empty", func(t *testing.T) {
		t.Setenv("TILLR_ITEM_ID", "")
		got := blockedByWithEnvDefault(nil, false)
		if len(got) != 0 {
			t.Fatalf("got %v, want empty", got)
		}
	})

	t.Run("env set and already in blockedBy does not duplicate", func(t *testing.T) {
		t.Setenv("TILLR_ITEM_ID", "item-lane-1")
		got := blockedByWithEnvDefault([]string{"item-lane-1"}, false)
		want := []string{"item-lane-1"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("env set appends alongside other blockedBy", func(t *testing.T) {
		t.Setenv("TILLR_ITEM_ID", "item-lane-1")
		got := blockedByWithEnvDefault([]string{"item-other-2"}, false)
		want := []string{"item-other-2", "item-lane-1"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestRequestDefaultBlockedByFromEnv(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	root := filepath.Join(dir, "repo")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	// Seed a parent item that represents the currently running lane item.
	var parentID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		env, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       []byte("Parent lane item.\n"),
			Title:       "Parent lane item",
			Seat:        "build",
			Workflow:    item.SingleWorkerWorkflow,
			Destination: item.Destination{To: "last"},
			At:          time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC),
			By:          "owner",
			Via:         "cli",
		})
		if err != nil {
			return err
		}
		var payload struct {
			ItemID string `json:"item_id"`
		}
		raw, err := json.Marshal(env.Payload)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return err
		}
		parentID = payload.ItemID
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if parentID == "" {
		t.Fatal("failed to seed parent item")
	}

	parseBlockedBy := func(t *testing.T, out []byte) []string {
		t.Helper()
		var env struct {
			Payload struct {
				BlockedBy []string `json:"blocked_by"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(out, &env); err != nil {
			t.Fatalf("unmarshal envelope: %v\n%s", err, out)
		}
		return env.Payload.BlockedBy
	}

	// (a) TILLR_ITEM_ID set -> auto-adds blocked_by: [$TILLR_ITEM_ID].
	code, out := RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "Follow-up with env", "--now", "2026-11-18T10:01:00Z"},
		"Follow-up filed from inside a running lane.\n",
		map[string]string{"TILLR_ITEM_ID": parentID},
		false,
	)
	if code != 0 {
		t.Fatalf("(a) TILLR_ITEM_ID set: exit=%d out=%s", code, out)
	}
	if got, want := parseBlockedBy(t, out), []string{parentID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("(a) blocked_by = %v, want %v", got, want)
	}

	// (b) TILLR_ITEM_ID set + --independent -> leaves blocked_by empty.
	code, out = RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "Independent follow-up", "--independent", "--now", "2026-11-18T10:02:00Z"},
		"Independent follow-up filed from inside a running lane.\n",
		map[string]string{"TILLR_ITEM_ID": parentID},
		false,
	)
	if code != 0 {
		t.Fatalf("(b) TILLR_ITEM_ID set + --independent: exit=%d out=%s", code, out)
	}
	if got := parseBlockedBy(t, out); len(got) != 0 {
		t.Fatalf("(b) blocked_by = %v, want empty", got)
	}

	// (c) TILLR_ITEM_ID unset -> leaves blocked_by empty.
	code, out = RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "Follow-up without env", "--now", "2026-11-18T10:03:00Z"},
		"Follow-up filed outside a lane.\n",
		map[string]string{"TILLR_ITEM_ID": ""},
		false,
	)
	if code != 0 {
		t.Fatalf("(c) TILLR_ITEM_ID unset: exit=%d out=%s", code, out)
	}
	if got := parseBlockedBy(t, out); len(got) != 0 {
		t.Fatalf("(c) blocked_by = %v, want empty", got)
	}

	// (d) TILLR_ITEM_ID set + explicit --blocked-by $TILLR_ITEM_ID -> single entry.
	code, out = RunInProcessWithIO(
		[]string{"request", "--store", dbPath, "--root", root, "--title", "Explicit blocked-by", "--blocked-by", parentID, "--now", "2026-11-18T10:04:00Z"},
		"Follow-up with explicit blocked-by matching TILLR_ITEM_ID.\n",
		map[string]string{"TILLR_ITEM_ID": parentID},
		false,
	)
	if code != 0 {
		t.Fatalf("(d) explicit --blocked-by: exit=%d out=%s", code, out)
	}
	if got, want := parseBlockedBy(t, out), []string{parentID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("(d) blocked_by = %v, want %v", got, want)
	}
}
