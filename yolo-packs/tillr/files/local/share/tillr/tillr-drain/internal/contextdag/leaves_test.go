package contextdag

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func runGitTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, string(out))
	}
	return strings.TrimSpace(string(out))
}

func TestLeafBuildContract(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	runGitTest(t, repo, "init")
	runGitTest(t, repo, "config", "user.name", "Test User")
	runGitTest(t, repo, "config", "user.email", "test@example.com")

	writeTestFile(t, filepath.Join(repo, ".justfile"), `
# comment
var := "val"

format:
    gofmt -w .

fast-checks:
    echo ok

pack-sync:
    echo sync

custom-task arg1:
    echo {{arg1}}
`)
	writeTestFile(t, filepath.Join(repo, "config/tillr/gate-policy.json"), `{
  "landing_strategy": "after-merge",
  "auto_revert": true,
  "lane_base": "tip",
  "red_cap": {"enabled": false},
  "test_budgets": {"pre_gate_budget_ms": 120000}
}`)
	writeTestFile(t, filepath.Join(repo, "tools/gate/checks/format.json"), `{}`)
	writeTestFile(t, filepath.Join(repo, "tools/gate/checks/go-vet.json"), `{}`)

	snap, err := BuildRepoBuildContract(ctx, repo, "abc123")
	if err != nil {
		t.Fatalf("BuildRepoBuildContract: %v", err)
	}
	if snap.NodeID != LeafBuildContract {
		t.Fatalf("NodeID = %q, want %q", snap.NodeID, LeafBuildContract)
	}
	if snap.BaseSHA != "abc123" {
		t.Fatalf("BaseSHA = %q, want abc123", snap.BaseSHA)
	}
	for _, want := range []string{
		"`.justfile`",
		"`format`",
		"`fast-checks`",
		"`pack-sync`",
		"custom-task",
		"user.name: configured (Test User)",
		"user.email: configured (test@example.com)",
		`landing_strategy="after-merge"`,
		"checks (`tools/gate/checks/`, 2): format, go-vet",
	} {
		if !strings.Contains(snap.Body, want) {
			t.Errorf("body missing %q:\n%s", want, snap.Body)
		}
	}
	if strings.Contains(snap.Body, "var") {
		t.Errorf("body should not treat justfile variable as recipe:\n%s", snap.Body)
	}
}

func TestLeafTreeAndPackages(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()

	writeTestFile(t, filepath.Join(repo, "tools/sample/go.mod"), "module example.com/sample\n\ngo 1.24.0\n")
	writeTestFile(t, filepath.Join(repo, "tools/sample/pkg/alpha.go"), `package pkg

type Widget struct{}

func NewWidget() Widget { return Widget{} }
func helper() {}
`)
	writeTestFile(t, filepath.Join(repo, "tools/sample/pkg/alpha_test.go"), `package pkg

import "testing"

func TestWidgetCreates(t *testing.T) {}
`)

	snap, err := BuildRepoTreeAndPackages(ctx, repo, "sha1")
	if err != nil {
		t.Fatalf("BuildRepoTreeAndPackages: %v", err)
	}
	if snap.NodeID != LeafTreeAndPackages {
		t.Fatalf("NodeID = %q, want %q", snap.NodeID, LeafTreeAndPackages)
	}
	for _, want := range []string{
		"`tools/sample/`",
		"`tools/sample/pkg/`",
		"`example.com/sample` (go 1.24.0)",
		"### `tools/sample/pkg` (`package pkg`)",
		"NewWidget",
		"Widget",
		"TestWidgetCreates",
	} {
		if !strings.Contains(snap.Body, want) {
			t.Errorf("body missing %q:\n%s", want, snap.Body)
		}
	}
	if strings.Contains(snap.Body, "helper") {
		t.Errorf("unexported helper should not be in symbols:\n%s", snap.Body)
	}
}

