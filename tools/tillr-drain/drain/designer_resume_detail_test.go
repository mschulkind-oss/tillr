package drain

import "testing"

func TestPreferredResumeFailureLineUsesClaudeErrorOverLauncherNotice(t *testing.T) {
	got := preferredResumeFailureLine(
		"yolo: claude: replaced or cleared AWS_ACCESS_KEY_ID in environment\nNo conversation found with session ID: deadbeef\n",
		"No conversation found with session ID: deadbeef\n",
	)
	const want = "No conversation found with session ID: deadbeef"
	if got != want {
		t.Fatalf("preferredResumeFailureLine() = %q, want %q", got, want)
	}
}
