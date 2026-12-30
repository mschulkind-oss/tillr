package bench

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// nonLandingDefinition is the store definition a replay root carries. Its `completes` is
// "hook", so `tillr-run exec` exports TILLR_NON_LANDING=1 and nothing in a replay root can
// land. The hook is a no-op: a replay root has no lander and no trunk to move.
const nonLandingDefinition = `{
  "definition": "replay",
  "version": 1,
  "states": ["in-queue", "blocked", "closed", "confirmed", "rejected"],
  "ready": "in-queue",
  "blocked": "blocked",
  "closed": "closed",
  "finished": ["confirmed", "rejected"],
  "transitions": [
    {"from": "in-queue", "to": "blocked"},
    {"from": "in-queue", "to": "closed"},
    {"from": "in-queue", "to": "confirmed"},
    {"from": "in-queue", "to": "rejected"},
    {"from": "blocked", "to": "in-queue"},
    {"from": "blocked", "to": "closed"},
    {"from": "closed", "to": "in-queue"}
  ],
  "prerequisites": [],
  "completes": "hook",
  "retention": "keep",
  "brief_template": "",
  "hooks": {"argv": ["/bin/true"], "names": ["complete-item"]}
}`

// ReplayRoot is a staged, disposable replay root: a standalone clone, a store of its own
// and one lane directory, all made from a task record's inputs/ and nothing else.
type ReplayRoot struct {
	Dir        string // <scratch>/replay-<id>
	Lane       string // the lane's directory name
	LaneDir    string // <Dir>/.tillr/lanes/<lane>
	Worktree   string // <LaneDir>/worktree, checked out at the base or frozen candidate
	BaseSHA    string
	SessionID  string
	Checkpoint *CheckpointState `json:"checkpoint,omitempty"`
}

// Remove deletes the replay root. It is safe to call more than once.
func (r *ReplayRoot) Remove() error {
	if r == nil || r.Dir == "" {
		return nil
	}
	return os.RemoveAll(r.Dir)
}

var briefLaneRe = regexp.MustCompile(`\.tillr/lanes/([^/\s"'` + "`" + `]+)/`)

// laneName is the lane directory the brief names; a brief that names none falls back to
// the task id, so the layout is still one lane directory under .tillr/lanes.
func laneName(brief []byte, id string) string {
	for _, m := range briefLaneRe.FindAllSubmatch(brief, -1) {
		if name := string(m[1]); name != "" && !strings.HasPrefix(name, ".") {
			return name
		}
	}
	return id
}

