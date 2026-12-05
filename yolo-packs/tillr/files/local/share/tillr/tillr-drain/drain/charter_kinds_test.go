package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func charterKindsTestDefinition() definition.Definition {
	return definition.Definition{
		Name:        "charter-kinds",
		Version:     1,
		Completes:   "landing",
		Retention:   "keep",
		States:      []string{"not-started", "blocked", "in-queue", "landed", "resolved-elsewhere", "closed"},
		Ready:       "in-queue",
		Blocked:     "blocked",
		Closed:      "closed",
		Finished:    []string{"landed", "resolved-elsewhere", "closed"},
		DefaultKind: "build",
		Transitions: []definition.Transition{
			{From: "not-started", To: "in-queue"},
			{From: "in-queue", To: "landed"},
			{From: "in-queue", To: "resolved-elsewhere"},
			{From: "in-queue", To: "closed"},
		},
		Kinds: map[string]definition.Lifecycle{
			"build": {},
			"idea": {
				DefaultSeat:             "design",
				Express:                 false,
				AllowsResolvedElsewhere: true,
			},
			"urgent": {
				DefaultSeat: "build",
				Express:     true,
			},
			"proposal": {
				DefaultSeat:     "design",
				DefaultWorkflow: "single-worker@v1",
			},
		},
	}
}

func TestCharterKindDefaultsAndExpressReplaceIDPrefixes(t *testing.T) {
	f, l := passFixture(t, "item-idea-123", "item-ordinary-urgent", "item-proposal-1", "item-proposal-override")
	l.cfg.Policy.Seats = map[string]string{"build": "fixture", "design": "fixture"}
	d := charterKindsTestDefinition()
	if err := d.Validate(); err != nil {
		t.Fatalf("charterKindsTestDefinition.Validate: %v", err)
	}
	fixtureWrite(t, f, func(tx *store.Tx) error {
		if _, err := tx.Exec(`
			UPDATE items SET kind = 'idea' WHERE item_id = 'item-idea-123';
			UPDATE items SET kind = 'urgent' WHERE item_id = 'item-ordinary-urgent';
			UPDATE items SET kind = 'proposal', seat = '' WHERE item_id = 'item-proposal-1';
			UPDATE items SET kind = 'proposal', seat = 'build', workflow = 'single-worker@v1' WHERE item_id = 'item-proposal-override';
		`); err != nil {
			return err
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return err
		}
		_, err = definition.SetTx(context.Background(), tx, raw)
		return err
	})

	s, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var rows map[string]itemRow
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		list, readErr := readItems(r)
		if readErr != nil {
			return readErr
		}
		rows = make(map[string]itemRow, len(list))
		for _, it := range list {
			rows[it.ItemID] = it
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// item-idea-123 has kind="idea" with express=false, overriding the legacy item-idea-* prefix.
	if rows["item-idea-123"].Express {
		t.Fatalf("expected item-idea-123 Express=false when kind.idea.express=false")
	}
	if rows["item-idea-123"].Seat != "design" {
		t.Fatalf("expected item-idea-123 Seat=design from kind.default_seat, got %q", rows["item-idea-123"].Seat)
	}
	// item-ordinary-urgent has kind="urgent" with express=true despite non-idea ID.
	if !rows["item-ordinary-urgent"].Express {
		t.Fatalf("expected item-ordinary-urgent Express=true from kind.urgent.express=true")
	}
	// item-proposal-1 inherits default_seat and default_workflow.
	if rows["item-proposal-1"].Seat != "design" || rows["item-proposal-1"].KindDefaultWorkflow != "single-worker@v1" {
		t.Fatalf("unexpected proposal defaults: seat=%q wf=%q", rows["item-proposal-1"].Seat, rows["item-proposal-1"].KindDefaultWorkflow)
	}
	// Explicit item fields override kind defaults.
	_, selected, source, err := selectWorkflowFromStored(storedWorkflowSelection{}, l.cfg.Root, rows["item-proposal-override"], nil, l.cfg.Policy)
	if err != nil {
		t.Fatal(err)
	}
	if selected != "single-worker@v1" || source != "block" {
		t.Fatalf("expected explicit workflow override, got selected=%q source=%q", selected, source)
	}
	// Unspecified workflow uses kind's default_workflow.
	_, selectedDefault, sourceDefault, err := selectWorkflowFromStored(storedWorkflowSelection{}, l.cfg.Root, rows["item-proposal-1"], nil, l.cfg.Policy)
	if err != nil {
		t.Fatal(err)
	}
	if selectedDefault != "single-worker@v1" || sourceDefault != "default" {
		t.Fatalf("expected kind default_workflow, got selected=%q source=%q", selectedDefault, sourceDefault)
	}
}

func TestCharterSyncFailedHoldsDispatchesAndNamesOwner(t *testing.T) {
	f, l := passFixture(t, "item-a")
	fixtureWrite(t, f, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO meta (key, value) VALUES (?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`,
			item.CharterSyncErrorMetaKey, "kinds.idea: unknown key")
		return err
	})

	d := decisionFor(t, l, "item-a").decision
	if d.Action != ActionHold || d.Reason != ReasonCharterSyncFailed {
		t.Fatalf("expected hold %q, got %+v", ReasonCharterSyncFailed, d)
	}
	_, _, mover := whyPresentation(d)
	if !strings.Contains(mover, "owner") {
		t.Fatalf("expected owner mover for charter-sync-failed, got %q", mover)
	}
}

func TestCandidateCheckAndResolveKindElsewhere(t *testing.T) {
	dir := t.TempDir()
	scriptPath := filepath.Join(dir, "check.sh")
	script := `#!/bin/sh
if [ "$1" = "pass" ]; then exit 0; fi
if [ "$1" = "refuse" ]; then echo "idea-no-outcome: missing block"; exit 1; fi
echo "boom" >&2
exit 2
`
	if err := os.WriteFile(scriptPath, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	f, l := passFixture(t, "item-idea-ok")
	l.cfg.Root = dir
	c := Candidate{ItemID: "item-idea-ok", RunID: "run-1", Worktree: dir, BaseSHA: "abc", HeadSHA: "abc"}

	if detail, err := l.runCandidateCheck(context.Background(), c, []string{"./check.sh", "pass"}); err != nil || detail != "" {
		t.Fatalf("pass case: detail=%q err=%v", detail, err)
	}
	if detail, err := l.runCandidateCheck(context.Background(), c, []string{"./check.sh", "refuse"}); err != nil || !strings.Contains(detail, "idea-no-outcome") {
		t.Fatalf("refuse case: detail=%q err=%v", detail, err)
	}
	if detail, err := l.runCandidateCheck(context.Background(), c, []string{"./check.sh", "fault"}); err == nil || detail != "" {
		t.Fatalf("fault case: expected err, got detail=%q err=%v", detail, err)
	}

	if err := l.resolveKindElsewhere(context.Background(), c); err != nil {
		t.Fatalf("resolveKindElsewhere: %v", err)
	}
	s, err := store.OpenRead(context.Background(), f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	var state string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT state FROM items WHERE item_id = 'item-idea-ok'`).Scan(&state)
	}); err != nil {
		t.Fatal(err)
	}
	if state != StateResolvedElsewhere {
		t.Fatalf("item state = %q, want %q", state, StateResolvedElsewhere)
	}
}
