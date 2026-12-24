package land

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// The kinds of regenerator failure a refusal records.
const (
	RegeneratorTimeout         = "timeout"
	RegeneratorExit            = "exit"
	RegeneratorUndeclaredPath  = "undeclared-path"
	RegeneratorExternalSymlink = "external-symlink"
	RegeneratorNotIdempotent   = "not-idempotent"
)

// Regeneration is what the trunk's [[land.regenerators]] did to one squashed tree
// (docs/design/fast-path-landing-and-batch-code-audit.md, "Regenerate before the final gate").
type Regeneration struct {
	// SettingsRevision identifies the [land] contract read from BaseSHA.
	SettingsRevision string `json:"settings_revision"`
	// Regenerators are the ids that ran, in order. A failed run stops at the one that failed.
	Regenerators []string `json:"regenerators"`
	// BaseSHA is the trunk commit the tree was prepared on: the base a verdict must bind.
	BaseSHA   string `json:"base_sha"`
	InputTree string `json:"input_tree"`
	// Tree is the prepared tree, and Commit the commit carrying it on BaseSHA. No ref names
	// Commit until it lands; a retry prepares the same tree again.
	Tree           string              `json:"tree,omitempty"`
	Commit         string              `json:"commit,omitempty"`
	GeneratedPaths []string            `json:"generated_paths,omitempty"`
	Failure        *RegeneratorFailure `json:"failure,omitempty"`
}

// RegeneratorFailure is why a regenerated tree was refused. It never carries the command's
// output or environment, which may hold secrets.
type RegeneratorFailure struct {
	RegeneratorID string   `json:"regenerator_id"`
	Command       []string `json:"command"`
	Kind          string   `json:"kind"`
	Detail        string   `json:"detail"`
	Paths         []string `json:"paths,omitempty"`
}

// LandSettings reads the [land] settings committed at trunk, a commit. The commit is the
// authority: a candidate's own .tillr.toml, or an uncommitted edit in a checkout, chooses no
// command. The drain's planner compares their Revision with that of its own settings.
func (t *Trunk) LandSettings(trunk string) (settings.Land, error) {
	listing, err := t.git("ls-tree", "--full-tree", "-z", trunk, "--", ".tillr.toml")
	if err != nil {
		return settings.Land{}, Externalf("reading .tillr.toml at %s: %v", trunk, err)
	}
	if listing == "" {
		return settings.Land{}, nil
	}
	if !strings.HasPrefix(listing, "100") {
		return settings.Land{}, Externalf(".tillr.toml at %s is not a regular file, so its land regenerators cannot be read", trunk)
	}
	raw, err := t.git("cat-file", "blob", trunk+":.tillr.toml")
	if err != nil {
		return settings.Land{}, Externalf("reading .tillr.toml at %s: %v", trunk, err)
	}
	// The strict parser refuses keys newer than this binary. A repository that declares no
	// regenerator must keep landing across such a change, so it is not parsed here.
	if !strings.Contains(raw, "regenerators") {
		return settings.Land{}, nil
	}
	dir, err := os.MkdirTemp("", "tillr-land-settings-")
	if err != nil {
		return settings.Land{}, Externalf("creating the settings directory: %v", err)
	}
	defer os.RemoveAll(dir)
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(raw), 0o600); err != nil {
		return settings.Land{}, Externalf("writing the settings snapshot: %v", err)
	}
	cfg, err := settings.Read(dir)
	if err != nil {
		return settings.Land{}, Externalf("the trunk's settings at %s: %s", trunk,
			strings.ReplaceAll(err.Error(), dir+string(filepath.Separator), ""))
	}
	return cfg.Land, nil
}

