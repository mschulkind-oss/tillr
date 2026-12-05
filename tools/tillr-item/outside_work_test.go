package main_test

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func TestOutsideWorkCLI(t *testing.T) {
	ctx := context.Background()
	dir := scratch(t, "outside-work-cli")
	dbPath := filepath.Join(dir, "state.db")
	at := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)

	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	payload, _ := json.Marshal(map[string]any{
		"item_id":       "item-alpha",
		"title":         "Alpha work",
		"state":         "in-queue",
		"seat":          "build",
		"workflow":      item.SingleWorkerWorkflow,
		"allowed_paths": []string{},
		"blocked_by":    []string{},
		"criteria":      []map[string]string{{"criterion_id": "c1", "text": "Criterion one"}},
	})
	var heldID string
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := item.Apply(ctx, tx, record.Envelope{
			Kind:      item.RecordKind,
			ID:        "item-alpha",
			CreatedAt: at,
			Payload:   payload,
		}); err != nil {
			return err
		}
		res, err := item.RecordOutsideWork(ctx, tx, item.OutsideWorkInput{
			SourceItemID: "item-alpha",
			SourceRunID:  "run-alpha-1",
			MaxPerRun:    3,
			MaxOpen:      0,
			At:           at,
			Entries: []item.OutsideWorkEntry{{
				Title:    "CLI held defect",
				Words:    "Details for CLI test.",
				CauseKey: "cli:held-defect",
			}},
		})
		if err != nil {
			return err
		}
		heldID = res.Results[0].FollowupLinkID
		return nil
	}); err != nil {
		s.Close()
		t.Fatalf("seed store: %v", err)
	}
	s.Close()

	// --help works on outside-work and each verb.
	for _, args := range [][]string{
		{"outside-work", "--help"},
		{"outside-work", "list", "--help"},
		{"outside-work", "file", "--help"},
		{"outside-work", "dismiss", "--help"},
	} {
		out, err := exec.Command(itemBin(t), args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v failed: %v\n%s", args, err, out)
		}
	}

	// list --pending --mode continue (and --held compatibility alias)
	for _, flag := range []string{"--pending", "--held"} {
		out, err := exec.Command(itemBin(t), "outside-work", "list", "--store", dbPath, flag, "--mode", "continue").CombinedOutput()
		if err != nil {
			t.Fatalf("outside-work list %s failed: %v\n%s", flag, err, out)
		}
		if !strings.Contains(string(out), heldID) {
			t.Fatalf("outside-work list %s output missing %s:\n%s", flag, heldID, out)
		}
	}

	// dismiss <followup_link_id> --by owner --reason "noisy"
	out, err := exec.Command(itemBin(t), "outside-work", "dismiss", heldID, "--store", dbPath, "--by", "owner", "--reason", "noisy").CombinedOutput()
	if err != nil {
		t.Fatalf("outside-work dismiss failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"disposition":"dismissed"`) {
		t.Fatalf("outside-work dismiss output unexpected:\n%s", out)
	}

	// file <followup_link_id> --by owner
	out, err = exec.Command(itemBin(t), "outside-work", "file", heldID, "--store", dbPath, "--by", "owner").CombinedOutput()
	if err != nil {
		t.Fatalf("outside-work file failed: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), `"disposition":"filed"`) {
		t.Fatalf("outside-work file output unexpected:\n%s", out)
	}
}
