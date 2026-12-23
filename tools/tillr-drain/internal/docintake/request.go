package docintake

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr-item/requestmeta"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// Git runs one git command in dir and answers its output.
type Git func(ctx context.Context, dir string, args ...string) (string, error)

// A filed request (`tillr item request`) is an item whose whole statement is the words the
// store holds for it: it has no document block, and its work must not give it one. Staging
// hands every node and the judge those words verbatim, and the candidate check below
// refuses a change that adds, edits or removes an item block.

// RequestBlockRefusal prefixes the refusal detail of a request candidate that touched an
// item block. The refusal is a fence refusal, so it returns to the same session.
const RequestBlockRefusal = "request-item-block"

// RequestRoadmapRefusal prefixes the refusal detail of a Principle-Zero-promoted feature
// request whose candidate did not attach the work to a repository roadmap milestone.
const RequestRoadmapRefusal = "request-roadmap-missing"

// RequestWordsSuffix is the byte-counted suffix the adapter's preflight excludes from its
// template checks (backends/preflight.sh), the same form a saved idea's words use.
func RequestWordsSuffix(words []byte) string {
	return fmt.Sprintf("\n## Saved request words (verbatim; %d bytes)\n%s", len(words), words)
}

// RequestWordsFor answers a filed request's words, or nil for any other item. It opens the
// store read-only: staging writes no store row.
func RequestWordsFor(ctx context.Context, path, id string) ([]byte, error) {
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	var words []byte
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		words, err = item.RequestWords(r, id)
		return err
	})
	return words, err
}

// RequestTask is a request's statement of the work in its brief.
func RequestTask(title string) string {
	return title + `

This item was filed from the command line as a request: it has no document block, and the owner's words are its whole statement. They follow at the very end of this brief in a byte-counted section; every byte after that section's heading, through the end of the file, is the saved text. Do what they ask — change what the work needs, and nothing else — on this node's part of the workflow.

Do not add, edit or remove a ` + "`<!-- tillr: item … -->`" + ` comment in any document, and do not depend on one: this item finishes without a block, and the loop refuses a candidate that touches one. Where the words leave a decision only the owner can make, do not guess: end blocked, naming the owner, with the question and its options.`
}

// PromotedFeatureRequestTask is the statement of work for a filed request that was
// promoted by Principle Zero onto the design path. Roadmap placement is asked for only
// when roadmaps are configured; without them the design turn is the design document and
// its companion plan alone.
func PromotedFeatureRequestTask(title string, roadmaps []string) string {
	var steps []string
	if len(roadmaps) > 0 {
		steps = append(steps, "Place this work onto the repository roadmap ("+strings.Join(roadmaps, ", ")+") under an appropriate milestone heading (or create one if warranted) rather than leaving it as an unmilestoned orphan.")
		steps = append(steps, "Create or link a design document (`docs/design/<slug>.md` with YAML frontmatter) and a companion build plan (`docs/design/<slug>-plan.md`) routed from that roadmap milestone, so that clearing `.tillr/state.db` and running `tillr-item sync` recovers the active implementation work and its `items.roadmap_milestone` cleanly.")
	} else {
		steps = append(steps, "Create or link a design document (`docs/design/<slug>.md` with YAML frontmatter) and a companion build plan (`docs/design/<slug>-plan.md`) that record the requested work.")
	}
	steps = append(steps, "Do not add, edit or remove any `<!-- tillr: item … -->` comment in any document: this item finishes without a document block.")
	steps = append(steps, "Where the words leave a decision only the owner can make, do not guess: file it as an open question in the design document or end blocked naming the owner with the question and its options.")
	var b strings.Builder
	for i, step := range steps {
		fmt.Fprintf(&b, "%d. %s\n", i+1, step)
	}
	return title + `

This item entered as an unmilestoned implementation/feature request and was promoted by Principle Zero onto the design path. Do NOT implement the feature code directly in this run.

Your job on this design turn:
` + b.String() + `
`
}

// RequestTaskForStaged returns PromotedFeatureRequestTask when the staged request
// is on the design seat due to Principle-Zero promotion, and RequestTask otherwise.
func RequestTaskForStaged(root, itemID, title, category, seat, workflow, intakeSource, roadmapMilestone string, trunkRepair bool, filedBy string, writePaths []string) string {
	if seat == "design" {
		if promote, _ := itemmeta.ShouldPromoteFeatureRequest(itemmeta.PrincipleZeroInput{
			ItemID:           itemID,
			Title:            title,
			Category:         category,
			Seat:             seat,
			Workflow:         workflow,
			IntakeSource:     intakeSource,
			RoadmapMilestone: roadmapMilestone,
			TrunkRepair:      trunkRepair,
			FiledBy:          filedBy,
			WritePaths:       writePaths,
		}); promote {
			var roadmaps []string
			if cfg, err := settings.Read(root); err == nil {
				roadmaps = cfg.Sync.Roadmaps
			}
			return PromotedFeatureRequestTask(title, roadmaps)
		}
	}
	return RequestTask(title)
}