// regenerate runs trunk's regenerators over tree in a disposable checkout and answers the
// tree they leave, or nil when trunk declares none. A refusal is Regeneration.Failure; an
// error means the run could not be judged. No ref, index or working tree of the repository
// is touched. Only unreferenced objects are written to it.
//
// A change to an ignored, untracked path is not seen, because it cannot reach the tree. A
// write outside the checkout through an absolute path is not seen either: the commands are
// the trunk's own, and this is not a sandbox.
func (t *Trunk) regenerate(trunk, tree string) (*Regeneration, error) {
	cfg, err := t.LandSettings(trunk)
	if err != nil || len(cfg.Regenerators) == 0 {
		return nil, err
	}
	c, err := t.newRegenCheckout(trunk, tree)
	if err != nil {
		return nil, err
	}
	defer c.close()

	out := &Regeneration{SettingsRevision: cfg.Revision(), BaseSHA: trunk, InputTree: tree}
	current := tree
	// The second pass proves the sequence is idempotent. A first pass that changed nothing
	// already ran every command on its own result.
	for pass := 1; pass <= 2; pass++ {
		before := current
		for _, r := range cfg.Regenerators {
			if pass == 1 {
				out.Regenerators = append(out.Regenerators, r.ID)
			}
			next, failure, err := c.step(r, current)
			if err != nil {
				return nil, err
			}
			if failure == nil && pass == 2 && next != current {
				paths, err := t.ChangedPaths(current, next)
				if err != nil {
					return nil, err
				}
				failure = regeneratorFailure(r, RegeneratorNotIdempotent, "a second run changed its own output", paths)
			}
			if failure != nil {
				out.Failure = failure
				return out, nil
			}
			current = next
		}
		if current == before {
			break
		}
	}
	out.Tree = current
	if current != tree {
		if out.GeneratedPaths, err = t.ChangedPaths(tree, current); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func regeneratorFailure(r settings.Regenerator, kind, detail string, paths []string) *RegeneratorFailure {
	return &RegeneratorFailure{RegeneratorID: r.ID, Command: r.Command, Kind: kind, Detail: detail, Paths: paths}
}

// regenCheckout is a temporary working tree with a git repository of its own, so a git
// command a regenerator runs cannot reach the real repository's refs or index.
type regenCheckout struct {
	t    *Trunk
	root string
	work string
	// env points the lander's own git at the real object store, the disposable working tree
	// and an index outside it.
	env []string
}

func (t *Trunk) newRegenCheckout(trunk, tree string) (c *regenCheckout, err error) {
	common, err := t.git("rev-parse", "--path-format=absolute", "--git-common-dir")
	if err != nil {
		return nil, Externalf("reading the git directory of %s: %v", t.repo, err)
	}
	common = strings.TrimSpace(common)
	root, err := os.MkdirTemp("", "tillr-land-regenerate-")
	if err != nil {
		return nil, Externalf("creating the regeneration checkout: %v", err)
	}
	c = &regenCheckout{t: t, root: root}
	defer func() {
		if err != nil {
			c.close()
			c, err = nil, Externalf("preparing the regeneration checkout of %s: %v", tree, err)
		}
	}()
	if c.root, err = filepath.EvalSymlinks(root); err != nil {
		return c, err
	}
	c.work = filepath.Join(c.root, "work")
	if err = os.Mkdir(c.work, 0o755); err != nil {
		return c, err
	}
	c.env = []string{"GIT_DIR=" + common, "GIT_WORK_TREE=" + c.work, "GIT_INDEX_FILE=" + filepath.Join(c.root, "index")}
	if _, err = c.git("-c", "core.sparseCheckout=false", "read-tree", "--reset", "-u", tree); err != nil {
		return c, err
	}

	// The command's own repository borrows the real objects and has the prepared tree as its
	// HEAD. The commit's identity and dates are fixed so two preparations look the same.
	const date = "2000-01-01T00:00:00Z"
	commit, stderr, err := t.runGit([]string{
		"GIT_AUTHOR_NAME=tillr-land", "GIT_AUTHOR_EMAIL=tillr-land@localhost", "GIT_AUTHOR_DATE=" + date,
		"GIT_COMMITTER_NAME=tillr-land", "GIT_COMMITTER_EMAIL=tillr-land@localhost", "GIT_COMMITTER_DATE=" + date,
	}, "commit-tree", tree, "-p", trunk, "-m", "regeneration input")
	if err != nil {
		return c, errors.New(failureText(stderr, err))
	}
	format, err := t.git("rev-parse", "--show-object-format")
	if err != nil {
		return c, err
	}
	if _, err = t.gitIn(c.work, "init", "-q", "--object-format="+strings.TrimSpace(format)); err != nil {
		return c, err
	}
	alternates := filepath.Join(c.work, ".git", "objects", "info", "alternates")
	if err = os.WriteFile(alternates, []byte(filepath.Join(common, "objects")+"\n"), 0o644); err != nil {
		return c, err
	}
	for _, args := range [][]string{
		{"update-ref", "--no-deref", "HEAD", strings.TrimSpace(commit)},
		{"read-tree", "HEAD"},
		{"update-index", "-q", "--refresh"},
	} {
		if _, err = t.gitIn(c.work, args...); err != nil {
			return c, err
		}
	}
	return c, nil
}

func (c *regenCheckout) close() { os.RemoveAll(c.root) }

func (c *regenCheckout) git(args ...string) (string, error) {
	out, stderr, err := c.t.runGitIn(c.work, c.env, args...)
	if err != nil {
		// A full disk makes git name every file it could not write.
		return "", errors.New(firstLines(failureText(stderr, err), 8))
	}
	return out, nil
}

// step runs one regenerator on the checkout, which holds before, and answers the tree it
// left once every change is one the regenerator declared.
func (c *regenCheckout) step(r settings.Regenerator, before string) (string, *RegeneratorFailure, error) {
	refuseLinks := func() (*RegeneratorFailure, error) {
		links, err := c.externalSymlinks(r.DerivedPaths)
		if err != nil || len(links) == 0 {
			return nil, err
		}
		return regeneratorFailure(r, RegeneratorExternalSymlink, "a derived path goes through a symlink that leaves the repository or cannot be resolved", links), nil
	}
	if failure, err := refuseLinks(); failure != nil || err != nil {
		return "", failure, err
	}
	failure, err := c.run(r)
	if failure != nil || err != nil {
		return "", failure, err
	}
	if _, err := c.git("-c", "core.fsmonitor=false", "add", "-A", "--", "."); err != nil {
		return "", nil, Externalf("reading what regenerator %q changed: %v", r.ID, err)
	}
	out, err := c.git("write-tree")
	if err != nil {
		return "", nil, Externalf("writing the tree regenerator %q left: %v", r.ID, err)
	}
	after := strings.TrimSpace(out)
	changed, err := c.t.ChangedPaths(before, after)
	if err != nil {
		return "", nil, err
	}
	var undeclared []string
	for _, path := range changed {
		if !settings.MatchAnyScopePath(r.DerivedPaths, path) {
			undeclared = append(undeclared, path)
		}
	}
	if len(undeclared) > 0 {
		return "", regeneratorFailure(r, RegeneratorUndeclaredPath, "the command changed paths outside its derived_paths", undeclared), nil
	}
	failure, err = refuseLinks()
	return after, failure, err
}

// externalSymlinks answers the symlinks at, above or below a derived path that do not
// resolve inside the checkout. The settings parser cannot see past a pattern's first
// wildcard, so this is the check of the real tree.
func (c *regenCheckout) externalSymlinks(patterns []string) ([]string, error) {
	listing, err := c.git("ls-files", "-s", "-z")
	if err != nil {
		return nil, Externalf("listing the symlinks of the regeneration checkout: %v", err)
	}
	var bad []string
	for _, line := range strings.Split(listing, "\x00") {
		meta, path, ok := strings.Cut(line, "\t")
		if !ok || !strings.HasPrefix(meta, "120000 ") || !nearDerivedPath(patterns, path) {
			continue
		}
		target, err := filepath.EvalSymlinks(filepath.Join(c.work, filepath.FromSlash(path)))
		if err == nil {
			var rel string
			if rel, err = filepath.Rel(c.work, target); err == nil && filepath.IsLocal(rel) {
				continue
			}
		}
		bad = append(bad, path)
	}
	return bad, nil
}

// nearDerivedPath reports whether link matches a pattern or could be a directory above a
// path that does. A name the pattern grammar cannot express is assumed to.
func nearDerivedPath(patterns []string, link string) bool {
	if !settings.ValidScopePattern(link) {
		return true
	}
	for _, pattern := range patterns {
		if settings.ScopePatternsOverlap(pattern, link) || settings.ScopePatternsOverlap(pattern, link+"/**") {
			return true
		}
	}
	return false
}

// run executes one argv with no shell, no input and no terminal. Its process group is
// killed when it ends, so no child can write to the checkout while it is being read.
func (c *regenCheckout) run(r settings.Regenerator) (*RegeneratorFailure, error) {
	if err := store.CheckIO("the regenerator " + r.ID); err != nil {
		return nil, err
	}
	parent := c.t.ctx
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, r.Timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.Command[0], r.Command[1:]...)
	cmd.Dir = c.work
	cmd.Env = regeneratorEnv(c.work)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return procgroup.Kill(cmd.Process.Pid) }
	cmd.WaitDelay = 5 * time.Second
	if err := cmd.Start(); err != nil {
		if parent.Err() != nil {
			return nil, parent.Err()
		}
		return nil, Externalf("regenerator %q could not start %q: %v", r.ID, r.Command[0], err)
	}
	err := cmd.Wait()
	_ = procgroup.Kill(cmd.Process.Pid)
	switch {
	case parent.Err() != nil:
		return nil, parent.Err()
	case err == nil:
		return nil, nil
	case ctx.Err() != nil:
		return regeneratorFailure(r, RegeneratorTimeout, "timed out after "+r.Timeout.String(), nil), nil
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return nil, Externalf("running regenerator %q: %v", r.ID, err)
	}
	return regeneratorFailure(r, RegeneratorExit, exit.ProcessState.String(), nil), nil
}

