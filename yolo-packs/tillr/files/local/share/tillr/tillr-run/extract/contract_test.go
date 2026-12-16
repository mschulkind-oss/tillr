package extract_test

// The extractor's contract test (docs/design/tillr-utility-contracts.md, slice 4). It rebuilds
// every file under ../contract through the real extractor code and compares it with what is
// committed, so a changed header key, footer name or place name fails here before any reader.
// TILLR_CONTRACT_UPDATE=1 rewrites the files; that is a contract change and lands with its
// readers (tools/tillr-run/run/contract_test.go).

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/claude"
	"github.com/mschulkind-oss/tillr-run/extract"
	"github.com/mschulkind-oss/tillr-run/run"
)

func checkContractFile(t *testing.T, rel string, want string) {
	t.Helper()
	path := filepath.Join("..", "contract", filepath.FromSlash(rel))
	if os.Getenv("TILLR_CONTRACT_UPDATE") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(want), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("contract/%s is missing: %v (rewrite with TILLR_CONTRACT_UPDATE=1; that is a contract change)", rel, err)
	}
	if !bytes.Equal(got, []byte(want)) {
		t.Errorf("contract/%s differs from what the extractor now produces; the run package reads it. Restore the behavior, or rewrite with TILLR_CONTRACT_UPDATE=1 and change every reader in the same commit.\n--- committed\n%s\n--- produced\n%s", rel, got, want)
	}
}

func i64(v int64) *int64     { return &v }
func f64(v float64) *float64 { return &v }

func render(text, ended string, tokens *int64, cost *float64, window *extract.WindowInfo) string {
	report, _ := extract.Render(extract.RenderInput{
		Backend: "claude", Model: "model-x", Route: "main", Effort: "high",
		Session: "11111111-1111-4111-8111-111111111111", ExitCode: "0",
		Started: "2026-11-16T00:00:00Z", Finished: "2026-11-16T00:01:00Z",
		StreamLines: 12, Events: 11, Unparseable: 1,
		Tokens: tokens, Cost: cost, Text: text, Window: window, Ended: ended,
	})
	return report
}

func TestContractReportExamples(t *testing.T) {
	util := 0.5
	window := &extract.WindowInfo{RateLimitType: "five_hour", Utilization: &util, Status: "allowed", ResetsAt: float64(1764201600)}
	done := render("Work.\nRESULT: done\n", "", i64(1500), f64(0.03), window)
	checkContractFile(t, "report/done.md", done)
	checkContractFile(t, "report/missing.md", render("Work.\n", "", nil, nil, nil))
	checkContractFile(t, "report/ended.md", render("Work.\n", "wall", i64(0), f64(0), nil))

	// The key set is read back from the rendered example, in order: nineteen keys.
	var keys []string
	for _, line := range strings.Split(strings.SplitN(done, "\n---\n", 2)[0], "\n")[2:] {
		if line == "" {
			continue
		}
		keys = append(keys, strings.SplitN(line, ": ", 2)[0])
	}
	if len(keys) != 19 {
		t.Fatalf("the report header has %d keys, want 19: %v", len(keys), keys)
	}
	checkContractFile(t, "report/header-keys.txt", strings.Join(keys, "\n")+"\n")
}

func TestContractFooterExamples(t *testing.T) {
	var names []string
	for _, name := range []string{"done", "blocked", "failed", "trunk-broken", "other"} {
		if extract.FooterResult("RESULT: "+name+"\n") == name {
			names = append(names, name)
		}
	}
	checkContractFile(t, "footer/names.txt", strings.Join(names, "\n")+"\n")

	var b strings.Builder
	b.WriteString("# input (Go quoted string) -> parsed result, empty when there is no footer\n")
	for _, in := range []string{
		"RESULT: done\n",
		"text\nRESULT: blocked\n\n",
		"RESULT: failed  \n",
		"RESULT: trunk-broken",
		"RESULT: done\nmore text\n",
		"RESULT: other\n",
		"result: done\n",
		"",
	} {
		fmt.Fprintf(&b, "%q -> %s\n", in, extract.FooterResult(in))
	}
	checkContractFile(t, "footer/examples.txt", b.String())
}

