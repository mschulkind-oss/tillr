package fixer

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "github.com/mschulkind-oss/tillr-land/schema"
	"github.com/mschulkind-oss/tillr/store"
)

func TestFormatCrossFixerSection_ZeroMatchesAndBounds(t *testing.T) {
	if got := FormatCrossFixerSection(nil); got != "" {
		t.Fatalf("FormatCrossFixerSection(nil) = %q, want empty", got)
	}
	if got := FormatCrossFixerSection([]CrossFixerEntry{}); got != "" {
		t.Fatalf("FormatCrossFixerSection([]) = %q, want empty", got)
	}

	// Single entry > 500 bytes is truncated while preserving ID, state, and SHA.
	longPaths := make([]string, 0, 30)
	for i := 0; i < 30; i++ {
		longPaths = append(longPaths, fmt.Sprintf("tools/tillr-drain/fixer/very_long_file_name_%02d.go", i))
	}
	single := CrossFixerEntry{
		ItemID:        "fixer-main-1234567890ab",
		State:         "landed",
		LandedSHA:     "abcdef1234567890",
		CommitSubject: "fix(fixer): repair shared helper",
		ChangedPaths:  longPaths,
		Selectors:     []string{"go-test:tools/tillr-drain:./fixer:TestOne"},
	}
	gotSingle := FormatCrossFixerSection([]CrossFixerEntry{single})
	entryLine := strings.TrimPrefix(gotSingle, crossFixerSectionHeader)
	if len(entryLine) > CrossFixerEntryMaxBytes {
		t.Fatalf("single entry len = %d, want <= %d", len(entryLine), CrossFixerEntryMaxBytes)
	}
	for _, want := range []string{"fixer-main-1234567890ab", "landed", "abcdef123456"} {
		if !strings.Contains(entryLine, want) {
			t.Fatalf("truncated entry missing %q: %q", want, entryLine)
		}
	}

	// 5 entries near 500 bytes each + header would exceed 2,500 bytes:
	// oldest entries are truncated first while preserving newest entries and ID/state/SHA.
	var five []CrossFixerEntry
	for i := 0; i < 5; i++ {
		five = append(five, CrossFixerEntry{
			ItemID:        fmt.Sprintf("fixer-main-%012d", i+1),
			State:         "landed",
			LandedSHA:     fmt.Sprintf("%012x", i+0xaa0000),
			CommitSubject: fmt.Sprintf("fix(pkg): repair %d", i+1),
			ChangedPaths:  longPaths,
			Selectors:     []string{fmt.Sprintf("go-test:tools/tillr-drain:./fixer:TestCase%d", i+1)},
		})
	}
	gotFive := FormatCrossFixerSection(five)
	if len(gotFive) > CrossFixerSectionMaxBytes {
		t.Fatalf("section len = %d, want <= %d", len(gotFive), CrossFixerSectionMaxBytes)
	}
	if !strings.Contains(gotFive, "fixer-main-000000000001 [landed 000000aa0000]") {
		t.Fatalf("newest entry prefix missing: %q", gotFive)
	}
	// Newest entry should not be truncated when only the oldest needs trimming.
	lines := strings.Split(strings.TrimPrefix(gotFive, crossFixerSectionHeader), "\n")
	if len(lines) < 4 {
		t.Fatalf("expected at least 4 entries retained under 2500-byte cap, got %d", len(lines))
	}
	if strings.HasSuffix(lines[0], "...") && len(lines[0]) < CrossFixerEntryMaxBytes-10 {
		t.Fatalf("newest entry unexpectedly over-truncated: %q", lines[0])
	}
}

func TestFormatNarrowReproSection(t *testing.T) {
	got := FormatNarrowReproSection([]string{
		"go-test:tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/fixer:TestAlpha",
		"go-test:tools/tillr-drain:./drain:TestBeta/sub",
		"tillr-docs",
	})
	for _, want := range []string{
		"go -C tools/tillr-drain test github.com/mschulkind-oss/tillr-drain/fixer -count=1 -run '^TestAlpha$'",
		"go -C tools/tillr-drain test ./drain -count=1 -run '^TestBeta/sub$'",
		"go-test-*",
		"tillr-gate shards",
		"go test ./...",
		"broad `-run` patterns",
		"forbidden",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("repro section missing %q:\n%s", want, got)
		}
	}

	nonGo := FormatNarrowReproSection([]string{"tillr-docs"})
	if strings.Contains(nonGo, "go -C") {
		t.Fatalf("non-Go section should not contain go -C command: %q", nonGo)
	}
	if !strings.Contains(nonGo, "forbidden") {
		t.Fatalf("non-Go section missing shard prohibition: %q", nonGo)
	}
}

