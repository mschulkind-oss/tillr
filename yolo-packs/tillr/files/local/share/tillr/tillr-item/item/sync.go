// Architecture and invariants: docs/reference/tillr-queue-persistence.md
package item

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/mschulkind-oss/tillr-item/docshare"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

// SyncRecordKind is the record the sync face emits: what the documents declared and what the
// store did about it. It is registered as neither an event kind nor a
// materializer: every write sync makes is its own item.add or item.update, appended by Apply,
// and a second record of the batch would claim a transition the log did not make.
const SyncRecordKind = "item.sync"

// The item block grammar (docs/reference/tillr-queue-persistence.md, "Block grammar and
// attributes", D-RS1, and the
// seat and source-placement amendments):
//
//	### <Title>
//	<!-- tillr: item id="<item_id>" paths="<prefix>,<prefix>" blocked_by="<id>,<id>" seat="<seat>" from="<id>" -->
//
//	- **c1:** <criterion text>
//
// A directive counts only when its opening `<!--` is the first non-whitespace on its line and
// the line is outside a fenced code block (D-TC1 in docs/reference/tillr-convergence.md). Prose
// that writes the directive inside inline code never starts a line with it, so the forty-odd
// mentions in the two queue-persistence documents are not blocks.
var (
	directiveStart   = docshare.Start
	attribute        = docshare.AttributePattern
	headingLine      = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*$`)
	criterionLine    = regexp.MustCompile(`^[-*+]\s+\*\*(c[0-9]+):\*\*\s*(.*)$`)
	bulletTitle      = regexp.MustCompile(`^(\s*)[-*+]\s+\*\*(.+?)\*\*`)
	listMarker       = regexp.MustCompile(`^(?:[-*+]|[0-9]+[.)])\s`)
	itemIDShape      = regexp.MustCompile(`^item-[a-z0-9-]+$`)
	cloneIDShape     = regexp.MustCompile(`^(item-[a-z0-9-]+)-v[0-9]+$`)
	linkTarget       = regexp.MustCompile(`\]\(([^)\s]+)`)
	linkWithTitle    = regexp.MustCompile(`\]\(([^)\s]+)(?:\s+(?:"([^"]*)"|'([^']*)'))?\s*\)`)
	roadmapLinkEntry = regexp.MustCompile(`\[([^\]]+)\]\(([^)\s]+)(?:\s+(?:"([^"]*)"|'([^']*)'))?\s*\)`)
)

// parkedSections are the roadmap section headings that park the documents they link to. A
// heading counts when its text starts with one of these words, so `## Icebox 🧊` parks too.
var parkedSections = []string{"Icebox", "Exploration"}

// SyncDocument is one tracked Markdown file: its repo-relative slash path and its bytes.
type SyncDocument = docshare.Document

// SyncInput is one sync run: the repository root the documents were read from (a path in a
// block that does not exist under it is a warning), the documents, and the clock.
type SyncInput struct {
	// Partial marks documents as a subset; it must not replace the last whole sync observation.
	Partial   bool
	Roadmaps  []string // selected roadmaps, in flag order; nil for every document
	Root      string
	Documents []SyncDocument
	At        time.Time
	// ProseRewrite is the running loop's [prose] rewrite setting. Sync no longer creates a
	// standalone rewrite item; the setting only tells intake to report prose findings,
	// which row 2 of the policy turns into a rewrite node.
	ProseRewrite *bool
	// QuestionsCmd overrides the Vantage index command when mirroring designs.
	QuestionsCmd []string
	// Index supplies a pre-read VantageIndex (primarily for tests).
	Index *vantage.VantageIndex
	// TrunkRef overrides the committed trunk ref used to read config/tillr/charter.json
	// (defaults to refs/heads/main).
	TrunkRef string
	// DesignDirs overrides [sync] design_dirs from .tillr.toml when non-nil;
	// nil reads .tillr.toml at Root (defaulting to ["docs/design/"]).
	DesignDirs []string
	// SkipPlacements skips previewPlacements during dry-run Sync when the caller
	// does not read SyncReport.Placed.
	SkipPlacements bool
}

