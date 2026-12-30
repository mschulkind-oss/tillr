package bench

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Options carries what Freeze cannot read from the repository itself.
type Options struct {
	// RecoverReport rebuilds report.md from a session log when no report file survived.
	// Nil means the default, which runs `tillr-run extract-report` from PATH.
	RecoverReport func(ctx context.Context, logPath string, req RecoverRequest) ([]byte, error)
}

// RecoverRequest names the run whose report is recovered.
type RecoverRequest struct {
	Adapter, Backend, Model, Route, Effort string
}

// Meta is sealed/meta.json.
type Meta struct {
	RunID          string `json:"run_id"`
	HeadSHA        string `json:"head_sha"`
	TrunkAfter     string `json:"trunk_after"`
	GatedTree      string `json:"gated_tree"`
	RegistryDigest string `json:"registry_digest"`
	Harness        string `json:"harness"`
	ExtensionSet   string `json:"extension_set"`
}

// Freeze writes each named run as a task record under out/<task-id>, where the task id is
// the run id. A run that is not admitted, whose task directory exists, or whose pieces are
// not all present is refused, and no partial directory is left behind. Runs are frozen in
// order; the first refusal stops the rest.
func Freeze(ctx context.Context, root, out string, runs []string, opt Options) ([]string, error) {
	cands, err := evaluate(ctx, root)
	if err != nil {
		return nil, err
	}
	byID := map[string]candidate{}
	for _, c := range cands {
		byID[c.finish.RunID] = c
	}
	var frozen []string
	for _, id := range runs {
		c, ok := byID[id]
		if !ok {
			return frozen, fmt.Errorf("run %s has no run.finish event: not frozen", id)
		}
		if c.rejected != nil {
			return frozen, fmt.Errorf("run %s is not admitted (rule %d): %s", id, c.rejected.Rule, c.rejected.Reason)
		}
		if err := freezeOne(ctx, root, out, c, opt); err != nil {
			return frozen, fmt.Errorf("run %s not frozen: %w", id, err)
		}
		frozen = append(frozen, filepath.Join(out, id))
	}
	return frozen, nil
}

func freezeOne(ctx context.Context, root, out string, c candidate, opt Options) (err error) {
	p := paths{root}
	id := c.finish.RunID
	final := filepath.Join(out, id)
	if _, statErr := os.Lstat(final); statErr == nil {
		return fmt.Errorf("%s already exists; a task record is written once", final)
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	stage := filepath.Join(out, ".freeze-"+id+".tmp")
	if err := os.RemoveAll(stage); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(stage)
		}
	}()
	inputs, sealed := filepath.Join(stage, "inputs"), filepath.Join(stage, "sealed")
	for _, d := range []string{inputs, sealed} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	loop := p.loop(id)
	if c.baseSHA != c.landing.BaseSHA {
		return fmt.Errorf("base_sha file %s disagrees with the landing's base_sha %s", c.baseSHA, c.landing.BaseSHA)
	}

	// inputs/
	copies := []struct{ src, dst string }{
		{filepath.Join(loop, "brief.md"), "brief.md"},
		{filepath.Join(loop, "fence.txt"), "fence.txt"},
		{filepath.Join(loop, "base_sha"), "base_sha"},
		{p.request(id), id + ".request.json"},
	}
	if c.conflict {
		copies = append(copies, struct{ src, dst string }{filepath.Join(loop, "conflict.json"), "conflict.json"})
	} else if _, e := os.Stat(filepath.Join(loop, "conflict.json")); e == nil {
		copies = append(copies, struct{ src, dst string }{filepath.Join(loop, "conflict.json"), "conflict.json"})
	}
	for _, cp := range copies {
		if err := copyFile(cp.src, filepath.Join(inputs, cp.dst)); err != nil {
			return missing(cp.dst, err)
		}
	}
	if err := makeBundle(ctx, root, c.baseSHA, filepath.Join(inputs, "repo.bundle"), stage); err != nil {
		return fmt.Errorf("repo.bundle: %w", err)
	}

	// Pin the replay inputs for paired benchmarks without exposing sealed outputs.
	digest, err := ClosedLoopInputsDigest(inputs)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(stage, "inputs.sha256"), []byte(digest+"\n"), 0o644); err != nil {
		return err
	}

	// sealed/
	patch, err := changePatch(ctx, root, c, stage)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(sealed, "change.patch"), patch, 0o644); err != nil {
		return err
	}
	lane := p.lane(c.finish.LaneID)
	report, err := findReport(ctx, p, c, lane, opt)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(sealed, "report.md"), report, 0o644); err != nil {
		return err
	}
	for _, cp := range []struct{ src, dst string }{
		{filepath.Join(loop, "gate.verdict.json"), "gate.verdict.json"},
		{filepath.Join(loop, "run.record.json"), "run.record.json"},
		{filepath.Join(lane, id+".log"), id + ".log"},
	} {
		if err := copyFile(cp.src, filepath.Join(sealed, cp.dst)); err != nil {
			return missing(cp.dst, err)
		}
	}
	meta, _ := json.MarshalIndent(Meta{
		RunID: id, HeadSHA: c.landing.HeadSHA, TrunkAfter: c.landing.TrunkAfter, GatedTree: c.landing.GatedTree,
		RegistryDigest: c.verdict.RegistryDigest, Harness: c.finish.Harness, ExtensionSet: c.finish.ExtensionSet,
	}, "", "  ")
	if err := os.WriteFile(filepath.Join(sealed, "meta.json"), append(meta, '\n'), 0o644); err != nil {
		return err
	}

	if _, statErr := os.Lstat(final); statErr == nil {
		return fmt.Errorf("%s appeared while freezing; refusing to overwrite", final)
	}
	return os.Rename(stage, final)
}

