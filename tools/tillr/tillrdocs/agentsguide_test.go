package tillrdocs

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// agentsGuideBudget bounds the always-loaded AGENTS.md. Detail belongs in docs/reference/,
// linked from the guide, so the guide stays a rule summary every agent can afford to read.
const (
	agentsGuideBudget     = 8000
	agentsGuideLineBudget = 25
)

var relativeLinkPattern = regexp.MustCompile(`\]\((\.{1,2}/[^)#\s]+)`)

// briefingBudgetErr reports text that exceeds the byte limit.
func briefingBudgetErr(text string, limit int) error {
	if len(text) > limit {
		return fmt.Errorf("%d bytes is over the %d-byte budget", len(text), limit)
	}
	return nil
}

// brokenRelativeLinks returns each relative Markdown link in text whose target does not
// exist, resolved against baseDir.
func brokenRelativeLinks(text, baseDir string) []string {
	var broken []string
	for _, m := range relativeLinkPattern.FindAllStringSubmatch(text, -1) {
		if _, err := os.Stat(filepath.Join(baseDir, m[1])); err != nil {
			broken = append(broken, m[1])
		}
	}
	return broken
}

func TestAgentsGuideStaysWithinBriefingBudget(t *testing.T) {
	root := repoRootForTest(t)
	data, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if err := briefingBudgetErr(string(data), agentsGuideBudget); err != nil {
		t.Fatalf("AGENTS.md: %v", err)
	}
	if lines := strings.Count(strings.TrimSuffix(string(data), "\n"), "\n") + 1; lines > agentsGuideLineBudget {
		t.Errorf("AGENTS.md: %d lines is over the %d-line budget", lines, agentsGuideLineBudget)
	}
	if err := briefingBudgetErr(strings.Repeat("x", agentsGuideBudget+1), agentsGuideBudget); err == nil {
		t.Fatal("a text one byte over the budget passed the budget check")
	}
}

func TestAgentsGuideLinksResolve(t *testing.T) {
	root := repoRootForTest(t)
	data, err := os.ReadFile(filepath.Join(root, "AGENTS.md"))
	if err != nil {
		t.Fatal(err)
	}
	if broken := brokenRelativeLinks(string(data), root); len(broken) != 0 {
		t.Fatalf("AGENTS.md links to missing files: %v", broken)
	}
	if broken := brokenRelativeLinks("see [rules](./docs/reference/no-such-file.md)", root); len(broken) != 1 {
		t.Fatalf("a link to a missing file was not reported: %v", broken)
	}
	if broken := brokenRelativeLinks("see [rules](./docs/reference/document-evidence-rules.md)", root); len(broken) != 0 {
		t.Fatalf("a link to an existing file was reported: %v", broken)
	}
}
