package pack

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// collectItems loads the items of every pack in the resolved closure (root,
// transitive and direct imports), applies [[patches.*]] in precedence order,
// and returns the qualified items in deterministic kind/name order.
func (st *resolverState) collectItems(rootDir string, rootManifest Manifest) ([]Item, error) {
	type packRef struct {
		binding  string
		fsys     fs.FS
		manifest Manifest
		label    string
		layer    int
	}
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		absRoot = rootDir
	}
	refs := []packRef{{
		fsys:     os.DirFS(absRoot),
		manifest: rootManifest,
		label:    filepath.ToSlash(absRoot) + "/pack.toml",
		layer:    layerRepoLocal,
	}}
	bindings := make([]string, 0, len(st.nodes))
	for b := range st.nodes {
		bindings = append(bindings, b)
	}
	sort.Strings(bindings)
	for _, b := range bindings {
		n := st.nodes[b]
		fsys, err := st.nodeFS(n)
		if err != nil {
			return nil, fmt.Errorf("import %s: %w", b, err)
		}
		layer := layerDirect
		if strings.Count(b, ".") >= 1 {
			layer = layerTransitive
		}
		refs = append(refs, packRef{
			binding:  b,
			fsys:     fsys,
			manifest: n.Manifest,
			label:    "import " + b,
			layer:    layer,
		})
	}

	items := map[string]*Item{}
	var sets []patchSet
	for _, r := range refs {
		loaded, err := loadPackItems(r.fsys, r.binding, r.label, r.manifest)
		if err != nil {
			return nil, err
		}
		for _, it := range loaded {
			items[string(it.Kind)+":"+it.Qualified] = it
		}
		sets = append(sets, patchSet{
			layer:   r.layer,
			scope:   r.binding,
			label:   r.label,
			patches: r.manifest.Patches,
		})
	}
	if st.cfg.userPatches != nil {
		sets = append(sets, patchSet{
			layer:   layerUserLocal,
			scope:   "",
			label:   "user-local seat policy",
			strict:  st.cfg.strict,
			patches: *st.cfg.userPatches,
		})
	}
	if err := applyPatchSets(items, sets); err != nil {
		return nil, err
	}

	out := make([]Item, 0, len(items))
	for _, it := range items {
		out = append(out, *it)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Qualified < out[j].Qualified
	})
	return out, nil
}

// nodeFS returns the filesystem holding a resolved pack's content.
func (st *resolverState) nodeFS(n ResolvedNode) (fs.FS, error) {
	if n.Kind == SourceKindBuiltin {
		ps, err := ParseSource(n.Source)
		if err != nil {
			return nil, err
		}
		fsys, ok := st.cfg.builtins[ps.Name]
		if !ok {
			return nil, fmt.Errorf("unknown builtin pack %q", n.Source)
		}
		return fsys, nil
	}
	return os.DirFS(n.Dir), nil
}