// SyncNote is one finding, warning or frozen definition, located where an author has to look:
// the file, heading, and line. For design-without-item, File names the design while Roadmap
// names the file containing the linking heading and line; other notes locate the directive.
type SyncNote struct {
	File    string `json:"file"`
	Heading string `json:"heading"`
	Line    int    `json:"line"`
	ItemID  string `json:"item_id,omitempty"`
	Roadmap string `json:"roadmap,omitempty"`
	Path    string `json:"path,omitempty"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

// SyncSkippedBlock is one unfenced item directive outside the selected roadmap scope.
type SyncSkippedBlock struct {
	File   string `json:"file"`
	ItemID string `json:"item_id"`
}

// SyncSkippedRoadmapEntry names an open roadmap entry that sync could not turn into queue work.
// The fields retain the roadmap location and the linked path (when one exists) for diagnostics.
type SyncSkippedRoadmapEntry struct {
	Roadmap string `json:"roadmap"`
	Heading string `json:"heading,omitempty"`
	Line    int    `json:"line"`
	Title   string `json:"title"`
	Path    string `json:"path,omitempty"`
	Reason  string `json:"reason"`
}

// SyncReport is item.sync's payload. The id lists are what this run wrote (or, on a dry run,
// would write); the counts beside them are the same lists' lengths, so a reader that wants
// only the summary does not count.
type SyncReport struct {
	Partial   bool   `json:"-"`
	Scope     any    `json:"scope"` // "all-documents" or selected roadmap paths
	Root      string `json:"root"`
	DryRun    bool   `json:"dry_run"`
	Documents int    `json:"documents"`
	Blocks    int    `json:"blocks"`

	Placed        []SyncPlacement    `json:"placed"`
	Created       []string           `json:"created"`
	Updated       []string           `json:"updated"`
	Unchanged     []string           `json:"unchanged"`
	Parked        []string           `json:"parked"`
	Unparked      []string           `json:"unparked"`
	Frozen        []SyncNote         `json:"frozen"`
	SkippedBlocks []SyncSkippedBlock `json:"skipped_blocks"`

	CreatedCount               int                       `json:"created_count"`
	UpdatedCount               int                       `json:"updated_count"`
	UnchangedCount             int                       `json:"unchanged_count"`
	FrozenCount                int                       `json:"frozen_count"`
	SkippedCount               int                       `json:"skipped_count"`
	IceboxWithoutDoc           int                       `json:"icebox_without_doc,omitempty"`
	MirroredRoadmaps           []string                  `json:"mirrored_roadmaps,omitempty"`
	CompanionPlansRead         int                       `json:"companion_plans_read"`
	CompanionPlansSkipped      int                       `json:"companion_plans_skipped"`
	SkippedRoadmapEntries      []SyncSkippedRoadmapEntry `json:"skipped_roadmap_entries"`
	SkippedRoadmapEntriesCount int                       `json:"skipped_roadmap_entries_count"`

	Warnings []SyncNote `json:"warnings"`
	Findings []SyncNote `json:"findings"`
	// SkippedFiles are the documents no item was written from because they carry a finding.
	SkippedFiles []string `json:"skipped_files"`

	// UnsharedOpen counts the store's non-terminal items that no document block declares and
	// that are not store-declared (an item carrying workflow_args, which its record declares):
	// private residue (docs/reference/tillr-queue-persistence.md, D-RS4). The oldest one's
	// last write is named so the residue's age is visible, not only its size.
	DocumentFed        bool     `json:"document_fed"`
	UnsharedOpen       int      `json:"unshared_open"`
	UnsharedOpenIDs    []string `json:"unshared_open_ids"`
	UnsharedOpenOldest string   `json:"unshared_open_oldest,omitempty"`
	// StaleDocBlocks counts the document blocks whose item the store already holds as
	// `landed`: a block the landing should have deleted.
	StaleDocBlocks   int      `json:"stale_doc_blocks"`
	StaleDocBlockIDs []string `json:"stale_doc_block_ids"`
}

// syncBlock is one parsed directive with the item it declares.
type syncBlock struct {
	file       string
	heading    string
	line       int
	payload    itemPayload
	attributes map[string]string
	// Line ranges, with an exclusive end, retain the exact source bytes retirement removes.
	directiveEnd   int
	criterionLines []int
	// parked is whether a roadmap's Icebox or Exploration section links to the block's
	// document, or contains the block itself; queued items become unranked not-started.
	parked         bool
	milestone      string
	proseParagraph bool
}

// ReadSyncDocuments answers the Markdown files git tracks under <root>/docs/ and any
// [sync] design_dirs configured in <root>/.tillr.toml (with optional <root>/.tillr/local.toml
// overrides), read from the working tree. Tracked is the rule because an untracked draft is
// not a shared document: a block in it would enter one developer's store and no one else's.
// A tracked file deleted from the working tree is skipped, since there is nothing to read.
func ReadSyncDocuments(root string) ([]SyncDocument, error) {
	var designDirs []string
	var roadmaps []string
	if root != "" {
		syncCfg, err := ReadSyncSettings(root)
		if err != nil {
			return nil, Usagef("%s", err)
		}
		designDirs = syncCfg.EffectiveDesignDirs()
		roadmaps = syncCfg.Roadmaps
	}
	docs, err := docshare.ReadTrackedForDirs(root, designDirs)
	if err != nil {
		var subdir docshare.SubdirectoryError
		if errors.As(err, &subdir) {
			return nil, Usagef("%s", err)
		}
		return nil, Externalf("%s", err)
	}
	if root != "" && len(roadmaps) > 0 {
		seen := make(map[string]bool, len(docs))
		for _, doc := range docs {
			seen[doc.Path] = true
		}
		added := false
		for _, rm := range roadmaps {
			rel := filepath.ToSlash(filepath.Clean(strings.TrimSpace(rm)))
			if rel == "" || rel == "." || strings.HasPrefix(rel, "../") || filepath.IsAbs(rel) || seen[rel] {
				continue
			}
			if _, err := os.Stat(filepath.Join(root, ".git")); err == nil {
				if err := exec.Command("git", "-C", root, "ls-files", "--error-unmatch", "--", rel).Run(); err != nil {
					continue
				}
			}
			content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, Externalf("reading %s: %v", rel, err)
			}
			docs = append(docs, SyncDocument{Path: rel, Content: content})
			seen[rel] = true
			added = true
		}
		if added {
			sort.Slice(docs, func(i, j int) bool { return docs[i].Path < docs[j].Path })
		}
	}
	return docs, nil
}

// syncPlan is what one sync decided before writing: per file, the items to write in write
// order, and the report as a dry run would print it.
type syncPlan struct {
	allowed        map[string]bool // nil for whole sync; declared in-scope ids for partial syncs
	allowedDocs    map[string]bool // nil for whole sync; in-scope document paths for partial syncs
	designMirror   designMirrorPlan
	roadmap        roadmapRankPlan
	disabledRepair *itemPayload
	report         SyncReport
	// writes are the files with something to write, in the order they may be written, and
	// each file's payloads in the order its items may be written.
	writes []fileWrites
	// placements retain block order independently of dependency-ordered writes.
	placements []sourcePlacement
}

type sourcePlacement struct{ id, from string }

type fileWrites struct {
	file     string
	heading  map[string]SyncNote // item id -> where its block is, for a refusal's location
	payloads []itemPayload
	created  map[string]bool
}

// Sync reads every item block in the documents and materializes the items it declares
// through Apply — the one record→row mapping — in the caller's transaction. A nil tx is a dry
// run: the same report, nothing written. A nil reader is a store that does not exist yet.
//
// What sync owns and what it never touches (D-TC2): it creates a declared item the store does
// not hold, `in-queue` or `not-started` when its document is parked; it updates the
// definition of an item it holds — title, fence, blockers, seat, criteria text, body_ref and
// design_doc — when no criterion of that item carries a recorded state; and it leaves the
// item's runs and criterion states exactly as the store holds them. Roadmap parking
// moves only in-queue to unranked not-started; a whole sync unparks not-started items
// to in-queue at the end of the stored ranks. Other states are preserved. The from
// mark places new items only; a crowded gap may respace keys while preserving the
// other items' relative order. An item whose
// definition differs while a criterion carries a state is reported `definition-frozen` and
// its definition is left alone, because rewriting presented criteria would make a recorded
// verdict stop meaning what it said. Routing still applies to that stored definition.
//
// A file with a finding writes nothing; every other file is written. Each file is applied
// under its own savepoint, so a refusal Apply makes for one file (an edge cycle, say) rolls
// back that file alone and becomes its finding.
func Sync(ctx context.Context, r *store.Reader, tx *store.Tx, in SyncInput) (SyncReport, error) {
	if len(in.Roadmaps) > 0 {
		in.Partial = true
	}
	charterNote, err := syncCharter(ctx, r, tx, in.Root, in.TrunkRef)
	if err != nil {
		return SyncReport{}, err
	}
	milestones, err := scanRoadmapMilestones(r, in)
	if err != nil {
		return SyncReport{}, err
	}
	plan, err := planSync(ctx, r, in)
	if err != nil {
		return SyncReport{}, err
	}
	if charterNote != nil {
		plan.report.Findings = append(plan.report.Findings, *charterNote)
	}
	if tx == nil {
		plan.report.DryRun = true
		if !in.SkipPlacements {
			plan.report.Placed, err = previewPlacements(r, plan)
			if err != nil {
				return SyncReport{}, err
			}
		}
		return finishReport(plan.report), nil
	}
	if err := writeRoadmapMilestones(tx, milestones); err != nil {
		return SyncReport{}, err
	}
	report := plan.report
	report.Created, report.Updated = []string{}, []string{}
	report.Parked, report.Unparked = []string{}, []string{}
	created := map[string]bool{}
	parking := map[string]bool{}
	for _, id := range plan.report.Parked {
		parking[id] = true
	}
	for _, e := range plan.designMirror.entries {
		if e.parkedOnly || e.blocked {
			parking[e.id] = true
		}
	}
	checkProtected, err := protectUnreadRanks(tx.Reader(), plan.allowed)
	if err != nil {
		return SyncReport{}, err
	}
	var keyed []string
	if len(in.Roadmaps) == 0 {
		keyed, err = keyMissingOrder(ctx, tx, in.At, parking, plan.allowed)
		if err != nil {
			return SyncReport{}, err
		}
	}
	var last string
	if err := tx.Reader().QueryRow(`SELECT COALESCE(MAX(rank),'') FROM items`).Scan(&last); err != nil {
		return SyncReport{}, err
	}
	appendIDs := []string{}
	needsKey := map[string]bool{}
	for _, fw := range plan.writes {
		for _, payload := range fw.payloads {
			needsKey[payload.ItemID] = payload.Rank == "" && InOrder(payload.State)
		}
	}
	for _, tr := range plan.designMirror.creates {
		if tr.payload.Rank == "" && tr.payload.State != "blocked" && InOrder(tr.payload.State) {
			needsKey[tr.id] = true
		}
	}
	for _, tr := range plan.designMirror.updates {
		if tr.payload.Rank == "" && tr.payload.State != "blocked" && InOrder(tr.payload.State) {
			needsKey[tr.id] = true
		}
	}
	for _, p := range plan.placements {
		if needsKey[p.id] && plan.roadmap.ranks[p.id] == "" {
			appendIDs = append(appendIDs, p.id)
		}
	}
	keys := appendKeys(last, len(appendIDs))
	appendRank := map[string]string{}
	for i, id := range appendIDs {
		appendRank[id] = keys[i]
	}
	appliedInSync := map[string]bool{}
	for _, fw := range plan.writes {
		if _, err := tx.Exec(`SAVEPOINT item_sync_file`); err != nil {
			return SyncReport{}, Internalf("opening the savepoint for %s: %v", fw.file, err)
		}
		var refused error
		var refusedID string
		for _, payload := range fw.payloads {
			if len(in.Roadmaps) > 0 {
				if rf := plan.roadmap.governingFile[payload.ItemID]; rf != "" {
					payload.RoadmapFile = rf
				}
				if rr := plan.roadmap.ranks[payload.ItemID]; rr != "" {
					payload.Rank = rr
				} else if parking[payload.ItemID] {
					payload.Rank = ""
				}
			} else if payload.Rank == "" && InOrder(payload.State) {
				// Planning precedes the missing-key writes. Preserve a key supplied above.
				if !fw.created[payload.ItemID] && !containsID(plan.report.Unparked, payload.ItemID) {
					if err := tx.Reader().QueryRow(`SELECT rank FROM items WHERE item_id=?`, payload.ItemID).Scan(&payload.Rank); err != nil {
						return SyncReport{}, err
					}
				}
				if payload.Rank == "" {
					payload.Rank = appendRank[payload.ItemID]
				}
			}
			env, err := envelopeOf(RecordKind, "item-"+payload.ItemID, in.At, payload)
			if err != nil {
				return SyncReport{}, err
			}
			if _, err := ApplyFiledWithSource(ctx, tx, env, SyncFiler, IntakeSourceSyncBlock); err != nil {
				if ExitCode(err) == record.ExitInternal {
					return SyncReport{}, err
				}
				refused, refusedID = err, payload.ItemID
				break
			}
		}
		if refused != nil {
			if _, err := tx.Exec(`ROLLBACK TO SAVEPOINT item_sync_file`); err != nil {
				return SyncReport{}, Internalf("rolling back %s: %v", fw.file, err)
			}
			at := fw.heading[refusedID]
			rule := "apply-refused"
			if rej, ok := RejectionOf(refused); ok {
				rule = rej.Rule
			}
			at.Rule, at.Message = rule, refused.Error()
			report.Findings = append(report.Findings, at)
			report.SkippedFiles = append(report.SkippedFiles, fw.file)
		} else {
			for _, payload := range fw.payloads {
				appliedInSync[payload.ItemID] = true
				if fw.created[payload.ItemID] {
					report.Created = append(report.Created, payload.ItemID)
					created[payload.ItemID] = true
				} else {
					report.Updated = append(report.Updated, payload.ItemID)
					if parking[payload.ItemID] {
						report.Parked = append(report.Parked, payload.ItemID)
					}
					if containsID(plan.report.Unparked, payload.ItemID) {
						report.Unparked = append(report.Unparked, payload.ItemID)
					}
				}
			}
		}
		if _, err := tx.Exec(`RELEASE SAVEPOINT item_sync_file`); err != nil {
			return SyncReport{}, Internalf("releasing the savepoint for %s: %v", fw.file, err)
		}
	}
	d, err := itemDefinition(tx.Reader())
	if err != nil {
		return SyncReport{}, err
	}
	for _, tr := range plan.designMirror.creates {
		payload := tr.payload
		if len(in.Roadmaps) > 0 {
			if rf := plan.roadmap.governingFile[payload.ItemID]; rf != "" {
				payload.RoadmapFile = rf
			}
			if payload.State == d.Blocked || parking[payload.ItemID] {
				payload.Rank = ""
			} else if rr := plan.roadmap.ranks[payload.ItemID]; rr != "" {
				payload.Rank = rr
			}
		} else if payload.Rank == "" && payload.State != d.Blocked && InOrder(payload.State) {
			payload.Rank = appendRank[payload.ItemID]
		}
		env, err := envelopeOf(RecordKind, "item-"+payload.ItemID, in.At, payload)
		if err != nil {
			return SyncReport{}, err
		}
		intakeSource := tr.intakeSource
		if intakeSource == "" {
			intakeSource = IntakeSourceSyncDesign
		}
		if _, err := ApplyFiledWithSource(ctx, tx, env, SyncFiler, intakeSource); err != nil {
			return SyncReport{}, err
		}
		if tr.waitingOn != nil {
			if _, err := SetState(ctx, tx, tr.id, d.Blocked, in.At, *tr.waitingOn); err != nil {
				return SyncReport{}, err
			}
		}
		report.Created = append(report.Created, tr.id)
		created[tr.id] = true
		appliedInSync[tr.id] = true
	}
	for _, tr := range plan.designMirror.updates {
		if tr.isReopen {
			if err := reopenFinishedDesignItem(ctx, tx, tr.id, d.Ready, in.At, tr.receipt); err != nil {
				return SyncReport{}, err
			}
		}
		payload := tr.payload
		if tr.isReopen && tr.waitingOn != nil {
			payload.State = d.Ready
		}
		if len(in.Roadmaps) > 0 {
			if rf := plan.roadmap.governingFile[payload.ItemID]; rf != "" {
				payload.RoadmapFile = rf
			}
			if payload.State == d.Blocked || tr.isPark || parking[payload.ItemID] {
				payload.Rank = ""
			} else if rr := plan.roadmap.ranks[payload.ItemID]; rr != "" {
				payload.Rank = rr
			}
		} else if payload.Rank == "" && payload.State != d.Blocked && InOrder(payload.State) {
			if !tr.isUnpark {
				if err := tx.Reader().QueryRow(`SELECT rank FROM items WHERE item_id=?`, payload.ItemID).Scan(&payload.Rank); err != nil {
					return SyncReport{}, err
				}
			}
			if payload.Rank == "" {
				payload.Rank = appendRank[payload.ItemID]
			}
		}
		env, err := envelopeOf(RecordKind, "item-"+payload.ItemID, in.At, payload)
		if err != nil {
			return SyncReport{}, err
		}
		if _, err := ApplyFiledWithSource(ctx, tx, env, SyncFiler, tr.intakeSource); err != nil {
			return SyncReport{}, err
		}
		if tr.waitingOn != nil {
			if _, err := SetState(ctx, tx, tr.id, d.Blocked, in.At, *tr.waitingOn); err != nil {
				return SyncReport{}, err
			}
		}
		report.Updated = append(report.Updated, tr.id)
		appliedInSync[tr.id] = true
		if tr.isPark {
			report.Parked = append(report.Parked, tr.id)
		}
		if tr.isUnpark {
			report.Unparked = append(report.Unparked, tr.id)
		}
	}
	if err := writeDesignSyncStates(tx, plan.designMirror.docStates, in.At); err != nil {
		return SyncReport{}, err
	}
	if err := writeCompanionWaits(tx, plan.designMirror.companion.waits); err != nil {
		return SyncReport{}, err
	}
	if err := SyncPlanConditions(ctx, tx, plan.designMirror.companion.conditions, in.At); err != nil {
		return SyncReport{}, err
	}
	for _, tr := range plan.designMirror.resolves {
		if _, err := SetStateWithReceipt(ctx, tx, tr.id, tr.toState, in.At, tr.receipt); err != nil {
			return SyncReport{}, err
		}
		report.Updated = append(report.Updated, tr.id)
	}
	for _, tr := range plan.designMirror.closes {
		if _, err := Close(ctx, tx, tr.id, tr.receipt.Reason, tr.receipt.By, in.At); err != nil {
			return SyncReport{}, err
		}
		report.Updated = append(report.Updated, tr.id)
	}
	if plan.disabledRepair != nil {
		env, err := envelopeOf(RecordKind, "item-"+plan.disabledRepair.ItemID, in.At, *plan.disabledRepair)
		if err != nil {
			return SyncReport{}, err
		}
		if _, err := ApplyFiledAsRepair(ctx, tx, env, SyncFiler, cutoffadmission.RepairDisabledTest); err != nil {
			return SyncReport{}, err
		}
		report.Created = append(report.Created, plan.disabledRepair.ItemID)
		created[plan.disabledRepair.ItemID] = true
	}
	// Derive roadmap ranks for existing unchanged/frozen roadmap items when [sync] roadmaps is configured.
	if len(in.Roadmaps) > 0 {
		govIDs := make([]string, 0, len(plan.roadmap.governingFile))
		for id := range plan.roadmap.governingFile {
			govIDs = append(govIDs, id)
		}
		sort.Strings(govIDs)
		for _, id := range govIDs {
			if appliedInSync[id] {
				continue
			}
			var storedRank, storedState string
			if err := tx.Reader().QueryRow(`SELECT rank, state FROM items WHERE item_id = ?`, id).Scan(&storedRank, &storedState); err != nil {
				continue
			}
			desiredRank := storedRank
			if rr, ok := plan.roadmap.ranks[id]; ok {
				desiredRank = rr
			} else if parking[id] || !InOrder(storedState) {
				if parking[id] {
					desiredRank = ""
				}
			}
			rankChanged, err := setRoadmapRankAndFile(ctx, tx, id, desiredRank, plan.roadmap.governingFile[id], in.At)
			if err != nil {
				return SyncReport{}, err
			}
			if rankChanged {
				if !containsID(report.Created, id) && !containsID(report.Updated, id) {
					report.Updated = append(report.Updated, id)
				}
				for i, v := range report.Unchanged {
					if v == id {
						report.Unchanged = append(report.Unchanged[:i], report.Unchanged[i+1:]...)
						break
					}
				}
			}
		}
	} else if !in.Partial {
		mirrored := make(map[string]bool, len(plan.designMirror.mirroredRoadmaps))
		for _, rm := range plan.designMirror.mirroredRoadmaps {
			mirrored[rm] = true
		}
		rows, err := tx.Reader().Query(`SELECT item_id, COALESCE(roadmap_file, '') FROM items WHERE roadmap_file != ''`)
		if err != nil {
			return SyncReport{}, Internalf("reading roadmap_file: %v", err)
		}
		var clearIDs []string
		for rows.Next() {
			var id, rf string
			if err := rows.Scan(&id, &rf); err != nil {
				rows.Close()
				return SyncReport{}, Internalf("reading roadmap_file: %v", err)
			}
			// Preserve roadmap_file on design items whose governing roadmap was not
			// mirrored in this unscoped sync (for example, a root roadmap.md).
			if isDesignItemID(id) && !mirrored[rf] {
				continue
			}
			clearIDs = append(clearIDs, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return SyncReport{}, Internalf("reading roadmap_file: %v", err)
		}
		rows.Close()
		for _, id := range clearIDs {
			if _, err := tx.Exec(`UPDATE items SET roadmap_file = '' WHERE item_id = ?`, id); err != nil {
				return SyncReport{}, Internalf("clearing roadmap_file: %v", err)
			}
		}
	}
	// Follow source marks after all successful imports have appended.
	// A source imported later in block order must not move away from its children.
	places, err := OrderPlaces(tx.Reader())
	if err != nil {
		return SyncReport{}, err
	}
	for _, p := range plan.placements {
		if created[p.id] && p.from != "" {
			if err := writeDerivedFromIfTargetExists(ctx, tx, p.id, p.from); err != nil {
				return SyncReport{}, err
			}
		}
		if created[p.id] && places[p.id] != 0 && p.from != "" {
			if err := placeFrom(tx, p.id, p.from, in.At, plan.allowed, plan.roadmap); err != nil {
				return SyncReport{}, err
			}
		}
	}
	if len(in.Roadmaps) > 0 {
		if err := recomputeAnchoredRanks(ctx, tx, in.At, &report); err != nil {
			return SyncReport{}, err
		}
	}
	for _, id := range keyed {
		if !containsID(report.Created, id) && !containsID(report.Updated, id) {
			report.Updated = append(report.Updated, id)
		}
		for i, v := range report.Unchanged {
			if v == id {
				report.Unchanged = append(report.Unchanged[:i], report.Unchanged[i+1:]...)
				break
			}
		}
	}
	placedIDs := map[string]string{}
	for _, id := range keyed {
		placedIDs[id] = ""
	}
	for _, id := range appendIDs {
		if containsID(report.Created, id) || containsID(report.Updated, id) {
			placedIDs[id] = ""
		}
	}
	for _, id := range plan.roadmap.orderedIDs {
		if created[id] || needsKey[id] {
			placedIDs[id] = ""
		}
	}
	for _, p := range plan.placements {
		if !created[p.id] || places[p.id] == 0 || p.from == "" || p.from == p.id {
			continue
		}
		var sourceKey string
		if err := tx.Reader().QueryRow(`SELECT COALESCE((SELECT rank FROM items WHERE item_id=?),'')`, p.from).Scan(&sourceKey); err != nil {
			return SyncReport{}, err
		}
		if sourceKey != "" {
			placedIDs[p.id] = p.from
		}
	}
	finalPlaces, err := OrderPlaces(tx.Reader())
	if err != nil {
		return SyncReport{}, err
	}
	report.Placed = placementReport(finalPlaces, placedIDs)
	if err := checkProtected(tx.Reader()); err != nil {
		return SyncReport{}, err
	}
	if err := replaceDesignWithoutItems(tx, report.Warnings, in.At.UnixMilli(), plan.allowedDocs, plan.designMirror.mirroredRoadmaps); err != nil {
		return SyncReport{}, err
	}
	if err := replaceRoadmapLinks(tx, in); err != nil {
		return SyncReport{}, err
	}
	if err := projectDocumentDependencies(ctx, tx, in, plan.designMirror.index); err != nil {
		return SyncReport{}, err
	}
	methodWarnings, err := syncWorkingMethods(tx, in)
	if err != nil {
		return SyncReport{}, err
	}
	report.Warnings = append(report.Warnings, methodWarnings...)
	if !in.Partial {
		if err := replaceSyncResidue(tx, report, in.At); err != nil {
			return SyncReport{}, Internalf("saving sync residue: %v", err)
		}
	}
	if !in.Partial || len(in.Roadmaps) > 0 {
		if err := replaceSyncSkippedRoadmapEntries(tx, report, in.Partial, in.Roadmaps); err != nil {
			return SyncReport{}, Internalf("saving skipped roadmap entries: %v", err)
		}
	}
	return finishReport(report), nil
}

// finishReport sorts the lists a reader compares and fills the counts.
func finishReport(report SyncReport) SyncReport {
	sort.Strings(report.SkippedFiles)
	report.SkippedFiles = uniqueStrings(report.SkippedFiles)
	sort.SliceStable(report.Findings, func(i, j int) bool {
		a, b := report.Findings[i], report.Findings[j]
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	if report.SkippedBlocks == nil {
		report.SkippedBlocks = []SyncSkippedBlock{}
	}
	report.CreatedCount = len(report.Created)
	report.UpdatedCount = len(report.Updated)
	report.UnchangedCount = len(report.Unchanged)
	report.FrozenCount = len(report.Frozen)
	report.SkippedCount = len(report.SkippedBlocks)
	report.SkippedRoadmapEntriesCount = len(report.SkippedRoadmapEntries)
	return report
}

// planSync parses every document, validates every block, compares each with the store and
// decides what to write. It writes nothing.
func planSync(ctx context.Context, r *store.Reader, in SyncInput) (syncPlan, error) {
	scoped := len(in.Roadmaps) > 0
	if scoped {
		in.Partial = true
	}
	d, err := itemDefinition(r)
	if err != nil {
		return syncPlan{}, err
	}
	finished := func(state string) bool { return d.IsFinished(state) || frozenStates[state] }
	report := SyncReport{
		Root: in.Root, Documents: len(in.Documents), Partial: in.Partial, Scope: "all-documents",
		Created: []string{}, Updated: []string{}, Unchanged: []string{}, Frozen: []SyncNote{},
		Parked: []string{}, Unparked: []string{}, SkippedBlocks: []SyncSkippedBlock{},
		Warnings: []SyncNote{}, Findings: []SyncNote{}, SkippedFiles: []string{},
		UnsharedOpenIDs: []string{}, StaleDocBlockIDs: []string{}, SkippedRoadmapEntries: []SyncSkippedRoadmapEntry{},
	}
	if scoped {
		report.Scope = append([]string(nil), in.Roadmaps...)
	}
	parked := parkedDocuments(in.Documents, in.Roadmaps)
	parkedLines := map[string]map[int]bool{}
	skippedRoadmapLines := map[string]map[int]bool{}
	var inScopeDocs map[string]bool
	if scoped {
		inScopeDocs = map[string]bool{}
		byPath := make(map[string]SyncDocument, len(in.Documents))
		for _, doc := range in.Documents {
			byPath[doc.Path] = doc
		}
		for _, doc := range in.Documents {
			if !isRoadmap(doc.Path, in.Roadmaps) {
				continue
			}
			inScopeDocs[doc.Path] = true
			skippedLines := map[int]bool{}
			warnedSkipped := map[string]bool{}
			heading := ""
			roadmapSections(doc, func(line int, text string, inParked, inExcluded bool) {
				if h := headingLine.FindStringSubmatch(text); h != nil {
					heading = strings.TrimSpace(strings.TrimRight(h[2], "#"))
				}
				if inParked || inExcluded {
					skippedLines[line] = true
					return
				}
				for _, m := range linkWithTitle.FindAllStringSubmatch(text, -1) {
					target := roadmapLink(doc.Path, m[1])
					if target == "" || isRoadmap(target) || isRoadmap(target, in.Roadmaps) || parked[target] {
						continue
					}
					if _, exists := byPath[target]; exists {
						inScopeDocs[target] = true
						continue
					}
					if isReferenceLinkTitle(m) || !strings.HasSuffix(target, ".md") || warnedSkipped[target] {
						continue
					}
					warnedSkipped[target] = true
					msg := skippedRoadmapLinkMessage(in.Root, m[1], target)
					report.Warnings = append(report.Warnings, SyncNote{
						File:    doc.Path,
						Heading: heading,
						Line:    line,
						Path:    target,
						Rule:    "roadmap-link-skipped",
						Message: msg,
					})
				}
			})
			skippedRoadmapLines[doc.Path] = skippedLines
		}
	} else {
		for _, doc := range in.Documents {
			if isRoadmap(doc.Path) {
				parkedLines[doc.Path] = map[int]bool{}
				roadmapLines(doc, func(line int, _ string, inParked bool) { parkedLines[doc.Path][line] = inParked })
			}
		}
	}

	var blocks []syncBlock
	var rawSkipped []skippedDirective
	inScopeDocuments := in.Documents
	if scoped {
		inScopeDocuments = make([]SyncDocument, 0, len(inScopeDocs))
	}
	bad := map[string]bool{}
	for _, doc := range in.Documents {
		if scoped && !inScopeDocs[doc.Path] {
			rawSkipped = append(rawSkipped, scanSkippedDirectives(doc.Path, doc.Content, nil)...)
			continue
		}
		var skipLine func(int) bool
		if scoped {
			inScopeDocuments = append(inScopeDocuments, doc)
			if lines := skippedRoadmapLines[doc.Path]; len(lines) > 0 {
				skipLine = func(line int) bool { return lines[line] }
				rawSkipped = append(rawSkipped, scanSkippedDirectives(doc.Path, doc.Content, skipLine)...)
			}
		}
		found, findings := parseItemBlocksScoped(doc.Path, doc.Content, skipLine)
		for i := range found {
			if !scoped {
				found[i].parked = parked[doc.Path] || parkedLines[doc.Path][found[i].line]
			}
			if ref := found[i].payload.Workflow; ref != "" {
				rule, message := "", ""
				if !WorkflowRefValid(ref) {
					rule, message = "invalid-workflow", "workflow must have the form <name>@v<N>"
				} else if ref != SingleWorkerWorkflow {
					if path, _, err := ResolveWorkflowFile(in.Root, ref); err != nil {
						rule, message = "workflow-missing", "workflow file config/tillr/workflows/"+ref+".json does not exist"
					} else if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
						rule, message = "workflow-missing", "workflow file config/tillr/workflows/"+ref+".json does not exist"
					}
				}
				if rule != "" {
					findings = append(findings, SyncNote{File: doc.Path, Heading: found[i].heading, Line: found[i].line, ItemID: found[i].payload.ItemID, Rule: rule, Message: message})
				}
			}
			report.Warnings = append(report.Warnings, proseWarnings(found[i])...)
		}
		blocks = append(blocks, found...)
		for _, f := range findings {
			bad[f.File] = true
		}
		report.Findings = append(report.Findings, findings...)
	}
	bugLinked := bugRoadmapTargets(inScopeDocuments, in.Roadmaps)
	bugBlocks, bugFindings := parseBugRecords(inScopeDocuments, bugLinked, parked)
	blocks = append(blocks, bugBlocks...)
	for _, f := range bugFindings {
		bad[f.File] = true
	}
	report.Findings = append(report.Findings, bugFindings...)
	if scoped {
		sort.Slice(rawSkipped, func(i, j int) bool {
			if rawSkipped[i].file != rawSkipped[j].file {
				return rawSkipped[i].file < rawSkipped[j].file
			}
			return rawSkipped[i].line < rawSkipped[j].line
		})
		report.SkippedBlocks = make([]SyncSkippedBlock, len(rawSkipped))
		for i, s := range rawSkipped {
			report.SkippedBlocks[i] = SyncSkippedBlock{File: s.file, ItemID: s.itemID}
		}
		report.SkippedCount = len(report.SkippedBlocks)
		report.Documents = len(inScopeDocuments)
	}
	blocks = roadmapBlocks(inScopeDocuments, blocks, in.Roadmaps)
	report.Blocks = len(blocks)
	report.SkippedRoadmapEntries = skippedOpenRoadmapEntries(inScopeDocuments, blocks, in.Roadmaps)

	// One id, one block, across every document: two blocks with one id are two definitions
	// of one item, and neither file can be trusted to be the one meant.
	byID := map[string][]syncBlock{}
	for _, b := range blocks {
		if b.payload.ItemID != "" {
			byID[b.payload.ItemID] = append(byID[b.payload.ItemID], b)
		}
	}
	for id, same := range byID {
		if len(same) < 2 {
			continue
		}
		places := make([]string, len(same))
		for i, b := range same {
			places[i] = fmt.Sprintf("%s:%d", b.file, b.line)
		}
		sort.Strings(places)
		for _, b := range same {
			report.Findings = append(report.Findings, note(b, "duplicate-id",
				fmt.Sprintf("item %q is declared by more than one block (%s)", id, strings.Join(places, ", "))))
			bad[b.file] = true
		}
	}

	held := map[string]storedState{}
	if r != nil {
		// tillr-store init creates the core schema, not the item materialization.
		// Until a writing item operation creates it, this reader holds no items.
		// Check the schema rather than suppressing query errors on an existing table.
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'items')`).Scan(&exists); err != nil {
			return syncPlan{}, Internalf("checking the stored item schema: %v", err)
		}
		if exists {
			var err error
			if held, err = readStoredStates(r); err != nil {
				return syncPlan{}, err
			}
		} else {
			r = nil
		}
	}

	if _, err := designStageRoles(in.Root); err != nil {
		return syncPlan{}, err
	}
	designMirror, err := planDesignMirror(ctx, r, in, held, finished, blocks)
	if err != nil {
		return syncPlan{}, err
	}
	if !in.Partial {
		designMirror.resolves = append(designMirror.resolves, planRetiredBugRecords(held, bugLinked, finished)...)
	}
	report.IceboxWithoutDoc = designMirror.iceboxNoDoc

	// Companion plans: the tasks of a DECIDED plan become items beside the design's own.
	partialCompanionOnly := in.Partial && len(in.Roadmaps) == 0
	if !partialCompanionOnly || hasCompanionPlanDoc(in.Documents) {
		rd := collectRoutedDesigns(in)
		report.MirroredRoadmaps = append([]string(nil), rd.mirroredRoadmaps...)
		candidates := companionCandidates(rd, held, finished)
		if partialCompanionOnly {
			candidates = partialCompanionCandidates(in.Documents)
		}
		if len(candidates) > 0 {
			var index vantage.VantageIndex
			if designMirror.index != nil {
				index = *designMirror.index
			} else if index, err = readDesignIndex(ctx, in); err != nil {
				return syncPlan{}, err
			}
			declaredIDs := make(map[string]bool, len(byID))
			blockDesignOwners := make(map[string][]string)
			for id, bs := range byID {
				declaredIDs[id] = true
				for _, b := range bs {
					if target := cleanDocRef(b.payload.DesignDoc); target != "" {
						blockDesignOwners[target] = append(blockDesignOwners[target], id)
					}
				}
			}
			companion, err := planCompanionPlans(r, in, rd, index, held, d, finished, declaredIDs, blockDesignOwners)
			if err != nil {
				return syncPlan{}, err
			}
			designMirror.companion = companion
			report.CompanionPlansRead = companion.read
			report.CompanionPlansSkipped = companion.skippedSketch
			designMirror.creates = append(designMirror.creates, companion.creates...)
			designMirror.updates = append(designMirror.updates, companion.updates...)
			designMirror.closes = append(designMirror.closes, companion.closes...)
			designMirror.unchanged = append(designMirror.unchanged, companion.unchanged...)
			designMirror.parkedIDs = append(designMirror.parkedIDs, companion.parked...)
			designMirror.unparkedIDs = append(designMirror.unparkedIDs, companion.unparked...)
			settleAcceptedDecidedCompanionDesigns(&designMirror, rd.byPath, held, finished, companion)
			report.Warnings = append(report.Warnings, companion.warnings...)
			report.Findings = append(report.Findings, companion.findings...)
			report.Frozen = append(report.Frozen, companion.frozen...)
			report.SkippedFiles = append(report.SkippedFiles, companion.skipped...)
		}
	}

	// Refuse only new copies of an unfinished stored item. Existing version-suffixed
	// ids keep their definitions and history; sync does not retroactively rename them.
	for _, b := range blocks {
		id := b.payload.ItemID
		if _, exists := held[id]; exists {
			continue
		}
		match := cloneIDShape.FindStringSubmatch(id)
		if match == nil {
			continue
		}
		original := match[1]
		// A legacy in-progress row still represents a held run for clone protection,
		// even though sync treats frozen legacy rows as finished document residue.
		if st, exists := held[original]; exists && (!finished(st.state) || st.state == "in-progress") {
			report.Findings = append(report.Findings, note(b, "clone-of-held-item",
				fmt.Sprintf("item %q copies held item %q in state %q; retry the original under its own id with tillr drain retry --item %s (see tillr drain retry --help)", id, original, st.state, original)))
			bad[b.file] = true
		}
	}

	// A blocker must be something: a block some document declares, or an item the store
	// already holds.
	for _, b := range blocks {
		for _, blocker := range b.payload.BlockedBy {
			if _, declared := byID[blocker]; declared {
				continue
			}
			if _, stored := held[blocker]; stored {
				continue
			}
			report.Findings = append(report.Findings, note(b, "unknown-blocker",
				fmt.Sprintf("blocked_by names %q, which no document block declares and the store does not hold", blocker)))
			bad[b.file] = true
		}
	}
	// Class weakening is a finding even when text is frozen, including in dry runs.
	if r != nil {
		for _, b := range blocks {
			if bad[b.file] {
				continue
			}
			stored, found, err := storedItem(r, b.payload.ItemID)
			if err != nil {
				return syncPlan{}, err
			}
			if found {
				if err := checkClaimMoves(b.payload.ItemID, stored.Criteria, b.payload.Criteria); err != nil {
					rejection, _ := RejectionOf(err)
					report.Findings = append(report.Findings, note(b, rejection.Rule, err.Error()))
					bad[b.file] = true
				}
			}
		}
	}
	// A blocker declared only in a file that writes nothing will not exist when this block's
	// edge is written. That makes this file a finding too, and the rule is applied until no
	// file changes, since one skipped file can strand another.
	for changed := true; changed; {
		changed = false
		for _, b := range blocks {
			if bad[b.file] {
				continue
			}
			for _, blocker := range b.payload.BlockedBy {
				if _, stored := held[blocker]; stored {
					continue
				}
				usable := false
				for _, decl := range byID[blocker] {
					if !bad[decl.file] {
						usable = true
					}
				}
				if usable {
					continue
				}
				report.Findings = append(report.Findings, note(b, "blocker-unavailable",
					fmt.Sprintf("blocked_by names %q, whose only block is in a document with a finding, and the store does not hold it", blocker)))
				bad[b.file] = true
				changed = true
				break
			}
		}
	}

	if !in.Partial {
		fed, unsharedIDs, oldest := unsharedOpenFromDocs(in.Documents, held, finished)
		report.DocumentFed = fed
		report.UnsharedOpenIDs = unsharedIDs
		report.UnsharedOpen = len(unsharedIDs)
		report.UnsharedOpenOldest = oldest
		// Only Git-landing promises to remove a deliverable terminal item's block. Another use may
		// declare these spellings as unfinished states with ordinary document updates.
		staleLanding := func(st storedState) bool {
			return d.Name == definition.GitLeanName && d.IsFinished(st.state) && (st.state == "landed" || st.state == "resolved-elsewhere" || IsResolvedElsewhereClose(st.state, st.closeReason))
		}
		for _, b := range blocks {
			if st, ok := held[b.payload.ItemID]; ok && staleLanding(st) {
				report.StaleDocBlockIDs = append(report.StaleDocBlockIDs, b.payload.ItemID)
			}
		}
		report.StaleDocBlocks = len(report.StaleDocBlockIDs)
	}
	staleLanding := func(st storedState) bool {
		return d.Name == definition.GitLeanName && d.IsFinished(st.state) && (st.state == "landed" || st.state == "resolved-elsewhere" || IsResolvedElsewhereClose(st.state, st.closeReason))
	}

	// Classify every block of a file with no finding.
	perFile := map[string]*fileWrites{}
	var fileOrder []string
	var placements []sourcePlacement
	for _, b := range blocks {
		if bad[b.file] {
			continue
		}
		// A landed block is stale document residue, not a definition to apply.
		// Skipping just this block lets its file's other items sync normally.
		if st, ok := held[b.payload.ItemID]; ok && staleLanding(st) {
			continue
		}
		desired := b.payload
		if !b.parked {
			desired.RoadmapMilestone = b.milestone
		}
		desired.Topics = withMilestoneTopic(b.payload.Topics, desired.RoadmapMilestone)
		var stored itemPayload
		found := false
		if r != nil {
			var err error
			if stored, found, err = storedItem(r, desired.ItemID); err != nil {
				return syncPlan{}, err
			}
		}
		fw := perFile[b.file]
		if fw == nil {
			fw = &fileWrites{file: b.file, heading: map[string]SyncNote{}, created: map[string]bool{}}
			perFile[b.file] = fw
			fileOrder = append(fileOrder, b.file)
		}
		fw.heading[desired.ItemID] = note(b, "", "")
		if !found {
			desired.State = d.Ready
			if b.parked && d.HasState("not-started") {
				desired.State = "not-started"
			}
			fw.payloads = append(fw.payloads, desired)
			fw.created[desired.ItemID] = true
			placements = append(placements, sourcePlacement{desired.ItemID, b.attributes["from"]})
			report.Created = append(report.Created, desired.ItemID)
			continue
		}
		// Legacy lists are inert history. Sync neither compares the declaration's
		// retired paths attribute nor clears the previously stored value.
		desired.AllowedPaths = stored.AllowedPaths
		desired.After = stored.After
		// A block that omits workflow carries no replacement value. Keep the stored
		// selection, including an operator edit; an explicit block workflow still wins.
		if desired.Workflow == "" {
			desired.Workflow = stored.Workflow
		}
		// An operator's explicit seat (tillr-item edit --seat) is stored state the
		// block does not own: later document reconciliations must not reset it.
		if stored.SeatOverride {
			desired.Seat = stored.Seat
		}
		var err error
		if desired.BlockedBy, err = preserveRuntimeBlockedBy(r, held, desired.ItemID, desired.BlockedBy, stored.BlockedBy); err != nil {
			return syncPlan{}, err
		}
		desired.BlockedBy = omitResolvedElsewhereBlockers(held, desired.BlockedBy)
		// Only a whole sync can observe that a roadmap no longer parks this document.
		unpark := !in.Partial && stored.State == "not-started" && !b.parked
		park := stored.State == "in-queue" && b.parked && d.HasState("not-started")
		// A parked block sits outside any milestone, and a finished row is terminal: keep the
		// stored milestone there. A configured roadmap's partial sync moves unfinished blocks.
		partialNoRoadmap := in.Partial && len(in.Roadmaps) == 0
		if partialNoRoadmap || finished(stored.State) || (b.parked && stored.State != d.Ready) {
			desired.RoadmapMilestone = stored.RoadmapMilestone
			desired.Topics = withMilestoneTopic(b.payload.Topics, desired.RoadmapMilestone)
		}
		field := syncDefinitionDiff(desired, stored)
		milestoneChanged := desired.RoadmapMilestone != stored.RoadmapMilestone
		if field == "" && !unpark && !park && !milestoneChanged {
			report.Unchanged = append(report.Unchanged, desired.ItemID)
			continue
		}
		// A finished item's stored definition stands whatever the block says, and it is
		// reported as state-terminal, not as a judged freeze: the item cannot change anyway.
		if finished(stored.State) && stored.State != d.Closed {
			report.Frozen = append(report.Frozen, note(b, "state-terminal",
				fmt.Sprintf("item %q is %q; its stored definition stands", stored.ItemID, stored.State)))
			continue
		}
		// Class-only hardening does not rewrite what the judge read.
		withoutClaims := desired
		withoutClaims.Criteria = append([]criterion(nil), desired.Criteria...)
		for i := range withoutClaims.Criteria {
			for _, held := range stored.Criteria {
				if held.CriterionID == withoutClaims.Criteria[i].CriterionID {
					withoutClaims.Criteria[i].ClaimClass = held.ClaimClass
				}
			}
		}
		// Routing is not part of the frozen definition: compare the block's own topics with the
		// stored milestone's slug, so a milestone move alone does not freeze topics.
		withoutClaims.Topics = withMilestoneTopic(b.payload.Topics, stored.RoadmapMilestone)
		if judged := judgedCriterion(stored); judged != "" && syncDefinitionDiff(withoutClaims, stored) != "" {
			report.Frozen = append(report.Frozen, note(b, "definition-frozen",
				fmt.Sprintf("the block's %s differs from the store's, and criterion %q already carries the state %q, so the stored definition stands: a presented criterion is not rewritten", field, judged, criterionState(stored, judged))))
			if !park && !unpark && !milestoneChanged {
				continue
			}
			// Routing is independent of the frozen definition. Preserve what
			// the judge read while applying only the state/rank transition.
			m := desired.RoadmapMilestone
			desired = stored
			desired.RoadmapMilestone = m
			desired.Topics = withMilestoneTopic(stored.Topics, m)
		}
		// The definition is the document's; everything the store learned is the store's.
		desired.State = stored.State
		desired.Rank = stored.Rank
		if park {
			desired.State, desired.Rank = "not-started", ""
			report.Parked = append(report.Parked, desired.ItemID)
		}
		if unpark {
			desired.State, desired.Rank = d.Ready, ""
			report.Unparked = append(report.Unparked, desired.ItemID)
		}
		fw.payloads = append(fw.payloads, desired)
		if desired.Rank == "" && InOrder(desired.State) {
			placements = append(placements, sourcePlacement{desired.ItemID, ""})
		}
		report.Updated = append(report.Updated, desired.ItemID)
	}
	for file := range bad {
		report.SkippedFiles = append(report.SkippedFiles, file)
	}

	writes, err := orderFileWrites(perFile, fileOrder)
	if err != nil {
		return syncPlan{}, err
	}
	for _, tr := range designMirror.creates {
		report.Created = append(report.Created, tr.id)
	}
	for _, tr := range designMirror.updates {
		report.Updated = append(report.Updated, tr.id)
	}
	for _, tr := range designMirror.resolves {
		report.Updated = append(report.Updated, tr.id)
	}
	for _, tr := range designMirror.closes {
		report.Updated = append(report.Updated, tr.id)
	}
	report.Unchanged = append(report.Unchanged, designMirror.unchanged...)
	report.Parked = append(report.Parked, designMirror.parkedIDs...)
	report.Unparked = append(report.Unparked, designMirror.unparkedIDs...)
	for _, id := range designMirror.spineOrder {
		placements = append(placements, sourcePlacement{id, ""})
	}
	placements = append(placements, designMirror.companion.placements...)

	var allowed, allowedDocs map[string]bool
	if scoped {
		allowed = map[string]bool{}
		for _, b := range blocks {
			if b.payload.ItemID != "" {
				allowed[b.payload.ItemID] = true
			}
		}
		for _, e := range designMirror.entries {
			allowed[e.id] = true
		}
		for _, id := range designMirror.companion.ids {
			allowed[id] = true
		}
		for _, tr := range designMirror.resolves {
			allowed[tr.id] = true
		}
		for _, tr := range designMirror.closes {
			allowed[tr.id] = true
		}
		allowedDocs = inScopeDocs
	} else if in.Partial {
		allowed = docshare.Declared(in.Documents)
		allowedDocs = allowedDocuments(in)
	}
	var disabledRepair *itemPayload
	if !in.Partial && in.Root != "" {
		var err error
		disabledRepair, err = planDisabledRepair(r, in.Root, d, writes)
		if err != nil {
			return syncPlan{}, err
		}
		if disabledRepair != nil {
			report.Created = append(report.Created, disabledRepair.ItemID)
		}
	}
	parkingMap := map[string]bool{}
	for _, id := range report.Parked {
		parkingMap[id] = true
	}
	for _, e := range designMirror.entries {
		if e.parkedOnly {
			parkingMap[e.id] = true
		}
	}
	payloadStates := map[string]string{}
	for _, fw := range writes {
		for _, p := range fw.payloads {
			payloadStates[p.ItemID] = p.State
		}
	}
	for _, tr := range designMirror.creates {
		payloadStates[tr.id] = tr.toState
	}
	for _, tr := range designMirror.updates {
		payloadStates[tr.id] = tr.toState
	}
	for _, tr := range designMirror.resolves {
		payloadStates[tr.id] = tr.toState
	}
	for _, tr := range designMirror.closes {
		payloadStates[tr.id] = tr.toState
	}
	roadmap := planRoadmapRanks(in, inScopeDocuments, blocks, designMirror, held, parkingMap, payloadStates)
	return syncPlan{report: report, writes: writes, placements: placements, allowed: allowed, allowedDocs: allowedDocs, designMirror: designMirror, roadmap: roadmap, disabledRepair: disabledRepair}, nil
}

