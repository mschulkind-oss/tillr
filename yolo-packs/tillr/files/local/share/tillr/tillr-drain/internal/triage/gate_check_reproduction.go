package triage

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"sort"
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

// gateTierRank orders the tiers the fallback prefers: fast, then heavy, then live.
var gateTierRank = map[string]int{"fast": 0, "heavy": 1, "live": 2}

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

// wholeSuiteRecipes names the recipes of the just calls in command that reach a whole-suite go
// test (see justRecipeReaches), each once, in order. A recipe such as `format` that reaches none
// is left out.
func wholeSuiteRecipes(root string, recipes map[string]*justRecipe, command string) []string {
	var out []string
	shimSimpleCommands(command, func(toks []string) {
		if path.Base(toks[0]) != "just" {
			return
		}
		for _, c := range justCalls(parseJustCall(root, toks[1:], recipes)) {
			if containsString(out, c.name) {
				continue
			}
			if justRecipeReaches(root, c.name, c.args, c.recipes, map[string]bool{}, 0) {
				out = append(out, c.name)
			}
		}
	})
	return out
}

// gateCheckCommand is the single-check command for a declaration: `tree-check --only` for fast,
// `checks --heavy-tree --only` (with its base, head, worktree and logs) for heavy, and
// `checks --live --only` for live. A tree-scope declaration of another tier, or one of another
// scope, gives "".
func gateCheckCommand(d gateDeclaration) string {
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

// GateCheckReproduction answers the one single-check tillr-gate command for a whole-suite
// command, or "" when GateCheckReproductions derives no command or more than one. The
// evidence-free form of GateCheckReproductions: see that function for the choice of check.
func GateCheckReproduction(root, command string) string {
	cmds, _ := GateCheckReproductions(root, command, "")
	if len(cmds) != 1 {
		return ""
	}
	return cmds[0]
}

// GateCheckReproductions answers the single-check tillr-gate commands for a whole-suite COMMAND,
// and the whole-suite recipes that get none.
//
// When COMMAND names one declared check ID, that check gives the one command (when it is a tree
// check of a known tier); several named checks give none. Otherwise each recipe COMMAND runs that
// reaches a whole-suite go test takes one declared tree check whose command runs that recipe.
// Among those, the check the evidence names as a whole word is chosen when exactly one of them
// is named; otherwise the first by tier (fast, heavy, live) and then by smallest ID. A check
// chosen for one recipe is not chosen for another. A recipe with no candidate is returned in
// none. The result does not depend on the order the declaration files are read.
func GateCheckReproductions(root, command, evidence string) (cmds, none []string) {
	decls := gateDeclarations(root)
	named := map[string]gateDeclaration{}
	for _, w := range strings.Fields(command) {
		w = strings.Trim(w, "'\"`")
		if d, ok := decls[w]; ok {
			named[d.ID] = d
		}
	}
	switch len(named) {
	case 0:
	case 1:
		for _, d := range named {
			if c := gateCheckCommand(d); c != "" {
				cmds = append(cmds, c)
			}
		}
		return cmds, nil
	default:
		return nil, nil
	}
	recipes := loadJustRecipes(root)
	used := map[string]bool{}
	for _, r := range wholeSuiteRecipes(root, recipes, command) {
		var kept []gateDeclaration
		for _, d := range decls {
			if d.Scope != "tree" {
				continue
			}
			if _, ok := gateTierRank[d.Tier]; !ok {
				continue
			}
			if d.runsRecipe(root, recipes, r) {
				kept = append(kept, d)
			}
		}
		d, ok := chooseGateCheck(kept, evidence, used)
		if !ok {
			none = append(none, r)
			continue
		}
		used[d.ID] = true
		cmds = append(cmds, gateCheckCommand(d))
	}
	return cmds, none
}

// chooseGateCheck picks one check from kept (tree checks of a known tier running one recipe),
// skipping those already used. The evidence picks a check only when it names exactly one of
// the kept checks as a whole word and that check is not used. Otherwise the order is tier, then
// smallest ID.
func chooseGateCheck(kept []gateDeclaration, evidence string, used map[string]bool) (gateDeclaration, bool) {
	var named []gateDeclaration
	for _, d := range kept {
		if wholeWordIn(evidence, d.ID) {
			named = append(named, d)
		}
	}
	if len(named) == 1 && !used[named[0].ID] {
		return named[0], true
	}
	var cands []gateDeclaration
	for _, d := range kept {
		if !used[d.ID] {
			cands = append(cands, d)
		}
	}
	if len(cands) == 0 {
		return gateDeclaration{}, false
	}
	sort.Slice(cands, func(i, j int) bool {
		ri, rj := gateTierRank[cands[i].Tier], gateTierRank[cands[j].Tier]
		if ri != rj {
			return ri < rj
		}
		return cands[i].ID < cands[j].ID
	})
	return cands[0], true
}

// wholeWordIn reports whether word occurs in text not joined to a neighbouring identifier
// character (letters, digits, '-' or '_').
func wholeWordIn(text, word string) bool {
	if word == "" {
		return false
	}
	isIDByte := func(b byte) bool {
		return b == '-' || b == '_' || (b >= '0' && b <= '9') || (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
	}
	for i := 0; i <= len(text); {
		j := strings.Index(text[i:], word)
		if j < 0 {
			return false
		}
		start := i + j
		end := start + len(word)
		if (start == 0 || !isIDByte(text[start-1])) && (end == len(text) || !isIDByte(text[end])) {
			return true
		}
		i = start + 1
	}
	return false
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
