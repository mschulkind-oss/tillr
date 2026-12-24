package remotepush

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/triage"
	"github.com/mschulkind-oss/tillr-drain/remotesync"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/heavy"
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
	if who != "design" || reason != triage.ObstacleOwner {
		t.Fatalf("owner obstacle = (%q, %q)", who, reason)
	}
	who, reason = RemoteSyncObstacleMover(triage.ObstacleAccess)
	if who != "whale" || reason != triage.ObstacleAccess {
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

func TestPushCommandUsesInheritedBrokerGitAndConfigEnv(t *testing.T) {
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	runGitTest(t, dir, "init", "--bare", remote)
	work := filepath.Join(dir, "work")
	runGitTest(t, dir, "init", "-b", "main", work)
	runGitTest(t, work, "config", "user.name", "Test")
	runGitTest(t, work, "config", "user.email", "test@example.com")
	runGitTest(t, work, "commit", "--allow-empty", "-m", "init")

	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	shim := filepath.Join(dir, "broker-bin")
	if err := os.Mkdir(shim, 0o755); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "broker-git-env")
	script := fmt.Sprintf("#!/bin/sh\nprintf '%%s\\n%%s\\n%%s\\n' \"$GIT_CONFIG_COUNT\" \"$GIT_CONFIG_KEY_0\" \"$GIT_CONFIG_VALUE_0\" > %q\nexec %q \"$@\"\n", marker, realGit)
	if err := os.WriteFile(filepath.Join(shim, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := heavy.WithGitEnv(context.Background(), []string{
		"PATH=" + shim + string(os.PathListSeparator) + os.Getenv("PATH"),
		"GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=http.userAgent",
		"GIT_CONFIG_VALUE_0=tillr-test-broker",
	})
	if err := PushCommand(ctx, work, "--", remote, "HEAD:refs/heads/main"); err != nil {
		t.Fatalf("PushCommand: %v", err)
	}
	raw, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("broker Git wrapper did not run: %v", err)
	}
	if got, want := string(raw), "1\nhttp.userAgent\ntillr-test-broker\n"; got != want {
		t.Fatalf("broker Git environment = %q, want %q", got, want)
	}
}

func TestPushCommandNFFClassification(t *testing.T) {
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	runGitTest(t, dir, "init", "--bare", remote)

	workA := filepath.Join(dir, "workA")
	runGitTest(t, dir, "clone", remote, workA)
	runGitTest(t, workA, "config", "user.name", "Test")
	runGitTest(t, workA, "config", "user.email", "test@example.com")
	runGitTest(t, workA, "checkout", "-B", "main")
	if err := os.WriteFile(filepath.Join(workA, "a.txt"), []byte("a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, workA, "add", "a.txt")
	runGitTest(t, workA, "commit", "-m", "init")
	runGitTest(t, workA, "push", "-u", "origin", "main")

	workB := filepath.Join(dir, "workB")
	runGitTest(t, dir, "clone", "-b", "main", remote, workB)
	runGitTest(t, workB, "config", "user.name", "Test")
	runGitTest(t, workB, "config", "user.email", "test@example.com")
	if err := os.WriteFile(filepath.Join(workB, "b.txt"), []byte("b\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, workB, "add", "b.txt")
	runGitTest(t, workB, "commit", "-m", "remote advance")
	runGitTest(t, workB, "push", "origin", "main")

	if err := os.WriteFile(filepath.Join(workA, "c.txt"), []byte("c\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, workA, "add", "c.txt")
	runGitTest(t, workA, "commit", "-m", "local advance")

	err := PushCommand(context.Background(), workA, "origin", "refs/heads/main:refs/heads/main")
	var state *PushStateError
	if !errors.As(err, &state) || state.Kind != PushKindNFF {
		t.Fatalf("PushCommand on NFF = %T (%v), want *PushStateError(%q)", err, err, PushKindNFF)
	}
	if !IsNFFPushOutput(state.Detail) {
		t.Fatalf("PushStateError.Detail = %q, want IsNFFPushOutput=true", state.Detail)
	}
	var refused *RefusedPushError
	if !errors.As(err, &refused) {
		t.Fatalf("porcelain refusal lost its guarded replay marker: %T (%v)", err, err)
	}

	// Simulate a non-porcelain lock-ref failure via pre-push hook -> PushKindNFF with hint.
	hookPath := filepath.Join(workA, ".git", "hooks", "pre-push")
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\necho \"error: cannot lock ref 'refs/heads/main': reference exists\" >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	err = PushCommand(context.Background(), workA, "origin", "refs/heads/main:refs/heads/main")
	if !errors.As(err, &state) || state.Kind != PushKindNFF {
		t.Fatalf("PushCommand on lock-ref = %T (%v), want *PushStateError(%q)", err, err, PushKindNFF)
	}
	if !strings.Contains(state.Detail, "Pull and rebase") {
		t.Fatalf("PushKindNFF detail missing pull/rebase hint: %q", state.Detail)
	}
	refused = nil
	if errors.As(err, &refused) {
		t.Fatal("NFF-looking hook output acquired the porcelain replay marker")
	}

	// Non-NFF hook failure stays PushKindFailed.
	if err := os.WriteFile(hookPath, []byte("#!/bin/sh\necho \"fatal: could not read Username\" >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	err = PushCommand(context.Background(), workA, "origin", "refs/heads/main:refs/heads/main")
	if !errors.As(err, &state) || state.Kind != PushKindFailed {
		t.Fatalf("PushCommand on non-NFF = %T (%v), want *PushStateError(%q)", err, err, PushKindFailed)
	}
}
