package item_test

import (
	"context"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

func initGitTestRepo(t *testing.T, files map[string]string) (string, map[string]string) {
	t.Helper()
	root := t.TempDir()
	runGit := func(args ...string) string {
		t.Helper()
		cmd := osexec.Command("git", append([]string{"-C", root}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	runGit("init")
	runGit("config", "user.name", "Test User")
	runGit("config", "user.email", "test@example.com")

	for rel, content := range files {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", abs, err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", abs, err)
		}
	}
	runGit("add", ".")
	runGit("commit", "-m", "init")

	blobs := map[string]string{}
	for rel := range files {
		blobs[rel] = runGit("rev-parse", "HEAD:"+rel)
	}
	return root, blobs
}

func TestSyncProjectsWholeDocumentDependenciesWithoutHolding(t *testing.T) {
	s := syncStore(t)

	alphaContent := "---\ntitle: \"Alpha\"\nstage: DESIGN\ndepends-on:\n  - beta.md\n  - gamma.md#D-1\n---\n# Alpha\n"
	betaContent := "---\ntitle: \"Beta\"\nstage: DESIGN\ndepends-on:\n  - alpha.md\n---\n# Beta\n"
	gammaContent := "---\ntitle: \"Gamma\"\nstage: DECIDED\n---\n# Gamma\n<a id=\"D-1\"></a>\n"
	roadmapContent := "# Roadmap\n1. [Alpha](design/alpha.md)\n2. [Beta](design/beta.md)\n"

	root, blobs := initGitTestRepo(t, map[string]string{
		"docs/roadmap.md":      roadmapContent,
		"docs/design/alpha.md": alphaContent,
		"docs/design/beta.md":  betaContent,
		"docs/design/gamma.md": gammaContent,
	})

	rawIndex := `{
		"index": {
			"config": {"stages": {"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}},
			"documents": [
				{
					"path": "docs/design/alpha.md",
					"status": "in-review",
					"stage": "DESIGN",
					"dependsOn": [
						{"raw": "beta.md", "target": "docs/design/beta.md", "fragment": "", "line": 5},
						{"raw": "gamma.md#D-1", "target": "docs/design/gamma.md", "fragment": "D-1", "line": 6}
					],
					"questions": []
				},
				{
					"path": "docs/design/beta.md",
					"status": "in-review",
					"stage": "DESIGN",
					"dependsOn": [
						{"raw": "alpha.md", "target": "docs/design/alpha.md", "fragment": "", "line": 5}
					],
					"questions": []
				},
				{
					"path": "docs/design/gamma.md",
					"status": "accepted",
					"stage": "DECIDED",
					"ids": ["D-1"],
					"questions": []
				}
			]
		}
	}`
	idx := vantage.ParseIndex([]byte(rawIndex), "ddq3-whole-doc")

	docs := []item.SyncDocument{
		doc("docs/roadmap.md", roadmapContent),
		doc("docs/design/alpha.md", alphaContent),
		doc("docs/design/beta.md", betaContent),
		doc("docs/design/gamma.md", gammaContent),
	}

	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{
			Root:      root,
			Documents: docs,
			Index:     &idx,
			At:        syncAt,
		})
		return err
	}); err != nil {
		t.Fatalf("first sync failed: %v", err)
	}

	var deps []item.DocumentDependency
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		deps, err = item.ListDocumentDependencies(r)
		return err
	}); err != nil {
		t.Fatalf("ListDocumentDependencies: %v", err)
	}

	if len(deps) != 2 {
		t.Fatalf("got %d document_dependencies rows, want 2: %+v", len(deps), deps)
	}
	want := map[string]string{
		"docs/design/alpha.md->docs/design/beta.md": blobs["docs/design/beta.md"],
		"docs/design/beta.md->docs/design/alpha.md": blobs["docs/design/alpha.md"],
	}
	for _, d := range deps {
		key := d.DependentDoc + "->" + d.DependencyDoc
		if d.LastSeenBlob != want[key] || d.LastSeenBlob == "" {
			t.Fatalf("edge %s last_seen_blob = %q, want %q", key, d.LastSeenBlob, want[key])
		}
	}

	// Zero backfill notices on first sync.
	if n := count(t, s, `SELECT count(*) FROM document_change_notices`); n != 0 {
		t.Fatalf("expected 0 backfill notices on first sync, got %d", n)
	}

	// Neither alpha nor beta is held or blocked despite the mutual cycle.
	for _, id := range []string{"item-design-design-alpha", "item-design-design-beta"} {
		var state, waitingOn string
		if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
			return r.QueryRow(`SELECT state, waiting_on FROM items WHERE item_id = ?`, id).Scan(&state, &waitingOn)
		}); err != nil {
			t.Fatalf("querying %s: %v", id, err)
		}
		if state != "in-queue" || waitingOn != "" {
			t.Fatalf("%s state=%q waiting_on=%q, want in-queue with empty waiting_on", id, state, waitingOn)
		}
	}
	if n := count(t, s, `SELECT count(*) FROM item_edges`); n != 0 {
		t.Fatalf("expected 0 item_edges for whole-doc cycle, got %d", n)
	}

	// Advancing last_seen_blob in store is preserved across subsequent syncs.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		return item.UpdateDocumentDependencyLastSeenBlob(tx, "docs/design/alpha.md", "docs/design/beta.md", "deadbeef")
	}); err != nil {
		t.Fatalf("UpdateDocumentDependencyLastSeenBlob: %v", err)
	}
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		_, err := item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{
			Root:      root,
			Documents: docs,
			Index:     &idx,
			At:        syncAt.Add(time.Minute),
		})
		return err
	}); err != nil {
		t.Fatalf("second sync failed: %v", err)
	}
	var gotBlob string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT last_seen_blob FROM document_dependencies WHERE dependent_doc='docs/design/alpha.md' AND dependency_doc='docs/design/beta.md'`).Scan(&gotBlob)
	}); err != nil {
		t.Fatalf("reading preserved blob: %v", err)
	}
	if gotBlob != "deadbeef" {
		t.Fatalf("second sync overwrote last_seen_blob: got %q, want deadbeef", gotBlob)
	}
}

func TestDocumentChangeNoticesDeduplicateByBlobAndFilterWhitespace(t *testing.T) {
	s := syncStore(t)

	// 1. Deduplication on UNIQUE(dependent_doc, dependency_doc, new_blob) + event + delivery + ack.
	notice := item.DocumentChangeNotice{
		DependentDoc:  "docs/design/alpha.md",
		DependencyDoc: "docs/design/beta.md",
		TrunkSHA:      "1111111111111111111111111111111111111111",
		OldBlob:       "aaaa",
		NewBlob:       "bbbb",
		Summary:       "Updated section 2",
	}

	var first item.DocumentChangeNotice
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		got, inserted, err := item.RecordDocumentChangeNotice(tx, notice, syncAt)
		if err != nil {
			return err
		}
		if !inserted {
			t.Fatalf("expected first insert to return inserted=true")
		}
		first = got

		// Duplicate (same dependent_doc, dependency_doc, new_blob) with different trunk_sha is ignored.
		dup := notice
		dup.TrunkSHA = "2222222222222222222222222222222222222222"
		gotDup, insertedDup, err := item.RecordDocumentChangeNotice(tx, dup, syncAt.Add(time.Second))
		if err != nil {
			return err
		}
		if insertedDup {
			t.Fatalf("expected duplicate insert to return inserted=false")
		}
		if gotDup.NoticeID != first.NoticeID {
			t.Fatalf("duplicate returned notice_id %q, want %q", gotDup.NoticeID, first.NoticeID)
		}
		return nil
	}); err != nil {
		t.Fatalf("RecordDocumentChangeNotice: %v", err)
	}

	if n := count(t, s, `SELECT count(*) FROM document_change_notices`); n != 1 {
		t.Fatalf("expected 1 notice row, got %d", n)
	}
	if n := count(t, s, `SELECT count(*) FROM events WHERE kind = ?`, item.DependencyNoticeKind); n != 1 {
		t.Fatalf("expected 1 %s event, got %d", item.DependencyNoticeKind, n)
	}

	// Mark delivered and verify unacknowledged list, then acknowledge and verify cleared.
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		return item.MarkNoticesDelivered(tx, []string{first.NoticeID}, "run-123")
	}); err != nil {
		t.Fatalf("MarkNoticesDelivered: %v", err)
	}
	var unacked []item.DocumentChangeNotice
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		unacked, err = item.UnacknowledgedNotices(r, "docs/design/alpha.md")
		return err
	}); err != nil {
		t.Fatalf("UnacknowledgedNotices: %v", err)
	}
	if len(unacked) != 1 || unacked[0].DeliveredRunID != "run-123" || unacked[0].AcknowledgedAt != "" {
		t.Fatalf("unexpected unacked state: %+v", unacked)
	}

	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		return item.AcknowledgeNoticesForRun(tx, "docs/design/alpha.md", "run-123", syncAt.Add(2*time.Minute))
	}); err != nil {
		t.Fatalf("AcknowledgeNoticesForRun: %v", err)
	}
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		var err error
		unacked, err = item.UnacknowledgedNotices(r, "docs/design/alpha.md")
		return err
	}); err != nil {
		t.Fatalf("UnacknowledgedNotices after ack: %v", err)
	}
	if len(unacked) != 0 {
		t.Fatalf("expected 0 unacked notices after ack, got %+v", unacked)
	}
	var ackAt string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		return r.QueryRow(`SELECT acknowledged_at FROM document_change_notices WHERE notice_id = ?`, first.NoticeID).Scan(&ackAt)
	}); err != nil {
		t.Fatalf("reading acknowledged_at: %v", err)
	}
	if ackAt == "" {
		t.Fatalf("expected non-empty acknowledged_at")
	}

	// 2. Whitespace-only and stamp-only diff filtering (both in-memory and git blob diff).
	baseDoc := "---\ntitle: \"Spec\"\nstage: DESIGN\nupdated: 2026-12-01\nstage-since: 2026-12-01\n---\n\n# Spec\n\n**Status:** 2026-12-01. Normative rule.\n\nBody text here.\n"
	whitespaceOnly := "---\ntitle: \"Spec\"\nstage: DESIGN\nupdated: 2026-12-01\nstage-since: 2026-12-01\n---\n\n# Spec  \n\n**Status:** 2026-12-01.   Normative\trule.\n\n\nBody   text here.\n"
	stampOnly := "---\ntitle: \"Spec\"\nstage: DESIGN\nupdated: 2026-12-02\nstage-since: 2026-12-02\n---\n\n# Spec\n\n**Status:** 2026-12-02. Normative rule.\n\nBody text here.\n"
	substantive := "---\ntitle: \"Spec\"\nstage: DECIDED\nupdated: 2026-12-02\nstage-since: 2026-12-02\n---\n\n# Spec\n\n**Status:** 2026-12-02. Normative rule.\n\nBody text here, updated with new requirement.\n"

	if item.IsSubstantiveDocumentDiff([]byte(baseDoc), []byte(whitespaceOnly)) {
		t.Fatalf("expected pure whitespace diff to be filtered out")
	}
	if item.IsSubstantiveDocumentDiff([]byte(baseDoc), []byte(stampOnly)) {
		t.Fatalf("expected frontmatter updated:/stage-since: and Status date-only stamp edit to be filtered out")
	}
	if !item.IsSubstantiveDocumentDiff([]byte(baseDoc), []byte(substantive)) {
		t.Fatalf("expected substantive diff to be reported as substantive")
	}

	// Also exercise git diff -w + git cat-file blob via IsSubstantiveGitBlobDiff.
	root, blobs := initGitTestRepo(t, map[string]string{
		"docs/design/base.md":        baseDoc,
		"docs/design/whitespace.md":  whitespaceOnly,
		"docs/design/stamp.md":       stampOnly,
		"docs/design/substantive.md": substantive,
	})
	for name, other := range map[string]struct {
		blob string
		want bool
	}{
		"whitespace":  {blobs["docs/design/whitespace.md"], false},
		"stamp":       {blobs["docs/design/stamp.md"], false},
		"substantive": {blobs["docs/design/substantive.md"], true},
	} {
		got, err := item.IsSubstantiveGitBlobDiff(context.Background(), root, blobs["docs/design/base.md"], other.blob)
		if err != nil {
			t.Fatalf("IsSubstantiveGitBlobDiff(%s): %v", name, err)
		}
		if got != other.want {
			t.Fatalf("IsSubstantiveGitBlobDiff(%s) = %v, want %v", name, got, other.want)
		}
	}
}

func TestCompanionPlanAcceptsAnyQuestionPrefix(t *testing.T) {
	s := syncStore(t)

	rawIndex := `{
		"index": {
			"config": {"stages": {"SKETCH": "open", "DESIGN": "open", "DECIDED": "ready", "BUILT": "built", "CURRENT": "done"}},
			"documents": [
				{
					"path": "docs/design/target.md",
					"status": "in-review",
					"stage": "DESIGN",
					"questions": [
						{"id": "Q-1", "state": "open", "title": "First non-OQ question"},
						{"id": "RFC-42", "state": "open", "title": "RFC question"},
						{"id": "OQ-9", "state": "open", "title": "Legacy OQ question"}
					]
				},
				{
					"path": "docs/design/target-plan.md",
					"status": "accepted",
					"stage": "DECIDED",
					"questions": []
				}
			]
		}
	}`
	idx := vantage.ParseIndex([]byte(rawIndex), "ddq3-prefix")

	designDoc := "---\ntitle: \"Target\"\nstage: DESIGN\n---\n# Target\n\n## Heading One\n\nSome prose.\n"
	validPlan := strings.Join([]string{
		"---",
		"title: \"Target Plan\"",
		"status: accepted",
		"stage: DECIDED",
		"depends-on:",
		"  - target.md",
		"planning-actions: none",
		"---",
		"",
		"# Target Plan",
		"",
		"## Tasks",
		"",
		"### Task t1: Wait on Q-1 and RFC-42",
		"",
		"- **Seat:** build",
		"- **After:** none",
		"- **Waits on questions:** `docs/design/target.md#Q-1`, `docs/design/target.md#RFC-42`",
		"- **Criteria:**",
		"  - **c1:** Works.",
	}, "\n")

	roadmap := "# Roadmap\n1. [Target](design/target.md)\n"
	docs := []item.SyncDocument{
		doc("docs/roadmap.md", roadmap),
		doc("docs/design/target.md", designDoc),
		doc("docs/design/target-plan.md", validPlan),
	}

	var report item.SyncReport
	if err := s.WriteTx(context.Background(), func(tx *store.Tx) error {
		var err error
		report, err = item.Sync(context.Background(), tx.Reader(), tx, item.SyncInput{
			Documents: docs,
			Index:     &idx,
			At:        syncAt,
		})
		return err
	}); err != nil {
		t.Fatalf("sync failed: %v", err)
	}
	if len(report.Findings) != 0 {
		t.Fatalf("expected 0 findings for valid Q-1 / RFC-42 waits, got %+v", report.Findings)
	}

	var qWaits []string
	if err := s.ReadTx(context.Background(), func(r *store.Reader) error {
		rows, err := r.Query(`SELECT question_id FROM item_question_waits WHERE item_id = 'item-target-t1' ORDER BY question_id`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var qid string
			if err := rows.Scan(&qid); err != nil {
				return err
			}
			qWaits = append(qWaits, qid)
		}
		return rows.Err()
	}); err != nil {
		t.Fatalf("reading item_question_waits: %v", err)
	}
	if len(qWaits) != 2 || qWaits[0] != "Q-1" || qWaits[1] != "RFC-42" {
		t.Fatalf("item_question_waits question_id = %v, want [Q-1 RFC-42]", qWaits)
	}

	// Malformed bullets must still be rejected.
	root, _ := initGitTestRepo(t, map[string]string{
		"docs/design/target.md": designDoc,
	})
	for name, badBullet := range map[string]string{
		"no-ref":        "just some prose without a ref",
		"unknown-id":    "`docs/design/target.md#UNKNOWN-1`",
		"missing-quote": "`docs/design/target.md#heading-one`",
	} {
		badPlan := strings.Replace(validPlan, "`docs/design/target.md#Q-1`, `docs/design/target.md#RFC-42`", badBullet, 1)
		if err := os.WriteFile(filepath.Join(root, "docs/design/target-plan.md"), []byte(badPlan), 0o644); err != nil {
			t.Fatalf("write bad plan: %v", err)
		}
		rep, err := item.CheckCompanionPlanWithOptions(root, "docs/design/target-plan.md", item.CheckPlanOptions{Index: &idx})
		if err != nil {
			t.Fatalf("CheckCompanionPlanWithOptions(%s): %v", name, err)
		}
		if len(rep.Findings) == 0 {
			t.Fatalf("expected finding for malformed bullet %s (%s), got none", name, badBullet)
		}
	}
}
