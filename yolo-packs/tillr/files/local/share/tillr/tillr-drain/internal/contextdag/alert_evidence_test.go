package contextdag

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestAlertEvidenceBundleIncludesBoundedSubjectEvidence(t *testing.T) {
	ctx := context.Background()
	repo := initTestGitRepo(t)
	writeRepoFile(t, repo, "README.md", "fixture\n")
	head := commitRepo(t, repo, "fixture")
	storePath := filepath.Join(repo, ".tillr", "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	logPath := filepath.Join(repo, "failed.log")
	if err := os.WriteFile(logPath, []byte(strings.Repeat("x", evidenceMaxLogTailBytes+80)+"TAIL_MARKER"), 0o600); err != nil {
		t.Fatal(err)
	}
	refs := `[{"kind":"log","ref":"` + logPath + `"}]`
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE runs(run_id TEXT PRIMARY KEY,item_id TEXT,backend TEXT,state TEXT,exit_code INTEGER,started_at INTEGER,finished_at INTEGER,artifact_refs TEXT,event_seq INTEGER)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,backend,state,exit_code,started_at,finished_at,artifact_refs,event_seq)
			VALUES('subject-run','item-subject','fixture','exited',1,10,20,?,0),
			('prior-run','item-subject','fixture','exited',0,1,2,'[]',0)`, refs)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	got := BuildAlertEvidenceBundle(ctx, AlertEvidenceInput{
		RepoRoot: repo, BaseSHA: head, StorePath: storePath, SubjectKey: "item-subject",
		VariablesJSON: `{"run_id":"subject-run"}`, EpisodeMetadata: "episode marker",
	})
	for _, marker := range []string{"### Subject item attempts", "attempts=2", "### Failing log tail", "TAIL_MARKER", "### Recent trunk commits", "episode marker"} {
		if !strings.Contains(got, marker) {
			t.Errorf("bundle missing %q", marker)
		}
	}
	if len(got) > evidenceMaxBytes {
		t.Fatalf("bundle is %d bytes; cap is %d", len(got), evidenceMaxBytes)
	}
	if strings.Contains(got, strings.Repeat("x", evidenceMaxLogTailBytes+1)) {
		t.Fatal("log tail exceeded its bound")
	}
}

func TestAlertEvidenceBundleOmitsUnavailableSourcesAndStaysBounded(t *testing.T) {
	got := BuildAlertEvidenceBundle(context.Background(), AlertEvidenceInput{
		RepoRoot: t.TempDir(), EpisodeMetadata: strings.Repeat("episode", evidenceMaxBytes),
	})
	if len(got) > evidenceMaxBytes {
		t.Fatalf("bundle is %d bytes; cap is %d", len(got), evidenceMaxBytes)
	}
	for _, marker := range []string{"### Subject item attempts", "### Failing log tail", "### Recent trunk commits"} {
		if strings.Contains(got, marker) {
			t.Errorf("unavailable source unexpectedly rendered %q", marker)
		}
	}
	if !strings.Contains(got, "truncated") {
		t.Fatal("oversized metadata should be visibly truncated")
	}
}

func TestAlertEvidenceBundleSubjectPrefersSubjectKeyOverTrackingItem(t *testing.T) {
	ctx := context.Background()
	repo := initTestGitRepo(t)
	writeRepoFile(t, repo, "README.md", "fixture\n")
	head := commitRepo(t, repo, "fixture")
	storePath := filepath.Join(repo, ".tillr", "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE runs(run_id TEXT PRIMARY KEY,item_id TEXT,backend TEXT,state TEXT,exit_code INTEGER,started_at INTEGER,finished_at INTEGER,artifact_refs TEXT,event_seq INTEGER)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,backend,state,exit_code,started_at,finished_at,artifact_refs,event_seq)
			VALUES('desk-run','desk-subject','fixture','exited',0,1,2,'[]',0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	got := BuildAlertEvidenceBundle(ctx, AlertEvidenceInput{
		RepoRoot: repo, BaseSHA: head, StorePath: storePath, SubjectKey: "desk-subject",
		TrackingItemID: "fixer-main-9", EpisodeMetadata: "episode marker",
	})
	if !strings.Contains(got, "item=`desk-subject` attempts=1") {
		t.Fatalf("subject item attempts missing for non-item- subject:\n%s", got)
	}
	if strings.Contains(got, "fixer-main-9") {
		t.Fatalf("remediation tracking item leaked into subject evidence:\n%s", got)
	}
}

func TestAlertEvidenceBundleSubjectKeyGlobalFallsBackToTrackingItem(t *testing.T) {
	ctx := context.Background()
	repo := initTestGitRepo(t)
	writeRepoFile(t, repo, "README.md", "fixture\n")
	head := commitRepo(t, repo, "fixture")
	storePath := filepath.Join(repo, ".tillr", "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE runs(run_id TEXT PRIMARY KEY,item_id TEXT,backend TEXT,state TEXT,exit_code INTEGER,started_at INTEGER,finished_at INTEGER,artifact_refs TEXT,event_seq INTEGER)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,backend,state,exit_code,started_at,finished_at,artifact_refs,event_seq)
			VALUES('tracking-run','tracking-item','fixture','exited',1,1,2,'[]',0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	got := BuildAlertEvidenceBundle(ctx, AlertEvidenceInput{
		RepoRoot: repo, BaseSHA: head, StorePath: storePath, SubjectKey: "global",
		TrackingItemID: "tracking-item", EpisodeMetadata: "episode marker",
	})
	if !strings.Contains(got, "item=`tracking-item` attempts=1") {
		t.Fatalf("non-item SubjectKey must fall back to TrackingItemID evidence:\n%s", got)
	}
}

func TestAlertEvidenceBundleOmitsLogTailForSuccessfulRunAndMissingLog(t *testing.T) {
	ctx := context.Background()
	repo := initTestGitRepo(t)
	writeRepoFile(t, repo, "README.md", "fixture\n")
	head := commitRepo(t, repo, "fixture")
	storePath := filepath.Join(repo, ".tillr", "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	okLogPath := filepath.Join(repo, "ok.log")
	if err := os.WriteFile(okLogPath, []byte("green run output\nOK_TAIL_MARKER\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	okRefs := `[{"kind":"log","ref":"ok.log"}]`
	missingRefs := `[{"kind":"log","ref":"does-not-exist.log"}]`
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE runs(run_id TEXT PRIMARY KEY,item_id TEXT,backend TEXT,state TEXT,exit_code INTEGER,started_at INTEGER,finished_at INTEGER,artifact_refs TEXT,event_seq INTEGER)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO runs(run_id,item_id,backend,state,exit_code,started_at,finished_at,artifact_refs,event_seq)
			VALUES('ok-run','item-subject','fixture','exited',0,1,2,?,0),
			('missing-run','item-subject','fixture','exited',1,3,4,?,0)`, okRefs, missingRefs)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	ok := BuildAlertEvidenceBundle(ctx, AlertEvidenceInput{
		RepoRoot: repo, BaseSHA: head, StorePath: storePath, VariablesJSON: `{"run_id":"ok-run"}`,
	})
	if strings.Contains(ok, "### Failing log tail") || strings.Contains(ok, "OK_TAIL_MARKER") {
		t.Fatalf("exit_code=0 run must not render a log tail:\n%s", ok)
	}
	missing := BuildAlertEvidenceBundle(ctx, AlertEvidenceInput{
		RepoRoot: repo, BaseSHA: head, StorePath: storePath, VariablesJSON: `{"run_id":"missing-run"}`,
	})
	if strings.Contains(missing, "### Failing log tail") {
		t.Fatalf("missing log file must be omitted gracefully:\n%s", missing)
	}
	if !strings.Contains(missing, "### Recent trunk commits") {
		t.Fatal("missing log file must not drop the remaining evidence")
	}
}

