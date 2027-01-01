package bench

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClosedLoopScenarioCorpus(t *testing.T) {
	files, err := filepath.Glob("testdata/closed-loop/*/scenario.json")
	if err != nil {
		t.Fatal(err)
	}
	required := map[string][]string{"case-1": {"missing_authorization", "repeated_fault"}, "case-2": {"format_only_refusal", "outside_fence", "restart"}}
	seen := map[string]bool{}
	root := filepath.Join("..", "..", "..")
	for _, path := range files {
		name := filepath.Base(filepath.Dir(path))
		seen[name] = true
		t.Run(name, func(t *testing.T) {
			var scenario struct {
				SchemaVersion int    `json:"schema_version"`
				ItemID        string `json:"item_id"`
				Scenario      string `json:"scenario"`
				Landing       string `json:"end_to_end_landing"`
				Provenance    struct {
					Record      string   `json:"replay_record"`
					SHAs        []string `json:"checkpoint_shas"`
					BaseFixture string   `json:"base_fixture"`
				} `json:"provenance"`
				Witness struct {
					File string
					Test string
				} `json:"witness"`
				Controls map[string]string `json:"controls"`
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(raw, &scenario); err != nil {
				t.Fatal(err)
			}
			p := scenario.Provenance
			if scenario.SchemaVersion != 1 || scenario.ItemID == "" || scenario.Scenario == "" || len(scenario.Controls) == 0 || len(p.SHAs) == 0 && p.BaseFixture == "" {
				t.Fatalf("incomplete scenario: %+v", scenario)
			}
			if !filepath.IsLocal(p.Record) || !strings.HasPrefix(p.Record, "docs/reference/") || !strings.HasSuffix(p.Record, "-replay-record.md") {
				t.Fatalf("invalid replay record: %q", p.Record)
			}
			if _, err := os.Stat(filepath.Join(root, p.Record)); err != nil {
				t.Fatal(err)
			}
			for _, sha := range p.SHAs {
				if !closedLoopCommit.MatchString(sha) {
					t.Errorf("invalid checkpoint SHA: %q", sha)
				}
			}
			if name == "case-1" && (scenario.Landing != "unproven" || len(p.SHAs) != 2) {
				t.Fatal("case 1 must record both checkpoints and unproven landing")
			}
			for _, control := range required[name] {
				if strings.TrimSpace(scenario.Controls[control]) == "" {
					t.Errorf("missing control %q", control)
				}
			}
			if !filepath.IsLocal(scenario.Witness.File) || !strings.HasSuffix(scenario.Witness.File, "_test.go") || !strings.HasPrefix(scenario.Witness.Test, "Test") {
				t.Fatalf("invalid witness: %+v", scenario.Witness)
			}
			file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, scenario.Witness.File), nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && fn.Name.Name == scenario.Witness.Test {
					return
				}
			}
			t.Fatalf("witness function %s not found in %s", scenario.Witness.Test, scenario.Witness.File)
		})
	}
	for name := range required {
		if !seen[name] {
			t.Errorf("missing scenario %s", name)
		}
	}
}