// orderFileWrites answers the files with writes in an order where a file is written after
// the files holding the blockers its items name, and each file's items in an order where a
// blocker is written before the item it blocks. Files that block each other both ways are
// written in path order, and Apply's own edge rule then refuses the one that cannot go first,
// which becomes that file's finding.
func orderFileWrites(perFile map[string]*fileWrites, order []string) ([]fileWrites, error) {
	owner := map[string]string{}
	for _, file := range order {
		for _, p := range perFile[file].payloads {
			owner[p.ItemID] = file
		}
	}
	sort.Strings(order)
	done := map[string]bool{}
	var out []fileWrites
	for len(done) < len(order) {
		pick := ""
		for _, file := range order {
			if done[file] {
				continue
			}
			ready := true
			for _, p := range perFile[file].payloads {
				for _, blocker := range p.BlockedBy {
					if o, ok := owner[blocker]; ok && o != file && !done[o] {
						ready = false
					}
				}
				for _, after := range p.After {
					if o, ok := owner[after]; ok && o != file && !done[o] {
						ready = false
					}
				}
			}
			if ready {
				pick = file
				break
			}
		}
		if pick == "" {
			// The remaining files block each other: path order, and Apply decides.
			for _, file := range order {
				if !done[file] {
					pick = file
					break
				}
			}
		}
		done[pick] = true
		fw := *perFile[pick]
		if len(fw.payloads) == 0 {
			continue
		}
		ordered, err := orderItems(fw.payloads)
		if err != nil {
			// A cycle inside one file is that file's to fix; Apply would refuse it edge by
			// edge, so the payloads go in document order and the savepoint carries the refusal.
			ordered = fw.payloads
		}
		fw.payloads = ordered
		out = append(out, fw)
	}
	return out, nil
}

