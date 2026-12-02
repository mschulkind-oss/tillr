package gatespans

import (
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/record"
)

func mustWriteEnvelope(t *testing.T, path, kind, id string, payload any) {
	t.Helper()
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := record.Encode(record.Envelope{
		RecordVersion: 1,
		Kind:          kind,
		ID:            id,
		Producer:      record.Producer{System: "tillr", Utility: "gate", Version: "0.1.0"},
		CreatedAt:     time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC),
		Payload:       rawPayload,
	})
	if err != nil {
		t.Fatal(err)
	}
	writeForkFile(t, path, string(raw))
}

func TestChangedPackagesCoverFailingTestsGoLogs(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeForkFile(t, filepath.Join(root, "go.mod"), "module example.com/root\n\ngo 1.22\n")
	writeForkFile(t, filepath.Join(root, "services", "api", "go.mod"), "module example.com/services/api\n\ngo 1.22\n")

	alphaLog := filepath.Join(t.TempDir(), "alpha.log")
	writeForkFile(t, alphaLog, ""+
		"=== RUN   TestAlpha\n"+
		"    alpha_test.go:11: expected 2, got 1\n"+
		"--- FAIL: TestAlpha (0.01s)\n"+
		"FAIL\texample.com/root/pkg/alpha\t0.015s\n")

	nestedLog := filepath.Join(t.TempDir(), "nested.log")
	writeForkFile(t, nestedLog, ""+
		`{"Action":"fail","Package":"example.com/services/api/handlers","Test":"TestCreateOrder"}`+"\n"+
		`{"Action":"fail","Package":"example.com/services/api/handlers"}`+"\n")

	rootPkgLog := filepath.Join(t.TempDir(), "rootpkg.log")
	writeForkFile(t, rootPkgLog, ""+
		"--- FAIL: TestRoot (0.01s)\n"+
		"FAIL\texample.com/root\t0.012s\n")

	mixedLog := filepath.Join(t.TempDir(), "mixed.log")
	writeForkFile(t, mixedLog, ""+
		"--- FAIL: TestAlpha (0.01s)\n"+
		"FAIL\texample.com/root/pkg/alpha\t0.010s\n"+
		"--- FAIL: TestBeta (0.01s)\n"+
		"FAIL\texample.com/root/pkg/beta\t0.010s\n")

	buildFailLog := filepath.Join(t.TempDir(), "build-fail.log")
	writeForkFile(t, buildFailLog, ""+
		"# example.com/root/pkg/alpha\n"+
		"pkg/alpha/alpha.go:4:2: undefined: missing\n"+
		"FAIL\texample.com/root/pkg/alpha [build failed]\n")

	truncatedLog := filepath.Join(t.TempDir(), "truncated.log")
	writeForkFile(t, truncatedLog, "--- FAIL: TestAlpha (0.01s)\nFAIL\n")

	unnamedPkgLog := filepath.Join(t.TempDir(), "unnamed-pkg.log")
	writeForkFile(t, unnamedPkgLog, "panic: init boom\nFAIL\texample.com/root/pkg/alpha\t0.005s\n")

	affectedSummaryLog := filepath.Join(t.TempDir(), "affected.log")
	writeForkFile(t, affectedSummaryLog, ""+
		"go-affected: failing packages and tests:\n"+
		"  example.com/root/pkg/alpha: TestAlpha, TestAlpha/sub\n")

	cases := []struct {
		name    string
		checks  []string
		changed []string
		reads   map[string][]string
		logs    map[string]string
		want    bool
	}{
		{
			name:    "touched Go subpackage fast-returns",
			checks:  []string{"unit"},
			changed: []string{"pkg/alpha/alpha.go"},
			logs:    map[string]string{"unit": alphaLog},
			want:    true,
		},
		{
			name:    "touched Go package testdata fixture fast-returns",
			checks:  []string{"unit"},
			changed: []string{"pkg/alpha/testdata/input.golden"},
			logs:    map[string]string{"unit": alphaLog},
			want:    true,
		},
		{
			name:    "untouched Go sibling package does not fast-return even under broad reads",
			checks:  []string{"unit"},
			changed: []string{"pkg/beta/beta.go"},
			reads:   map[string][]string{"unit": {"pkg/"}},
			logs:    map[string]string{"unit": alphaLog},
			want:    false,
		},
		{
			name:    "nested Go module outside tools resolves and fast-returns",
			checks:  []string{"api-unit"},
			changed: []string{"services/api/handlers/order.go"},
			logs:    map[string]string{"api-unit": nestedLog},
			want:    true,
		},
		{
			name:    "root Go package touched by root file fast-returns",
			checks:  []string{"root-unit"},
			changed: []string{"main.go"},
			logs:    map[string]string{"root-unit": rootPkgLog},
			want:    true,
		},
		{
			name:    "root Go package not touched by child package edit",
			checks:  []string{"root-unit"},
			changed: []string{"pkg/alpha/alpha.go"},
			logs:    map[string]string{"root-unit": rootPkgLog},
			want:    false,
		},
		{
			name:    "mixed touched and untouched failing packages runs replay",
			checks:  []string{"unit"},
			changed: []string{"pkg/alpha/alpha.go"},
			logs:    map[string]string{"unit": mixedLog},
			want:    false,
		},
		{
			name:    "build failure never fast-returns",
			checks:  []string{"unit"},
			changed: []string{"pkg/alpha/alpha.go"},
			logs:    map[string]string{"unit": buildFailLog},
			want:    false,
		},
		{
			name:    "missing package line never fast-returns",
			checks:  []string{"unit"},
			changed: []string{"pkg/alpha/alpha.go"},
			logs:    map[string]string{"unit": truncatedLog},
			want:    false,
		},
		{
			name:    "unnamed package panic never fast-returns",
			checks:  []string{"unit"},
			changed: []string{"pkg/alpha/alpha.go"},
			logs:    map[string]string{"unit": unnamedPkgLog},
			want:    false,
		},
		{
			name:    "go-affected summary in touched package fast-returns",
			checks:  []string{GoAffectedCheckID},
			changed: []string{"pkg/alpha/alpha.go"},
			logs:    map[string]string{GoAffectedCheckID: affectedSummaryLog},
			want:    true,
		},
		{
			name:    "second opaque failing check prevents fast-return",
			checks:  []string{"unit", "opaque-lint"},
			changed: []string{"pkg/alpha/alpha.go"},
			logs:    map[string]string{"unit": alphaLog},
			want:    false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ChangedPackagesCoverFailingTests(ChangedPackageAttribution{
				Root:         root,
				Worktree:     root,
				Checks:       tc.checks,
				ChangedPaths: tc.changed,
				CheckReads:   tc.reads,
				CheckLogs:    tc.logs,
			})
			if got != tc.want {
				t.Fatalf("ChangedPackagesCoverFailingTests() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestChangedPackagesCoverFailingTestsAdapterReportsAndScopedReads(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	writeForkFile(t, filepath.Join(root, "tools", "tillr-drain", "go.mod"), "module github.com/mschulkind-oss/tillr-drain\n\ngo 1.22\n")

	runID := "run-adapter-1"
	runDir := drainmodel.RunDir(root, runID)
	reportPath := filepath.Join(runDir, "test-reports", "observatory-web.json")
	mustWriteEnvelope(t, reportPath, adapterRunResultKind, "tr-1", map[string]any{
		"check_id": "observatory-web",
		"adapter":  "vitest",
		"status":   "fail",
		"tests": []map[string]any{
			{
				"id":      map[string]any{"adapter": "vitest", "suite": "tools/tillr-view/web:tests/alerts.test.tsx", "case": []string{"AlertsPage", "renders"}},
				"outcome": "pass",
			},
			{
				"id":           map[string]any{"adapter": "vitest", "suite": "tools/tillr-view/web:tests/alerts.test.tsx", "case": []string{"AlertsPage", "filters active"}},
				"outcome":      "fail",
				"failure_kind": "assertion",
				"where":        "tools/tillr-view/web/tests/alerts.test.tsx:48",
				"message":      "expected 1 active alert, got 0",
				"reproduce":    "npx --prefix tools/tillr-view/web vitest run tests/alerts.test.tsx -t 'filters active'",
			},
		},
		"unattributed_errors": []any{},
	})

	compileReportPath := filepath.Join(runDir, "test-reports", "compile-red.json")
	mustWriteEnvelope(t, compileReportPath, adapterRunResultKind, "tr-2", map[string]any{
		"check_id": "compile-red",
		"adapter":  "vitest",
		"status":   "fail",
		"tests": []map[string]any{
			{
				"id":      map[string]any{"adapter": "vitest", "suite": "tools/tillr-view/web:tests/alerts.test.tsx", "case": []string{"AlertsPage", "filters active"}},
				"outcome": "fail",
			},
		},
		"unattributed_errors": []map[string]any{
			{"kind": "compile", "where": "tools/tillr-view/web/src/Alerts.tsx:9", "summary": "TS2322 type mismatch"},
		},
	})

	mustWriteEnvelope(t, filepath.Join(runDir, "gate.verdict.json"), "gate.verdict", "v-1", map[string]any{
		"checks": []map[string]any{
			{
				"check_id":        "observatory-web",
				"result":          "fail",
				"test_report_ref": filepath.Join("test-reports", "observatory-web.json"),
			},
			{
				"check_id":        "compile-red",
				"result":          "fail",
				"test_report_ref": filepath.Join("test-reports", "compile-red.json"),
			},
			{
				"check_id": "drain-inline",
				"result":   "fail",
				"failing_tests": []map[string]any{
					{"adapter": "go-test", "suite": "tools/tillr-drain:github.com/mschulkind-oss/tillr-drain/drain", "case": []string{"TestTrunk"}},
				},
			},
		},
	})

	if !ChangedPackagesCoverFailingTests(ChangedPackageAttribution{
		Root:         root,
		Worktree:     root,
		RunID:        runID,
		Checks:       []string{"observatory-web"},
		ChangedPaths: []string{"tools/tillr-view/web/src/Alerts.tsx"},
	}) {
		t.Fatal("expected touched vitest adapter workdir to fast-return")
	}

	if ChangedPackagesCoverFailingTests(ChangedPackageAttribution{
		Root:         root,
		Worktree:     root,
		RunID:        runID,
		Checks:       []string{"observatory-web"},
		ChangedPaths: []string{"tools/tillr-drain/drain/trunk.go"},
		CheckReads:   map[string][]string{"observatory-web": {"tools/"}},
	}) {
		t.Fatal("expected untouched vitest adapter workdir to require base replay")
	}

	if ChangedPackagesCoverFailingTests(ChangedPackageAttribution{
		Root:         root,
		Worktree:     root,
		RunID:        runID,
		Checks:       []string{"compile-red"},
		ChangedPaths: []string{"tools/tillr-view/web/src/Alerts.tsx"},
	}) {
		t.Fatal("expected adapter report with unattributed_errors to require base replay")
	}

	if !ChangedPackagesCoverFailingTests(ChangedPackageAttribution{
		Root:         root,
		Worktree:     root,
		RunID:        runID,
		Checks:       []string{"drain-inline"},
		ChangedPaths: []string{"tools/tillr-drain/drain/trunk.go"},
	}) {
		t.Fatal("expected inline go-test failing_tests in touched Go package to fast-return")
	}

	triageLog := filepath.Join(t.TempDir(), "billing-triage.log")
	writeForkFile(t, triageLog, ""+
		"fork-check: triage -- 1 failed check(s), diagnosed from this run's own output and never re-run:\n"+
		"  triage billing-suite: billing integration tests\n"+
		"       case: test_invoice_rounding -- tests/test_invoice.py:42\n")

	if !ChangedPackagesCoverFailingTests(ChangedPackageAttribution{
		Root:         root,
		Worktree:     root,
		Checks:       []string{"billing-suite"},
		ChangedPaths: []string{"services/billing/invoice.py"},
		CheckReads:   map[string][]string{"billing-suite": {"services/billing/", "proto/billing/"}},
		CheckLogs:    map[string]string{"billing-suite": triageLog},
	}) {
		t.Fatal("expected explicit scoped reads touched by candidate diff to fast-return")
	}

	if ChangedPackagesCoverFailingTests(ChangedPackageAttribution{
		Root:         root,
		Worktree:     root,
		Checks:       []string{"billing-suite"},
		ChangedPaths: []string{"services/billing/invoice.py"},
		CheckReads:   map[string][]string{"billing-suite": {"."}},
		CheckLogs:    map[string]string{"billing-suite": triageLog},
	}) {
		t.Fatal("expected synthesized whole-tree '.' reads not to fast-return an unmapped check")
	}

	ending := AdapterEndingCases(runDir, "observatory-web", filepath.Join("test-reports", "observatory-web.json"), nil)
	if len(ending) != 1 || len(ending[0].Cases) != 1 || ending[0].Cases[0].Name != "AlertsPage > filters active" {
		t.Fatalf("AdapterEndingCases() = %+v", ending)
	}
	names, ok := AdapterSingleFailingTests(root, runID, []string{"observatory-web"})
	if !ok || len(names) != 1 || names[0] != "AlertsPage > filters active" {
		t.Fatalf("AdapterSingleFailingTests() = %v, %v", names, ok)
	}
}
