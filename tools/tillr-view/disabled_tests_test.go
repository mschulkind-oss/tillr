package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	item "github.com/mschulkind-oss/tillr-item/itemmeta"
)

func runGitFixture(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func TestDisabledTestsStatusAndAPI(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	runGitFixture(t, root, "init", "-b", "main")
	runGitFixture(t, root, "config", "user.name", "Fixture")
	runGitFixture(t, root, "config", "user.email", "fixture@example.invalid")

	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[gate]\ndisabled_tests = \"tools/gate/disabled-tests.json\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tools", "gate"), 0o755); err != nil {
		t.Fatal(err)
	}
	listPath := filepath.Join(root, "tools", "gate", "disabled-tests.json")
	if err := os.WriteFile(listPath, []byte(`{
  "version": 1,
  "disabled": [
    {"selector": "fast-sample", "source": "trunk-proof", "failed_on": "abc1234"}
  ]
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitFixture(t, root, "add", ".")
	runGitFixture(t, root, "commit", "--date", "2026-11-28T10:00:00Z", "-m", "disable fast-sample")
	// Set committer date explicitly on a second commit adding TestA and TestB.
	if err := os.WriteFile(listPath, []byte(`{
  "version": 1,
  "disabled": [
    {"selector": "fast-sample", "source": "trunk-proof", "failed_on": "abc1234"},
    {"selector": "go-test:tools/m:example.com/m:TestAlpha", "source": "trunk-proof", "failed_on": "def5678", "first_line": "a_test.go:9: boom"},
    {"selector": "go-test:tools/m:example.com/m:TestBeta", "source": "hand"}
  ]
}
`), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitFixture(t, root, "add", ".")
	cmd := exec.Command("git", "-C", root, "commit", "-m", "add TestAlpha and TestBeta")
	cmd.Env = append(os.Environ(), "GIT_COMMITTER_DATE=2026-11-29T12:00:00Z", "GIT_AUTHOR_DATE=2026-11-29T12:00:00Z")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git commit: %v\n%s", err, out)
	}

	h := newServeHarness(t)
	h.seed(
		item.SeedItem{ItemID: "flaky-fast-sample", Title: "re-enable fast-sample", State: "in-queue", UpdatedAt: 1000},
		item.SeedItem{ItemID: "item-fix-alpha", Title: "fix TestAlpha flake", State: "in-queue", UpdatedAt: 1000},
		item.SeedItem{ItemID: "item-closed-beta", Title: "fix TestBeta", State: "closed", UpdatedAt: 1000},
	)
	storePath := h.store

	// Check statusFace JSON and text output.
	env, code := statusFace([]string{"--store", storePath, "--root", root})
	if code != 0 {
		t.Fatalf("statusFace exited %d", code)
	}
	var payload statusPayload
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.DisabledTests) != 3 {
		t.Fatalf("got %d disabled tests, want 3: %+v", len(payload.DisabledTests), payload.DisabledTests)
	}
	bySel := map[string]disabledTestEntry{}
	for _, e := range payload.DisabledTests {
		bySel[e.Selector] = e
	}
	if bySel["fast-sample"].CoveringItem == nil || *bySel["fast-sample"].CoveringItem != "flaky-fast-sample" {
		t.Fatalf("fast-sample covering_item = %v, want flaky-fast-sample", bySel["fast-sample"].CoveringItem)
	}
	if bySel["go-test:tools/m:example.com/m:TestAlpha"].CoveringItem == nil || *bySel["go-test:tools/m:example.com/m:TestAlpha"].CoveringItem != "item-fix-alpha" {
		t.Fatalf("TestAlpha covering_item = %v, want item-fix-alpha", bySel["go-test:tools/m:example.com/m:TestAlpha"].CoveringItem)
	}
	if bySel["go-test:tools/m:example.com/m:TestAlpha"].ListedAt == nil || *bySel["go-test:tools/m:example.com/m:TestAlpha"].ListedAt != "2026-11-29T12:00:00Z" {
		t.Fatalf("TestAlpha listed_at = %v, want 2026-11-29T12:00:00Z", bySel["go-test:tools/m:example.com/m:TestAlpha"].ListedAt)
	}
	if bySel["go-test:tools/m:example.com/m:TestBeta"].CoveringItem != nil {
		t.Fatalf("TestBeta covering_item = %v, want nil (closed item must not cover)", *bySel["go-test:tools/m:example.com/m:TestBeta"].CoveringItem)
	}

	text := statusText(payload)
	if !strings.Contains(text, "disabled tests: 3") || !strings.Contains(text, "-> flaky-fast-sample") || !strings.Contains(text, "-> uncovered") {
		t.Fatalf("unexpected statusText:\n%s", text)
	}

	// Check GET /api/v1/disabled-tests.
	srv := newServer(ctx, storePath, "", "", "", root, "", nil)
	srv.now = func() time.Time { return time.Date(2026, 11, 29, 13, 0, 0, 0, time.UTC) }
	defer srv.close()
	handler := srv.routes()
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/disabled-tests", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/disabled-tests status %d: %s", w.Code, w.Body.String())
	}
	var apiResp struct {
		Data disabledTestsPayload `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &apiResp); err != nil {
		t.Fatal(err)
	}
	if len(apiResp.Data.Entries) != 3 {
		t.Fatalf("API returned %d entries, want 3", len(apiResp.Data.Entries))
	}
	for _, e := range apiResp.Data.Entries {
		if e.Selector == "go-test:tools/m:example.com/m:TestAlpha" {
			if e.AgeMS == nil || *e.AgeMS != 3600*1000 {
				t.Fatalf("TestAlpha age_ms = %v, want 3600000", e.AgeMS)
			}
		}
	}
}

func TestDisabledTestsReadsOnDiskWithoutGitHead(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(root))
	if err := os.WriteFile(filepath.Join(root, "tillr-disabled-tests.json"), []byte(`{"version":1,"disabled":[{"selector":"fast-sample","source":"hand"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	entries := readDisabledTests(context.Background(), nil, root, time.Now())
	if len(entries) != 1 || entries[0].Selector != "fast-sample" || entries[0].ListedAt != nil || entries[0].AgeMS != nil || entries[0].CoveringItem != nil {
		t.Fatalf("unexpected entries without HEAD: %+v", entries)
	}
}
