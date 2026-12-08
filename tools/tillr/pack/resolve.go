package pack

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// ResolvedNode represents one pack in the resolved transitive closure.
type ResolvedNode struct {
	Binding    string     `json:"binding"`
	Kind       SourceKind `json:"kind"`
	Source     string     `json:"source"`
	Subpath    string     `json:"subpath,omitempty"`
	Version    string     `json:"version,omitempty"`
	SHA        string     `json:"resolved_sha,omitempty"`
	TreeSHA256 string     `json:"tree_sha256"`
	Dir        string     `json:"dir,omitempty"`
	Manifest   Manifest   `json:"manifest"`
	Imports    []string   `json:"imports,omitempty"` // child binding paths in lexicographical order
}

// ResolvedGraph is the deterministic transitive resolution of a pack directory.
type ResolvedGraph struct {
	Root  ResolvedNode            `json:"root"`
	Nodes map[string]ResolvedNode `json:"nodes"` // keyed by binding path
	Order []string                `json:"order"` // deterministic pre-order traversal of binding paths
}

type config struct {
	cacheRoot string
	gitBin    string
	builtins  map[string]fs.FS
}

// Option configures Resolve, Check, Sync, and Lock.
type Option func(*config)

// WithCacheRoot overrides the content-addressed pack cache directory.
func WithCacheRoot(dir string) Option {
	return func(c *config) {
		c.cacheRoot = dir
	}
}

// WithGitBinary overrides the system git executable path used by Sync and Lock.
func WithGitBinary(bin string) Option {
	return func(c *config) {
		c.gitBin = bin
	}
}

// WithBuiltinFS registers an embedded/in-memory fs.FS for builtin://<name>.
func WithBuiltinFS(name string, fsys fs.FS) Option {
	return func(c *config) {
		if c.builtins == nil {
			c.builtins = map[string]fs.FS{}
		}
		if name != "" && fsys != nil {
			c.builtins[name] = fsys
		}
	}
}

func buildConfig(opts []Option) (*config, error) {
	c := &config{
		gitBin:   "git",
		builtins: map[string]fs.FS{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	if c.cacheRoot == "" {
		root, err := DefaultCacheRoot()
		if err != nil {
			return nil, err
		}
		c.cacheRoot = root
	}
	return c, nil
}

type sourceKey struct {
	source  string
	subpath string
}

type seenCommit struct {
	sha     string
	binding string
}

type resolverState struct {
	cfg     *config
	lockByB map[string]LockEntry
	hasLock bool
	seen    map[sourceKey]seenCommit
	nodes   map[string]ResolvedNode
	order   []string
	active  map[string]bool
}

// Resolve deterministically resolves the pack in rootDir and all of its
// transitive imports without ever invoking git or mutating the cache.
func Resolve(rootDir string, opts ...Option) (*ResolvedGraph, error) {
	cfg, err := buildConfig(opts)
	if err != nil {
		return nil, err
	}

	if err := ValidatePackDir(rootDir); err != nil {
		return nil, err
	}

	manifestPath := filepath.Join(rootDir, "pack.toml")
	rawManifest, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.ToSlash(manifestPath), err)
	}
	rootManifest, err := DecodeManifest(manifestPath, rawManifest)
	if err != nil {
		return nil, err
	}
	if err := ValidateManifest(manifestPath, rootManifest); err != nil {
		return nil, err
	}

	rootDigest, err := ComputeTreeSHA256Dir(rootDir)
	if err != nil {
		return nil, err
	}

	lockPath := filepath.Join(rootDir, "packs.lock")
	lockByB := map[string]LockEntry{}
	hasLock := false
	if rawLock, err := os.ReadFile(lockPath); err == nil {
		lf, err := DecodeLockfile(lockPath, rawLock)
		if err != nil {
			return nil, err
		}
		if err := ValidateLockfile(lockPath, lf); err != nil {
			return nil, err
		}
		hasLock = true
		for _, e := range lf.Entries {
			lockByB[e.Binding] = e
		}
	} else if !os.IsNotExist(err) {
		return nil, fmt.Errorf("%s: %w", filepath.ToSlash(lockPath), err)
	}

	st := &resolverState{
		cfg:     cfg,
		lockByB: lockByB,
		hasLock: hasLock,
		seen:    map[sourceKey]seenCommit{},
		nodes:   map[string]ResolvedNode{},
		active:  map[string]bool{},
	}

	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		absRoot = rootDir
	}
	st.active["dir:"+absRoot] = true
	defer delete(st.active, "dir:"+absRoot)

	rootNode := ResolvedNode{
		Binding:    "",
		Kind:       SourceKindLocal,
		Source:     ".",
		TreeSHA256: rootDigest,
		Dir:        absRoot,
		Manifest:   rootManifest,
	}

	childBindings, err := st.walkImports("", absRoot, nil, rootManifest)
	if err != nil {
		return nil, err
	}
	rootNode.Imports = childBindings

	return &ResolvedGraph{
		Root:  rootNode,
		Nodes: st.nodes,
		Order: st.order,
	}, nil
}

