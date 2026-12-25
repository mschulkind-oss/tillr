package drain

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

// A desk run that resumes its recorded designer session must launch in resume mode, carrying
// the staged brief; every other designer reason must stay a new session with no resume prompt.
func TestResumeDeskRequestByDesignerReason(t *testing.T) {
	t.Parallel()
	const brief = "# Brief\n\nComment id: c1\n"
	for _, tc := range []struct {
		reason string
		resume bool
	}{
		{"resumed-warm", true},
		{"resumed-expired", true},
		{"resumed-compacted", true},
		{"no-designer", false},
		{"seat-changed", false},
		{"cannot-resume", false},
		{"resume-failed", false},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			laneDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(laneDir, BriefFile), []byte(brief), 0644); err != nil {
				t.Fatal(err)
			}
			d := Decision{DeskDocument: "docs/design/example.md", DesignerReason: tc.reason, DesignerSessionID: "11111111-1111-4111-8111-111111111111"}
			req := run.Request{RunID: "run-1"}
			if err := resumeDeskRequest(&req, d, laneDir); err != nil {
				t.Fatal(err)
			}
			if req.Resume != tc.resume || req.SessionTurn || req.FreshSession {
				t.Fatalf("request = %+v, want resume=%v with SessionTurn and FreshSession unset", req, tc.resume)
			}
			if tc.resume && req.ResumePrompt != brief {
				t.Fatalf("resume prompt = %q, want the staged brief", req.ResumePrompt)
			}
			if !tc.resume && req.ResumePrompt != "" {
				t.Fatalf("new session carries resume prompt %q", req.ResumePrompt)
			}
		})
	}
}

// Requests that are not desk runs, or that already carry a launch mode, keep it.
func TestResumeDeskRequestLeavesOtherRunsAlone(t *testing.T) {
	t.Parallel()
	laneDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(laneDir, BriefFile), []byte("brief"), 0644); err != nil {
		t.Fatal(err)
	}
	resumed := "resumed-warm"
	for name, tc := range map[string]struct {
		d   Decision
		req run.Request
	}{
		"not a desk":        {Decision{DesignerReason: resumed, DesignerSessionID: "s"}, run.Request{}},
		"no session":        {Decision{DeskDocument: "d.md", DesignerReason: resumed}, run.Request{}},
		"fresh":             {Decision{DeskDocument: "d.md", DesignerReason: resumed, DesignerSessionID: "s"}, run.Request{FreshSession: true}},
		"session turn kept": {Decision{DeskDocument: "d.md", DesignerReason: resumed, DesignerSessionID: "s"}, run.Request{SessionTurn: true}},
	} {
		t.Run(name, func(t *testing.T) {
			req := tc.req
			if err := resumeDeskRequest(&req, tc.d, laneDir); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(req, tc.req) {
				t.Fatalf("request changed to %+v, want %+v", req, tc.req)
			}
		})
	}
}

// A resumed desk run without its staged brief must fail rather than resume with no comments.
func TestResumeDeskRequestFailsWithoutStagedBrief(t *testing.T) {
	t.Parallel()
	d := Decision{DeskDocument: "d.md", DesignerReason: "resumed-warm", DesignerSessionID: "s"}
	req := run.Request{}
	if err := resumeDeskRequest(&req, d, t.TempDir()); err == nil {
		t.Fatalf("resume without a staged brief succeeded: %+v", req)
	}
}