func missing(piece string, err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("missing piece %s: %v", piece, err)
	}
	return fmt.Errorf("copying %s: %w", piece, err)
}

func copyFile(src, dst string) error {
	b, err := os.ReadFile(src)
	if err != nil {
		return err
	}
	return os.WriteFile(dst, b, 0o644)
}

// makeBundle writes a bundle holding base's history with one ref at base and nothing
// else. The bundle is made from a scratch bare repository that borrows the source's
// objects, so the source gains no ref and no object.
func makeBundle(ctx context.Context, root, base, dst, scratch string) error {
	objs, err := git(ctx, root, nil, nil, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return err
	}
	bare := filepath.Join(scratch, "bundle-src.git")
	if _, err := git(ctx, scratch, nil, nil, "init", "--bare", "-q", bare); err != nil {
		return err
	}
	defer os.RemoveAll(bare)
	if err := os.WriteFile(filepath.Join(bare, "objects", "info", "alternates"), []byte(strings.TrimSpace(string(objs))+"\n"), 0o644); err != nil {
		return err
	}
	sha, err := git(ctx, bare, nil, nil, "rev-parse", "--verify", base+"^{commit}")
	if err != nil {
		return err
	}
	if _, err := git(ctx, bare, nil, nil, "update-ref", "refs/heads/base", strings.TrimSpace(string(sha))); err != nil {
		return err
	}
	_, err = git(ctx, bare, nil, nil, "bundle", "create", dst, "refs/heads/base")
	return err
}

