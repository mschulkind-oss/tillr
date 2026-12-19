package triage

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// justInclude is one `import` line: the file it names (relative to the declaring file's directory
// unless absolute) and whether a `?` makes a missing file skipped.
type justInclude struct {
	path     string
	optional bool
}

// justModDecl is one `mod` line: the module's name, the file it names ("" when it names none, so
// the file is found by its name) and whether a `?` makes a missing file skipped.
type justModDecl struct {
	name     string
	path     string
	optional bool
}

// justFile is the text of one justfile read line by line: its own recipes and aliases, and the
// import and mod lines it declares, in order.
type justFile struct {
	recipes map[string]*justRecipe
	imports []justInclude
	mods    []justModDecl
}

// justNamespace is what a justfile contributes to a just call: its recipes and aliases with the
// recipes of its imports merged in (the file's own first), its modules by name, the name of its
// default recipe (from its own recipes only), and dir, the directory its modules' recipes run in
// and the directory a call runs its recipes in when it runs from this file.
type justNamespace struct {
	recipes map[string]*justRecipe
	mods    map[string]*justNamespace
	def     string
	dir     string
}

var (
	// justImportRe matches an `import` or `import?` line with a single- or double-quoted path.
	justImportRe = regexp.MustCompile(`^import(\?)?\s+(?:'([^']+)'|"([^"]+)")\s*(#.*)?$`)
	// justModRe matches a `mod` or `mod?` line naming a module, with an optional quoted path.
	justModRe = regexp.MustCompile(`^mod(\?)?\s+([A-Za-z_][A-Za-z0-9_-]*)(?:\s+(?:'([^']+)'|"([^"]+)"))?\s*(#.*)?$`)
	// justDepNameRe matches a dependency word: a recipe name, or a module-qualified `mod::recipe`.
	justDepNameRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*(::[A-Za-z_][A-Za-z0-9_-]*)*$`)
)

// justModFileNames are the files a module NAME with no path may name, relative to the declaring
// file's directory, in the order they are tried; % stands for NAME. These are the names just
// searches (checked against `just` 1.58).
var justModFileNames = []string{"%.just", "%/mod.just", "%/justfile", "%/.justfile", "%/Justfile", "%/.Justfile"}

// justFileExists reports whether p names a regular file.
func justFileExists(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular()
}

// justResolvePath answers the path p names from directory dir: p itself when absolute, else dir
// joined with p.
func justResolvePath(dir, p string) string {
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(dir, p)
}

// justModFile answers the file a `mod` line declares, read from the declaring file's directory
// dir: its path when it gives one, else the first of justModFileNames that exists. false when no
// such file exists.
func justModFile(dir string, m justModDecl) (string, bool) {
	if m.path != "" {
		p := justResolvePath(dir, m.path)
		return p, justFileExists(p)
	}
	for _, c := range justModFileNames {
		p := filepath.Join(dir, strings.ReplaceAll(c, "%", m.name))
		if justFileExists(p) {
			return p, true
		}
	}
	return "", false
}

// loadJustNamespace reads the justfile at p with the files it imports and the modules it declares,
// as just reads them. The importing file's own recipes come first, so they win a name declared in
// an import; each import is merged after them, in order. It answers false when p cannot be read,
// when an `import` or a non-optional `mod` names a missing file, when a module or import fails to
// load, when the files nest deeper than justMaxDepth, or when an import or mod leads back to a
// file being read (stack holds the files being read, outermost first). A missing `import?` or
// `mod?` file is skipped.
func loadJustNamespace(p string, stack []string) (*justNamespace, bool) {
	p = filepath.Clean(p)
	if len(stack) >= justMaxDepth {
		return nil, false
	}
	for _, s := range stack {
		if s == p {
			return nil, false
		}
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, false
	}
	next := append(append([]string{}, stack...), p)
	dir := filepath.Dir(p)
	f := parseJustfileFile(data)
	ns := &justNamespace{recipes: f.recipes, mods: map[string]*justNamespace{}, def: justDefaultRecipe(f.recipes), dir: dir}
	for _, m := range f.mods {
		if _, dup := ns.mods[m.name]; dup {
			continue
		}
		mp, ok := justModFile(dir, m)
		if !ok {
			if m.optional {
				continue
			}
			return nil, false
		}
		sub, ok := loadJustNamespace(mp, next)
		if !ok {
			return nil, false
		}
		ns.mods[m.name] = sub
	}
	for _, im := range f.imports {
		ip := justResolvePath(dir, im.path)
		if !justFileExists(ip) {
			if im.optional {
				continue
			}
			return nil, false
		}
		child, ok := loadJustNamespace(ip, next)
		if !ok {
			return nil, false
		}
		for name, r := range child.recipes {
			if _, dup := ns.recipes[name]; !dup {
				ns.recipes[name] = r
			}
		}
		for name, m := range child.mods {
			if _, dup := ns.mods[name]; !dup {
				ns.mods[name] = m
			}
		}
	}
	return ns, true
}

// justNamedRun answers the recipe name of ns as a run from dir: its key is prefix and name joined
// by `::` (just the name when prefix is ""). name "" is the namespace's default recipe. The recipe
// may be an alias; justCalls resolves it. false when ns declares no such recipe.
func justNamedRun(ns *justNamespace, name, prefix, dir string) (justRun, bool) {
	if name == "" {
		name = ns.def
	}
	r, ok := ns.recipes[name]
	if !ok {
		return justRun{}, false
	}
	key := name
	if prefix != "" {
		key = prefix + "::" + name
	}
	return justRun{key: key, name: name, rec: r, ns: ns, dir: dir}, true
}

// resolveJustRecipe answers the recipe that the leading words of a just call name, run from dir in
// namespace ns, with how many words it uses. A word `mod::recipe` names the recipe of a module
// (through each module on the way); a bare word names a recipe of ns; a word naming a module
// takes the next word as its recipe, or else runs the module's default recipe. Modules run their
// recipes in their own directory. false when no recipe resolves.
func resolveJustRecipe(ns *justNamespace, dir string, words []string) (justRun, int, bool) {
	if ns == nil || len(words) == 0 {
		return justRun{}, 0, false
	}
	w := words[0]
	if strings.Contains(w, "::") {
		parts := strings.Split(w, "::")
		cur := ns
		runDir := dir
		var prefix []string
		for _, p := range parts[:len(parts)-1] {
			m, ok := cur.mods[p]
			if !ok {
				return justRun{}, 0, false
			}
			cur, runDir = m, m.dir
			prefix = append(prefix, p)
		}
		run, ok := justNamedRun(cur, parts[len(parts)-1], strings.Join(prefix, "::"), runDir)
		return run, 1, ok
	}
	if _, isRecipe := ns.recipes[w]; !isRecipe {
		if m, ok := ns.mods[w]; ok {
			if len(words) > 1 {
				run, ok := justNamedRun(m, words[1], w, m.dir)
				return run, 2, ok
			}
			run, ok := justNamedRun(m, "", w, m.dir)
			return run, 1, ok
		}
	}
	run, ok := justNamedRun(ns, w, "", dir)
	return run, 1, ok
}
