// Architecture and invariants: docs/design/tillr-document-dependencies-and-question-blockers.md (R-DDQ1, D-DDQ3)
package item

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

// DocumentDependency is one projected whole-document depends-on edge.
type DocumentDependency struct {
	DependentDoc  string `json:"dependent_doc"`
	DependencyDoc string `json:"dependency_doc"`
	LastSeenBlob  string `json:"last_seen_blob"`
}

// DocumentChangeNotice is one advisory notice recorded when a whole-document
// dependency changes substantively on trunk.
type DocumentChangeNotice struct {
	NoticeID       string `json:"notice_id"`
	DependentDoc   string `json:"dependent_doc"`
	DependencyDoc  string `json:"dependency_doc"`
	TrunkSHA       string `json:"trunk_sha"`
	OldBlob        string `json:"old_blob"`
	NewBlob        string `json:"new_blob"`
	Summary        string `json:"summary"`
	CreatedAt      string `json:"created_at"`
	DeliveredRunID string `json:"delivered_run_id,omitempty"`
	AcknowledgedAt string `json:"acknowledged_at,omitempty"`
}

type depEdgeKey struct {
	dependent  string
	dependency string
}

func cleanRepoDocPath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	return path.Clean(filepath.ToSlash(p))
}

func resolveRelativeDocTarget(dependentDoc, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || strings.Contains(raw, "#") {
		return ""
	}
	raw = filepath.ToSlash(raw)
	if strings.HasPrefix(raw, "docs/") {
		return path.Clean(raw)
	}
	return path.Clean(path.Join(path.Dir(dependentDoc), raw))
}

// projectDocumentDependencies projects every whole-document depends-on entry from
// in.Documents into document_dependencies, initializing last_seen_blob from
// git ls-tree HEAD without generating any backfill notices.
func projectDocumentDependencies(ctx context.Context, tx *store.Tx, in SyncInput, index *vantage.VantageIndex) error {
	if index == nil && in.Index != nil {
		index = in.Index
	}

	desired := map[depEdgeKey]bool{}
	syncedDependents := map[string]bool{}
	for _, doc := range in.Documents {
		dependent := cleanRepoDocPath(doc.Path)
		if dependent == "" || dependent == "." {
			continue
		}
		syncedDependents[dependent] = true
		if index != nil {
			deps, err := index.DependsOn(dependent)
			if err != nil {
				return Externalf("index-unreadable: %v", err)
			}
			for _, dep := range deps {
				if strings.TrimSpace(dep.Fragment) != "" {
					continue
				}
				target := cleanRepoDocPath(dep.Target)
				if target == "" || target == "." || target == dependent {
					continue
				}
				desired[depEdgeKey{dependent: dependent, dependency: target}] = true
			}
			continue
		}
		vals, ok := frontmatterValues(doc.Content, "depends-on")
		if !ok {
			continue
		}
		for _, raw := range vals {
			target := resolveRelativeDocTarget(dependent, raw)
			if target == "" || target == "." || target == dependent {
				continue
			}
			desired[depEdgeKey{dependent: dependent, dependency: target}] = true
		}
	}

	existing := map[depEdgeKey]string{}
	rows, err := tx.Reader().Query(`SELECT dependent_doc, dependency_doc, last_seen_blob FROM document_dependencies`)
	if err != nil {
		return Internalf("reading document_dependencies: %v", err)
	}
	for rows.Next() {
		var dep, target, blob string
		if err := rows.Scan(&dep, &target, &blob); err != nil {
			_ = rows.Close()
			return Internalf("scanning document_dependencies: %v", err)
		}
		existing[depEdgeKey{dependent: dep, dependency: target}] = blob
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return Internalf("reading document_dependencies: %v", err)
	}
	_ = rows.Close()

	needBlobs := map[string]bool{}
	for k := range desired {
		if blob, ok := existing[k]; !ok || blob == "" {
			needBlobs[k.dependency] = true
		}
	}

	blobs := map[string]string{}
	if len(needBlobs) > 0 && in.Root != "" {
		paths := make([]string, 0, len(needBlobs))
		for p := range needBlobs {
			paths = append(paths, p)
		}
		sort.Strings(paths)
		if ctx == nil {
			ctx = context.Background()
		}
		blobs = gitLSTreeBlobs(ctx, in.Root, paths)
	}

	fullSync := !in.Partial && len(in.Roadmaps) == 0
	for k := range existing {
		if desired[k] {
			continue
		}
		if fullSync || syncedDependents[k.dependent] {
			if _, err := tx.Exec(`DELETE FROM document_dependencies WHERE dependent_doc = ? AND dependency_doc = ?`, k.dependent, k.dependency); err != nil {
				return Internalf("deleting stale document_dependencies row: %v", err)
			}
		}
	}

	keys := make([]depEdgeKey, 0, len(desired))
	for k := range desired {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].dependent != keys[j].dependent {
			return keys[i].dependent < keys[j].dependent
		}
		return keys[i].dependency < keys[j].dependency
	})
	for _, k := range keys {
		blob := blobs[k.dependency]
		if prevBlob, ok := existing[k]; ok {
			if prevBlob == "" && blob != "" {
				if _, err := tx.Exec(`UPDATE document_dependencies SET last_seen_blob = ? WHERE dependent_doc = ? AND dependency_doc = ?`, blob, k.dependent, k.dependency); err != nil {
					return Internalf("updating document_dependencies blob: %v", err)
				}
			}
			continue
		}
		if _, err := tx.Exec(`INSERT INTO document_dependencies(dependent_doc, dependency_doc, last_seen_blob) VALUES(?, ?, ?) ON CONFLICT(dependent_doc, dependency_doc) DO NOTHING`, k.dependent, k.dependency, blob); err != nil {
			return Internalf("inserting document_dependencies row: %v", err)
		}
	}
	return nil
}