// changePatch exports the original change over base_sha. A head_sha that still resolves
// is exported directly. Otherwise the landing's squash (trunk_before..trunk_after) is
// replayed onto base_sha in a scratch index, and the patch is kept only when that
// reproduces landings.gated_tree.
func changePatch(ctx context.Context, root string, c candidate, scratch string) ([]byte, error) {
	l := c.landing
	if commitResolves(ctx, root, l.HeadSHA) {
		return git(ctx, root, nil, nil, "diff", "--binary", "--full-index", c.baseSHA, l.HeadSHA)
	}
	var gone []string
	if l.HeadSHA == "" {
		gone = append(gone, "head_sha is empty")
	} else {
		gone = append(gone, "head_sha "+l.HeadSHA+" does not resolve")
	}
	for _, f := range []struct{ name, sha string }{{"trunk_before", l.TrunkBefore}, {"trunk_after", l.TrunkAfter}} {
		if !commitResolves(ctx, root, f.sha) {
			return nil, fmt.Errorf("missing piece change.patch: %s, and %s %q does not resolve", strings.Join(gone, ""), f.name, f.sha)
		}
	}
	if l.GatedTree == "" {
		return nil, fmt.Errorf("missing piece change.patch: %s, and the landing has no gated_tree to verify a reconstruction against", strings.Join(gone, ""))
	}
	patch, err := git(ctx, root, nil, nil, "diff", "--binary", "--full-index", l.TrunkBefore, l.TrunkAfter)
	if err != nil {
		return nil, err
	}
	objs, err := git(ctx, root, nil, nil, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	if err != nil {
		return nil, err
	}
	tmp := filepath.Join(scratch, "reconstruct")
	if err := os.MkdirAll(filepath.Join(tmp, "objects"), 0o755); err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	env := []string{
		"GIT_OBJECT_DIRECTORY=" + filepath.Join(tmp, "objects"),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES=" + strings.TrimSpace(string(objs)),
		"GIT_INDEX_FILE=" + filepath.Join(tmp, "index"),
	}
	fail := func(step string, err error) ([]byte, error) {
		return nil, fmt.Errorf("missing piece change.patch: %s, and replaying trunk_after onto base_sha failed at %s: %v", strings.Join(gone, ""), step, err)
	}
	if _, err := git(ctx, root, env, nil, "read-tree", c.baseSHA); err != nil {
		return fail("read-tree", err)
	}
	if _, err := git(ctx, root, env, patch, "apply", "--cached", "--binary"); err != nil {
		return fail("apply", err)
	}
	tree, err := git(ctx, root, env, nil, "write-tree")
	if err != nil {
		return fail("write-tree", err)
	}
	if got := strings.TrimSpace(string(tree)); got != l.GatedTree {
		return nil, fmt.Errorf("missing piece change.patch: %s, and replaying trunk_after onto base_sha gives tree %s, not gated_tree %s", strings.Join(gone, ""), got, l.GatedTree)
	}
	return patch, nil
}

// findReport reads the report from where a run leaves it, newest layout first, and
// recovers it from the session log when ended-item collection has removed them all.
func findReport(ctx context.Context, p paths, c candidate, lane string, opt Options) ([]byte, error) {
	id := c.finish.RunID
	for _, f := range []string{
		filepath.Join(lane, "scratch", id, "report.md"),
		filepath.Join(lane, "durable", id, "report.md"),
		filepath.Join(p.loop(id), "node-report.md"),
	} {
		if b, err := os.ReadFile(f); err == nil {
			return b, nil
		}
	}
	logPath := filepath.Join(lane, id+".log")
	if _, err := os.Stat(logPath); err != nil {
		return nil, fmt.Errorf("missing piece report.md: no report file under %s or %s, and no session log to recover it from", lane, p.loop(id))
	}
	recover := opt.RecoverReport
	if recover == nil {
		recover = extractReport
	}
	var req requestFile
	if b, err := os.ReadFile(p.request(id)); err == nil {
		_ = json.Unmarshal(b, &req)
	}
	b, err := recover(ctx, logPath, RecoverRequest{
		Adapter: req.adapter(), Backend: c.finish.Backend, Model: req.flag("--model"),
		Route: c.finish.Route, Effort: req.flag("--effort"),
	})
	if err != nil || len(bytes.TrimSpace(b)) == 0 {
		return nil, fmt.Errorf("missing piece report.md: no report file survived and recovering it from %s failed: %v", logPath, err)
	}
	return b, nil
}

// extractReport runs the run face's extract-report over the session log.
func extractReport(ctx context.Context, logPath string, r RecoverRequest) ([]byte, error) {
	dialect := strings.TrimPrefix(r.Adapter, "run-")
	args := []string{"extract-report", "--dialect", dialect, "--backend", r.Backend, "--model", r.Model, "--exit-code", "0"}
	if r.Route != "" {
		args = append(args, "--route", r.Route)
	}
	if r.Effort != "" {
		args = append(args, "--effort", r.Effort)
	}
	f, err := os.Open(logPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cmd := exec.CommandContext(ctx, "tillr-run", args...)
	cmd.Stdin = f
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("tillr-run extract-report: %v: %s", err, strings.TrimSpace(errb.String()))
	}
	return out.Bytes(), nil
}