// Check validates the pack in rootDir and its full transitive closure strictly
// read-only (never invoking git).
func Check(rootDir string, opts ...Option) error {
	_, err := Resolve(rootDir, opts...)
	return err
}

func (st *resolverState) walkImports(parentBinding, parentDir string, parentFS fs.FS, m Manifest) ([]string, error) {
	bindings := SortedBindings(m.Imports)
	children := make([]string, 0, len(bindings))
	for _, b := range bindings {
		imp := m.Imports[b]
		bindingPath := b
		if parentBinding != "" {
			bindingPath = parentBinding + "." + b
		}
		children = append(children, bindingPath)

		src, err := ParseSource(imp.Source)
		if err != nil {
			return nil, fmt.Errorf("import %s: %w", bindingPath, err)
		}

		switch src.Kind {
		case SourceKindBuiltin:
			if err := st.resolveBuiltin(bindingPath, src); err != nil {
				return nil, err
			}
		case SourceKindLocal:
			if parentFS != nil && parentDir == "" {
				return nil, fmt.Errorf("import %s: relative local import %q is not supported inside builtin pack", bindingPath, imp.Source)
			}
			if err := st.resolveLocal(bindingPath, parentDir, src); err != nil {
				return nil, err
			}
		case SourceKindRemote:
			if err := st.resolveRemote(bindingPath, imp, src); err != nil {
				return nil, err
			}
		}
	}
	return children, nil
}

func (st *resolverState) resolveBuiltin(bindingPath string, src ParsedSource) error {
	fsys, ok := st.cfg.builtins[src.Name]
	if !ok {
		return fmt.Errorf("import %s: unknown builtin pack %q", bindingPath, src.Raw)
	}
	cycleKey := "builtin:" + src.Name
	if st.active[cycleKey] {
		return fmt.Errorf("import %s: cyclic import of %s", bindingPath, src.Raw)
	}
	st.active[cycleKey] = true
	defer delete(st.active, cycleKey)

	if err := ValidatePackFS(fsys, ".", src.Raw); err != nil {
		return fmt.Errorf("import %s: %w", bindingPath, err)
	}
	raw, err := fs.ReadFile(fsys, "pack.toml")
	if err != nil {
		return fmt.Errorf("import %s: read %s/pack.toml: %w", bindingPath, src.Raw, err)
	}
	m, err := DecodeManifest(src.Raw+"/pack.toml", raw)
	if err != nil {
		return fmt.Errorf("import %s: %w", bindingPath, err)
	}
	if err := ValidateManifest(src.Raw+"/pack.toml", m); err != nil {
		return fmt.Errorf("import %s: %w", bindingPath, err)
	}
	digest, err := ComputeTreeSHA256FS(fsys, ".")
	if err != nil {
		return fmt.Errorf("import %s: %w", bindingPath, err)
	}

	st.order = append(st.order, bindingPath)
	childBindings, err := st.walkImports(bindingPath, "", fsys, m)
	if err != nil {
		return err
	}
	st.nodes[bindingPath] = ResolvedNode{
		Binding:    bindingPath,
		Kind:       SourceKindBuiltin,
		Source:     src.Raw,
		TreeSHA256: digest,
		Manifest:   m,
		Imports:    childBindings,
	}
	return nil
}