func TestLeafDocsIndex(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()

	writeTestFile(t, filepath.Join(repo, "docs/design/sample.md"), `---
title: "Sample Design"
status: accepted
stage: DECIDED
---

# Sample Design

## 1. Overview
Open question OQ-SD1 and OQ-SD2.

## 2. Architecture Details
More text referencing OQ-SD1.
`)
	writeTestFile(t, filepath.Join(repo, "docs/reference/operating-rulings.md"), `---
title: "Operating rulings"
status: accepted
stage: CURRENT
---

# Operating rulings

## 1. Operating the whale
### 1.1 The whale is optional
`)
	writeTestFile(t, filepath.Join(repo, "docs/tillr/roadmap.md"), `---
title: "Roadmap"
status: accepted
---

# Roadmap

## Current Priority Sequence (2026-12-10 Owner Direction)

1. **P0: Context DAG**
2. **P1: Statemap wave**
`)

	snap, err := BuildDocsIndex(ctx, repo, "sha2")
	if err != nil {
		t.Fatalf("BuildDocsIndex: %v", err)
	}
	if snap.NodeID != LeafDocsIndex {
		t.Fatalf("NodeID = %q, want %q", snap.NodeID, LeafDocsIndex)
	}
	for _, want := range []string{
		"`docs/design/sample.md` — Sample Design [status=accepted, stage=DECIDED]",
		"#1-overview",
		"#2-architecture-details",
		"OQ-SD1, OQ-SD2",
		"## Operating Rulings TOC (`docs/reference/operating-rulings.md`)",
		"1.1 The whale is optional (`#11-the-whale-is-optional`)",
		"## Roadmap Priority Summary (`docs/tillr/roadmap.md`)",
		"1. **P0: Context DAG**",
		"2. **P1: Statemap wave**",
	} {
		if !strings.Contains(snap.Body, want) {
			t.Errorf("body missing %q:\n%s", want, snap.Body)
		}
	}
}

func TestLeafSeatIntakeRules(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()

	writeTestFile(t, filepath.Join(repo, "config/tillr/request-flaws.json"), `{
  "flaws": [
    {"id": "F1", "title": "Another seat's work", "amendable": true},
    {"id": "F5", "title": "Several behaviors", "amendable": false}
  ]
}`)
	writeTestFile(t, filepath.Join(repo, "config/tillr/deny-list.json"), `{
  "entries": [
    {"path": ".tillr", "reason": "store belongs to loop"},
    {"content": "item-declaration", "reason": "cannot edit declarations"}
  ]
}`)

	snap, err := BuildSeatIntakeRules(ctx, repo, "sha3")
	if err != nil {
		t.Fatalf("BuildSeatIntakeRules: %v", err)
	}
	if snap.NodeID != LeafIntakeRules {
		t.Fatalf("NodeID = %q, want %q", snap.NodeID, LeafIntakeRules)
	}
	for _, want := range []string{
		"`F1` (amendable): Another seat's work",
		"`F5` (non-amendable): Several behaviors",
		"path `.tillr`: store belongs to loop",
		"content `item-declaration`: cannot edit declarations",
	} {
		if !strings.Contains(snap.Body, want) {
			t.Errorf("body missing %q:\n%s", want, snap.Body)
		}
	}
}