func TestQueryCrossFixerEntries_OverlapWindowAndOutcomes(t *testing.T) {
	ctx := context.Background()
	root := initTestRepo(t)
	_, s := openTestStore(t)

	// Create a green commit and a landed fixer commit in git.
	if err := os.MkdirAll(filepath.Join(root, "tools/tillr-drain/fixer"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "tools/tillr-drain/fixer/a.go"), []byte("package fixer\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "tools/tillr-drain/fixer/a.go")
	now := time.Now().UTC()
	greenDate := now.Add(-2 * time.Hour).Format(time.RFC3339)
	runGitTest(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "--date="+greenDate, "-m", "green baseline")
	// Re-commit with committer date = greenDate so %ct is 2h ago.
	greenTree := strings.TrimSpace(runGitTest(t, root, "rev-parse", "HEAD^{tree}"))
	greenParent := strings.TrimSpace(runGitTest(t, root, "rev-parse", "HEAD^"))
	cmd := exec.Command("git", "-C", root, "commit-tree", greenTree, "-p", greenParent, "-m", "green baseline")
	cmd.Env = append(clearGitRepoEnv(os.Environ()), "GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.com", "GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.com", "GIT_AUTHOR_DATE="+greenDate, "GIT_COMMITTER_DATE="+greenDate)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("commit-tree: %v", err)
	}
	greenSHA := strings.TrimSpace(string(out))
	runGitTest(t, root, "update-ref", "refs/tillr/green", greenSHA)

	if err := os.WriteFile(filepath.Join(root, "tools/tillr-drain/fixer/a.go"), []byte("package fixer\n// fixed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitTest(t, root, "add", "tools/tillr-drain/fixer/a.go")
	runGitTest(t, root, "commit", "-m", "fix(fixer): repair TestOne")
	landedSHA := strings.TrimSpace(runGitTest(t, root, "rev-parse", "HEAD"))

	curID := "fixer-main-cur000000001"
	landedID := "fixer-main-landed000001"
	missingSHAID := "fixer-main-missing00001"
	resolvedID := "fixer-main-resolved0001"
	closedID := "fixer-main-closed000001"
	blockedID := "repair-disabled-blk0001"
	unrelatedID := "fixer-main-unrelated001"
	oldID := "fixer-main-tooold000001"

	insertItem := func(tx *store.Tx, id, state, allowed, crit, waitingOn, closeReason, lifecycleReason string, updatedAt int64) error {
		if _, err := tx.Exec(
			`INSERT INTO items(item_id, title, state, allowed_paths, waiting_on, close_reason, lifecycle_reason, updated_at, seat)
			 VALUES(?, ?, 'in-queue', ?, ?, ?, ?, ?, 'build')`,
			id, "fix trunk", allowed, waitingOn, closeReason, lifecycleReason, updatedAt,
		); err != nil {
			return err
		}
		if state != "in-queue" {
			if _, err := tx.Exec(`UPDATE items SET state = ? WHERE item_id = ?`, state, id); err != nil {
				return err
			}
		}
		_, err := tx.Exec(
			`INSERT INTO item_criteria(item_id, criterion_id, text, state, claim_class)
			 VALUES(?, 'trunk-green', ?, 'not-done', 'verification-only')`,
			id, crit,
		)
		return err
	}

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		// Current fixer
		if err := insertItem(tx, curID, "in-queue", `["tools/tillr-drain/fixer/"]`,
			"the full gate is green at abc1234 (red: go-test:tools/tillr-drain:./fixer:TestCur)", "", "", "", now.UnixMilli()); err != nil {
			return err
		}
		// 1. Landed fixer (matches by same Go package ./fixer)
		if err := insertItem(tx, landedID, "landed", `["tools/tillr-drain/fixer/"]`,
			"the full gate is green at abc1234 (red: go-test:tools/tillr-drain:./fixer:TestOne)", "", "", "", now.Add(-10*time.Minute).UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO landings(event_seq, item_id, run_id, base_sha, head_sha, trunk_before, trunk_after, gated_tree, landed_tree, verdict_id, result)
			 VALUES(1, ?, 'run-l1', 'b', 'h', ?, ?, 'gt', 'lt', 'v1', 'landed')`,
			landedID, greenSHA, landedSHA,
		); err != nil {
			return err
		}
		// 2. Landed fixer with missing SHA (git diff-tree failure -> paths unavailable)
		if err := insertItem(tx, missingSHAID, "landed", `["tools/tillr-drain/fixer/"]`,
			"the full gate is green at abc1234 (red: go-test:tools/tillr-drain:./fixer:TestMissing)", "", "", "", now.Add(-20*time.Minute).UnixMilli()); err != nil {
			return err
		}
		if _, err := tx.Exec(
			`INSERT INTO landings(event_seq, item_id, run_id, base_sha, head_sha, trunk_before, trunk_after, gated_tree, landed_tree, verdict_id, result)
			 VALUES(2, ?, 'run-m1', 'b', 'h', ?, 'deadbeefdeadbeefdeadbeefdeadbeefdeadbeef', 'gt', 'lt', 'v2', 'landed')`,
			missingSHAID, greenSHA,
		); err != nil {
			return err
		}
		// 3. Resolved-elsewhere fixer (matches by same package)
		if err := insertItem(tx, resolvedID, StateResolvedElsewhere, `[]`,
			"the full gate is green at abc1234 (red: go-test:tools/tillr-drain:./fixer:TestTwo)", "", "", "resolved by trunk proof", now.Add(-30*time.Minute).UnixMilli()); err != nil {
			return err
		}
		provedPayload, _ := json.Marshal(map[string]any{"fixer_item": resolvedID, "green": landedSHA})
		if _, err := tx.Exec(`INSERT INTO events(kind, ts, actor, object_type, object_id, payload) VALUES(?, ?, 'drain', 'item', ?, ?)`,
			FixerProvedKind, now.Add(-30*time.Minute).UnixMilli(), resolvedID, string(provedPayload)); err != nil {
			return err
		}
		// 4. Closed fixer
		if err := insertItem(tx, closedID, "closed", `["tools/tillr-drain/fixer/"]`,
			"the full gate is green at abc1234 (red: go-test:tools/tillr-drain:./fixer:TestThree)", "", "not-reproducible on tip", "", now.Add(-40*time.Minute).UnixMilli()); err != nil {
			return err
		}
		// 5. Blocked fixer with drain.refusal and structured item.conflict obstacle + raw transcript noise
		if err := insertItem(tx, blockedID, "blocked", `["tools/tillr-drain/fixer/"]`,
			"Disabled test: go-test:tools/tillr-drain:./fixer:TestFour", "owner", "", "", now.Add(-50*time.Minute).UnixMilli()); err != nil {
			return err
		}
		refusalPayload, _ := json.Marshal(map[string]any{
			"item_id":        blockedID,
			"step":           "gate",
			"failing_checks": []string{"go-test-drain", "tillr-docs"},
			"checks": []map[string]any{
				{
					"check_id": "go-test-drain",
					"failing": []map[string]any{
						{
							"id": "go-test-drain",
							"cases": []map[string]any{
								{"name": "TestFour"},
							},
						},
					},
				},
			},
		})
		if _, err := tx.Exec(`INSERT INTO events(kind, ts, actor, object_type, object_id, payload) VALUES('drain.refusal', ?, 'drain', 'run', 'run-b1', ?)`,
			now.Add(-49*time.Minute).UnixMilli(), string(refusalPayload)); err != nil {
			return err
		}
		conflictPayload, _ := json.Marshal(map[string]any{
			"conflict_id":   "c-blk",
			"item_id":       blockedID,
			"obstacle_kind": "owner",
			"status":        "raised",
			"waiting_on":    "owner",
			"text":          "RAW TRANSCRIPT LINE SHOULD NOT APPEAR\nEVIDENCE: TestFour fails intermittently\nQUESTION: keep or delete?",
		})
		if _, err := tx.Exec(`INSERT INTO events(kind, ts, actor, object_type, object_id, payload) VALUES('item.conflict', ?, 'drain', 'item', ?, ?)`,
			now.Add(-48*time.Minute).UnixMilli(), blockedID, string(conflictPayload)); err != nil {
			return err
		}
		// 6. Unrelated fixer (different package & paths) -> must not match
		if err := insertItem(tx, unrelatedID, "landed", `["tools/tillr-view/"]`,
			"the full gate is green at abc1234 (red: go-test:tools/tillr-view:.:TestOther)", "", "", "", now.Add(-5*time.Minute).UnixMilli()); err != nil {
			return err
		}
		// 7. Too-old fixer (before green commit & >24h) -> must not match
		if err := insertItem(tx, oldID, "closed", `["tools/tillr-drain/fixer/"]`,
			"the full gate is green at abc1234 (red: go-test:tools/tillr-drain:./fixer:TestOld)", "", "stale", "", now.Add(-48*time.Hour).UnixMilli()); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	var entries []CrossFixerEntry
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		entries, err = QueryCrossFixerEntries(ctx, r, CrossFixerQuery{
			Root:   root,
			ItemID: curID,
			Now:    now,
		})
		return err
	}); err != nil {
		t.Fatalf("QueryCrossFixerEntries: %v", err)
	}

	if len(entries) != 5 {
		t.Fatalf("len(entries) = %d, want 5: %+v", len(entries), entries)
	}
	section := FormatCrossFixerSection(entries)
	for _, want := range []string{
		landedID,
		"tools/tillr-drain/fixer/a.go",
		"fix(fixer): repair TestOne",
		missingSHAID,
		"(paths unavailable)",
		resolvedID,
		closedID,
		"not-reproducible on tip",
		blockedID,
		"refusal(gate): go-test-drain(TestFour), tillr-docs",
		"obstacle(owner): EVIDENCE=TestFour fails intermittently, QUESTION=keep or delete?",
	} {
		if !strings.Contains(section, want) {
			t.Fatalf("section missing %q:\n%s", want, section)
		}
	}
	for _, unwanted := range []string{unrelatedID, oldID, "RAW TRANSCRIPT LINE SHOULD NOT APPEAR"} {
		if strings.Contains(section, unwanted) {
			t.Fatalf("section unexpectedly contains %q:\n%s", unwanted, section)
		}
	}
}
