package pack

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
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
	Nodes map[string]ResolvedNode `json:"nodes"`           // keyed by binding path
	Order []string                `json:"order"`           // deterministic pre-order traversal of binding paths
	Items []Item                  `json:"items,omitempty"` // qualified pack items with patches applied, sorted by kind then name
}

type config struct {
	cacheRoot   string
	gitBin      string
	builtins    map[string]fs.FS
	userPatches *Patches
	strict      bool
}

// WithUserPatches supplies the user-local seat-policy [[patches.*]] layer, the
// highest precedence layer. Its targets are qualified names from the root pack.
func WithUserPatches(p Patches) Option {
	return func(c *config) {
		cp := p
		c.userPatches = &cp
	}
}

// WithStrictAttestation enables --strict attestation mode: user-local
// [[patches.check]] overrides may not disable required organization checks.
func WithStrictAttestation() Option {
	return func(c *config) {
		c.strict = true
	}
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

	items, err := st.collectItems(rootDir, rootManifest)
	if err != nil {
		return nil, err
	}

	return &ResolvedGraph{
		Root:  rootNode,
		Nodes: st.nodes,
		Order: st.order,
		Items: items,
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

// Lock resolves the full transitive closure of rootDir, invokes system git to
// materialize any pinned remote commits into the content-addressed cache,
// verifies no diamond SHA conflicts exist, and writes packs.lock atomically.
func Lock(rootDir string, opts ...Option) (*Lockfile, error) {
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

	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		absRoot = rootDir
	}

	st := &lockState{
		cfg:    cfg,
		seen:   map[sourceKey]seenCommit{},
		active: map[string]bool{"dir:" + absRoot: true},
	}
	if err := st.walk("", absRoot, nil, rootManifest); err != nil {
		return nil, err
	}

	sort.Slice(st.entries, func(i, j int) bool {
		return st.entries[i].Binding < st.entries[j].Binding
	})

	lf := Lockfile{
		Schema:  SchemaVersion,
		Entries: st.entries,
	}
	encoded, err := EncodeLockfile(lf)
	if err != nil {
		return nil, err
	}

	lockPath := filepath.Join(rootDir, "packs.lock")
	if err := writeFileAtomic(lockPath, encoded, 0o644); err != nil {
		return nil, fmt.Errorf("write %s: %w", filepath.ToSlash(lockPath), err)
	}
	return &lf, nil
}

// Sync reads pack.toml and packs.lock in rootDir, invokes system git to
// materialize any missing remote entries into the content-addressed cache,
// verifies their tree_sha256 against packs.lock, and validates the full closure.
func Sync(rootDir string, opts ...Option) (*Lockfile, error) {
	cfg, err := buildConfig(opts)
	if err != nil {
		return nil, err
	}
	lockPath := filepath.Join(rootDir, "packs.lock")
	rawLock, err := os.ReadFile(lockPath)
	if err != nil {
		if os.IsNotExist(err) {
			// Check if rootDir has any remote imports; if not, empty lockfile is fine.
			if _, resErr := Resolve(rootDir, opts...); resErr != nil {
				return nil, resErr
			}
			return &Lockfile{Schema: SchemaVersion}, nil
		}
		return nil, fmt.Errorf("%s: %w", filepath.ToSlash(lockPath), err)
	}
	lf, err := DecodeLockfile(lockPath, rawLock)
	if err != nil {
		return nil, err
	}
	if err := ValidateLockfile(lockPath, lf); err != nil {
		return nil, err
	}

	seen := map[sourceKey]seenCommit{}
	for _, entry := range lf.Entries {
		key := sourceKey{source: entry.Source, subpath: entry.Subpath}
		if prev, ok := seen[key]; ok {
			if prev.sha != entry.ResolvedSHA {
				return nil, fmt.Errorf("diamond SHA conflict in packs.lock for (%s, %q): binding %s pins %s, binding %s pins %s",
					entry.Source, entry.Subpath, prev.binding, prev.sha, entry.Binding, entry.ResolvedSHA)
			}
		} else {
			seen[key] = seenCommit{sha: entry.ResolvedSHA, binding: entry.Binding}
		}

		if _, err := LookupCachedPack(cfg.cacheRoot, entry.TreeSHA256); err == nil {
			continue
		}
		_, gotTree, err := materializeRemoteCommit(cfg.gitBin, cfg.cacheRoot, entry.Source, entry.Subpath, entry.ResolvedSHA)
		if err != nil {
			return nil, fmt.Errorf("sync %s: %w", entry.Binding, err)
		}
		if gotTree != entry.TreeSHA256 {
			return nil, fmt.Errorf("sync %s: tree_sha256 mismatch: packs.lock has %s, materialized %s",
				entry.Binding, entry.TreeSHA256, gotTree)
		}
	}

	if _, err := Resolve(rootDir, opts...); err != nil {
		return nil, err
	}
	return &lf, nil
}

type lockState struct {
	cfg     *config
	seen    map[sourceKey]seenCommit
	active  map[string]bool
	entries []LockEntry
}

func (st *lockState) walk(parentBinding, parentDir string, parentFS fs.FS, m Manifest) error {
	for _, b := range SortedBindings(m.Imports) {
		imp := m.Imports[b]
		bindingPath := b
		if parentBinding != "" {
			bindingPath = parentBinding + "." + b
		}
		src, err := ParseSource(imp.Source)
		if err != nil {
			return fmt.Errorf("import %s: %w", bindingPath, err)
		}
		switch src.Kind {
		case SourceKindBuiltin:
			fsys, ok := st.cfg.builtins[src.Name]
			if !ok {
				return fmt.Errorf("import %s: unknown builtin pack %q", bindingPath, src.Raw)
			}
			cycleKey := "builtin:" + src.Name
			if st.active[cycleKey] {
				return fmt.Errorf("import %s: cyclic import of %s", bindingPath, src.Raw)
			}
			st.active[cycleKey] = true
			if err := ValidatePackFS(fsys, ".", src.Raw); err != nil {
				delete(st.active, cycleKey)
				return fmt.Errorf("import %s: %w", bindingPath, err)
			}
			raw, err := fs.ReadFile(fsys, "pack.toml")
			if err != nil {
				delete(st.active, cycleKey)
				return fmt.Errorf("import %s: %w", bindingPath, err)
			}
			childM, err := DecodeManifest(src.Raw+"/pack.toml", raw)
			if err != nil {
				delete(st.active, cycleKey)
				return fmt.Errorf("import %s: %w", bindingPath, err)
			}
			if err := ValidateManifest(src.Raw+"/pack.toml", childM); err != nil {
				delete(st.active, cycleKey)
				return fmt.Errorf("import %s: %w", bindingPath, err)
			}
			err = st.walk(bindingPath, "", fsys, childM)
			delete(st.active, cycleKey)
			if err != nil {
				return err
			}

		case SourceKindLocal:
			if parentFS != nil && parentDir == "" {
				return fmt.Errorf("import %s: relative local import %q is not supported inside builtin pack", bindingPath, imp.Source)
			}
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
			if err := ValidatePackDir(absDir); err != nil {
				delete(st.active, cycleKey)
				return fmt.Errorf("import %s: %w", bindingPath, err)
			}
			manifestPath := filepath.Join(absDir, "pack.toml")
			raw, err := os.ReadFile(manifestPath)
			if err != nil {
				delete(st.active, cycleKey)
				return fmt.Errorf("import %s: %w", bindingPath, err)
			}
			childM, err := DecodeManifest(manifestPath, raw)
			if err != nil {
				delete(st.active, cycleKey)
				return fmt.Errorf("import %s: %w", bindingPath, err)
			}
			if err := ValidateManifest(manifestPath, childM); err != nil {
				delete(st.active, cycleKey)
				return fmt.Errorf("import %s: %w", bindingPath, err)
			}
			err = st.walk(bindingPath, absDir, nil, childM)
			delete(st.active, cycleKey)
			if err != nil {
				return err
			}

		case SourceKindRemote:
			wantSHA, ok := parsePinnedSHA(imp.Version)
			if !ok {
				return fmt.Errorf("import %s: version %q must be sha:<40-hex>", bindingPath, imp.Version)
			}
			key := sourceKey{source: src.RepoURL, subpath: src.Subpath}
			if prev, ok := st.seen[key]; ok {
				if prev.sha != wantSHA {
					return fmt.Errorf("diamond SHA conflict for (%s, %q): binding %s pins %s, binding %s pins %s",
						src.RepoURL, src.Subpath, prev.binding, prev.sha, bindingPath, wantSHA)
				}
			} else {
				st.seen[key] = seenCommit{sha: wantSHA, binding: bindingPath}
			}

			finalDir, treeSHA256, err := materializeRemoteCommit(st.cfg.gitBin, st.cfg.cacheRoot, src.RepoURL, src.Subpath, wantSHA)
			if err != nil {
				return fmt.Errorf("import %s: %w", bindingPath, err)
			}
			st.entries = append(st.entries, LockEntry{
				Binding:     bindingPath,
				Source:      src.RepoURL,
				Subpath:     src.Subpath,
				ResolvedSHA: wantSHA,
				TreeSHA256:  treeSHA256,
			})

			cycleKey := "tree:" + treeSHA256
			if st.active[cycleKey] {
				return fmt.Errorf("import %s: cyclic remote import %s", bindingPath, src.Raw)
			}
			st.active[cycleKey] = true
			manifestPath := filepath.Join(finalDir, "pack.toml")
			raw, err := os.ReadFile(manifestPath)
			if err != nil {
				delete(st.active, cycleKey)
				return fmt.Errorf("import %s: %w", bindingPath, err)
			}
			childM, err := DecodeManifest(manifestPath, raw)
			if err != nil {
				delete(st.active, cycleKey)
				return fmt.Errorf("import %s: %w", bindingPath, err)
			}
			err = st.walk(bindingPath, finalDir, nil, childM)
			delete(st.active, cycleKey)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func writeFileAtomic(path string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-lock-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(mode); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}
