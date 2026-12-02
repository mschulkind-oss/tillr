package briefending

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

func TestStagedEndingCapability(t *testing.T) {
	dir := t.TempDir()
	got, err := StagedEndingCapability(dir)
	if err != nil || got != run.EndingFooter {
		t.Fatalf("missing file: got %q, %v (want %q)", got, err, run.EndingFooter)
	}
	for _, want := range []string{run.EndingFooter, run.EndingCallSuspends} {
		if err := os.WriteFile(filepath.Join(dir, EndingCapabilityFile), []byte("  "+want+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		got, err = StagedEndingCapability(dir)
		if err != nil || got != want {
			t.Fatalf("valid %q: got %q, %v", want, got, err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, EndingCapabilityFile), []byte("unknown-mode\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := StagedEndingCapability(dir); err == nil {
		t.Fatal("expected error for invalid capability")
	}
}

func TestCallEndingBriefAndNoChange(t *testing.T) {
	body := `Intro.
Your
first message without a tool call ends the run, so keep
working with tools until the goal in **Report shape** is met or one of the obstacles it
names holds.
Check **Report shape** carefully.

## Report shape
Footer instructions.
The only other ending is an **obstacle**:
| OBSTACLE | When |
Your final message must end with RESULT: done.
`
	got, err := CallEndingBrief(body)
	if err != nil {
		t.Fatalf("CallEndingBrief: %v", err)
	}
	for _, want := range []string{
		"See **Finishing** for how to end this run.",
		"Check **Finishing** carefully.",
		Finishing,
		"The only other ending is an **obstacle**:",
		"Call `obstacle` with `kind`",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Report shape") {
		t.Errorf("still contains Report shape in:\n%s", got)
	}
	if _, err := CallEndingBrief("missing sections"); err == nil {
		t.Fatal("expected error for malformed brief template")
	}

	withNoChange := AddNoChangeToFinishing(got)
	if !strings.Contains(withNoChange, NoChangeMarkerLine) || !strings.Contains(withNoChange, NoChangeFinishingNote) {
		t.Fatalf("missing no-change note in:\n%s", withNoChange)
	}
	if second := AddNoChangeToFinishing(withNoChange); second != withNoChange {
		t.Fatalf("AddNoChangeToFinishing not idempotent")
	}
}
