package item_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestGitLeanCharterLifecycle(t *testing.T) {
	ctx := context.Background()
	storePath := filepath.Join(t.TempDir(), "state.db")
	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatalf("initialize store: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })

	definitionPath := filepath.Join("..", "..", "..", "config", "tillr", "charters", "git-lean", "definition.json")
	definitionJSON, err := os.ReadFile(definitionPath)
	if err != nil {
		t.Fatalf("read git-lean definition: %v", err)
	}
	if _, err := definition.Set(ctx, s, definitionJSON); err != nil {
		t.Fatalf("set git-lean definition: %v", err)
	}

	words := []byte("Exercise the git-lean lifecycle.\n")
	id := requestID(string(words), "Exercise the git-lean lifecycle")
	at := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.FileRequest(ctx, tx, item.RequestFiling{
			Words:       words,
			Title:       "Exercise the git-lean lifecycle",
			By:          "owner",
			Ordinary:    true,
			Destination: item.Destination{To: "last"},
			At:          at,
		})
		return err
	}); err != nil {
		t.Fatalf("request item: %v", err)
	}

	checkState := func(want string) {
		t.Helper()
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			shown, err := item.Show(r, id, "")
			if err != nil {
				return err
			}
			var show struct {
				State string `json:"state"`
			}
			if err := json.Unmarshal(shown.Payload, &show); err != nil {
				return err
			}
			if show.State != want {
				t.Errorf("Show state = %q, want %q", show.State, want)
			}

			listed, err := item.List(r, nil)
			if err != nil {
				return err
			}
			var list struct {
				Items []item.ItemSummary `json:"items"`
			}
			if err := json.Unmarshal(listed.Payload, &list); err != nil {
				return err
			}
			if len(list.Items) != 1 || list.Items[0].ItemID != id || list.Items[0].State != want {
				t.Errorf("List items = %+v, want only %q in state %q", list.Items, id, want)
			}
			return nil
		}); err != nil {
			t.Fatalf("Show/List in state %q: %v", want, err)
		}
	}

	checkState("in-queue")
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, id, "blocked", at.Add(time.Minute), item.WaitingOn{Waiter: "owner", Reason: "waiting for input"})
		return err
	}); err != nil {
		t.Fatalf("move to blocked: %v", err)
	}
	checkState("blocked")
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.SetState(ctx, tx, id, "in-queue", at.Add(2*time.Minute))
		return err
	}); err != nil {
		t.Fatalf("move back to ready: %v", err)
	}
	checkState("in-queue")

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Close(ctx, tx, id, "request no longer wanted", "owner", at.Add(3*time.Minute))
		return err
	}); err != nil {
		t.Fatalf("close item: %v", err)
	}
	checkState("closed")
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Reopen(ctx, tx, id, "request wanted again", "owner", at.Add(4*time.Minute))
		return err
	}); err != nil {
		t.Fatalf("reopen item: %v", err)
	}
	checkState("in-queue")

	var rejected error
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, rejected = item.SetState(ctx, tx, id, "not-a-git-lean-state", at.Add(5*time.Minute))
		return nil
	}); err != nil {
		t.Fatalf("write transaction for undeclared state: %v", err)
	}
	if rejected == nil {
		t.Fatal("undeclared state was accepted")
	}
	checkState("in-queue")
}
