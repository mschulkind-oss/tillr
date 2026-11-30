package tillrdocs

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// RecipeHeading is the heading of the skill's explicit-store standalone section.
const RecipeHeading = "## Standalone on an explicit store"

// RecipeCommands are the commands the explicit-store recipe must show, in order.
var RecipeCommands = []string{
	"tillr store init",
	"tillr item apply",
	"tillr run exec",
	"tillr item show",
	"tillr run status",
	"tillr view status",
	"tillr view events",
}

var recipeFence = regexp.MustCompile("(?s)```sh\n(.*?)\n```")

// RecipeSection returns the explicit-store section of the skill text, up to the next
// second-level heading.
func RecipeSection(skill string) (string, error) {
	start := strings.Index(skill, "\n"+RecipeHeading+"\n")
	if start < 0 {
		return "", fmt.Errorf("the tillr-operating skill has no %q section", RecipeHeading)
	}
	rest := skill[start+1:]
	if end := strings.Index(rest[len(RecipeHeading):], "\n## "); end >= 0 {
		rest = rest[:len(RecipeHeading)+end+1]
	}
	return rest, nil
}

// RecipeScript returns the recipe's single shell block, which runs as written.
func RecipeScript(section string) (string, error) {
	blocks := recipeFence.FindAllStringSubmatch(section, -1)
	if len(blocks) != 1 {
		return "", fmt.Errorf("the explicit-store recipe has %d shell blocks, want exactly 1", len(blocks))
	}
	return blocks[0][1], nil
}

// RecipeErrors reports what a recipe section lacks: each required command, the
// one-dispatcher statement, the run-link-missing hold, and a --since read.
func RecipeErrors(section string) []string {
	var errs []string
	script, err := RecipeScript(section)
	if err != nil {
		return []string{err.Error()}
	}
	for _, want := range RecipeCommands {
		if !strings.Contains(script, want+" ") {
			errs = append(errs, fmt.Sprintf("the explicit-store recipe never runs `%s`", want))
		}
	}
	for _, flag := range []string{"--store", "--lane-root", "--since", "item.record"} {
		if !strings.Contains(script, flag) {
			errs = append(errs, fmt.Sprintf("the explicit-store recipe never uses %s", flag))
		}
	}
	for _, want := range []string{"one dispatcher", "run-link-missing"} {
		if !strings.Contains(section, want) {
			errs = append(errs, fmt.Sprintf("the explicit-store recipe never states %q", want))
		}
	}
	return errs
}

// RecipeHelpError checks that every tillr command in the recipe answers --help with
// exit 0, using the binaries built in directory.
func RecipeHelpError(directory, root string) error {
	skill := filepath.Join(root, SkillRelPath)
	text, err := os.ReadFile(skill)
	if err != nil {
		return err
	}
	section, err := RecipeSection(string(text))
	if err != nil {
		return err
	}
	copyDir, err := os.MkdirTemp(directory, "recipe-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(copyDir)
	doc := filepath.Join(copyDir, "recipe.md")
	if err := os.WriteFile(doc, []byte(section), 0o644); err != nil {
		return err
	}
	invs, err := Invocations(copyDir, doc)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, argv := range invs {
		have[strings.Join(argv, " ")] = true
	}
	for _, want := range RecipeCommands {
		found := false
		for k := range have {
			if strings.HasPrefix(k, want) {
				found = true
			}
		}
		if !found {
			return fmt.Errorf("the explicit-store recipe has no checked invocation of `%s`", want)
		}
	}
	err, _ = FacesHelpError(directory, []string{doc}, copyDir)
	return err
}