// PromotedRequestLandingContext explains the Principle-Zero promotion contract to the
// post-gate landing reviewer so the candidate is judged against the promoted design-turn
// deliverable (design doc and companion plan, plus roadmap placement when roadmaps are
// configured) rather than direct feature/config implementation.
func PromotedRequestLandingContext(roadmaps []string) string {
	if len(roadmaps) == 0 {
		return `This item entered as an unmilestoned implementation/feature request and was promoted by Principle Zero onto the design path (` + "`design`" + ` seat). The worker was instructed NOT to implement the feature code directly in this run. No roadmap is configured for this repository, so no roadmap edit is required.

Expected deliverable for this design turn:
1. Create or link a design document (` + "`docs/design/<slug>.md`" + ` with YAML frontmatter) and a companion build plan (` + "`docs/design/<slug>-plan.md`" + `) for the requested work.
2. Do not add, edit or remove any ` + "`<!-- tillr: item … -->`" + ` comment in any document.

Judge ` + "`c1`" + ` and the diff against this promoted design-turn deliverable (design doc and companion plan for the requested work) rather than expecting direct implementation of the requested code or config change in this run.`
	}
	roadmapList := strings.Join(roadmaps, ", ")
	return `This item entered as an unmilestoned implementation/feature request and was promoted by Principle Zero onto the roadmap-backed design path (` + "`design`" + ` seat). The worker was instructed NOT to implement the feature code directly in this run, and ` + "`ValidateRequestForCandidate`" + ` requires modifying a roadmap file (` + roadmapList + `).

Expected deliverable for this design turn:
1. Place this work onto the repository roadmap (` + roadmapList + `) under an appropriate milestone heading.
2. Create or link a design document (` + "`docs/design/<slug>.md`" + ` with YAML frontmatter) and a companion build plan (` + "`docs/design/<slug>-plan.md`" + `) routed from that roadmap milestone.
3. Do not add, edit or remove any ` + "`<!-- tillr: item … -->`" + ` comment in any document.

Judge ` + "`c1`" + ` and the diff against this promoted design-turn deliverable (roadmap placement, design doc, and companion plan for the requested work) rather than expecting direct implementation of the requested code or config change in this run.`
}

func isFixedRequestCriterionID(id string) bool {
	switch id {
	case "c1", "c2", "c3", "c4":
		return true
	default:
		return false
	}
}

// ScopePromotedRequestCriteria splits a Principle-Zero-promoted request's criteria into
// the fixed request criteria (c1–c4) judged on the design turn and any custom or
// checklist criteria (c5+) deferred to the follow-on implementation slices.
func ScopePromotedRequestCriteria(criteria []Criterion) (active, deferred []Criterion) {
	for _, c := range criteria {
		if isFixedRequestCriterionID(c.CriterionID) {
			active = append(active, c)
		} else {
			deferred = append(deferred, c)
		}
	}
	return active, deferred
}