// storedState is the part of a stored item the counters read.
type storedState struct {
	kind         string
	state        string
	closeReason  string
	designDoc    string
	bodyRef      string
	roadmapFile  string
	filedBy      string
	intakeSource string
	updatedAt    int64
	// storeDeclared is an item whose record is its declaration, so it is never unshared:
	// one carrying its workflow's arguments, which no document block can carry, or a filed
	// request, whose words the store holds (request.go).
	storeDeclared bool
}

func isDesignStoredItem(id string, st storedState) bool {
	if st.kind != "" {
		return st.kind == "design"
	}
	return isDesignItemID(id)
}

func readStoredStates(r *store.Reader) (map[string]storedState, error) {
	var hasArgs bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'workflow_args')`).Scan(&hasArgs); err != nil {
		return nil, Internalf("checking workflow arguments: %v", err)
	}
	var hasKind bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
		return nil, Internalf("checking item kind: %v", err)
	}
	var hasIntakeSource bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'intake_source')`).Scan(&hasIntakeSource); err != nil {
		return nil, Internalf("checking intake source: %v", err)
	}
	var hasRoadmapFile bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'roadmap_file')`).Scan(&hasRoadmapFile); err != nil {
		return nil, Internalf("checking roadmap file: %v", err)
	}
	kindColumn := "''"
	designCond := "item_id LIKE 'item-design-%'"
	if hasKind {
		kindColumn = "COALESCE(kind, '')"
		designCond = "(COALESCE(kind, '') = 'design' OR (COALESCE(kind, '') = '' AND item_id LIKE 'item-design-%'))"
	}
	intakeSourceColumn := "''"
	if hasIntakeSource {
		intakeSourceColumn = "COALESCE(intake_source, '')"
	}
	roadmapFileColumn := "''"
	if hasRoadmapFile {
		roadmapFileColumn = "COALESCE(roadmap_file, '')"
	}
	argsColumn := "0"
	if hasArgs {
		argsColumn = "COALESCE(workflow_args, '') != ''"
	}
	var hasRequests bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'request_words')`).Scan(&hasRequests); err != nil {
		return nil, Internalf("checking request words: %v", err)
	}
	if hasRequests {
		argsColumn = "(" + argsColumn + " OR item_id IN (SELECT item_id FROM request_words))"
	}
	rows, err := r.Query(`SELECT item_id, `+kindColumn+`, state, COALESCE(close_reason, ''), COALESCE(updated_at, 0), COALESCE(design_doc, ''), COALESCE(body_ref, ''), `+roadmapFileColumn+`, CASE WHEN `+designCond+` THEN COALESCE((SELECT json_extract(payload, '$.filed_by') FROM events WHERE kind = ? AND object_id = items.item_id ORDER BY seq ASC LIMIT 1), '') ELSE '' END, `+intakeSourceColumn+`, `+argsColumn+` FROM items`, AddKind)
	if err != nil {
		return nil, Internalf("reading the stored items: %v", err)
	}
	defer rows.Close()
	held := map[string]storedState{}
	for rows.Next() {
		var id string
		var st storedState
		if err := rows.Scan(&id, &st.kind, &st.state, &st.closeReason, &st.updatedAt, &st.designDoc, &st.bodyRef, &st.roadmapFile, &st.filedBy, &st.intakeSource, &st.storeDeclared); err != nil {
			return nil, Internalf("reading a stored item: %v", err)
		}
		held[id] = st
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("reading the stored items: %v", err)
	}
	return held, nil
}

