package triage

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// gateDeclaration is the part of a tools/gate/checks declaration that picks the single-check
// reproduction: its ID, scope and tier.
type gateDeclaration struct {
	ID    string `json:"id"`
	Scope string `json:"scope"`
	Tier  string `json:"tier"`
}

// GateCheckReproduction answers the single-check tillr-gate command for a whole-suite
// command whose COMMAND names a declared tree check under root. The command is derived only
// when exactly one declared check ID appears among COMMAND's words, the check is a tree
// declaration, and the tier picks the form: `tree-check --only` for fast, `checks
// --heavy-tree --only` for heavy (with the base, head, worktree and logs it requires), and
// `checks --live --only` for live. A change check, an undeclared name, or several distinct
// names give "", so the caller says no reproduction could be derived.
func GateCheckReproduction(root, command string) string {
	decls := gateDeclarations(root)
	named := map[string]gateDeclaration{}
	for _, w := range strings.Fields(command) {
		w = strings.Trim(w, "'\"`")
		if d, ok := decls[w]; ok {
			named[d.ID] = d
		}
	}
	if len(named) != 1 {
		return ""
	}
	var d gateDeclaration
	for _, v := range named {
		d = v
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