func gitLSTreeBlobs(ctx context.Context, root string, paths []string) map[string]string {
	out := map[string]string{}
	if root == "" || len(paths) == 0 {
		return out
	}
	args := make([]string, 0, 5+len(paths))
	args = append(args, "-C", root, "ls-tree", "-z", "HEAD", "--")
	args = append(args, paths...)
	raw, err := exec.CommandContext(ctx, "git", args...).Output()
	if err != nil {
		return out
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
		out[cleanRepoDocPath(filePath)] = fields[2]
	}
	return out
}

// ListDocumentDependencies returns every projected whole-document dependency row.
func ListDocumentDependencies(r *store.Reader) ([]DocumentDependency, error) {
	rows, err := r.Query(`SELECT dependent_doc, dependency_doc, last_seen_blob FROM document_dependencies ORDER BY dependent_doc, dependency_doc`)
	if err != nil {
		return nil, Internalf("querying document_dependencies: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var out []DocumentDependency
	for rows.Next() {
		var d DocumentDependency
		if err := rows.Scan(&d.DependentDoc, &d.DependencyDoc, &d.LastSeenBlob); err != nil {
			return nil, Internalf("scanning document_dependencies: %v", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("iterating document_dependencies: %v", err)
	}
	return out, nil
}

// DocumentDependenciesByDependency returns all dependents watching dependencyDoc.
func DocumentDependenciesByDependency(r *store.Reader, dependencyDoc string) ([]DocumentDependency, error) {
	dependencyDoc = cleanRepoDocPath(dependencyDoc)
	rows, err := r.Query(`SELECT dependent_doc, dependency_doc, last_seen_blob FROM document_dependencies WHERE dependency_doc = ? ORDER BY dependent_doc`, dependencyDoc)
	if err != nil {
		return nil, Internalf("querying document_dependencies for %s: %v", dependencyDoc, err)
	}
	defer func() { _ = rows.Close() }()
	var out []DocumentDependency
	for rows.Next() {
		var d DocumentDependency
		if err := rows.Scan(&d.DependentDoc, &d.DependencyDoc, &d.LastSeenBlob); err != nil {
			return nil, Internalf("scanning document_dependencies: %v", err)
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("iterating document_dependencies: %v", err)
	}
	return out, nil
}

// UpdateDocumentDependencyLastSeenBlob advances last_seen_blob for one edge.
func UpdateDocumentDependencyLastSeenBlob(tx *store.Tx, dependentDoc, dependencyDoc, lastSeenBlob string) error {
	dependentDoc = cleanRepoDocPath(dependentDoc)
	dependencyDoc = cleanRepoDocPath(dependencyDoc)
	if _, err := tx.Exec(`UPDATE document_dependencies SET last_seen_blob = ? WHERE dependent_doc = ? AND dependency_doc = ?`, lastSeenBlob, dependentDoc, dependencyDoc); err != nil {
		return Internalf("updating last_seen_blob for %s -> %s: %v", dependentDoc, dependencyDoc, err)
	}
	return nil
}

func deterministicNoticeID(dependentDoc, dependencyDoc, newBlob string) string {
	sum := sha256.Sum256([]byte(dependentDoc + "\x00" + dependencyDoc + "\x00" + newBlob))
	return fmt.Sprintf("notice-%x", sum[:8])
}

// RecordDocumentChangeNotice idempotently inserts a document_change_notices row
// keyed on UNIQUE(dependent_doc, dependency_doc, new_blob). On insert, it appends an
// item.dependency-notice event and returns (notice, true, nil); on duplicate, it
// appends no event and returns (existing, false, nil).
func RecordDocumentChangeNotice(tx *store.Tx, n DocumentChangeNotice, at time.Time) (DocumentChangeNotice, bool, error) {
	n.DependentDoc = cleanRepoDocPath(n.DependentDoc)
	n.DependencyDoc = cleanRepoDocPath(n.DependencyDoc)
	if n.DependentDoc == "" || n.DependencyDoc == "" || strings.TrimSpace(n.NewBlob) == "" {
		return DocumentChangeNotice{}, false, Usagef("document change notice requires dependent_doc, dependency_doc, and new_blob")
	}
	if n.NoticeID == "" {
		n.NoticeID = deterministicNoticeID(n.DependentDoc, n.DependencyDoc, n.NewBlob)
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	if n.CreatedAt == "" {
		n.CreatedAt = at.UTC().Format(time.RFC3339Nano)
	}

	res, err := tx.Exec(`INSERT INTO document_change_notices(
  notice_id, dependent_doc, dependency_doc, trunk_sha, old_blob, new_blob, summary, created_at, delivered_run_id, acknowledged_at
) VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(dependent_doc, dependency_doc, new_blob) DO NOTHING`,
		n.NoticeID, n.DependentDoc, n.DependencyDoc, n.TrunkSHA, n.OldBlob, n.NewBlob, n.Summary, n.CreatedAt, n.DeliveredRunID, n.AcknowledgedAt)
	if err != nil {
		return DocumentChangeNotice{}, false, Internalf("inserting document_change_notices: %v", err)
	}
	inserted, err := res.RowsAffected()
	if err != nil {
		return DocumentChangeNotice{}, false, Internalf("checking document_change_notices insert count: %v", err)
	}
	if inserted == 0 {
		var existing DocumentChangeNotice
		if err := tx.Reader().QueryRow(`SELECT notice_id, dependent_doc, dependency_doc, trunk_sha, old_blob, new_blob, summary, created_at, delivered_run_id, acknowledged_at
FROM document_change_notices WHERE dependent_doc = ? AND dependency_doc = ? AND new_blob = ?`,
			n.DependentDoc, n.DependencyDoc, n.NewBlob).Scan(
			&existing.NoticeID, &existing.DependentDoc, &existing.DependencyDoc, &existing.TrunkSHA,
			&existing.OldBlob, &existing.NewBlob, &existing.Summary, &existing.CreatedAt,
			&existing.DeliveredRunID, &existing.AcknowledgedAt,
		); err != nil {
			return DocumentChangeNotice{}, false, Internalf("reading existing document_change_notices row: %v", err)
		}
		return existing, false, nil
	}

	itemID := designItemID(n.DependentDoc)
	payload := map[string]any{
		"notice_id":      n.NoticeID,
		"item_id":        itemID,
		"dependent_doc":  n.DependentDoc,
		"dependency_doc": n.DependencyDoc,
		"trunk_sha":      n.TrunkSHA,
		"old_blob":       n.OldBlob,
		"new_blob":       n.NewBlob,
		"summary":        n.Summary,
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return DocumentChangeNotice{}, false, Internalf("encoding %s payload: %v", DependencyNoticeKind, err)
	}
	if _, err := tx.Append(event.Event{
		Kind:       DependencyNoticeKind,
		ObjectType: "item",
		ObjectID:   &itemID,
		Payload:    body,
		At:         at,
	}); err != nil {
		return DocumentChangeNotice{}, false, Internalf("appending %s event: %v", DependencyNoticeKind, err)
	}
	return n, true, nil
}

// UnacknowledgedNotices returns unacknowledged notices for dependentDoc in creation order.
func UnacknowledgedNotices(r *store.Reader, dependentDoc string) ([]DocumentChangeNotice, error) {
	dependentDoc = cleanRepoDocPath(dependentDoc)
	rows, err := r.Query(`SELECT notice_id, dependent_doc, dependency_doc, trunk_sha, old_blob, new_blob, summary, created_at, delivered_run_id, acknowledged_at
FROM document_change_notices WHERE dependent_doc = ? AND acknowledged_at = '' ORDER BY created_at, notice_id`, dependentDoc)
	if err != nil {
		return nil, Internalf("querying unacknowledged notices for %s: %v", dependentDoc, err)
	}
	defer func() { _ = rows.Close() }()
	return scanNoticeRows(rows)
}

// AllUnacknowledgedNotices returns all unacknowledged notices across all documents.
func AllUnacknowledgedNotices(r *store.Reader) ([]DocumentChangeNotice, error) {
	rows, err := r.Query(`SELECT notice_id, dependent_doc, dependency_doc, trunk_sha, old_blob, new_blob, summary, created_at, delivered_run_id, acknowledged_at
FROM document_change_notices WHERE acknowledged_at = '' ORDER BY dependent_doc, created_at, notice_id`)
	if err != nil {
		return nil, Internalf("querying all unacknowledged notices: %v", err)
	}
	defer func() { _ = rows.Close() }()
	return scanNoticeRows(rows)
}

func scanNoticeRows(rows interface {
	Next() bool
	Scan(...any) error
	Err() error
}) ([]DocumentChangeNotice, error) {
	var out []DocumentChangeNotice
	for rows.Next() {
		var n DocumentChangeNotice
		if err := rows.Scan(
			&n.NoticeID, &n.DependentDoc, &n.DependencyDoc, &n.TrunkSHA,
			&n.OldBlob, &n.NewBlob, &n.Summary, &n.CreatedAt,
			&n.DeliveredRunID, &n.AcknowledgedAt,
		); err != nil {
			return nil, Internalf("scanning document_change_notices: %v", err)
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("iterating document_change_notices: %v", err)
	}
	return out, nil
}

// MarkNoticesDelivered stamps delivered_run_id on the named notices.
func MarkNoticesDelivered(tx *store.Tx, noticeIDs []string, runID string) error {
	for _, id := range noticeIDs {
		if id == "" {
			continue
		}
		if _, err := tx.Exec(`UPDATE document_change_notices SET delivered_run_id = ? WHERE notice_id = ?`, runID, id); err != nil {
			return Internalf("marking notice %s delivered: %v", id, err)
		}
	}
	return nil
}

// AcknowledgeNotices stamps acknowledged_at on the named notices.
func AcknowledgeNotices(tx *store.Tx, noticeIDs []string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	stamp := at.UTC().Format(time.RFC3339Nano)
	for _, id := range noticeIDs {
		if id == "" {
			continue
		}
		if _, err := tx.Exec(`UPDATE document_change_notices SET acknowledged_at = ? WHERE notice_id = ? AND acknowledged_at = ''`, stamp, id); err != nil {
			return Internalf("acknowledging notice %s: %v", id, err)
		}
	}
	return nil
}

// AcknowledgeNoticesForRun stamps acknowledged_at on all unacknowledged notices
// delivered to runID for dependentDoc.
func AcknowledgeNoticesForRun(tx *store.Tx, dependentDoc, runID string, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	dependentDoc = cleanRepoDocPath(dependentDoc)
	stamp := at.UTC().Format(time.RFC3339Nano)
	if _, err := tx.Exec(`UPDATE document_change_notices SET acknowledged_at = ? WHERE dependent_doc = ? AND delivered_run_id = ? AND acknowledged_at = ''`, stamp, dependentDoc, runID); err != nil {
		return Internalf("acknowledging notices for %s run %s: %v", dependentDoc, runID, err)
	}
	return nil
}

var (
	frontmatterStampKey = regexp.MustCompile(`(?i)^\s*(updated|stage-since)\s*:`)
	statusLinePrefix    = regexp.MustCompile(`^\s*\*\*Status:\*\*`)
	isoDatePattern      = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}\b`)
)

// IsSubstantiveDocumentDiff reports whether oldContent and newContent differ in
// anything other than whitespace (git diff -w equivalent) or frontmatter
// updated:/stage-since: and **Status:** date-only stamps.
func IsSubstantiveDocumentDiff(oldContent, newContent []byte) bool {
	return normalizeForSubstance(oldContent) != normalizeForSubstance(newContent)
}

func normalizeForSubstance(content []byte) string {
	s := strings.ReplaceAll(string(content), "\r\n", "\n")
	lines := strings.Split(s, "\n")
	inFrontmatter := len(lines) > 0 && strings.TrimSpace(lines[0]) == "---"
	var out []string
	for i, line := range lines {
		if inFrontmatter {
			if i > 0 && strings.TrimSpace(line) == "---" {
				inFrontmatter = false
			} else if i > 0 && frontmatterStampKey.MatchString(line) {
				continue
			}
		} else if statusLinePrefix.MatchString(line) {
			line = isoDatePattern.ReplaceAllString(line, "<DATE>")
		}
		compact := strings.Map(func(r rune) rune {
			if r == ' ' || r == '\t' {
				return -1
			}
			return r
		}, line)
		if compact == "" {
			continue
		}
		out = append(out, compact)
	}
	return strings.Join(out, "\n")
}

// IsSubstantiveGitBlobDiff checks git diff -w between oldBlob and newBlob in root,
// then filters out frontmatter updated:/stage-since: and **Status:** date-only stamp edits.
func IsSubstantiveGitBlobDiff(ctx context.Context, root, oldBlob, newBlob string) (bool, error) {
	if oldBlob == newBlob {
		return false, nil
	}
	if oldBlob == "" || newBlob == "" {
		return true, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	err := exec.CommandContext(ctx, "git", "-C", root, "diff", "-w", "--quiet", oldBlob, newBlob).Run()
	if err == nil {
		return false, nil
	}
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
		return false, Externalf("git diff -w %s %s: %v", oldBlob, newBlob, err)
	}
	oldBytes, err := exec.CommandContext(ctx, "git", "-C", root, "cat-file", "blob", oldBlob).Output()
	if err != nil {
		return false, Externalf("git cat-file blob %s: %v", oldBlob, err)
	}
	newBytes, err := exec.CommandContext(ctx, "git", "-C", root, "cat-file", "blob", newBlob).Output()
	if err != nil {
		return false, Externalf("git cat-file blob %s: %v", newBlob, err)
	}
	return IsSubstantiveDocumentDiff(oldBytes, newBytes), nil
}
