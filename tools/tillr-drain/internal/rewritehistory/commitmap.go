package rewritehistory

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
)

// Evidence names how a commit was resolved onto the rewritten trunk.
const (
	EvidenceMapped   = "rewrite-history:mapped"
	EvidencePruned   = "rewrite-history:pruned-to-ancestor"
	EvidenceRootless = "rewrite-history:pruned-root"
)

// CommitMap is the old-to-new commit pairs of a rewrite. A new value of all zeros means the
// commit was pruned before any surviving commit.
type CommitMap struct {
	pairs map[string]string
	order []string
}

// ParseCommitMap reads whitespace-separated `<old> <new>` lines, skipping the optional
// `old new` header and blank lines. A repeated old commit with a different new one is an error.
func ParseCommitMap(r io.Reader) (*CommitMap, error) {
	m := &CommitMap{pairs: map[string]string{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	n := 0
	for sc.Scan() {
		n++
		f := strings.Fields(sc.Text())
		if len(f) == 0 {
			continue
		}
		if len(f) == 2 && f[0] == "old" && f[1] == "new" {
			continue
		}
		if len(f) != 2 || !isOID(f[0]) || !isOID(f[1]) {
			return nil, fmt.Errorf("commit map line %d: want `<old-sha> <new-sha>`, got %q", n, sc.Text())
		}
		if prev, ok := m.pairs[f[0]]; ok {
			if prev != f[1] {
				return nil, fmt.Errorf("commit map line %d: %s maps to both %s and %s", n, f[0], prev, f[1])
			}
			continue
		}
		m.pairs[f[0]] = f[1]
		m.order = append(m.order, f[0])
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return m, nil
}

// Len is the number of distinct old commits.
func (m *CommitMap) Len() int { return len(m.pairs) }

// Olds lists the old commits in file order.
func (m *CommitMap) Olds() []string { return append([]string(nil), m.order...) }

// Lookup returns the direct mapping of old. ok is false when old is absent; a pruned commit
// is present with pruned true and an empty new.
func (m *CommitMap) Lookup(old string) (newSHA string, pruned, ok bool) {
	v, ok := m.pairs[old]
	if !ok {
		return "", false, false
	}
	if isZero(v) {
		return "", true, true
	}
	return v, false, true
}

// Resolve returns the commit on the rewritten trunk that stands for old. A pruned commit
// resolves to the replacement of its nearest mapped first-parent ancestor; when none
// survives (a pruned root) the result is empty with EvidenceRootless. parentOf returns a
// commit's first parent, or "" at a root.
func (m *CommitMap) Resolve(ctx context.Context, parentOf func(context.Context, string) (string, error), old string) (string, string, error) {
	cur, pruned := old, false
	for i := 0; ; i++ {
		newSHA, wasPruned, ok := m.Lookup(cur)
		switch {
		case ok && !wasPruned:
			if pruned {
				return newSHA, EvidencePruned, nil
			}
			return newSHA, EvidenceMapped, nil
		case !ok && !wasPruned && cur == old:
			return "", "", fmt.Errorf("commit %s is not in the commit map", old)
		}
		pruned = true
		parent, err := parentOf(ctx, cur)
		if err != nil {
			return "", "", err
		}
		if parent == "" {
			return "", EvidenceRootless, nil
		}
		cur = parent
		if _, _, ok := m.Lookup(cur); !ok {
			return "", "", fmt.Errorf("pruned ancestor %s of %s is not in the commit map", cur, old)
		}
	}
}

func isOID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func isZero(s string) bool { return strings.Trim(s, "0") == "" }