func TestContractObstacleFields(t *testing.T) {
	kinds := make([]string, 0, len(claude.ObstacleRequired))
	for kind := range claude.ObstacleRequired {
		kinds = append(kinds, kind)
	}
	sort.Strings(kinds)
	var b strings.Builder
	b.WriteString("# kind: required fields; optional fields after a semicolon\n")
	for _, kind := range kinds {
		fmt.Fprintf(&b, "%s: %s", kind, strings.Join(claude.ObstacleRequired[kind], " "))
		if opt := claude.ObstacleOptional[kind]; len(opt) > 0 {
			fmt.Fprintf(&b, "; %s", strings.Join(opt, " "))
		}
		b.WriteByte('\n')
	}
	checkContractFile(t, "obstacle/fields.txt", b.String())
}

func TestContractAdapterPlaces(t *testing.T) {
	checkContractFile(t, "places/ending-capability.txt", strings.Join([]string{run.EndingFooter, run.EndingCallSuspends, run.EndingCallBlocks, run.EndingCallThenMessage}, "\n")+"\n")
	checkContractFile(t, "places/pause-kind.txt", strings.Join([]string{run.PauseAtGap, run.PauseWhereItStands, run.PauseCannotResume}, "\n")+"\n")
	// Each shipped adapter's declarations are members of the closed sets.
	for _, dir := range []string{"agy", "claude", "muse", "native", "pi"} {
		for place, set := range map[string][]string{
			"ending-capability": {run.EndingFooter, run.EndingCallSuspends, run.EndingCallBlocks, run.EndingCallThenMessage},
			"pause-kind":        {run.PauseAtGap, run.PauseWhereItStands, run.PauseCannotResume},
		} {
			raw, err := os.ReadFile(filepath.Join("..", "backends", dir, place))
			if err != nil {
				continue
			}
			got := strings.TrimSuffix(string(raw), "\n")
			ok := false
			for _, s := range set {
				ok = ok || s == got
			}
			if !ok {
				t.Errorf("backends/%s/%s holds %q, outside the contract set %v", dir, place, got, set)
			}
		}
	}
}

func TestContractExitCodes(t *testing.T) {
	if extract.ExitUsage != 2 {
		t.Fatalf("ExitUsage is %d, want 2", extract.ExitUsage)
	}
	// 124 is the wall's exit and 2 a refusal that ran nothing; each adapter names both.
	for _, dir := range []string{"agy", "claude", "muse", "pi"} {
		raw, err := os.ReadFile(filepath.Join("..", "backends", dir, "run-"+dir))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(strings.Fields(strings.ReplaceAll(string(raw), "\n#", " ")), " "), "124 from the wall, or 2 from") {
			t.Errorf("backends/%s/run-%s no longer documents exit 124 (wall) and 2 (refusal)", dir, dir)
		}
	}
	checkContractFile(t, "exit-codes.txt", "# adapter exit codes the run reads besides the harness's own\n2 refusal that ran nothing\n124 the wall ended the harness\n")
}

func TestContractProvides(t *testing.T) {
	checkContractFile(t, "provides", `# tillr-run contract: provides (docs/design/tillr-utility-contracts.md, slice 4)
# One entry per line: <kind> <name> <file under contract/>. Each is written by a test in
# tools/tillr-run/extract/contract_test.go and read by tools/tillr-run/run/contract_test.go.
# Sentences are never contract.
record report-example report/done.md
record report-example report/missing.md
record report-example report/ended.md
name-list report-header-keys report/header-keys.txt
name-set result-footer footer/names.txt
record footer-examples footer/examples.txt
record obstacle-fields obstacle/fields.txt
name-set ending-capability places/ending-capability.txt
name-set pause-kind places/pause-kind.txt
name-set run-states names/run-states.txt
seed runs seed/runs.sql
record exit-codes exit-codes.txt
package run readers/run.txt
package extract readers/extract.txt
package claude readers/claude.txt
package pihelper readers/pihelper.txt
package testseed readers/testseed.txt
table runs tables/runs.txt
table lanes tables/lanes.txt
table read_only_runs tables/read_only_runs.txt
table quota_pauses tables/quota_pauses.txt
write-functions run-table-writes writes/table-writes.txt
`)
	checkContractFile(t, "expects", "# tillr-run contract: expects\n# tillr-run reads no other utility through this contract yet.\n")
}
