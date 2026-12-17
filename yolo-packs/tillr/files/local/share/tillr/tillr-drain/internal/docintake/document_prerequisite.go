package docintake

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/docshare"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/docquestions"
	"github.com/mschulkind-oss/tillr/store"
)

// ReasonTriageNoBlock is a prerequisite of the document-fed Git landing workflow,
// not of the queue: an undeclared request must be shaped before it can be built.
const ReasonTriageNoBlock = "triage-no-block"

func NeedsDesignIndex(r *store.Reader, root string, proseRewrite *bool) (bool, error) {
	if root == "" {
		return false, nil
	}
	docs, err := docshare.ReadQueue(root)
	if err != nil {
		return false, err
	}
	return item.NeedsDesignIndex(r, item.SyncInput{Root: root, Documents: docs, ProseRewrite: proseRewrite})
}

// DocumentPrerequisitesForItems computes DocumentPrerequisites scoped to itemIDs,
// avoiding a full item.Sync when none of itemIDs has an active rewrite item.
func DocumentPrerequisitesForItems(r *store.Reader, root string, proseRewrite *bool, questions QuestionSource, isGenerated func(string) bool, itemIDs []string) (map[string]bool, map[string]string, map[string]string, error) {
	missing := map[string]bool{}
	rewrites := map[string]string{}
	owners := map[string]string{}
	if root == "" || len(itemIDs) == 0 {
		return missing, rewrites, owners, nil
	}
	// If any scoped item is a prose rewrite item or has an unlanded rewrite sibling,
	// run the full DocumentPrerequisites check so prose rewrite findings stay exact.
	needFull := false
	rewriteIDs := make([]string, 0, len(itemIDs))
	for _, id := range itemIDs {
		if item.ProseRewriteOriginal(id) != "" {
			needFull = true
			break
		}
		if !item.IsCommentItem(id) {
			rewriteIDs = append(rewriteIDs, "rewrite-"+id)
		}
	}
	if !needFull && len(rewriteIDs) > 0 {
		const chunk = 400
		for start := 0; start < len(rewriteIDs) && !needFull; start += chunk {
			end := start + chunk
			if end > len(rewriteIDs) {
				end = len(rewriteIDs)
			}
			batch := rewriteIDs[start:end]
			args := make([]any, 0, len(batch)+1)
			for _, id := range batch {
				args = append(args, id)
			}
			args = append(args, drainmodel.StateLanded)
			ph := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
			var exists bool
			if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM items WHERE item_id IN (`+ph+`) AND state != ?)`, args...).Scan(&exists); err != nil {
				return nil, nil, nil, err
			}
			if exists {
				needFull = true
			}
		}
	}
	if needFull {
		return DocumentPrerequisites(r, root, proseRewrite, questions, isGenerated)
	}
	candidates := make([]string, 0, len(itemIDs))
	for _, id := range itemIDs {
		if isGenerated(id) || strings.HasPrefix(id, "item-design-") || item.IsCommentItem(id) {
			continue
		}
		candidates = append(candidates, id)
	}
	if len(candidates) == 0 {
		return missing, rewrites, owners, nil
	}
	docs, err := docshare.ReadQueue(root)
	if err != nil {
		return nil, nil, nil, err
	}
	fed, unsharedIDs, err := item.UnsharedOpenIDsForItems(r, docs, candidates)
	if err != nil {
		return nil, nil, nil, err
	}
	if fed {
		for _, id := range unsharedIDs {
			intake, err := ReadIdeaIntake(r, id)
			if err != nil {
				return nil, nil, nil, err
			}
			if intake == nil {
				missing[id] = true
			}
		}
	}
	return missing, rewrites, owners, nil
}

func DocumentPrerequisites(r *store.Reader, root string, proseRewrite *bool, questions QuestionSource, isGenerated func(string) bool) (map[string]bool, map[string]string, map[string]string, error) {
	missing := map[string]bool{}
	rewrites := map[string]string{}
	owners := map[string]string{}
	if root == "" {
		return missing, rewrites, owners, nil
	}
	docs, err := docshare.ReadQueue(root)
	if err != nil {
		return nil, nil, nil, err
	}
	in := item.SyncInput{Root: root, Documents: docs, ProseRewrite: proseRewrite, SkipPlacements: true}
	switch source := questions.(type) {
	case *VantageQuestions:
		if source != nil {
			in.QuestionsCmd = source.Command
			if idx, ok := source.LoadedIndex(); ok {
				in.Index = &idx
			} else if needed, err := item.NeedsDesignIndex(r, in); err == nil && needed {
				_, _ = source.Done("")
				if idx, ok := source.LoadedIndex(); ok {
					in.Index = &idx
				}
			}
		}
	case *SavedVantageQuestions:
		if source != nil {
			in.QuestionsCmd = source.Command()
			if idx, ok := source.LoadedIndex(); ok {
				in.Index = &idx
			} else if needed, err := item.NeedsDesignIndex(r, in); err == nil && needed {
				_, _ = source.Done("")
				if idx, ok := source.LoadedIndex(); ok {
					in.Index = &idx
				}
			}
		}
	case *docquestions.TreeQuestions:
		if source != nil {
			if idx, ok := source.LoadedIndex(); ok {
				in.Index = &idx
			} else if needed, err := item.NeedsDesignIndex(r, in); err == nil && needed {
				_, _ = source.Done("")
				if idx, ok := source.LoadedIndex(); ok {
					in.Index = &idx
				}
			}
		}
	}
	report, err := item.Sync(context.Background(), r, nil, in)
	if err != nil {
		return nil, nil, nil, err
	}
	if report.DocumentFed {
		for _, id := range report.UnsharedOpenIDs {
			// A generated item (isGenerated) is filed by the loop or produced by sync,
			// not requested by anyone: its brief is its criteria, and it has no block of its
			// own to declare it in. Triage would send it to the owner for a document it can
			// never have.
			if isGenerated(id) || strings.HasPrefix(id, "item-design-") || item.IsCommentItem(id) {
				continue
			}
			intake, err := ReadIdeaIntake(r, id)
			if err != nil {
				return nil, nil, nil, err
			}
			// Saved ideas deliberately have no block: their turn creates new items,
			// rather than triaging a declaration of the idea itself.
			if intake == nil {
				missing[id] = true
			}
		}
	}
	for id, notes := range item.ProseRewriteFindings(report) {
		if item.IsCommentItem(id) {
			continue
		}
		var state string
		rewrite := "rewrite-" + id
		err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, rewrite).Scan(&state)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, nil, nil, err
		}
		if state != drainmodel.StateLanded {
			rewrites[id] = rewrite
			for _, note := range notes {
				if strings.HasPrefix(note.Message, "criteria-count:") {
					owners[rewrite] = ReasonProseCriteriaCount + ": the original has more than eight criteria; preserving them cannot pass the guide. The owner must reconcile the original criteria before a rewrite can run."
				}
			}
		}
	}
	return missing, rewrites, owners, nil
}

func DocumentPrerequisitesFromInputs(root string, syncState item.SyncStoreState, intakes map[string]IdeaIntakeResult, itemStates map[string]string, isGenerated func(string) bool) (map[string]bool, map[string]string, map[string]string, error) {
	if root == "" {
		return map[string]bool{}, map[string]string{}, map[string]string{}, nil
	}
	docs, err := docshare.ReadQueue(root)
	if err != nil {
		return nil, nil, nil, err
	}
	return DocumentPrerequisitesFromInputsWithDocs(root, docs, syncState, intakes, itemStates, isGenerated)
}

func DocumentPrerequisitesFromInputsWithDocs(root string, docs []item.SyncDocument, syncState item.SyncStoreState, intakes map[string]IdeaIntakeResult, itemStates map[string]string, isGenerated func(string) bool) (map[string]bool, map[string]string, map[string]string, error) {
	missing := map[string]bool{}
	rewrites := map[string]string{}
	owners := map[string]string{}
	if root == "" {
		return missing, rewrites, owners, nil
	}
	fed, unsharedOpenIDs, proseFindings, err := item.CheckDocumentSharing(syncState, root, docs)
	if err != nil {
		return nil, nil, nil, err
	}
	if fed {
		for _, id := range unsharedOpenIDs {
			if isGenerated(id) || strings.HasPrefix(id, "item-design-") || item.IsCommentItem(id) {
				continue
			}
			res := intakes[id]
			if res.Err != nil {
				return nil, nil, nil, res.Err
			}
			if res.Intake == nil {
				missing[id] = true
			}
		}
	}
	for id, notes := range proseFindings {
		if item.IsCommentItem(id) {
			continue
		}
		rewrite := "rewrite-" + id
		state, exists := itemStates[rewrite]
		if !exists {
			continue
		}
		if state != drainmodel.StateLanded {
			rewrites[id] = rewrite
			for _, note := range notes {
				if strings.HasPrefix(note.Message, "criteria-count:") {
					owners[rewrite] = ReasonProseCriteriaCount + ": the original has more than eight criteria; preserving them cannot pass the guide. The owner must reconcile the original criteria before a rewrite can run."
				}
			}
		}
	}
	return missing, rewrites, owners, nil
}

// RequestVersion reads only the request's three fields, never its execution state.
// The criteria order is stable; neither a rank edit nor a disposition grants a run.
func RequestVersion(r *store.Reader, id string) (string, string, error) {
	fields, err := runhistory.ReadStoredBlockFields(r, id)
	if err != nil {
		return "", "", err
	}
	return RequestVersionFromStored(fields)
}

func RequestVersionFromStored(fields runhistory.StoredBlockFields) (string, string, error) {
	raw, err := json.Marshal([]any{fields.Title, fields.BodyRef, fields.Criteria})
	if err != nil {
		return "", "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), fields.BodyRef, nil
}

func TriageDocument(ref string) string {
	file, _, _ := strings.Cut(ref, "#")
	clean := path.Clean(file)
	if file == "" || strings.Contains(file, "\\") || path.IsAbs(file) || clean == ".." || strings.HasPrefix(clean, "../") || !strings.HasPrefix(clean, "docs/") || !strings.HasSuffix(clean, ".md") {
		return ""
	}
	return clean
}

func TriageTask(itemID, title, bodyRef, seat, workflow string) string {
	return fmt.Sprintf(`Triage this stored request; do not build it yet.

Title: %s
Body reference: %s
Stored seat: %s; workflow: %s. Preserve this routing in the block unless shaping the request requires a different next step.
The criteria below are the stored request, not acceptance of its wording.

Produce exactly one of these three results:
1. Write a ready item block for %s in the referenced document. Keep the same id; you may tidy the wording and shape rough text into designable work in this run. Commit it for landing through the gate like any design change.
2. If the request is too thin to shape, declare that same item and write a numbered question to the owner in the same document, saying exactly what is missing. It will wait on question-open after landing.
3. Report that this request duplicates a named item or is already done, explaining the evidence. Commit nothing for this result; the report goes to an owner conflict.

Follow the prose guide at .agents/skills/tillr-prose-style/SKILL.md. Its ready-item shape requires an imperative heading of at most twelve words, a paragraph explaining why before the directive, valid allowed paths, item-id dependencies, one to eight nonempty criteria, and the current prose="2" mark. Read the guide before writing. The loop refuses every sync finding or warning on your block, including prose-unmarked and prose-shape. Do not implement the original request.`, title, bodyRef, seat, workflow, itemID)
}

// ValidateTriage reads the pinned candidate's tracked documents rather than the
// mutable lane tree. Use the same sync parser, including cross-document checks.
func ValidateTriage(ctx context.Context, storePath, itemID, bodyRef, worktree, headSHA string, now time.Time, git Git) (string, error) {
	names, err := git(ctx, worktree, "ls-tree", "-r", "-z", "--name-only", headSHA, "--", "docs")
	if err != nil {
		return "", err
	}
	docs := []item.SyncDocument{}
	file := TriageDocument(bodyRef)
	seen := false
	for _, name := range strings.Split(names, "\x00") {
		if !strings.HasSuffix(name, ".md") {
			continue
		}
		raw, err := git(ctx, worktree, "show", headSHA+":"+name)
		if err != nil {
			return "", err
		}
		docs = append(docs, item.SyncDocument{Path: name, Content: []byte(raw)})
		if name == file {
			seen = item.DefinitionBlockExists(name, itemID, []byte(raw))
		}
	}
	if !seen {
		return "triage-no-block: candidate does not declare the requested item in " + file, nil
	}
	r, err := store.Open(ctx, storePath, true)
	if err != nil {
		return "", err
	}
	defer r.Close()
	detail := ""
	err = r.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec("SAVEPOINT triage_admission"); err != nil {
			return err
		}
		// Run the real writer validation, including dependency cycles, then roll
		// every materialized row and event back before leaving this transaction.
		report, err := item.Sync(ctx, tx.Reader(), tx, item.SyncInput{Root: worktree, Documents: docs, At: now.UTC()})
		if err != nil {
			return err
		}
		for kind, notes := range [][]item.SyncNote{report.Findings, report.Warnings, report.Frozen} {
			for _, n := range notes {
				if n.ItemID == itemID || (n.File == file && (n.ItemID == "" || kind != 1)) {
					detail += n.Rule + ": " + n.Message + "\n"
				}
			}
		}
		if _, err := tx.Exec("ROLLBACK TO SAVEPOINT triage_admission"); err != nil {
			return err
		}
		_, err = tx.Exec("RELEASE SAVEPOINT triage_admission")
		return err
	})
	return strings.TrimSpace(detail), err
}
