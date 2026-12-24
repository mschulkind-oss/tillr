package watch

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTrunkRepairActiveRequiresItsProjection(t *testing.T) {
	const doc = `[[rule]]
id = "case"
scope = "core"
severity = "warning"
[rule.reads]
events = ["drain.refusal"]
projections = ["trunk_repairs"]
[rule.when]
group_by = "global"
pattern = "predicate_match"
match = 'event.kind == "drain.refusal"'
clear_when = 'trunk_repair.active'
window = "1h"
[rule.guidance]
summary = "s"
check = ["c"]
do = ["d"]
[rule.delivery]
remediation = "escalate"
receiver = "operator-session"
`
	load := func(doc string) ([]Rule, error) {
		t.Helper()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "rule.toml"), []byte(doc), 0o600); err != nil {
			t.Fatal(err)
		}
		return LoadRules(dir)
	}
	rules, err := load(doc)
	if err != nil {
		t.Fatalf("global rule reading trunk_repairs: %v", err)
	}
	if reason := rules[0].evaluatorReason(); reason != "" {
		t.Fatalf("evaluatorReason = %q, want supported", reason)
	}
	_, err = load(strings.Replace(doc, `projections = ["trunk_repairs"]`, "", 1))
	if err == nil || !strings.Contains(err.Error(), "trunk_repair.active requires the trunk_repairs projection") {
		t.Fatalf("missing projection error = %v", err)
	}
}