func TestLeafOpsOpenDefects(t *testing.T) {
	ctx := context.Background()
	repo := t.TempDir()
	storePath := filepath.Join(repo, ".tillr", "state.db")

	if err := event.Register("contextdag.open-defects-test", "contextdag"); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	var eventSeq int64
	err = s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS items (
			item_id TEXT PRIMARY KEY,
			title TEXT NOT NULL,
			state TEXT NOT NULL,
			rank TEXT NOT NULL DEFAULT '',
			waiting_on TEXT NOT NULL DEFAULT '',
			updated_at INTEGER NOT NULL DEFAULT 0
		)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS alert_episodes (
			alert_id TEXT PRIMARY KEY,
			rule_id TEXT NOT NULL,
			subject_key TEXT NOT NULL,
			state TEXT NOT NULL,
			severity TEXT NOT NULL,
			last_observed_at INTEGER NOT NULL
		)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO items(item_id, title, state, rank, waiting_on, updated_at) VALUES
			('item-1', 'Fix trunk', 'in-queue', '001', '', 100),
			('item-2', 'Needs owner', 'blocked', '002', 'owner', 200),
			('item-3', 'Already done', 'landed', '003', '', 300)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO alert_episodes(alert_id, rule_id, subject_key, state, severity, last_observed_at) VALUES
			('al-1', 'trunk-red', 'main', 'open', 'critical', 500),
			('al-2', 'old-alert', 'main', 'resolved', 'warning', 400)`); err != nil {
			return err
		}
		var err error
		eventSeq, err = tx.Append(event.Event{Kind: "contextdag.open-defects-test", ObjectType: "item", Payload: []byte(`{}`)})
		return err
	})
	_ = s.Close()
	if err != nil {
		t.Fatalf("seed store: %v", err)
	}

	snap, err := BuildOpsOpenDefects(ctx, LeafOptions{RepoRoot: repo, BaseSHA: "sha4"})
	if err != nil {
		t.Fatalf("BuildOpsOpenDefects: %v", err)
	}
	if snap.NodeID != LeafOpenDefects {
		t.Fatalf("NodeID = %q, want %q", snap.NodeID, LeafOpenDefects)
	}
	if snap.BaseEventSeq != eventSeq {
		t.Fatalf("BaseEventSeq = %d, want %d", snap.BaseEventSeq, eventSeq)
	}
	for _, want := range []string{
		"## Open Items (2 total, showing 2)",
		"`item-1` [in-queue] (rank=001): Fix trunk",
		"`item-2` [blocked] (rank=002) (waiting_on=owner): Needs owner",
		"## Active Alarms (1 total, showing 1)",
		"`al-1` [open/critical] rule=`trunk-red` subject=`main`",
	} {
		if !strings.Contains(snap.Body, want) {
			t.Errorf("body missing %q:\n%s", want, snap.Body)
		}
	}
	if strings.Contains(snap.Body, "item-3") || strings.Contains(snap.Body, "al-2") {
		t.Errorf("terminal/resolved records should be excluded:\n%s", snap.Body)
	}

	// Verify bounded limit.
	bounded, err := BuildOpsOpenDefects(ctx, LeafOptions{
		RepoRoot:        repo,
		BaseSHA:         "sha4",
		MaxOpenItems:    1,
		MaxActiveAlarms: 1,
	})
	if err != nil {
		t.Fatalf("BuildOpsOpenDefects bounded: %v", err)
	}
	if !strings.Contains(bounded.Body, "## Open Items (2 total, showing 1)") {
		t.Errorf("expected bounded open items header, got:\n%s", bounded.Body)
	}
}

func TestLeavesMissingOptionalFilesGracefulDegradation(t *testing.T) {
	ctx := context.Background()
	emptyRepo := t.TempDir()

	cacheStore := NewStore(emptyRepo)
	for _, id := range DeterministicLeafIDs() {
		snap, err := BuildDeterministicLeaf(ctx, id, LeafOptions{
			RepoRoot: emptyRepo,
			BaseSHA:  "deadbeef",
		})
		if err != nil {
			t.Fatalf("BuildDeterministicLeaf(%q) on empty repo failed: %v", id, err)
		}
		if snap.NodeID != id {
			t.Fatalf("NodeID = %q, want %q", snap.NodeID, id)
		}
		if snap.ContentSHA256 == "" {
			t.Fatalf("empty ContentSHA256 for %q", id)
		}
		if _, err := cacheStore.Put(snap); err != nil {
			t.Fatalf("Store.Put(%q): %v", id, err)
		}
		got, ok, err := cacheStore.Get(id, "")
		if err != nil || !ok || got.Body != snap.Body {
			t.Fatalf("Store.Get(%q) mismatch: ok=%v err=%v", id, ok, err)
		}
	}

	if _, err := BuildDeterministicLeaf(ctx, "unknown:leaf", LeafOptions{RepoRoot: emptyRepo}); err == nil {
		t.Fatalf("expected error for unknown leaf")
	}
}

func TestExtractRoadmapPrioritySummaryShortLines(t *testing.T) {
	content := `# Roadmap

## Current Priority

123
1.x
2. **P1: Next item**
`
	got := extractRoadmapPrioritySummary(content)
	if len(got) != 2 || got[0] != "1.x" || got[1] != "2. **P1: Next item**" {
		t.Fatalf("extractRoadmapPrioritySummary = %v, want [1.x, 2. **P1: Next item**]", got)
	}
}
