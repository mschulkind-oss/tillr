package evidencebrief

import (
	"strings"
	"testing"
)

func TestVerificationRewrite(t *testing.T) {
	t.Parallel()
	in := "- `go test ./...`\n- `cd tools/x && go test ./...`\n- `go run -C tools/tillr-gate . shards tools/tillr-drain -k 6`\n- `go test ./drain -run '^TestA$'`\n- `go test -exec true ./...`"
	got := RewriteVerification(in, false)
	lines := strings.Split(got, "\n")
	for i := 0; i < 3; i++ {
		if !strings.Contains(lines[i], "go test -exec true ./...") || !strings.Contains(lines[i], "landing gate runs the full suite") {
			t.Errorf("line %d not rewritten: %q", i, lines[i])
		}
	}
	if strings.Contains(lines[2], "shards") {
		t.Errorf("whole-module shards line kept: %q", lines[2])
	}
	if !strings.Contains(lines[2], "cd tools/tillr-drain &&") {
		t.Errorf("shards line lost its module: %q", lines[2])
	}
	if lines[3] != "- `go test ./drain -run '^TestA$'`" || lines[4] != "- `go test -exec true ./...`" {
		t.Errorf("targeted or compile-only lines changed: %q", lines[3:])
	}
	// Negative control: a granted item keeps its lines.
	if RewriteVerification(in, true) != in {
		t.Error("a granted item's verification was rewritten")
	}
}
