package drain

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/disabledtests"
)

func writeDisabledMarkerFixture(t *testing.T, resultsStore string, marker checkresult.DisabledMarker) string {
	t.Helper()
	disabledDir := filepath.Join(resultsStore, "disabled")
	if err := os.MkdirAll(disabledDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if marker.Episode == "" {
		marker.Episode = checkresult.FormatEpisode(marker.Fingerprint, marker.PassAt, marker.FailAt)
	}
	raw, err := json.Marshal(marker)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(marker.CheckID))
	path := filepath.Join(disabledDir, hex.EncodeToString(sum[:])+".json")
	if err := os.WriteFile(path, append(raw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestMigrateDisabledMarkersMovesMarkersOnceIntoTrackedListAndCleansStore(t *testing.T) {
	h := newRevertHarness(t, nil)
	l := h.loop
	resultsStore := filepath.Join(h.root, ".git", "tillr-gate", "results")
	disabledDir := filepath.Join(resultsStore, "disabled")
	if err := os.MkdirAll(disabledDir, 0o755); err != nil {
		t.Fatal(err)
	}
	failLog := filepath.Join(disabledDir, "ep1.fail.log")
	if err := os.WriteFile(failLog, []byte("\n  \nfirst failure line\nsecond line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	passLog := filepath.Join(disabledDir, "ep1.pass.log")
	if err := os.WriteFile(passLog, []byte("ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, legacy := range []string{"enabled", "resolved"} {
		if err := os.MkdirAll(filepath.Join(resultsStore, legacy), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(resultsStore, legacy, "old.json"), []byte("{}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	markerPath := writeDisabledMarkerFixture(t, resultsStore, checkresult.DisabledMarker{
		CheckID:     "fast-sample",
		Fingerprint: "fp-1",
		PassAt:      "2026-11-21T02:00:00Z",
		PassLogRef:  passLog,
		FailAt:      "2026-11-21T02:05:00Z",
		FailLogRef:  failLog,
	})

	l.migrateDisabledMarkers(context.Background())

	tip := heavyGit(t, h.root, "rev-parse", "main")
	list, err := disabledListAt(context.Background(), h.root, tip, "tillr-disabled-tests.json")
	if err != nil {
		t.Fatalf("read migrated list: %v", err)
	}
	if len(list.Disabled) != 1 || list.Disabled[0].Selector != "fast-sample" ||
		list.Disabled[0].Source != disabledtests.SourceTrunkProof ||
		list.Disabled[0].FirstLine != "first failure line" {
		t.Fatalf("unexpected migrated list: %+v", list.Disabled)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("expected marker removed, err=%v", err)
	}
	if _, err := os.Stat(failLog); !os.IsNotExist(err) {
		t.Fatalf("expected copied fail log removed, err=%v", err)
	}
	for _, dir := range []string{disabledDir, filepath.Join(resultsStore, "enabled"), filepath.Join(resultsStore, "resolved")} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("expected legacy dir %s removed, err=%v", dir, err)
		}
	}

	// Simulate a repair removing fast-sample; migrating again must not re-add it.
	emptyRaw, _ := (disabledtests.List{Version: disabledtests.Version, Disabled: []disabledtests.Entry{}}).Marshal()
	if err := os.WriteFile(filepath.Join(h.root, "tillr-disabled-tests.json"), emptyRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	heavyGit(t, h.root, "add", "tillr-disabled-tests.json")
	heavyGit(t, h.root, "commit", "-qm", "re-enable fast-sample")
	afterRepair := heavyGit(t, h.root, "rev-parse", "main")

	l.migrateDisabledMarkers(context.Background())
	if got := heavyGit(t, h.root, "rev-parse", "main"); got != afterRepair {
		t.Fatalf("expected no commit after repair, tip moved %s -> %s", afterRepair, got)
	}
}

func TestMigrateDisabledMarkersDeletesAlreadyListedMarkerWithoutLanding(t *testing.T) {
	h := newRevertHarness(t, nil)
	l := h.loop
	raw, _ := (disabledtests.List{
		Version: disabledtests.Version,
		Disabled: []disabledtests.Entry{
			{Selector: "fast-sample", Source: disabledtests.SourceHand},
		},
	}).Marshal()
	if err := os.WriteFile(filepath.Join(h.root, "tillr-disabled-tests.json"), raw, 0o644); err != nil {
		t.Fatal(err)
	}
	heavyGit(t, h.root, "add", "tillr-disabled-tests.json")
	heavyGit(t, h.root, "commit", "-qm", "already listed")
	before := heavyGit(t, h.root, "rev-parse", "main")

	resultsStore := filepath.Join(h.root, ".git", "tillr-gate", "results")
	markerPath := writeDisabledMarkerFixture(t, resultsStore, checkresult.DisabledMarker{
		CheckID:     "fast-sample",
		Fingerprint: "fp-2",
		PassAt:      "2026-11-21T02:00:00Z",
		FailAt:      "2026-11-21T02:05:00Z",
	})

	l.migrateDisabledMarkers(context.Background())

	if got := heavyGit(t, h.root, "rev-parse", "main"); got != before {
		t.Fatalf("expected no landing when already listed, tip moved %s -> %s", before, got)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("expected marker removed, err=%v", err)
	}
}

func TestReportHeavyRunNamesDisabledTests(t *testing.T) {
	_, l := passFixture(t)
	var out strings.Builder
	l.cfg.Report = &out
	l.reportHeavyRun(context.Background(), HeavyRun{
		BaseSHA: "111111111111",
		TipSHA:  "222222222222",
		Result:  "green",
		Checks: []HeavyCheck{
			{
				CheckID: "go-test-tillr-drain",
				Result:  "pass",
				Disabled: []heavy.DisabledTest{
					{Selector: "go-test:tools/m:example.com/m:TestA"},
					{Selector: "go-test:tools/m:example.com/m:TestB"},
				},
			},
		},
	})
	if !strings.Contains(out.String(), "loop: heavy 222222222222 disabled tests=go-test:tools/m:example.com/m:TestA,go-test:tools/m:example.com/m:TestB") {
		t.Fatalf("expected disabled tests summary line, got:\n%s", out.String())
	}
}

func TestDisableContradictedTestsLandsSelectorAndClearsOutbox(t *testing.T) {
	h := newRevertHarness(t, nil)
	l := h.loop
	outbox := filepath.Join(h.root, ".git", "tillr-gate", "test-verdicts")
	if err := os.MkdirAll(outbox, 0o755); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(outbox, "unitkey1.contradiction.json")
	const selector = "go-test:tools/tillr-sample:github.com/mschulkind-oss/tillr-sample/pkg:TestFlip"
	body := `{"format":1,"key":"unitkey1","tests":[{"selector":"` + selector + `","first_line":"flipped"}]}`
	if err := os.WriteFile(record, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	l.disableContradictedTests(context.Background())

	tip := heavyGit(t, h.root, "rev-parse", "main")
	list, err := disabledListAt(context.Background(), h.root, tip, "tillr-disabled-tests.json")
	if err != nil {
		t.Fatalf("read list: %v", err)
	}
	if len(list.Disabled) != 1 || list.Disabled[0].Selector != selector {
		t.Fatalf("disabled list = %+v, want only %s", list.Disabled, selector)
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatalf("outbox record should be cleared after landing, err=%v", err)
	}
}