// SyncStoreState retains the stored item states and definition read inside a ReadTx so
// document sharing and prose checks can run after the read transaction closes.
type SyncStoreState struct {
	def  definition.Definition
	held map[string]storedState
}

// ReadSyncStoreState reads the stored item states and definition from r without touching
// the filesystem or starting subprocesses.
func ReadSyncStoreState(r *store.Reader) (SyncStoreState, error) {
	d, err := itemDefinition(r)
	if err != nil {
		return SyncStoreState{}, err
	}
	held := map[string]storedState{}
	if r != nil {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'items')`).Scan(&exists); err != nil {
			return SyncStoreState{}, Internalf("checking the stored item schema: %v", err)
		}
		if exists {
			if held, err = readStoredStates(r); err != nil {
				return SyncStoreState{}, err
			}
		}
	}
	return SyncStoreState{def: d, held: held}, nil
}

// CheckDocumentSharing evaluates DocumentFed, UnsharedOpenIDs, and ProseRewriteFindings
// against a pre-read SyncStoreState without opening or holding a store transaction.
func CheckDocumentSharing(s SyncStoreState, root string, docs []SyncDocument) (bool, []string, map[string][]SyncNote, error) {
	if _, err := designStageRoles(root); err != nil {
		return false, nil, nil, err
	}
	var report SyncReport
	for _, doc := range docs {
		found, findings := parseItemBlocksScoped(doc.Path, doc.Content, nil)
		for i := range found {
			report.Warnings = append(report.Warnings, proseWarnings(found[i])...)
		}
		report.Findings = append(report.Findings, findings...)
	}
	finished := func(state string) bool { return s.def.IsFinished(state) || frozenStates[state] }
	fed, unsharedIDs, _ := unsharedOpenFromDocs(docs, s.held, finished)
	return fed, unsharedIDs, ProseRewriteFindings(report), nil
}

// UnsharedOpenIDsForItems reports whether the repository is document-fed and which
// of itemIDs are open, non-store-declared items absent from docs and their companion plans.
func UnsharedOpenIDsForItems(r *store.Reader, docs []SyncDocument, itemIDs []string) (bool, []string, error) {
	if len(itemIDs) == 0 || r == nil {
		return false, nil, nil
	}
	declaredDef, err := definition.ForReader(r)
	if err != nil {
		return false, nil, err
	}
	finished := func(state string) bool { return declaredDef.Parsed.IsFinished(state) }
	var hasArgs, hasKind, hasRequests bool
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'workflow_args')`).Scan(&hasArgs); err != nil {
		return false, nil, Internalf("checking workflow arguments: %v", err)
	}
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM pragma_table_info('items') WHERE name = 'kind')`).Scan(&hasKind); err != nil {
		return false, nil, Internalf("checking item kind: %v", err)
	}
	if err := r.QueryRow(`SELECT EXISTS (SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'request_words')`).Scan(&hasRequests); err != nil {
		return false, nil, Internalf("checking request words: %v", err)
	}
	kindColumn := "''"
	if hasKind {
		kindColumn = "COALESCE(kind, '')"
	}
	argsColumn := "0"
	if hasArgs {
		argsColumn = "COALESCE(workflow_args, '') != ''"
	}
	if hasRequests {
		argsColumn = "(" + argsColumn + " OR item_id IN (SELECT item_id FROM request_words))"
	}
	held := map[string]storedState{}
	const chunk = 400
	for start := 0; start < len(itemIDs); start += chunk {
		end := start + chunk
		if end > len(itemIDs) {
			end = len(itemIDs)
		}
		batch := itemIDs[start:end]
		args := make([]any, len(batch))
		for i, id := range batch {
			args[i] = id
		}
		ph := strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",")
		rows, err := r.Query(`SELECT item_id, `+kindColumn+`, state, `+argsColumn+` FROM items WHERE item_id IN (`+ph+`)`, args...)
		if err != nil {
			return false, nil, Internalf("reading stored items for sharing check: %v", err)
		}
		for rows.Next() {
			var id string
			var st storedState
			if err := rows.Scan(&id, &st.kind, &st.state, &st.storeDeclared); err != nil {
				rows.Close()
				return false, nil, Internalf("reading stored item for sharing check: %v", err)
			}
			held[id] = st
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return false, nil, Internalf("reading stored items for sharing check: %v", err)
		}
		rows.Close()
	}
	fed, unsharedIDs, _ := unsharedOpenFromDocs(docs, held, finished)
	return fed, unsharedIDs, nil
}

func unsharedOpenFromDocs(docs []SyncDocument, held map[string]storedState, finished func(string) bool) (bool, []string, string) {
	states := make(map[string]string, len(held))
	for id, st := range held {
		states[id] = st.state
	}
	fed, missing := docshare.SharingWithFinished(docs, states, finished)
	unshared := make(map[string]bool, len(missing))
	shared := companionPlanIDs(docs)
	for _, id := range missing {
		// A companion plan task is declared by its plan, not by a document block.
		if !shared[id] {
			unshared[id] = true
		}
	}
	ids := make([]string, 0, len(held))
	for id := range held {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	unsharedIDs := []string{}
	var oldest int64
	oldestSet := false
	for _, id := range ids {
		st := held[id]
		if !unshared[id] || ProseRewriteOriginal(id) != "" || st.storeDeclared || isDesignStoredItem(id, st) || isBugItemID(id) || isGraduateItemID(id) || IsDisabledRepairID(id) {
			continue
		}
		unsharedIDs = append(unsharedIDs, id)
		if !oldestSet || st.updatedAt < oldest {
			oldest, oldestSet = st.updatedAt, true
		}
	}
	oldestText := ""
	if oldestSet {
		oldestText = time.UnixMilli(oldest).UTC().Format(time.RFC3339Nano)
	}
	return fed, unsharedIDs, oldestText
}

func isDocumentIntakeSource(source string) bool {
	switch source {
	case IntakeSourceSyncBlock, IntakeSourceSyncDesign, IntakeSourceSyncPlan:
		return true
	default:
		return false
	}
}

func readDepAddedTargets(r *store.Reader, itemID string) (map[string]bool, error) {
	if r == nil {
		return nil, nil
	}
	rows, err := r.Query(`SELECT payload FROM events WHERE kind = ? AND object_id = ?`, DepKind, itemID)
	if err != nil {
		return nil, Internalf("reading item.dep events for %q: %v", itemID, err)
	}
	defer rows.Close()
	added := map[string]bool{}
	for rows.Next() {
		var raw string
		if err := rows.Scan(&raw); err != nil {
			return nil, Internalf("reading item.dep payload for %q: %v", itemID, err)
		}
		var ev struct {
			Added []string `json:"added"`
		}
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			return nil, Internalf("decoding item.dep payload for %q: %v", itemID, err)
		}
		for _, dep := range ev.Added {
			if dep != "" {
				added[dep] = true
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, Internalf("reading item.dep events for %q: %v", itemID, err)
	}
	return added, nil
}

// omitResolvedElsewhereBlockers keeps a plan block from resurrecting an edge that the
// store already closed with the resolved-elsewhere disposition.
func omitResolvedElsewhereBlockers(held map[string]storedState, blockers []string) []string {
	kept := make([]string, 0, len(blockers))
	for _, blocker := range blockers {
		if st, ok := held[blocker]; ok && IsResolvedElsewhereClose(st.state, st.closeReason) {
			continue
		}
		kept = append(kept, blocker)
	}
	return kept
}

// preserveRuntimeBlockedBy merges runtime-added blocked_by edges from storedBlockedBy
// into blockBlockedBy so tillr item sync does not wipe out dependencies added via
// item.dep or edges to non-document items (such as heavy-repair-*).
func preserveRuntimeBlockedBy(r *store.Reader, held map[string]storedState, itemID string, blockBlockedBy, storedBlockedBy []string) ([]string, error) {
	if len(storedBlockedBy) == 0 {
		return blockBlockedBy, nil
	}
	blockSet := make(map[string]bool, len(blockBlockedBy))
	for _, dep := range blockBlockedBy {
		blockSet[dep] = true
	}
	var extra []string
	for _, dep := range storedBlockedBy {
		if !blockSet[dep] {
			extra = append(extra, dep)
		}
	}
	if len(extra) == 0 {
		return blockBlockedBy, nil
	}
	depAdded, err := readDepAddedTargets(r, itemID)
	if err != nil {
		return nil, err
	}
	var preserved []string
	for _, dep := range extra {
		if depAdded[dep] {
			preserved = append(preserved, dep)
			continue
		}
		if strings.HasPrefix(dep, "heavy-repair-") {
			preserved = append(preserved, dep)
			continue
		}
		if st, ok := held[dep]; ok && st.intakeSource != "" && !isDocumentIntakeSource(st.intakeSource) {
			preserved = append(preserved, dep)
			continue
		}
	}
	if len(preserved) == 0 {
		return blockBlockedBy, nil
	}
	merged := make([]string, 0, len(blockBlockedBy)+len(preserved))
	merged = append(merged, blockBlockedBy...)
	merged = append(merged, preserved...)
	sort.Strings(merged)
	return merged, nil
}

// definitionDiff names the first field of the item's definition where the block and the
// store disagree, or "" when they agree. The definition is everything sync derives from the
// document; the item's state, its rank and its criteria's states are not part of it.
func syncDefinitionDiff(block, stored itemPayload) string {
	field := definitionDiff(block, stored)
	if field == "" && isBugItemID(block.ItemID) && block.Task != stored.Task {
		return "task"
	}
	return field
}

func definitionDiff(block, stored itemPayload) string {
	switch {
	case block.Title != stored.Title:
		return "title"
	case block.BodyRef != stored.BodyRef:
		return "body_ref"
	case block.DesignDoc != stored.DesignDoc:
		return "design_doc"
	case block.Seat != stored.Seat:
		return "seat"
	case block.Express != stored.Express:
		return "express"
	case block.Exclusive != stored.Exclusive:
		return "exclusive"
	case block.TrunkRepair != stored.TrunkRepair:
		return "trunk_repair"
	case block.JudgeMode != stored.JudgeMode:
		return "judge"
	case block.Workflow != stored.Workflow:
		return "workflow"
	case block.Prose != stored.Prose:
		return "prose"
	case !sameTopicValues(block.Topics, stored.Topics):
		return "topics"
	case strings.Join(block.AllowedPaths, "\x00") != strings.Join(stored.AllowedPaths, "\x00"):
		return "paths"
	case strings.Join(block.BlockedBy, "\x00") != strings.Join(stored.BlockedBy, "\x00"):
		return "blocked_by"
	case len(block.Criteria) != len(stored.Criteria):
		return "criteria"
	}
	for i, c := range block.Criteria {
		if c.CriterionID != stored.Criteria[i].CriterionID || c.Text != stored.Criteria[i].Text || c.ClaimClass != stored.Criteria[i].ClaimClass || c.LiveCheck != stored.Criteria[i].LiveCheck {
			return "criterion " + c.CriterionID
		}
	}
	return ""
}

// judgedCriterion answers the first stored criterion carrying a state, or "".
func judgedCriterion(stored itemPayload) string {
	for _, c := range stored.Criteria {
		if c.State != "" {
			return c.CriterionID
		}
	}
	return ""
}

func criterionState(stored itemPayload, id string) string {
	for _, c := range stored.Criteria {
		if c.CriterionID == id {
			return c.State
		}
	}
	return ""
}

// note locates a finding, warning or frozen report at its block.
func note(b syncBlock, rule, message string) SyncNote {
	return SyncNote{File: b.file, Heading: b.heading, Line: b.line, ItemID: b.payload.ItemID, Rule: rule, Message: message}
}

// parkedDocuments answers the documents a roadmap's `## Icebox` or `## Exploration` section
// links to, as repo-relative slash paths. Only the roadmaps among the documents are read, so
// the answer is a function of the same tracked files the blocks came from.
func parkedDocuments(docs []SyncDocument, selected ...[]string) map[string]bool {
	parked := map[string]bool{}
	byPath := map[string][]byte{}
	for _, d := range docs {
		byPath[d.Path] = d.Content
	}
	for roadmap, content := range byPath {
		if !isRoadmap(roadmap, selected...) {
			continue
		}
		roadmapLines(SyncDocument{Path: roadmap, Content: content}, func(_ int, line string, inParked bool) {
			if !inParked {
				return
			}
			for _, m := range linkTarget.FindAllStringSubmatch(line, -1) {
				if target := roadmapLink(roadmap, m[1]); target != "" {
					parked[target] = true
				}
			}
		})
	}
	return parked
}