func TestAlertEvidenceBundleIncludesCachedTopicDigest(t *testing.T) {
	ctx := context.Background()
	repo := initTestGitRepo(t)
	writeRepoFile(t, repo, "README.md", "fixture\n")
	head := commitRepo(t, repo, "fixture")
	if _, err := NewStore(repo).Put(Snapshot{
		NodeID: "topic-overview", ParamsHash: hashParams(map[string]string{"topic": "docs:design-pair:alpha"}),
		BaseSHA: head, Body: "pc9 topic digest marker",
	}); err != nil {
		t.Fatalf("Put: %v", err)
	}

	got := BuildAlertEvidenceBundle(ctx, AlertEvidenceInput{
		RepoRoot: repo, BaseSHA: head, EpisodeMetadata: "episode touches docs/design/alpha.md",
	})
	if !strings.Contains(got, "pc9 topic digest marker") {
		t.Fatalf("cached topic digest missing from triage evidence:\n%s", got)
	}
}

func TestBoundedEvidenceNeverEndsInsideFence(t *testing.T) {
	value := "### Episode\n\nepisode\n\n### Failing log tail\n\n```text\n" + strings.Repeat("line\n", 40) + "```\n"
	got := boundedEvidence(value, 120)
	if len(got) > 120 {
		t.Fatalf("bounded evidence is %d bytes; cap is 120", len(got))
	}
	if fenceOpen(got) {
		t.Fatalf("truncated evidence ends inside a fence:\n%s", got)
	}
}
