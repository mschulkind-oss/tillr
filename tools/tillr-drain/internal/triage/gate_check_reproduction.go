package triage

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// gateDeclaration is the part of a tools/gate/checks declaration that picks the single-check
// reproduction: its ID, scope, tier and the command it runs.
type gateDeclaration struct {
	ID      string          `json:"id"`
	Scope   string          `json:"scope"`
	Tier    string          `json:"tier"`
	Command json.RawMessage `json:"command"`
}

// commandText is the declaration's command as one shell-like string: its argv joined by spaces,
// or the string itself when the declaration gives one.
func (d gateDeclaration) commandText() string {
	var argv []string
	if json.Unmarshal(d.Command, &argv) == nil {
		quoted := make([]string, len(argv))
		for i, a := range argv {
			quoted[i] = a
			if strings.ContainsAny(a, " \t") {
				quoted[i] = "'" + a + "'"
			}
		}
		return strings.Join(quoted, " ")
	}
	var s string
	if json.Unmarshal(d.Command, &s) == nil {
		return s
	}
	return ""
}

// runsRecipe reports whether the declaration's command runs `just <recipe>`, directly or inside
// `sh -c` or `bash -c`.
func (d gateDeclaration) runsRecipe(root string, recipes map[string]*justRecipe, recipe string) bool {
	return containsString(justRecipesIn(root, recipes, d.commandText()), recipe)
}

// justRecipesIn names the recipes the just calls in command run, every recipe of every call
// (see justCalls), each once, in order. A call that names no recipe runs the default recipe of
// its justfile (see parseJustCall).
func justRecipesIn(root string, recipes map[string]*justRecipe, command string) []string {
	var out []string
	shimSimpleCommands(command, func(toks []string) {
		if path.Base(toks[0]) != "just" {
			return
		}
		for _, c := range justCalls(parseJustCall(root, toks[1:], recipes)) {
			if !containsString(out, c.name) {
				out = append(out, c.name)
			}
		}
	})
	return out
}

// GateCheckReproduction answers the single-check tillr-gate command for a whole-suite command.
// The check is the declared check whose ID appears among COMMAND's words; when COMMAND names no
// declared check ID, it is the one declared tree check whose command runs the single `just`
// recipe COMMAND names. A change check, an undeclared name, several distinct names, or no or
// several matching checks give "", so the caller says no reproduction could be derived. The
// tier picks the form: `tree-check --only` for fast, `checks --heavy-tree --only` for heavy
// (with the base, head, worktree and logs it requires), and `checks --live --only` for live.
func GateCheckReproduction(root, command string) string {
	decls := gateDeclarations(root)
	named := map[string]gateDeclaration{}
	for _, w := range strings.Fields(command) {
		w = strings.Trim(w, "'\"`")
		if d, ok := decls[w]; ok {
			named[d.ID] = d
		}
	}
	var d gateDeclaration
	switch len(named) {
	case 0:
		m, ok := recipeGateCheck(root, decls, command)
		if !ok {
			return ""
		}
		d = m
	case 1:
		for _, v := range named {
			d = v
		}
	default:
		return ""
	}
	if d.Scope != "tree" {
		return ""
	}
	switch d.Tier {
	case "fast":
		return "`tillr-gate tree-check --only " + d.ID + "`"
	case "heavy":
		return "`tillr-gate checks --heavy-tree --only " + d.ID + " --base HEAD --head HEAD --worktree . --logs \"$TILLR_SCRATCH_DIR/heavy-logs\"`"
	case "live":
		return "`tillr-gate checks --live --only " + d.ID + "`"
	}
	return ""
}

// recipeGateCheck answers the one declared check whose command runs the single just recipe that
// command names. It is false when command names no single recipe or no single check runs it.
func recipeGateCheck(root string, decls map[string]gateDeclaration, command string) (gateDeclaration, bool) {
	recipes := loadJustRecipes(root)
	names := justRecipesIn(root, recipes, command)
	if len(names) != 1 {
		return gateDeclaration{}, false
	}
	var matches []gateDeclaration
	for _, d := range decls {
		if d.runsRecipe(root, recipes, names[0]) {
			matches = append(matches, d)
		}
	}
	if len(matches) != 1 {
		return gateDeclaration{}, false
	}
	return matches[0], true
}

// gateDeclarations reads every check declaration under root's tools/gate/checks, keyed by
// ID. An unreadable or malformed declaration is skipped.
func gateDeclarations(root string) map[string]gateDeclaration {
	out := map[string]gateDeclaration{}
	if root == "" {
		return out
	}
	files, err := filepath.Glob(filepath.Join(root, "tools", "gate", "checks", "*.json"))
	if err != nil {
		return out
	}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var d gateDeclaration
		if json.Unmarshal(raw, &d) != nil || d.ID == "" {
			continue
		}
		out[d.ID] = d
	}
	return out
}
