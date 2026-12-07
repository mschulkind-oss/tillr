package remotepush

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-drain/remotesync"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestPublishedRefAndAwaitingRebasedProof(t *testing.T) {
	if got := PublishedRef("origin", "refs/heads/main"); got != "refs/tillr/published/origin/main" {
		t.Fatalf("PublishedRef() = %q", got)
	}
	if got := AwaitingRebasedProof("1234567890abcdef"); !strings.Contains(got, "12345678") {
		t.Fatalf("AwaitingRebasedProof() = %q", got)
	}
}

func TestRemoteSyncObstacleMover(t *testing.T) {
	who, reason := RemoteSyncObstacleMover(triage.ObstacleOwner)
	if who != "owner" || reason != triage.ObstacleOwner {
		t.Fatalf("owner obstacle = (%q, %q)", who, reason)
	}
	who, reason = RemoteSyncObstacleMover(triage.ObstacleAccess)
	if who != "owner" || reason != triage.ObstacleAccess {
		t.Fatalf("access obstacle = (%q, %q)", who, reason)
	}
	who, reason = RemoteSyncObstacleMover("")
	if who != "operator" || reason != "repeated or unresolved block" {
		t.Fatalf("empty obstacle = (%q, %q)", who, reason)
	}
}

func TestRemoteSyncFirstConflictParentAndError(t *testing.T) {
	st := remotesync.RemoteSyncState{
		ItemID:         "item-rs-1",
		Remote:         "origin",
		Ref:            "refs/heads/main",
		RemoteTip:      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ConflictParent: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
	}
	if got := RemoteSyncFirstConflictParent(st); got != st.ConflictParent {
		t.Fatalf("RemoteSyncFirstConflictParent() = %q, want %q", got, st.ConflictParent)
	}
	st.FirstConflictParent = "cccccccccccccccccccccccccccccccccccccccc"
	if got := RemoteSyncFirstConflictParent(st); got != st.FirstConflictParent {
		t.Fatalf("RemoteSyncFirstConflictParent() = %q, want %q", got, st.FirstConflictParent)
	}
	err := RemoteSyncConflictError(st, "main", "owner", "blocked")
	if err.Kind != remotesync.PushKindConflict || err.Escalated != "owner" || err.RemoteTip != st.RemoteTip {
		t.Fatalf("RemoteSyncConflictError() = %+v", err)
	}
}

func TestAdvancePublishedAndCheckAncestry(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	runGitTest(t, dir, "init", "-b", "main")
	runGitTest(t, dir, "config", "user.name", "Test")
	runGitTest(t, dir, "config", "user.email", "test@example.com")
	runGitTest(t, dir, "commit", "--allow-empty", "-m", "c1")
	c1 := runGitTest(t, dir, "rev-parse", "HEAD")
	runGitTest(t, dir, "commit", "--allow-empty", "-m", "c2")
	c2 := runGitTest(t, dir, "rev-parse", "HEAD")

	if !OnTrunk(ctx, dir, "main") {
		t.Fatalf("expected OnTrunk(main) = true")
	}
	if OnTrunk(ctx, dir, "other") {
		t.Fatalf("expected OnTrunk(other) = false")
	}

	if err := AdvancePublished(ctx, dir, "origin", "refs/heads/main", c1); err != nil {
		t.Fatalf("AdvancePublished(c1): %v", err)
	}
	if got := PriorPublished(ctx, dir, "origin", "refs/heads/main"); got != c1 {
		t.Fatalf("PriorPublished() = %q, want %q", got, c1)
	}
	if err := AdvancePublished(ctx, dir, "origin", "refs/heads/main", c2); err != nil {
		t.Fatalf("AdvancePublished(c2): %v", err)
	}
	if got := PriorPublished(ctx, dir, "origin", "refs/heads/main"); got != c2 {
		t.Fatalf("PriorPublished() = %q, want %q", got, c2)
	}

	if err := CheckPublishedAncestry(ctx, dir, "origin", "refs/heads/main", c1, c2); err != nil {
		t.Fatalf("CheckPublishedAncestry(c1 -> c2): %v", err)
	}
	err := CheckPublishedAncestry(ctx, dir, "origin", "refs/heads/main", c2, c1)
	if err == nil {
		t.Fatalf("expected CheckPublishedAncestry(c2 -> c1) to fail")
	}
	pse, ok := err.(*PushStateError)
	if !ok || pse.Kind != PushKindRewritten {
		t.Fatalf("expected *PushStateError with Kind=%q, got %#v", PushKindRewritten, err)
	}
}

func TestOpenRemoteSyncStagesAndReadConflict(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "store.db")
	s, err := store.Open(ctx, dbPath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC()
	st := remotesync.RemoteSyncState{
		ItemID:    remotesync.RemoteSyncItemID("1234567890abcdef"),
		Remote:    "origin",
		Ref:       "refs/heads/main",
		RemoteTip: "1234567890abcdef",
		BaseSHA:   "fedcba0987654321",
	}
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		itemPayload, err := json.Marshal(map[string]any{
			"item_id": st.ItemID,
			"title":   "resolve conflict",
			"state":   "in-queue",
		})
		if err != nil {
			return err
		}
		if _, err := item.ApplyFiledWithSource(ctx, tx, record.Envelope{
			RecordVersion: 1,
			Kind:          item.RecordKind,
			ID:            "item-" + st.ItemID,
			Producer:      record.Producer{System: "tillr", Utility: "test", Version: "1"},
			CreatedAt:     now,
			Payload:       itemPayload,
		}, "test", item.IntakeSourceGenerated); err != nil {
			return err
		}
		stPayload, err := json.Marshal(st)
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{
			Kind:       remotesync.RemoteSyncStagedKind,
			ObjectType: "run",
			ObjectID:   &st.ItemID,
			Payload:    stPayload,
			At:         now,
		})
		return err
	})
	if err != nil {
		t.Fatalf("WriteTx: %v", err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		open, err := OpenRemoteSyncStages(r)
		if err != nil {
			return err
		}
		if len(open) != 1 || open[0].Stage.ItemID != st.ItemID {
			t.Fatalf("OpenRemoteSyncStages() = %+v", open)
		}
		pse, err := ReadRemoteSyncConflict(r, "main", open[0].Stage, open[0].State)
		if err != nil {
			return err
		}
		if pse.Kind != remotesync.PushKindConflict || pse.RemoteTip != st.RemoteTip {
			t.Fatalf("ReadRemoteSyncConflict() = %+v", pse)
		}
		return nil
	}); err != nil {
		t.Fatalf("ReadTx: %v", err)
	}
}