// regeneratorEnv is this process's environment without the variables that would point git
// at another repository, and with the settings that vary output between hosts fixed.
func regeneratorEnv(work string) []string {
	drop := map[string]bool{
		"GIT_DIR": true, "GIT_WORK_TREE": true, "GIT_INDEX_FILE": true, "GIT_COMMON_DIR": true,
		"GIT_OBJECT_DIRECTORY": true, "GIT_ALTERNATE_OBJECT_DIRECTORIES": true, "GIT_NAMESPACE": true, "GIT_PREFIX": true,
		"PWD": true, "LC_ALL": true, "TZ": true, "GIT_TERMINAL_PROMPT": true,
	}
	var env []string
	for _, entry := range os.Environ() {
		if key, _, _ := strings.Cut(entry, "="); !drop[key] {
			env = append(env, entry)
		}
	}
	return append(env, "PWD="+work, "LC_ALL=C", "TZ=UTC", "GIT_TERMINAL_PROMPT=0")
}

// regenerateSquash replaces p.squash with its regenerated form and decides whether a
// verdict covers the result. It answers false, with the refusal set on p.landing, when the
// tree may not land.
//
// The gate cannot run here, because land.lock is held and no gate may hold it. A tree no
// verdict binds is therefore refused with the commit to gate, and the caller presents that
// verdict in a second request (LandingRequest.RegeneratedVerdict).
func (t *Trunk) regenerateSquash(p *preparedLanding, req LandingRequest, trunk string) (bool, error) {
	key := trunk + " " + p.squash.Tree
	regen, done := req.regenerations[key]
	if !done {
		var err error
		if regen, err = t.regenerate(trunk, p.squash.Tree); err != nil {
			return false, err
		}
		req.regenerations[key] = regen
	}
	if regen == nil {
		return true, nil
	}
	evidence := *regen
	p.landing.Regeneration = &evidence
	refuse := func(reason string, paths []string) (bool, error) {
		p.landing.Result, p.landing.Reason, p.landing.ConflictPaths = ResultRefused, reason, paths
		return false, nil
	}
	if regen.Failure != nil {
		return refuse(ReasonRegeneratorFailed, regen.Failure.Paths)
	}
	if regen.Tree == p.squash.Tree {
		evidence.Commit = p.squash.Commit
		return true, nil
	}
	trunkTree, err := t.TreeOf(trunk)
	if err != nil {
		return false, err
	}
	if regen.Tree == trunkTree {
		return refuse(ReasonAlreadyOnTrunk, nil)
	}
	commit, err := t.commitSquash(req.BaseSHA, trunk, req.MessageFrom, regen.Tree, req.At)
	if err != nil {
		return false, err
	}
	evidence.Commit = commit
	p.squash.Commit, p.squash.Tree = commit, regen.Tree
	if regen.Tree == p.landing.GatedTree {
		return true, nil
	}
	v := req.RegeneratedVerdict
	if v == nil || v.TreeSHA != regen.Tree || v.BaseSHA != trunk {
		return refuse(ReasonRegeneratedTreeUngated, nil)
	}
	p.landing.VerdictID, p.landing.GatedTree = v.VerdictID, regen.Tree
	switch v.Result {
	case VerdictPass, VerdictPassInherited:
		return true, nil
	case VerdictFail:
		return refuse(ReasonVerdictFailed, nil)
	default:
		return refuse(ReasonVerdictError, nil)
	}
}

// regeneratedMarker reports whether a marker commit's tree is what the regenerators of its
// parent make of the plain squash, which is how a crashed landing of a regenerated tree is
// told from another head's. It reruns them only when every difference is a derived path.
func (t *Trunk) regeneratedMarker(parent, squashed, markerTree string) (bool, error) {
	cfg, err := t.LandSettings(parent)
	if err != nil || len(cfg.Regenerators) == 0 {
		return false, err
	}
	changed, err := t.ChangedPaths(squashed, markerTree)
	if err != nil {
		return false, err
	}
	derived := cfg.DerivedPaths()
	for _, path := range changed {
		if !settings.MatchAnyScopePath(derived, path) {
			return false, nil
		}
	}
	regen, err := t.regenerate(parent, squashed)
	if err != nil {
		return false, err
	}
	if regen.Failure != nil {
		// The trunk may already carry this run's change, so squashing again is not safe.
		return false, Externalf("the trunk carries a commit this run marked, and regenerator %q could not reproduce its tree (%s: %s): nothing was recorded or moved",
			regen.Failure.RegeneratorID, regen.Failure.Kind, regen.Failure.Detail)
	}
	return regen.Tree == markerTree, nil
}