// fenceState tracks fenced code blocks (``` and ~~~) line by line. step answers whether the
// line is fence content or a fence delimiter, which is every line no directive, heading or
// criterion may come from.
type fenceState struct{ docshare.Fence }

func (f *fenceState) step(line string) bool { return f.Step(line) }
func splitLines(content []byte) []string {
	text := strings.ReplaceAll(string(content), "\r\n", "\n")
	return strings.Split(text, "\n")
}

type skippedDirective struct {
	file   string
	line   int
	itemID string
}

func scanSkippedDirectives(file string, content []byte, skipLine func(int) bool) []skippedDirective {
	lines := splitLines(content)
	fenced := make([]bool, len(lines))
	fence := fenceState{}
	for i, line := range lines {
		fenced[i] = fence.step(line)
	}
	var out []skippedDirective
	for i := 0; i < len(lines); i++ {
		if fenced[i] || !directiveStart.MatchString(strings.TrimLeft(lines[i], " \t")) {
			continue
		}
		var text strings.Builder
		end := -1
		for j := i; j < len(lines); j++ {
			text.WriteString(lines[j])
			text.WriteString("\n")
			if strings.Contains(lines[j], "-->") {
				end = j
				break
			}
		}
		id := ""
		if end >= 0 {
			body := text.String()
			body = body[strings.Index(body, "<!--")+len("<!--"):]
			body = body[:strings.Index(body, "-->")]
			body = strings.TrimSpace(body)
			body = strings.TrimSpace(strings.TrimPrefix(body, "tillr:"))
			body = strings.TrimPrefix(body, "item")
			attrs, _ := docshare.Attributes(body)
			id = strings.TrimSpace(attrs["id"])
		}
		if skipLine == nil || skipLine(i+1) {
			out = append(out, skippedDirective{file: file, line: i + 1, itemID: id})
		}
		if end < 0 {
			break
		}
		i = end
	}
	return out
}

