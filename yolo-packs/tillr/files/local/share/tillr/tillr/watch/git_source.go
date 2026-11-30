package watch

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// maxGitObservations bounds the ref.updated records a GitSource keeps.
const maxGitObservations = 1024

// GitSource observes a standalone Git repository for `[rule.source] type =
// "git"`. It reports each ref that moves as a `ref.updated` observation whose
// Seq counts moves, answers git_refs and lag_behind through the repository
// root the evaluator reads, and never writes the repository.
//
// The ref snapshot is persisted in the cursor's Extra so a restart reports the
// moves that happened while no process was watching.
type GitSource struct {
	repo        string
	mu          sync.Mutex
	initialized bool
	seq         int64
	refs        map[string]string
	records     []Observation
	lastErr     string
}

// NewGitSource builds a source for `[rule.source] type = "git"`; a relative
// repo resolves against root.
func NewGitSource(root string, cfg map[string]any) (*GitSource, error) {
	repo, _ := cfg["repo"].(string)
	if repo == "" {
		return nil, fmt.Errorf("repo: required")
	}
	if !filepath.IsAbs(repo) && root != "" {
		repo = filepath.Join(root, repo)
	}
	return &GitSource{repo: filepath.Clean(repo)}, nil
}

// Root is the repository the git_refs and lag_behind projections read.
func (s *GitSource) Root() string { return s.repo }

// NotReady answers why the repository cannot be read yet, or "".
func (s *GitSource) NotReady() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lastErr != "" {
		return "source not ready: " + s.lastErr
	}
	return ""
}

// WatchTargets names HEAD and packed-refs (watched through their directory)
// and every directory under refs/ (a trailing slash: any entry in it wakes).
func (s *GitSource) WatchTargets() ([]string, time.Duration) {
	common, ok := resolveCommonDir(s.repo)
	if !ok {
		return nil, 0
	}
	targets := []string{filepath.Join(common, "HEAD"), filepath.Join(common, "packed-refs")}
	_ = filepath.WalkDir(filepath.Join(common, "refs"), func(path string, d os.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			targets = append(targets, path+string(filepath.Separator))
		}
		return nil
	})
	return targets, 0
}

// Project has no sidecar projections; git_refs is read by the evaluator.
func (s *GitSource) Project(context.Context, []string) (map[string]any, error) { return nil, nil }

// BeginPass reads the refs once for the pass, resuming from the persisted
// snapshot when another process moved the cursor.
func (s *GitSource) BeginPass(restored SourceCursor, has bool, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if has && (!s.initialized || restored.Seq != s.seq) {
		s.initialized = true
		s.seq = restored.Seq
		s.records = nil
		s.refs = nil
		if restored.Extra != "" {
			var snap map[string]string
			if json.Unmarshal([]byte(restored.Extra), &snap) == nil {
				s.refs = snap
			}
		}
	}
	s.scan(context.Background(), now)
}

// PassCursor answers the cursor as of the latest scan.
func (s *GitSource) PassCursor() SourceCursor {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursorLocked()
}

func (s *GitSource) cursorLocked() SourceCursor {
	raw, _ := json.Marshal(s.refs)
	return SourceCursor{Epoch: 1, Seq: s.seq, Extra: string(raw)}
}

// ReadWindow returns the retained ref.updated observations.
func (s *GitSource) ReadWindow(ctx context.Context, _ int64, kinds []string) ([]Observation, SourceCursor, SkippedLines, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.initialized {
		s.scan(ctx, time.Now())
	}
	var out []Observation
	for _, o := range s.records {
		if len(kinds) == 0 || containsString(kinds, o.Kind) {
			out = append(out, o)
		}
	}
	return out, s.cursorLocked(), 0, nil
}

// scan diffs the repository's refs against the snapshot. The first scan with
// no snapshot is the baseline and reports nothing. Callers hold mu.
func (s *GitSource) scan(ctx context.Context, now time.Time) {
	current, err := listRefs(ctx, s.repo)
	if err != nil {
		s.lastErr = err.Error()
		return // the snapshot stays where it was
	}
	s.lastErr = ""
	s.initialized = true
	if s.refs == nil {
		s.refs = current
		return // baseline
	}
	names := make([]string, 0, len(current)+len(s.refs))
	for name := range current {
		names = append(names, name)
	}
	for name := range s.refs {
		if _, ok := current[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		old, new := s.refs[name], current[name]
		if old == new {
			continue
		}
		s.seq++
		s.records = append(s.records, Observation{
			Seq:  s.seq,
			TS:   now.UnixMilli(),
			Kind: "ref.updated",
			Fields: map[string]any{
				"ref":      name,
				"old_oid":  old,
				"new_oid":  new,
				"created":  old == "",
				"deleted":  new == "",
				"git_repo": s.repo,
			},
		})
	}
	if over := len(s.records) - maxGitObservations; over > 0 {
		s.records = s.records[over:]
	}
	s.refs = current
}

// listRefs reads every ref under refs/ and its object name through git in the
// isolated projection environment.
func listRefs(ctx context.Context, repo string) (map[string]string, error) {
	raw, err := gitOutput(ctx, repo, "for-each-ref", "--format=%(refname) %(objectname)")
	if err != nil {
		return nil, err
	}
	refs := map[string]string{}
	for _, line := range strings.Split(string(raw), "\n") {
		name, oid, ok := strings.Cut(strings.TrimSpace(line), " ")
		if ok && name != "" {
			refs[name] = oid
		}
	}
	return refs, nil
}
