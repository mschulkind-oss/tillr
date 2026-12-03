// Architecture and invariants: docs/design/tillr-document-dependencies-and-question-blockers.md (R-DDQ1, D-DDQ3, OQ-DDQ1)
package depnotice

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

var (
	headingLinePattern = regexp.MustCompile(`^[+-]\s*(#{1,6}\s+.+)$`)
	docIDPattern       = regexp.MustCompile(`\b(?:OQ|Q|D|R)-[A-Z0-9][A-Z0-9-]*\b`)
)

type blobTransition struct {
	dependencyDoc string
	oldBlob       string
	newBlob       string
}

type transitionResult struct {
	substantive bool
	summary     string
}

// HandleTrunkAdvance runs one git diff-tree -r --name-only between trunkBefore and
// trunkAfter, inspects only paths present in document_dependencies.dependency_doc,
// advances last_seen_blob, and inserts deduplicated document_change_notices rows for
// substantive changes. It returns the number of newly inserted notices.
func HandleTrunkAdvance(ctx context.Context, root, storePath, trunkBefore, trunkAfter string, at time.Time) (int, error) {
	if root == "" || storePath == "" || trunkBefore == "" || trunkAfter == "" || trunkBefore == trunkAfter {
		return 0, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}

	changedPaths, err := gitDiffTreeNames(ctx, root, trunkBefore, trunkAfter)
	if err != nil {
		return 0, err
	}
	if len(changedPaths) == 0 {
		return 0, nil
	}
	changedSet := make(map[string]bool, len(changedPaths))
	for _, p := range changedPaths {
		changedSet[p] = true
	}

	db, err := store.Open(ctx, storePath, true)
	if err != nil {
		return 0, err
	}
	defer db.Close()

	var deps []item.DocumentDependency
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		var rErr error
		deps, rErr = item.ListDocumentDependencies(r)
		return rErr
	}); err != nil {
		return 0, err
	}
	if len(deps) == 0 {
		return 0, nil
	}

	var matched []item.DocumentDependency
	matchedDocsMap := map[string]bool{}
	for _, dep := range deps {
		if changedSet[dep.DependencyDoc] {
			matched = append(matched, dep)
			matchedDocsMap[dep.DependencyDoc] = true
		}
	}
	if len(matched) == 0 {
		return 0, nil
	}

	matchedDocs := make([]string, 0, len(matchedDocsMap))
	for doc := range matchedDocsMap {
		matchedDocs = append(matchedDocs, doc)
	}
	sort.Strings(matchedDocs)

	newBlobs, err := gitLSTreeBlobsAt(ctx, root, trunkAfter, matchedDocs)
	if err != nil {
		return 0, err
	}

	transitions := map[blobTransition]transitionResult{}
	for _, dep := range matched {
		newBlob := newBlobs[dep.DependencyDoc]
		if newBlob == "" || newBlob == dep.LastSeenBlob {
			continue
		}
		key := blobTransition{
			dependencyDoc: dep.DependencyDoc,
			oldBlob:       dep.LastSeenBlob,
			newBlob:       newBlob,
		}
		if _, done := transitions[key]; done {
			continue
		}
		substantive, err := item.IsSubstantiveGitBlobDiff(ctx, root, dep.LastSeenBlob, newBlob)
		if err != nil {
			return 0, err
		}
		var summary string
		if substantive {
			summary = buildNoticeSummary(ctx, root, dep.DependencyDoc, dep.LastSeenBlob, newBlob)
		}
		transitions[key] = transitionResult{substantive: substantive, summary: summary}
	}

	if len(transitions) == 0 {
		return 0, nil
	}

	insertedCount := 0
	if err := db.WriteTx(ctx, func(tx *store.Tx) error {
		for _, dep := range matched {
			newBlob := newBlobs[dep.DependencyDoc]
			if newBlob == "" || newBlob == dep.LastSeenBlob {
				continue
			}
			key := blobTransition{
				dependencyDoc: dep.DependencyDoc,
				oldBlob:       dep.LastSeenBlob,
				newBlob:       newBlob,
			}
			res := transitions[key]
			if err := item.UpdateDocumentDependencyLastSeenBlob(tx, dep.DependentDoc, dep.DependencyDoc, newBlob); err != nil {
				return err
			}
			if !res.substantive {
				continue
			}
			_, inserted, err := item.RecordDocumentChangeNotice(tx, item.DocumentChangeNotice{
				DependentDoc:  dep.DependentDoc,
				DependencyDoc: dep.DependencyDoc,
				TrunkSHA:      trunkAfter,
				OldBlob:       dep.LastSeenBlob,
				NewBlob:       newBlob,
				Summary:       res.summary,
			}, at)
			if err != nil {
				return err
			}
			if inserted {
				insertedCount++
			}
		}
		return nil
	}); err != nil {
		return 0, err
	}
	return insertedCount, nil
}