// parseItemBlocks answers every item block in one document and the findings its blocks
// carry. It reads no store and no disk: the file's bytes are the whole input.
func parseItemBlocks(file string, content []byte) ([]syncBlock, []SyncNote) {
	return parseItemBlocksScoped(file, content, nil)
}

func parseItemBlocksScoped(file string, content []byte, skipLine func(int) bool) ([]syncBlock, []SyncNote) {
	lines := splitLines(content)
	topics, topicsErr := documentTopics(content)
	fenced := make([]bool, len(lines))
	fence := fenceState{}
	for i, line := range lines {
		fenced[i] = fence.step(line)
	}
	isHeading := func(i int) (string, bool) {
		if fenced[i] {
			return "", false
		}
		m := headingLine.FindStringSubmatch(lines[i])
		if m == nil {
			return "", false
		}
		return strings.TrimSpace(strings.TrimRight(m[2], "#")), true
	}
	isDirective := func(i int) bool {
		return !fenced[i] && directiveStart.MatchString(strings.TrimLeft(lines[i], " \t"))
	}

	var blocks []syncBlock
	var findings []SyncNote
	heading := ""
	sectionStart := 0
	for i := 0; i < len(lines); i++ {
		if h, ok := isHeading(i); ok {
			heading = h
			sectionStart = i + 1
			continue
		}
		if !isDirective(i) {
			continue
		}
		if skipLine != nil && skipLine(i+1) {
			end := -1
			for j := i; j < len(lines); j++ {
				if strings.Contains(lines[j], "-->") {
					end = j
					break
				}
			}
			if end < 0 {
				break
			}
			i = end
			continue
		}
		b := syncBlock{file: file, heading: heading, line: i + 1,
			proseParagraph: hasProseParagraph(lines, fenced, sectionStart, i)}
		b.payload.Topics = topics
		bad := func(rule, format string, args ...any) {
			findings = append(findings, note(b, rule, fmt.Sprintf(format, args...)))
		}
		if topicsErr != nil {
			bad("invalid-topics", "%s", topicsErr)
		}

		// The directive runs to its `-->`, which may be lines below.
		var text strings.Builder
		end := -1
		for j := i; j < len(lines); j++ {
			text.WriteString(lines[j])
			text.WriteString("\n")
			if strings.Contains(lines[j], "-->") {
				end = j
				break
			}
		}
		if end < 0 {
			bad("malformed-directive", "the directive opened here is never closed with -->")
			break
		}
		b.directiveEnd = end + 1
		body := text.String()
		body = body[strings.Index(body, "<!--")+len("<!--"):]
		body = body[:strings.Index(body, "-->")]
		body = strings.TrimSpace(body)
		body = strings.TrimSpace(strings.TrimPrefix(body, "tillr:"))
		body = strings.TrimPrefix(body, "item")

		attrs, pending := docshare.Attributes(body)
		b.attributes = attrs

		id := strings.TrimSpace(attrs["id"])
		b.payload.ItemID = id
		b.payload.Prose = attrs["prose"]
		b.payload.Workflow = attrs["workflow"]
		if express, named := attrs["express"]; named {
			if express != "true" && express != "false" {
				bad("invalid-express", "express must be true or false")
			}
			b.payload.Express = express == "true"
		}
		if trunkRepair, named := attrs["trunk_repair"]; named {
			if trunkRepair != "true" && trunkRepair != "false" {
				bad("invalid-trunk-repair", "trunk_repair must be true or false")
			}
			b.payload.TrunkRepair = trunkRepair == "true"
		}
		if judge, named := attrs["judge"]; named {
			if judge != "agent" {
				bad("invalid-judge", "judge %q is not agent: omit the attribute for mechanical retirement", judge)
			}
			b.payload.JudgeMode = judge
		}
		for _, f := range pending {
			bad(f[0], "%s", f[1])
		}
		switch {
		case id == "":
			bad("missing-id", "the directive names no id")
		case !itemIDShape.MatchString(id):
			bad("invalid-id", "id %q does not match ^item-[a-z0-9-]+$", id)
		}

		if from, named := attrs["from"]; named && !itemIDShape.MatchString(from) {
			bad("invalid-from", "from %q does not match ^item-[a-z0-9-]+$", from)
		}

		blockers := splitList(attrs["blocked_by"])
		for _, blocker := range blockers {
			if blocker == id && id != "" {
				bad("invalid-blocker", "the item is blocked by itself")
			} else if !itemIDShape.MatchString(blocker) {
				bad("invalid-blocker", "blocked_by carries %q, which is not an item id", blocker)
			}
		}
		sort.Strings(blockers)
		b.payload.BlockedBy = blockers

		if seat, named := attrs["seat"]; named {
			if !ValidSeatName(seat) {
				bad("invalid-seat", invalidSeatName, seat)
			}
			b.payload.Seat = seat
		}

		// The title is the enclosing roadmap bullet's bold lead when the directive sits
		// indented beneath one, and the nearest heading otherwise.
		title := heading
		if indent := len(lines[i]) - len(strings.TrimLeft(lines[i], " \t")); indent > 0 {
			for k := i - 1; k >= 0; k-- {
				if _, ok := isHeading(k); ok {
					break
				}
				if fenced[k] {
					continue
				}
				if m := bulletTitle.FindStringSubmatch(lines[k]); m != nil && len(m[1]) < indent {
					title = strings.TrimSpace(m[2])
					break
				}
			}
		}
		title = strings.TrimSpace(title)
		if title == "" {
			bad("missing-title", "the block has no heading above it and no enclosing bullet, so the item has no title")
		}
		b.payload.Title = title
		b.payload.DesignDoc = file
		b.payload.BodyRef = file
		if heading != "" {
			b.payload.BodyRef = file + "#" + headingSlug(heading)
		}

		// Criteria run from the directive's end to the next heading or directive.
		var criteria []criterion
		seen := map[string]bool{}
		current := -1
		k := end + 1
		for ; k < len(lines); k++ {
			if _, ok := isHeading(k); ok {
				break
			}
			if isDirective(k) {
				break
			}
			if fenced[k] {
				current = -1
				continue
			}
			trimmed := strings.TrimSpace(lines[k])
			if m := criterionLine.FindStringSubmatch(trimmed); m != nil {
				b.criterionLines = append(b.criterionLines, k)
				if seen[m[1]] {
					bad("duplicate-criterion", "criterion %q appears twice", m[1])
					current = -1
					continue
				}
				seen[m[1]] = true
				criteria = append(criteria, criterion{CriterionID: m[1], Text: strings.TrimSpace(m[2])})
				current = len(criteria) - 1
				continue
			}
			if trimmed == "" || listMarker.MatchString(trimmed) || strings.HasPrefix(trimmed, "<!--") {
				current = -1
				continue
			}
			if current >= 0 {
				b.criterionLines = append(b.criterionLines, k)
				criteria[current].Text = strings.TrimSpace(criteria[current].Text + " " + trimmed)
			}
		}
		if !seen["c1"] {
			bad("missing-criterion", "the block carries no `- **c1:**` criterion: an item without one has nothing a verdict can judge")
		}
		claimIDs := map[string]bool{}
		for _, entry := range splitList(attrs["claims"]) {
			criterionID, class, ok := strings.Cut(entry, ":")
			criterionID, class = strings.TrimSpace(criterionID), strings.TrimSpace(class)
			if !ok || !claimClasses[class] {
				bad("invalid-claim-class", "claims carries %q: name a criterion and a known claim class", entry)
				continue
			}
			if !seen[criterionID] {
				bad("claim-criterion-missing", "claims names criterion %q, which this block does not carry", criterionID)
				continue
			}
			if claimIDs[criterionID] {
				bad("duplicate-claim", "claims names criterion %q twice", criterionID)
				continue
			}
			claimIDs[criterionID] = true
			for i := range criteria {
				if criteria[i].CriterionID == criterionID {
					criteria[i].ClaimClass = class
				}
			}
		}
		if err := checkCriteria(id, criteria); err != nil {
			rule := "invalid-criteria"
			if rejection, ok := RejectionOf(err); ok {
				rule = rejection.Rule
			}
			bad(rule, "%s", err)
		}
		for _, c := range criteria {
			if c.Text == "" {
				bad("empty-criterion", "criterion %q has no text", c.CriterionID)
			}
		}
		sort.Slice(criteria, func(x, y int) bool { return criteria[x].CriterionID < criteria[y].CriterionID })
		b.payload.Criteria = criteria
		blocks = append(blocks, b)
		// Resume after the directive; the criteria scan does not consume the next heading.
		i = end
	}
	return blocks, findings
}

