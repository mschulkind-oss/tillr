package rewritehistory

import (
	"context"
	"fmt"
	"sort"
	"strings"
)

// Candidate is a waiting candidate's pre-rewrite bindings and the rewritten base to replay onto.
type Candidate struct {
	BaseOld string
	HeadOld string
	// WorkerHeadOld is set when the loop's retirement commit sits on the worker's commit
	// (HeadOld). It stays paired with the replayed head.
	WorkerHeadOld string
	BaseNew       string
	// MessageFrom, when set, is the worker commit whose message and identity the replayed
	// worker commit keeps: the original is then the loop's take-in merge of the trunk.
	MessageFrom string
}

// Conflict is a replay the three-way merge could not complete. Paths are sorted and unique,
// so the same inputs report the same conflict.
type Conflict struct {
	Commit string
	Paths  []string
}

func (c *Conflict) Error() string {
	return fmt.Sprintf("replaying %s conflicts in %s", c.Commit, strings.Join(c.Paths, ", "))
}

// Replayed is the candidate on the rewritten trunk.
type Replayed struct {
	BaseNew       string
	HeadNew       string
	WorkerHeadNew string
	// Adopted is true when the commit map already held the head and nothing was replayed.
	Adopted bool
	// Conflict is non-nil when the replay stopped; the head fields are then empty.
	Conflict *Conflict
}

// ReplayCandidate maps or replays a candidate onto Candidate.BaseNew without moving any ref.
// A head the commit map already rewrites is adopted. Otherwise the change of HeadOld over
// BaseOld is replayed with `git merge-tree --write-tree` and committed with `git commit-tree`
// keeping the message, author and committer of the original. With a paired worker commit,
// the worker commit is replayed first and the retirement change on top of it.
func (r Repo) ReplayCandidate(ctx context.Context, m *CommitMap, c Candidate) (Replayed, error) {
	out := Replayed{BaseNew: c.BaseNew}
	if c.BaseNew == "" || c.BaseOld == "" || c.HeadOld == "" {
		return out, fmt.Errorf("replay needs base_old, head_old and base_new")
	}
	paired := c.WorkerHeadOld != "" && c.WorkerHeadOld != c.HeadOld
	if m != nil {
		if head, _, ok := m.Lookup(c.HeadOld); ok && head != "" {
			out.HeadNew, out.Adopted = head, true
			if paired {
				if w, _, ok := m.Lookup(c.WorkerHeadOld); ok && w != "" {
					out.WorkerHeadNew = w
				} else {
					out.HeadNew, out.Adopted = "", false
				}
			}
			if out.Adopted {
				return out, nil
			}
		}
	}
	onto, mergeBase := c.BaseNew, c.BaseOld
	if paired {
		w, conflict, err := r.replayOne(ctx, mergeBase, onto, c.WorkerHeadOld, c.MessageFrom)
		if err != nil || conflict != nil {
			out.Conflict = conflict
			return out, err
		}
		out.WorkerHeadNew = w
		onto, mergeBase = w, c.WorkerHeadOld
	}
	headMessage := c.MessageFrom
	if paired {
		headMessage = ""
	}
	h, conflict, err := r.replayOne(ctx, mergeBase, onto, c.HeadOld, headMessage)
	if err != nil || conflict != nil {
		out.WorkerHeadNew, out.Conflict = "", conflict
		return out, err
	}
	out.HeadNew = h
	if !paired {
		out.WorkerHeadNew = ""
	}
	return out, nil
}

func (r Repo) replayOne(ctx context.Context, mergeBase, onto, commit, messageFrom string) (string, *Conflict, error) {
	res, err := r.git(ctx, nil, "", "merge-tree", "--write-tree", "--name-only", "--no-messages", "--merge-base="+mergeBase, onto, commit)
	if err != nil && res.code != 1 {
		return "", nil, err
	}
	lines := strings.Split(strings.TrimRight(res.out, "\n"), "\n")
	if res.code == 1 {
		set := map[string]bool{}
		for _, l := range lines[1:] {
			if l == "" {
				break
			}
			set[l] = true
		}
		paths := make([]string, 0, len(set))
		for p := range set {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		return "", &Conflict{Commit: commit, Paths: paths}, nil
	}
	tree := strings.TrimSpace(lines[0])
	if messageFrom == "" {
		messageFrom = commit
	}
	raw, err := r.git(ctx, nil, "", "cat-file", "commit", messageFrom)
	if err != nil {
		return "", nil, err
	}
	head, msg, _ := strings.Cut(raw.out, "\n\n")
	env := []string{}
	for _, line := range strings.Split(head, "\n") {
		key, val, _ := strings.Cut(line, " ")
		if key != "author" && key != "committer" {
			continue
		}
		name, date, ok := splitIdent(val)
		if !ok {
			return "", nil, fmt.Errorf("commit %s has a malformed %s line", messageFrom, key)
		}
		prefix := "GIT_AUTHOR_"
		if key == "committer" {
			prefix = "GIT_COMMITTER_"
		}
		who, email, _ := strings.Cut(strings.TrimSuffix(name, ">"), " <")
		env = append(env, prefix+"NAME="+who, prefix+"EMAIL="+email, prefix+"DATE="+date)
	}
	created, err := r.git(ctx, env, msg, "commit-tree", tree, "-p", onto, "-F", "-")
	if err != nil {
		return "", nil, err
	}
	return strings.TrimSpace(created.out), nil, nil
}

// splitIdent splits "Name <mail> 1700000000 +0000" into "Name <mail>" and "1700000000 +0000".
func splitIdent(s string) (ident, date string, ok bool) {
	i := strings.LastIndex(s, "> ")
	if i < 0 {
		return "", "", false
	}
	return s[:i+1], s[i+2:], true
}
