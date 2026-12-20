package trunkclaim

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var crits = []Criterion{{"c1", "one"}, {"c2", "two"}}

func TestClosingCheckUnsplitParse(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		raw     string
		wantErr bool
		pass    bool
		unmet   string
	}{
		{"all done", `{"evaluated_head":"H","verdicts":[{"criterion_id":"c1","verdict":"done","evidence":"x"},{"criterion_id":"c2","verdict":"done","evidence":"y"}]}`, false, true, ""},
		{"one not done", `{"evaluated_head":"H","verdicts":[{"criterion_id":"c1","verdict":"done","evidence":"x"},{"criterion_id":"c2","verdict":"not-done","reason":"flag missing"}]}`, false, false, "c2: flag missing"},
		{"missing verdict", `{"evaluated_head":"H","verdicts":[{"criterion_id":"c1","verdict":"done","evidence":"x"}]}`, false, false, "c2:"},
		{"done without evidence", `{"evaluated_head":"H","verdicts":[{"criterion_id":"c1","verdict":"done"},{"criterion_id":"c2","verdict":"done","evidence":"y"}]}`, false, false, "c1: marked done"},
		{"wrong head", `{"evaluated_head":"G","verdicts":[]}`, true, false, ""},
		{"not json", `nope`, true, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := Parse([]byte(tc.raw), "H", crits)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
			if out.Pass != tc.pass {
				t.Fatalf("pass = %v, want %v", out.Pass, tc.pass)
			}
			if tc.unmet != "" && !strings.Contains(Findings(out, "r", []string{"abc"}), tc.unmet) {
				t.Fatalf("findings %q lack %q", Findings(out, "r", nil), tc.unmet)
			}
		})
	}
	if _, err := Parse([]byte(`{"evaluated_head":"H"}`), "H", nil); err == nil {
		t.Fatal("an item with no criteria must not pass")
	}
}

func TestClosingCheckUnsplitBrief(t *testing.T) {
	t.Parallel()
	b := Brief(Claim{ItemID: "i", RunID: "r", Head: "HEAD1", Output: "/o", Commits: []string{"abc1234"}, Criteria: crits, Words: "the words"})
	for _, want := range []string{"abc1234", "HEAD1", "c1: one", "c2: two", "the words", "/o", "read-only"} {
		if !strings.Contains(b, want) {
			t.Errorf("brief lacks %q", want)
		}
	}
}

func TestClosingCheckBriefPassesRunPiPreflight(t *testing.T) {
	t.Parallel()
	laneDir := t.TempDir()
	briefPath := filepath.Join(laneDir, "brief.md")
	brief := Brief(Claim{ItemID: "item-a", RunID: "run-a", Target: laneDir, Head: "HEAD1", Tree: "TREE1", Output: "/verdict.json", Seats: "- `verify`: `pi`", Commits: []string{"abc1234"}, Criteria: crits})
	if err := os.WriteFile(briefPath, []byte(brief), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"brace-literals":    "0\n",
		"ending-capability": "footer\n",
	} {
		if err := os.WriteFile(filepath.Join(laneDir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	preflight, err := filepath.Abs(filepath.Join("..", "..", "..", "tillr-run", "backends", "preflight.sh"))
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", `. "$1"; PROG=run-pi; preflight_brief "$2"`, "preflight", preflight, briefPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("run-pi preflight rejected closing-check brief: %v\n%s", err, out)
	}
}