// badFencePath answers why a fence path cannot be stored, or "".
func badFencePath(p string) string {
	switch {
	case strings.ContainsAny(p, "*?["):
		return "a fence is spelled as path prefixes, never as a pattern"
	case p == "." || p == "./" || p == "/" || p == "..":
		return "it names the whole repository instead of a fence"
	case strings.HasPrefix(p, "/"):
		return "a fence path is repo-relative, not absolute"
	case strings.HasPrefix(p, "./") || strings.HasPrefix(p, "../") || strings.Contains(p, "/../"):
		return "a fence path is a plain repo-relative prefix, not a traversal"
	}
	return ""
}

// splitList is a comma-separated attribute's values, trimmed, with empty entries dropped so a
// trailing comma is not a path.
func splitList(value string) []string {
	out := []string{}
	for _, part := range strings.Split(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

func firstWord(s string) string {
	if i := strings.IndexAny(s, " \t\n"); i >= 0 {
		return s[:i]
	}
	return s
}

// headingSlug is the GitHub-style anchor of a heading: lowercased, letters, digits, `-` and
// `_` kept, spaces turned into hyphens, everything else dropped.
func headingSlug(heading string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(heading) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r) || r == '-' || r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('-')
		}
	}
	return b.String()
}

func uniqueStrings(sorted []string) []string {
	out := sorted[:0]
	for i, s := range sorted {
		if i == 0 || s != sorted[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// SyncEnvelope is the item.sync record for one report.
func SyncEnvelope(report SyncReport, at time.Time) (record.Envelope, error) {
	return envelopeOf(SyncRecordKind, "sync", at, report)
}

// SyncText is the report as a person reads it: the summary, the two residue counters, then
// one line per warning, frozen definition and finding.
func SyncText(report SyncReport, at time.Time) string {
	var b strings.Builder
	label := "sync"
	if report.DryRun {
		label = "sync (dry run, nothing written)"
	}
	skippedCount := report.SkippedCount
	if skippedCount == 0 && len(report.SkippedBlocks) > 0 {
		skippedCount = len(report.SkippedBlocks)
	}
	skippedSummary := ""
	if skippedCount > 0 {
		skippedSummary = fmt.Sprintf(", skipped %d", skippedCount)
	}
	fmt.Fprintf(&b, "%s: %d block(s) in %d tracked document(s): created %d, unchanged %d, updated %d, frozen %d%s\n",
		label, report.Blocks, report.Documents, report.CreatedCount, report.UnchangedCount, report.UpdatedCount, report.FrozenCount, skippedSummary)
	if len(report.MirroredRoadmaps) > 0 {
		fmt.Fprintf(&b, "roadmaps: %d (%s)\n", len(report.MirroredRoadmaps), strings.Join(report.MirroredRoadmaps, ", "))
	} else {
		b.WriteString("roadmaps: 0\n")
	}
	fmt.Fprintf(&b, "companion_plans: %d DECIDED read, %d SKETCH skipped\n", report.CompanionPlansRead, report.CompanionPlansSkipped)
	if len(report.SkippedRoadmapEntries) > 0 {
		fmt.Fprintf(&b, "skipped_roadmap_entries: %d\n", len(report.SkippedRoadmapEntries))
		for _, entry := range report.SkippedRoadmapEntries {
			where := fmt.Sprintf("%s:%d", entry.Roadmap, entry.Line)
			if entry.Heading != "" {
				where += " (" + entry.Heading + ")"
			}
			if entry.Path != "" {
				fmt.Fprintf(&b, "%s: %s: %s\n", entry.Reason, where, entry.Path)
			} else {
				fmt.Fprintf(&b, "%s: %s: %s\n", entry.Reason, where, entry.Title)
			}
		}
	}
	oldest := ""
	if report.UnsharedOpenOldest != "" {
		if t, err := time.Parse(time.RFC3339, report.UnsharedOpenOldest); err == nil {
			oldest = fmt.Sprintf(" (oldest %s)", at.Sub(t).Round(time.Minute))
		}
	}
	if report.Partial {
		b.WriteString("unshared_open: not computed; needs a sync of every document\n")
		b.WriteString("stale_doc_blocks: not computed; needs a sync of every document\n")
	} else {
		fmt.Fprintf(&b, "unshared_open: %d%s\n", report.UnsharedOpen, oldest)
		fmt.Fprintf(&b, "stale_doc_blocks: %d\n", report.StaleDocBlocks)
	}
	if report.IceboxWithoutDoc > 0 {
		fmt.Fprintf(&b, "icebox_without_doc: %d\n", report.IceboxWithoutDoc)
	}
	for _, id := range report.Created {
		fmt.Fprintf(&b, "created: %s\n", id)
	}
	for _, id := range report.Updated {
		fmt.Fprintf(&b, "updated: %s\n", id)
	}
	for _, id := range report.Parked {
		fmt.Fprintf(&b, "parked: %s\n", id)
	}
	for _, id := range report.Unparked {
		fmt.Fprintf(&b, "unparked: %s\n", id)
	}
	for _, p := range report.Placed {
		fmt.Fprintf(&b, "placed: %s at %d", p.ItemID, p.Place)
		if p.From != "" {
			fmt.Fprintf(&b, " from %s", p.From)
		}
		b.WriteByte('\n')
	}
	for _, sb := range report.SkippedBlocks {
		id := sb.ItemID
		if id == "" {
			id = "(missing id)"
		}
		fmt.Fprintf(&b, "skipped: %s %s\n", sb.File, id)
	}
	for _, id := range report.StaleDocBlockIDs {
		fmt.Fprintf(&b, "stale: %s is landed in this store; delete its block\n", id)
	}
	for _, n := range report.Warnings {
		fmt.Fprintf(&b, "warning: %s\n", noteText(n))
	}
	for _, n := range report.Frozen {
		fmt.Fprintf(&b, "frozen: %s\n", noteText(n))
	}
	for _, n := range report.Findings {
		fmt.Fprintf(&b, "finding: %s\n", noteText(n))
	}
	if len(report.SkippedFiles) > 0 {
		fmt.Fprintf(&b, "no item was written from: %s\n", strings.Join(report.SkippedFiles, ", "))
	}
	return b.String()
}

func noteText(n SyncNote) string {
	where := fmt.Sprintf("%s:%d", n.File, n.Line)
	if n.Heading != "" {
		where += fmt.Sprintf(" (%s)", n.Heading)
	}
	id := ""
	if n.ItemID != "" {
		id = " " + n.ItemID
	}
	return fmt.Sprintf("%s%s: %s: %s", where, id, n.Rule, n.Message)
}

// syncWorkingMethods reconciles the tracked working-methods file into working_methods
// (D-WM1, D-WM5). A missing file is an empty tracked set. A tracked entry is written as
// origin 'tracked', state 'active', and wins over a run-staged row with the same key. A
// tracked row whose heading is gone becomes 'retired' with the removed-from-tracked-file
// reason; a heading whose body is malformed keeps its row and is reported as a warning.
func syncWorkingMethods(tx *store.Tx, in SyncInput) ([]SyncNote, error) {
	if in.Root == "" {
		return nil, nil
	}
	file := settings.DefaultWorkingMethodsFile
	if cfg, err := settings.Read(in.Root); err == nil {
		file = cfg.WorkingMethods.File
	}
	raw, err := os.ReadFile(filepath.Join(in.Root, filepath.FromSlash(file)))
	if err != nil && !os.IsNotExist(err) {
		return nil, Internalf("reading %s: %v", file, err)
	}
	entries, problems := ParseWorkingMethods(raw)
	var warnings []SyncNote
	present := map[string]bool{}
	for _, p := range problems {
		if p.Key != "" {
			present[p.Key] = true
		}
		warnings = append(warnings, SyncNote{File: file, Line: p.Line, Heading: p.Key, Rule: "working-method-malformed", Message: p.Message})
	}
	now := in.At.UnixMilli()
	for _, e := range entries {
		present[e.MethodKey] = true
		commands, _ := json.Marshal(nonNilStrings(e.Commands))
		paths, _ := json.Marshal(nonNilStrings(e.Paths))
		hash := EntryHash(e)
		var origin, state, stored string
		err := tx.Reader().QueryRow(`SELECT origin, state, content_hash FROM working_methods WHERE method_key = ?`, e.MethodKey).Scan(&origin, &state, &stored)
		switch {
		case err == nil && origin == WorkingMethodOriginTracked && state == WorkingMethodStateActive && stored == hash:
			continue
		case err == nil:
			if _, err := tx.Exec(`UPDATE working_methods SET origin = ?, state = ?, summary = ?, commands_json = ?, paths_json = ?, symptom = ?, recipe = ?, retire_when = ?, content_hash = ?, retired_reason = '', updated_at = ? WHERE method_key = ?`,
				WorkingMethodOriginTracked, WorkingMethodStateActive, e.Summary, string(commands), string(paths), e.Symptom, e.Recipe, e.RetireWhen, hash, now, e.MethodKey); err != nil {
				return nil, Internalf("updating working method %s: %v", e.MethodKey, err)
			}
		case errors.Is(err, sql.ErrNoRows):
			if _, err := tx.Exec(`INSERT INTO working_methods (method_key, origin, state, summary, commands_json, paths_json, symptom, recipe, retire_when, content_hash, created_at, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
				e.MethodKey, WorkingMethodOriginTracked, WorkingMethodStateActive, e.Summary, string(commands), string(paths), e.Symptom, e.Recipe, e.RetireWhen, hash, now, now); err != nil {
				return nil, Internalf("adding working method %s: %v", e.MethodKey, err)
			}
		default:
			return nil, Internalf("reading working method %s: %v", e.MethodKey, err)
		}
	}
	rows, err := tx.Reader().Query(`SELECT method_key FROM working_methods WHERE origin = ? AND state <> ?`, WorkingMethodOriginTracked, WorkingMethodStateRetired)
	if err != nil {
		return nil, Internalf("reading tracked working methods: %v", err)
	}
	var gone []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return nil, Internalf("reading tracked working methods: %v", err)
		}
		if !present[key] {
			gone = append(gone, key)
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, Internalf("reading tracked working methods: %v", err)
	}
	for _, key := range gone {
		if _, err := tx.Exec(`UPDATE working_methods SET state = ?, retired_reason = ?, updated_at = ? WHERE method_key = ?`, WorkingMethodStateRetired, WorkingMethodRemovedReason, now, key); err != nil {
			return nil, Internalf("retiring working method %s: %v", key, err)
		}
	}
	return warnings, nil
}

func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