// FormatDeferredRequestCriteria formats custom/checklist criteria omitted from a
// Principle-Zero-promoted design-turn landing review's pass/fail criteria list so the
// reviewer has context for the planned work without judging unimplemented runtime
// criteria or emitting cannot-judge.
func FormatDeferredRequestCriteria(deferred []Criterion) string {
	if len(deferred) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nDeferred implementation criteria (omitted from the pass/fail Criteria list below because they apply to the follow-on implementation slices, not this design-only turn; do NOT emit `cannot-judge` for them or include them in your verdict's `criteria` array):\n")
	for _, c := range deferred {
		fmt.Fprintf(&b, "- **%s:** %s\n", c.CriterionID, strings.TrimSpace(c.Text))
	}
	return strings.TrimRight(b.String(), "\n")
}

func requestPromotionState(ctx context.Context, root, storePath, itemID, seat string, fallbackItemSeat bool) (bool, string, []string, error) {
	s, openErr := store.OpenRead(ctx, storePath)
	if openErr != nil {
		return false, "", nil, openErr
	}
	defer s.Close()
	var meta struct {
		Title            string
		Category         string
		IntakeSource     string
		RoadmapMilestone string
		TrunkRepair      bool
		Workflow         string
		Seat             string
	}
	var filedBy string
	var delivery boundary.DeliveryDecision
	readErr := s.ReadTx(ctx, func(r *store.Reader) error {
		_ = r.QueryRow(
			`SELECT COALESCE(title,''), COALESCE(category,''), COALESCE(intake_source,''), COALESCE(roadmap_milestone,''), COALESCE(trunk_repair,0), COALESCE(workflow,''), COALESCE(seat,'') FROM items WHERE item_id = ?`,
			itemID,
		).Scan(&meta.Title, &meta.Category, &meta.IntakeSource, &meta.RoadmapMilestone, &meta.TrunkRepair, &meta.Workflow, &meta.Seat)
		filedBy, _ = requestmeta.Filer(r, itemID)
		delivery, _ = boundary.ReadDelivery(r, itemID)
		return nil
	})
	if readErr != nil {
		return false, "", nil, readErr
	}
	if seat == "" && fallbackItemSeat {
		seat = meta.Seat
	}
	if seat != "design" {
		return false, "", nil, nil
	}
	promote, _ := itemmeta.ShouldPromoteFeatureRequest(itemmeta.PrincipleZeroInput{
		ItemID:           itemID,
		Title:            meta.Title,
		Category:         meta.Category,
		Seat:             seat,
		Workflow:         meta.Workflow,
		IntakeSource:     meta.IntakeSource,
		RoadmapMilestone: meta.RoadmapMilestone,
		TrunkRepair:      meta.TrunkRepair,
		FiledBy:          filedBy,
		WritePaths:       delivery.WritePaths,
	})
	if !promote {
		return false, "", nil, nil
	}
	var roadmaps []string
	if cfg, cfgErr := settings.Read(root); cfgErr == nil {
		roadmaps = cfg.Sync.Roadmaps
	}
	return true, meta.Title, roadmaps, nil
}

// RequestLandingContext returns the Principle-Zero promotion context (when the request
// was promoted onto the design seat) and the byte-counted saved request words suffix for
// a filed request's post-gate landing review brief.
func RequestLandingContext(ctx context.Context, root, storePath, itemID, seat string) (string, string, error) {
	words, err := RequestWordsFor(ctx, storePath, itemID)
	if err != nil || words == nil {
		return "", "", err
	}
	promoted, _, roadmaps, err := requestPromotionState(ctx, root, storePath, itemID, seat, true)
	if err != nil {
		return "", "", err
	}
	var itemText string
	if promoted {
		itemText = PromotedRequestLandingContext(roadmaps)
	}
	return itemText, RequestWordsSuffix(words), nil
}

// ValidateRequestForCandidate checks request candidates against item-block rules and,
// for Principle-Zero-promoted requests on the design seat, requires touching a roadmap file.
func ValidateRequestForCandidate(ctx context.Context, root, storePath, itemID, seat, worktree, baseSHA, headSHA string, git Git) (string, error) {
	words, err := RequestWordsFor(ctx, storePath, itemID)
	if err != nil || words == nil {
		return "", err
	}
	requireRoadmap, title, roadmaps, err := requestPromotionState(ctx, root, storePath, itemID, seat, true)
	if err != nil {
		return "", err
	}
	return ValidateRequestWithRoadmaps(ctx, storePath, itemID, worktree, baseSHA, headSHA, requireRoadmap, title, roadmaps, git)
}

// ValidateRequest refuses a request candidate whose change adds, removes or edits an item
// block in any Markdown file it changes. It reads pinned blobs, never the lane's loose files.
func ValidateRequest(ctx context.Context, storePath, itemID, worktree, baseSHA, headSHA string, git Git) (string, error) {
	return ValidateRequestWithRoadmaps(ctx, storePath, itemID, worktree, baseSHA, headSHA, false, "", nil, git)
}

// ValidateRequestWithRoadmaps extends ValidateRequest for Principle-Zero-promoted requests:
// when requireRoadmap is true and baseSHA != headSHA, at least one configured roadmap file
// must be modified in the candidate diff, or a configured roadmap at baseSHA must already
// name the request title, so the work is attached to a roadmap milestone.
func ValidateRequestWithRoadmaps(ctx context.Context, storePath, itemID, worktree, baseSHA, headSHA string, requireRoadmap bool, title string, roadmaps []string, git Git) (string, error) {
	words, err := RequestWordsFor(ctx, storePath, itemID)
	if err != nil || words == nil {
		return "", err
	}
	changed, err := git(ctx, worktree, "diff", "--no-renames", "--name-only", "-z", baseSHA+".."+headSHA)
	if err != nil {
		return "", err
	}
	changedFiles := make(map[string]bool)
	for _, name := range strings.Split(changed, "\x00") {
		if name != "" {
			changedFiles[name] = true
		}
		if !strings.HasSuffix(name, ".md") {
			continue
		}
		before, err := BlobAt(ctx, git, worktree, baseSHA, name)
		if err != nil {
			return "", err
		}
		after, err := BlobAt(ctx, git, worktree, headSHA, name)
		if err != nil {
			return "", err
		}
		was, is := item.DefinitionBlockIDs(name, before), item.DefinitionBlockIDs(name, after)
		if !slices.Equal(was, is) {
			return fmt.Sprintf("%s: %s: the change moves item blocks from %v to %v; a request finishes with no block and changes none", RequestBlockRefusal, name, was, is), nil
		}
		for _, id := range was {
			ref := name + "#" + id
			if item.DefinitionBodyContent(ref, id, before) != item.DefinitionBodyContent(ref, id, after) {
				return fmt.Sprintf("%s: %s: the change edits item block %s; a request finishes with no block and changes none", RequestBlockRefusal, name, id), nil
			}
		}
	}
	if requireRoadmap && baseSHA != headSHA && len(roadmaps) > 0 {
		touchedRoadmap := false
		for _, rm := range roadmaps {
			if changedFiles[rm] {
				touchedRoadmap = true
				break
			}
		}
		if !touchedRoadmap {
			attached, err := roadmapAttachesTitle(ctx, git, worktree, baseSHA, roadmaps, title)
			if err != nil {
				return "", err
			}
			if attached {
				return "", nil
			}
			return fmt.Sprintf("%s: Principle-Zero-promoted request must attach to a roadmap milestone in %s rather than leaving the work unmilestoned", RequestRoadmapRefusal, strings.Join(roadmaps, ", ")), nil
		}
	}
	return "", nil
}

// roadmapAttachesTitle reports whether a configured roadmap at baseSHA already has a roadmap
// entry (a heading, list item, or table row outside frontmatter and code fences) whose words
// contain the request title as a whole-token sequence, so a Principle-Zero-promoted request for
// that milestone needs no roadmap edit in its candidate. A title too short to identify one
// milestone never matches.
func roadmapAttachesTitle(ctx context.Context, git Git, worktree, baseSHA string, roadmaps []string, title string) (bool, error) {
	want := roadmapTokens(title)
	if !specificRoadmapTokens(want) {
		return false, nil
	}
	for _, rm := range roadmaps {
		body, err := BlobAt(ctx, git, worktree, baseSHA, rm)
		if err != nil {
			return false, err
		}
		for _, entry := range roadmapEntries(string(body)) {
			if containsTokenSequence(roadmapTokens(entry), want) {
				return true, nil
			}
		}
	}
	return false, nil
}

var roadmapLinkTarget = regexp.MustCompile(`\]\([^)]*\)`)

// roadmapTokens lowercases text, drops Markdown link targets, and splits on every
// non-alphanumeric rune, so formatting and punctuation never reach the comparison.
func roadmapTokens(text string) []string {
	text = roadmapLinkTarget.ReplaceAllString(text, "]")
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// specificRoadmapTokens reports whether tokens name a milestone specifically enough to
// match against: two or more words, or one word of at least eight characters.
func specificRoadmapTokens(tokens []string) bool {
	chars := 0
	for _, token := range tokens {
		chars += len(token)
	}
	return len(tokens) >= 2 || chars >= 8
}

// containsTokenSequence reports whether needle appears in haystack as consecutive whole tokens.
func containsTokenSequence(haystack, needle []string) bool {
	if len(needle) == 0 {
		return false
	}
	for i := 0; i+len(needle) <= len(haystack); i++ {
		if slices.Equal(haystack[i:i+len(needle)], needle) {
			return true
		}
	}
	return false
}

var roadmapOrderedItem = regexp.MustCompile(`^\d+\. `)

// roadmapEntries answers the milestone and entry lines of a roadmap: headings, list items,
// and table rows. YAML frontmatter and fenced code blocks are skipped, and prose is not an entry.
func roadmapEntries(body string) []string {
	lines := strings.Split(body, "\n")
	i := 0
	if len(lines) > 0 && strings.TrimSpace(lines[0]) == "---" {
		i = 1
		for i < len(lines) && strings.TrimSpace(lines[i]) != "---" {
			i++
		}
		i++
	}
	var entries []string
	fence := ""
	for ; i < len(lines); i++ {
		trimmed := strings.TrimSpace(lines[i])
		if fence != "" {
			if strings.HasPrefix(trimmed, fence) {
				fence = ""
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			fence = "```"
			continue
		}
		if strings.HasPrefix(trimmed, "~~~") {
			fence = "~~~"
			continue
		}
		if strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "- ") ||
			strings.HasPrefix(trimmed, "* ") || roadmapOrderedItem.MatchString(trimmed) ||
			strings.HasPrefix(trimmed, "|") {
			entries = append(entries, trimmed)
		}
	}
	return entries
}

// BlobAt answers a file's bytes at a commit, or nil when the commit has no such file.
func BlobAt(ctx context.Context, git Git, worktree, sha, name string) ([]byte, error) {
	listing, err := git(ctx, worktree, "ls-tree", "-z", sha, "--", name)
	if err != nil || listing == "" {
		return nil, err
	}
	raw, err := git(ctx, worktree, "show", sha+":"+name)
	return []byte(raw), err
}