// StageReplayRoot creates <scratch>/replay-<id> from inputsDir (a task record's inputs/
// directory) alone; storeBin is the tillr-store binary that creates its store (empty is
// tillr-store on PATH). It never reads the record's sealed/ directory. A replay root left
// half-made by an earlier interrupted run is deleted and made afresh. On error nothing is
// left behind.
func StageReplayRoot(ctx context.Context, inputsDir, scratch, id, storeBin string) (root *ReplayRoot, err error) {
	rr := &ReplayRoot{Dir: filepath.Join(scratch, "replay-"+id)}
	if err := os.MkdirAll(scratch, 0o755); err != nil {
		return nil, err
	}
	if err := os.RemoveAll(rr.Dir); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			rr.Remove()
			root = nil
		}
	}()
	read := func(name string) ([]byte, error) {
		b, err := os.ReadFile(filepath.Join(inputsDir, name))
		if err != nil {
			return nil, missing(name, err)
		}
		return b, nil
	}
	baseRaw, err := read("base_sha")
	if err != nil {
		return nil, err
	}
	rr.BaseSHA = strings.TrimSpace(string(baseRaw))
	brief, err := read("brief.md")
	if err != nil {
		return nil, err
	}
	fence, err := read("fence.txt")
	if err != nil {
		return nil, err
	}
	var conflict []byte
	hasConflict := false
	if _, statErr := os.Stat(filepath.Join(inputsDir, "conflict.json")); statErr == nil {
		if conflict, err = read("conflict.json"); err != nil {
			return nil, err
		}
		hasConflict = true
	}

	checkpoint, rawCheckpoint, err := readCheckpoint(inputsDir, brief, rr.BaseSHA)
	if err != nil {
		return nil, err
	}
	rr.Checkpoint = checkpoint
	if checkpoint != nil && !hasConflict {
		return nil, fmt.Errorf("missing checkpoint input conflict.json")
	}

	// The clone: from the bundle, with no hardlinks and no remote, ending at base_sha.
	bundle := filepath.Join(inputsDir, "repo.bundle")
	if _, err := os.Stat(bundle); err != nil {
		return nil, missing("repo.bundle", err)
	}
	if _, err := git(ctx, scratch, nil, nil, "clone", "-q", "--no-hardlinks", "--branch", "base", bundle, rr.Dir); err != nil {
		return nil, err
	}
	worktreeSHA := rr.BaseSHA
	if checkpoint != nil {
		if _, err := git(ctx, rr.Dir, nil, nil, "fetch", "--no-tags", bundle, "refs/heads/candidate"); err != nil {
			return nil, err
		}
		head, err := git(ctx, rr.Dir, nil, nil, "rev-parse", "--verify", "FETCH_HEAD^{commit}")
		if err != nil || strings.TrimSpace(string(head)) != checkpoint.CandidateSHA {
			return nil, fmt.Errorf("bundle candidate does not match checkpoint pin")
		}
		worktreeSHA = checkpoint.CandidateSHA
	}
	if _, err := git(ctx, rr.Dir, nil, nil, "remote", "remove", "origin"); err != nil {
		return nil, err
	}
	head, err := git(ctx, rr.Dir, nil, nil, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return nil, err
	}
	if got := strings.TrimSpace(string(head)); got != rr.BaseSHA {
		return nil, fmt.Errorf("the bundle's clone is at %s, not base_sha %s", got, rr.BaseSHA)
	}
	for _, sha := range []string{rr.BaseSHA, worktreeSHA} {
		trackedState, err := git(ctx, rr.Dir, nil, nil, "ls-tree", sha, "--", ".tillr")
		if err != nil {
			return nil, err
		}
		if len(trackedState) != 0 {
			return nil, fmt.Errorf("replay commit %s must not contain tracked .tillr state", sha)
		}
	}
	// .tillr is the replay root's own state, never part of the clone's tree.
	exclude := filepath.Join(rr.Dir, ".git", "info", "exclude")
	if err := appendLine(exclude, "/.tillr/"); err != nil {
		return nil, err
	}

	// An empty store of its own, declared non-landing.
	if err := os.MkdirAll(filepath.Join(rr.Dir, ".tillr"), 0o755); err != nil {
		return nil, err
	}
	defPath := filepath.Join(rr.Dir, ".tillr", "store-definition.json")
	if err := os.WriteFile(defPath, []byte(nonLandingDefinition+"\n"), 0o644); err != nil {
		return nil, err
	}
	if storeBin == "" {
		storeBin = "tillr-store"
	}
	initCmd := exec.CommandContext(ctx, storeBin, "init", "--store", filepath.Join(rr.Dir, ".tillr", "state.db"), "--definition", defPath)
	if out, err := initCmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("initializing the replay store with %s: %v: %s", storeBin, err, strings.TrimSpace(string(out)))
	}

	// The lane directory at the path the brief names.
	rr.Lane = laneName(brief, id)
	rr.LaneDir = filepath.Join(rr.Dir, ".tillr", "lanes", rr.Lane)
	rr.Worktree = filepath.Join(rr.LaneDir, "worktree")
	if err := os.MkdirAll(rr.LaneDir, 0o755); err != nil {
		return nil, err
	}
	if _, err := git(ctx, rr.Dir, nil, nil, "worktree", "add", "-q", "--detach", rr.Worktree, worktreeSHA); err != nil {
		return nil, err
	}
	session, err := newSessionID()
	if err != nil {
		return nil, err
	}
	rr.SessionID = session
	files := []struct {
		name string
		body []byte
	}{
		{"brief.md", brief}, {"fence.txt", fence}, {"base_sha", baseRaw}, {"session-id", []byte(session + "\n")},
	}
	if hasConflict {
		files = append(files, struct {
			name string
			body []byte
		}{"conflict.json", conflict})
	}
	if checkpoint != nil {
		files = append(files, struct {
			name string
			body []byte
		}{checkpointFile, rawCheckpoint})
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(rr.LaneDir, f.name), f.body, 0o644); err != nil {
			return nil, err
		}
	}
	return rr, nil
}

func appendLine(path, line string) error {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, werr := f.WriteString(line + "\n")
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	return werr
}

// newSessionID is a random UUID (version 4), the shape `tillr-run` accepts for a lane's
// session-id file.
func newSessionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}