// StageBriefSection reads unacknowledged notices for dependentDoc and returns the
// markdown section to append to a design/plan brief along with the notice IDs.
func StageBriefSection(ctx context.Context, storePath, dependentDoc string) (string, []string, error) {
	if storePath == "" || strings.TrimSpace(dependentDoc) == "" {
		return "", nil, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return "", nil, err
	}
	defer db.Close()

	var notices []item.DocumentChangeNotice
	if err := db.ReadTx(ctx, func(r *store.Reader) error {
		var rErr error
		notices, rErr = item.UnacknowledgedNotices(r, dependentDoc)
		return rErr
	}); err != nil {
		return "", nil, err
	}
	if len(notices) == 0 {
		return "", nil, nil
	}

	ids := make([]string, 0, len(notices))
	for _, n := range notices {
		ids = append(ids, n.NoticeID)
	}
	return FormatBriefSection(dependentDoc, notices), ids, nil
}

// FormatBriefSection renders the "## Dependency documents changed on trunk" section
// for a list of unacknowledged notices.
func FormatBriefSection(dependentDoc string, notices []item.DocumentChangeNotice) string {
	if len(notices) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n## Dependency documents changed on trunk\n\n")
	for _, n := range notices {
		shortSHA := n.TrunkSHA
		if len(shortSHA) > 12 {
			shortSHA = shortSHA[:12]
		}
		date := n.CreatedAt
		if len(date) >= 10 {
			date = date[:10]
		}
		shaLabel := shortSHA
		if n.TrunkSHA != "" && n.TrunkSHA != shortSHA {
			shaLabel = fmt.Sprintf("%s (`%s`)", shortSHA, n.TrunkSHA)
		}
		if date != "" {
			fmt.Fprintf(&b, "- **`%s`** at %s (%s): %s\n", n.DependencyDoc, shaLabel, date, n.Summary)
		} else {
			fmt.Fprintf(&b, "- **`%s`** at %s: %s\n", n.DependencyDoc, shaLabel, n.Summary)
		}
		fmt.Fprintf(&b, "  Review whether `%s` requires adjustment after this change to `%s`. Settle any disagreement directly with `%s`'s designer; this notice is advisory and does not hold the queue.\n", dependentDoc, n.DependencyDoc, n.DependencyDoc)
	}
	return b.String()
}

// MarkDelivered stamps delivered_run_id on the given notices.
func MarkDelivered(ctx context.Context, storePath string, noticeIDs []string, runID string) error {
	if storePath == "" || len(noticeIDs) == 0 || runID == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	db, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.WriteTx(ctx, func(tx *store.Tx) error {
		return item.MarkNoticesDelivered(tx, noticeIDs, runID)
	})
}

// AcknowledgeForRun stamps acknowledged_at on unacknowledged notices delivered to runID
// for dependentDoc.
func AcknowledgeForRun(ctx context.Context, storePath, dependentDoc, runID string, at time.Time) error {
	if storePath == "" || strings.TrimSpace(dependentDoc) == "" || runID == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	db, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.WriteTx(ctx, func(tx *store.Tx) error {
		return item.AcknowledgeNoticesForRun(tx, dependentDoc, runID, at)
	})
}

func cleanRepoPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return path.Clean(filepath.ToSlash(p))
}

func gitDiffTreeNames(ctx context.Context, root, trunkBefore, trunkAfter string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", root, "diff-tree", "-r", "--name-only", "-z", trunkBefore, trunkAfter)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git diff-tree %s %s: %w", trunkBefore, trunkAfter, err)
	}
	var paths []string
	for _, raw := range bytes.Split(out, []byte{0}) {
		p := cleanRepoPath(string(raw))
		if p != "" && p != "." {
			paths = append(paths, p)
		}
	}
	return paths, nil
}

func gitLSTreeBlobsAt(ctx context.Context, root, treeish string, paths []string) (map[string]string, error) {
	out := map[string]string{}
	if len(paths) == 0 {
		return out, nil
	}
	args := make([]string, 0, 5+len(paths))
	args = append(args, "-C", root, "ls-tree", "-z", treeish, "--")
	args = append(args, paths...)
	raw, err := exec.CommandContext(ctx, "git", args...).Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-tree %s: %w", treeish, err)
	}
	for _, entry := range bytes.Split(raw, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		meta, filePath, ok := strings.Cut(string(entry), "\t")
		if !ok {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) < 3 || fields[1] != "blob" {
			continue
		}
		out[cleanRepoPath(filePath)] = fields[2]
	}
	return out, nil
}

func buildNoticeSummary(ctx context.Context, root, dependencyDoc, oldBlob, newBlob string) string {
	if oldBlob == "" {
		return fmt.Sprintf("diffstat: new dependency document %s", dependencyDoc)
	}

	diffstat := ""
	if statOut, err := exec.CommandContext(ctx, "git", "-C", root, "diff", "--stat", oldBlob, newBlob).Output(); err == nil {
		lines := strings.Split(strings.TrimSpace(string(statOut)), "\n")
		if len(lines) > 0 {
			diffstat = strings.TrimSpace(lines[len(lines)-1])
		}
	}

	var headings []string
	var ids []string
	seenHeading := map[string]bool{}
	seenID := map[string]bool{}
	addHeading := func(h string) {
		h = strings.TrimSpace(h)
		if h != "" && !seenHeading[h] {
			seenHeading[h] = true
			headings = append(headings, h)
		}
	}
	addID := func(id string) {
		if id != "" && !seenID[id] {
			seenID[id] = true
			ids = append(ids, id)
		}
	}

	if diffOut, err := exec.CommandContext(ctx, "git", "-C", root, "diff", "-U0", oldBlob, newBlob).Output(); err == nil {
		for _, line := range strings.Split(string(diffOut), "\n") {
			if strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") {
				continue
			}
			if strings.HasPrefix(line, "@@") {
				if idx := strings.Index(line[2:], "@@"); idx >= 0 {
					ctxHeading := strings.TrimSpace(line[2+idx+2:])
					if strings.HasPrefix(ctxHeading, "#") {
						addHeading(ctxHeading)
					}
				}
				continue
			}
			if !strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "-") {
				continue
			}
			if m := headingLinePattern.FindStringSubmatch(line); len(m) == 2 {
				addHeading(m[1])
			}
			for _, id := range docIDPattern.FindAllString(line, -1) {
				addID(id)
			}
		}
	}

	var parts []string
	if diffstat != "" {
		parts = append(parts, "diffstat: "+diffstat)
	} else {
		parts = append(parts, "diffstat: modified")
	}
	if len(headings) > 0 {
		parts = append(parts, "headings: "+strings.Join(headings, ", "))
	}
	if len(ids) > 0 {
		parts = append(parts, "ids: "+strings.Join(ids, ", "))
	}
	return strings.Join(parts, "; ")
}
