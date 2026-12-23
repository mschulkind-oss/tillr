package tillrdocs

import (
	"os"
	"strings"
	"testing"
)

// The operator recipe retires the --timeout 110m background-Bash recipe in
// favor of a persistent indefinite watcher started with the harness primitive.
// The retired recipe may be named only inside its retirement sentence.
func TestOperatorRecipeRetiresTimeoutBackgroundCall(t *testing.T) {
	const path = "../../../yolo-packs/tillr/skills/tillr-operating/references/operator-recipes.md"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, "--timeout 110m") && !strings.Contains(line, "retired") && !strings.Contains(line, "Do not use") {
			t.Fatalf("%s teaches the retired --timeout 110m recipe: %q", path, line)
		}
	}
	if strings.Contains(text, "run_in_background:") {
		t.Fatalf("%s still configures a raw run_in_background call", path)
	}
	if !strings.Contains(text, "mcp__watchers__watcher_start") {
		t.Fatalf("%s does not name the persistent watcher primitive", path)
	}
	if !strings.Contains(text, "--follow") {
		t.Fatalf("%s does not teach the indefinite --follow watcher", path)
	}
}