func (st *resolverState) resolveLocal(bindingPath, parentDir string, src ParsedSource) error {
	targetDir := filepath.Clean(filepath.Join(parentDir, filepath.FromSlash(src.Local)))
	absDir, err := filepath.Abs(targetDir)
	if err != nil {
		absDir = targetDir
	}
	cycleKey := "dir:" + absDir
	if st.active[cycleKey] {
		return fmt.Errorf("import %s: cyclic local import %s", bindingPath, filepath.ToSlash(targetDir))
	}
	st.active[cycleKey] = true
	defer delete(st.active, cycleKey)

	if err := ValidatePackDir(absDir); err != nil {
		return fmt.Errorf("import %s: %w", bindingPath, err)
	}
	manifestPath := filepath.Join(absDir, "pack.toml")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return fmt.Errorf("import %s: %w", bindingPath, err)
	}
	m, err := DecodeManifest(manifestPath, raw)
	if err != nil {
		return fmt.Errorf("import %s: %w", bindingPath, err)
	}
	if err := ValidateManifest(manifestPath, m); err != nil {
		return fmt.Errorf("import %s: %w", bindingPath, err)
	}
	digest, err := ComputeTreeSHA256Dir(absDir)
	if err != nil {
		return fmt.Errorf("import %s: %w", bindingPath, err)
	}

	st.order = append(st.order, bindingPath)
	childBindings, err := st.walkImports(bindingPath, absDir, nil, m)
	if err != nil {
		return err
	}
	st.nodes[bindingPath] = ResolvedNode{
		Binding:    bindingPath,
		Kind:       SourceKindLocal,
		Source:     src.Raw,
		TreeSHA256: digest,
		Dir:        absDir,
		Manifest:   m,
		Imports:    childBindings,
	}
	return nil
}

func (st *resolverState) recordCommit(bindingPath, source, subpath, sha string) error {
	key := sourceKey{source: source, subpath: subpath}
	if prev, ok := st.seen[key]; ok {
		if prev.sha != sha {
			return fmt.Errorf("diamond SHA conflict for (%s, %q): binding %s pins %s, binding %s pins %s",
				source, subpath, prev.binding, prev.sha, bindingPath, sha)
		}
		return nil
	}
	st.seen[key] = seenCommit{sha: sha, binding: bindingPath}
	return nil
}

func (st *resolverState) resolveRemote(bindingPath string, imp Import, src ParsedSource) error {
	wantSHA, ok := parsePinnedSHA(imp.Version)
	if !ok {
		return fmt.Errorf("import %s: version %q must be sha:<40-hex>", bindingPath, imp.Version)
	}
	if err := st.recordCommit(bindingPath, src.RepoURL, src.Subpath, wantSHA); err != nil {
		return err
	}
	if !st.hasLock {
		return fmt.Errorf("import %s: packs.lock is required for remote import %s (run tillr pack lock)", bindingPath, src.Raw)
	}
	entry, ok := st.lockByB[bindingPath]
	if !ok {
		return fmt.Errorf("import %s: missing entry in packs.lock for %s (run tillr pack lock)", bindingPath, src.Raw)
	}
	if entry.Source != src.RepoURL || entry.Subpath != src.Subpath {
		return fmt.Errorf("import %s: packs.lock source (%s, %q) does not match pack.toml (%s, %q)",
			bindingPath, entry.Source, entry.Subpath, src.RepoURL, src.Subpath)
	}
	if entry.ResolvedSHA != wantSHA {
		return fmt.Errorf("import %s: packs.lock resolved_sha %s does not match pack.toml %s",
			bindingPath, entry.ResolvedSHA, wantSHA)
	}

	cachedDir, err := LookupCachedPack(st.cfg.cacheRoot, entry.TreeSHA256)
	if err != nil {
		return fmt.Errorf("import %s: %w", bindingPath, err)
	}

	cycleKey := "tree:" + entry.TreeSHA256
	if st.active[cycleKey] {
		return fmt.Errorf("import %s: cyclic remote import %s", bindingPath, src.Raw)
	}
	st.active[cycleKey] = true
	defer delete(st.active, cycleKey)

	if err := ValidatePackDir(cachedDir); err != nil {
		return fmt.Errorf("import %s: %w", bindingPath, err)
	}
	manifestPath := filepath.Join(cachedDir, "pack.toml")
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return fmt.Errorf("import %s: %w", bindingPath, err)
	}
	m, err := DecodeManifest(manifestPath, raw)
	if err != nil {
		return fmt.Errorf("import %s: %w", bindingPath, err)
	}
	if err := ValidateManifest(manifestPath, m); err != nil {
		return fmt.Errorf("import %s: %w", bindingPath, err)
	}

	st.order = append(st.order, bindingPath)
	childBindings, err := st.walkImports(bindingPath, cachedDir, nil, m)
	if err != nil {
		return err
	}
	st.nodes[bindingPath] = ResolvedNode{
		Binding:    bindingPath,
		Kind:       SourceKindRemote,
		Source:     src.RepoURL,
		Subpath:    src.Subpath,
		Version:    imp.Version,
		SHA:        wantSHA,
		TreeSHA256: entry.TreeSHA256,
		Dir:        cachedDir,
		Manifest:   m,
		Imports:    childBindings,
	}
	return nil
}
