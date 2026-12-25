package originreconcile

import (
	"context"
	"fmt"
	"strings"
)

// Event kinds the pass records.
const (
	// ObservedKind: an external commit settled an item, or document sync resolved the item
	// and the commit is its attributed cause.
	ObservedKind = "land.external-observed"
	// CandidateKind: an external commit touched an open item's paths without naming it.
	CandidateKind = "drain.external-commit-candidate"
	// CursorInitializedKind: the first pass on a store set the cursor to the trunk tip.
	CursorInitializedKind = "drain.origin-cursor-initialized"
	// CursorRewrittenKind: the cursor is no longer in the trunk's history.
	CursorRewrittenKind = "drain.origin-cursor-rewritten"
	// TruncatedKind: the batch was too large for the per-commit path-overlap scan.
	TruncatedKind = "drain.origin-reconcile-truncated"
)

// EventKinds lists every event kind the pass records.
func EventKinds() []string {
	return []string{ObservedKind, CandidateKind, CursorInitializedKind, CursorRewrittenKind, TruncatedKind}
}

// Observed is the ObservedKind payload, unique by commit and item.
type Observed struct {
	CommitSHA       string   `json:"commit_sha"`
	ItemID          string   `json:"item_id"`
	MatchKind       string   `json:"match_kind"`
	ExternalTickets []string `json:"external_tickets"`
	Subject         string   `json:"subject"`
	ChangedPaths    []string `json:"changed_paths"`
}

// CandidateSeen is the CandidateKind payload, unique by commit and item.
type CandidateSeen struct {
	CommitSHA        string   `json:"commit_sha"`
	ItemID           string   `json:"item_id"`
	Subject          string   `json:"subject"`
	OverlappingPaths []string `json:"overlapping_paths"`
}

// CursorInitialized is the CursorInitializedKind payload.
type CursorInitialized struct {
	CursorSHA string `json:"cursor_sha"`
}

// CursorRewritten is the CursorRewrittenKind payload.
type CursorRewritten struct {
	OldCursor string `json:"old_cursor"`
	NewHead   string `json:"new_head"`
}

// Truncated is the TruncatedKind payload.
type Truncated struct {
	CursorSHA     string `json:"cursor_sha"`
	Tip           string `json:"tip"`
	ExternalCount int    `json:"external_count"`
	Limit         int    `json:"limit"`
}

// Snapshot is the store state one pass decides from.
type Snapshot struct {
	Items []Item
	Links []Link
	// Synced holds the items document sync resolved since the cursor last moved and that no
	// ObservedKind event accounts for yet.
	Synced []DocSynced
	// Claimed holds the items with an active local landing claim.
	Claimed map[string]bool
}

// Move is the end of a pass: the events to append and the cursor's new commit, written
// together. An event whose commit and item are already recorded is not appended again.
type Move struct {
	Tip         string
	Initialized *CursorInitialized
	Rewritten   *CursorRewritten
	Truncated   *Truncated
	Observed    []Observed
	Candidates  []CandidateSeen
}

// Effects is what the pass reads and writes. Every error is treated as transient: the pass
// stops, the cursor stays, and the next pass repeats the work.
type Effects interface {
	// Cursor returns the commit reconciled through, or "" on a store with no cursor yet.
	Cursor(ctx context.Context) (string, error)
	// Ancestor reports whether old is still in tip's history.
	Ancestor(ctx context.Context, old, tip string) (bool, error)
	// Commits returns the first-parent commits after old up to tip, oldest first, without
	// their Paths.
	Commits(ctx context.Context, old, tip string) ([]Commit, error)
	// Landings returns the commits this drain landed, and the commits of landings that are
	// still in progress and have no receipt yet.
	Landings(ctx context.Context) (landed, inProgress []string, err error)
	// Snapshot reads the items, links and claims the batch is matched against.
	Snapshot(ctx context.Context) (Snapshot, error)
	// ChangedPaths returns the paths sha changed against its first parent.
	ChangedPaths(ctx context.Context, sha string) ([]string, error)
	// Touching returns the commits after old up to tip that changed one of paths, newest first.
	Touching(ctx context.Context, old, tip string, paths []string) ([]string, error)
	// Settle resolves one item through the first observation's commit, ends its runs and
	// records every observation. It reports false when a local landing has claimed the item.
	Settle(ctx context.Context, itemID string, observed []Observed) (bool, error)
	// Finish records the move.
	Finish(ctx context.Context, move Move) error
}

// Run reconciles the trunk from the durable cursor to tip. When tip is the cursor it reads
// only the cursor. An item under a landing claim is left alone and keeps the cursor where it
// is, so a later pass examines the same commits once that landing has ended.
func Run(ctx context.Context, fx Effects, tip string) error {
	cursor, err := fx.Cursor(ctx)
	if err != nil {
		return fmt.Errorf("reading the origin cursor: %w", err)
	}
	if tip == cursor {
		return nil
	}
	if cursor == "" {
		return fx.Finish(ctx, Move{Tip: tip, Initialized: &CursorInitialized{CursorSHA: tip}})
	}
	ancestor, err := fx.Ancestor(ctx, cursor, tip)
	if err != nil {
		return fmt.Errorf("checking the origin cursor's ancestry: %w", err)
	}
	if !ancestor {
		return fx.Finish(ctx, Move{Tip: tip, Rewritten: &CursorRewritten{OldCursor: cursor, NewHead: tip}})
	}
	commits, err := fx.Commits(ctx, cursor, tip)
	if err != nil {
		return fmt.Errorf("listing commits since the origin cursor: %w", err)
	}
	landed, inProgress, err := fx.Landings(ctx)
	if err != nil {
		return fmt.Errorf("reading local landings: %w", err)
	}
	batch := externalCommits(commits, landed)
	if len(batch) == 0 {
		return fx.Finish(ctx, Move{Tip: tip})
	}
	if len(externalCommits(batch, inProgress)) != len(batch) {
		// A commit in the range is a local landing whose receipt is not written yet.
		return nil
	}
	snap, err := fx.Snapshot(ctx)
	if err != nil {
		return fmt.Errorf("reading open items: %w", err)
	}
	p := &pass{fx: fx, cursor: cursor, tip: tip, batch: batch, snap: snap}
	return p.run(ctx)
}

type pass struct {
	fx          Effects
	cursor, tip string
	batch       []Commit
	snap        Snapshot
}

func (p *pass) run(ctx context.Context) error {
	if len(p.batch) <= MaxExternalCommitsPerPass {
		for i := range p.batch {
			if _, err := p.paths(ctx, i); err != nil {
				return err
			}
		}
	} else if err := p.markDocumentCommits(ctx); err != nil {
		return err
	}
	res := Match(p.batch, p.tip, p.snap.Items, p.snap.Links, p.snap.Synced)

	move := Move{Tip: p.tip}
	explicit := map[string][]Observed{}
	var order []string
	for _, s := range res.Settlements {
		i := p.index(s.CommitSHA)
		if i < 0 {
			// Document sync fell back to a tip this drain landed itself, so no external
			// commit resolved the item.
			continue
		}
		if s.Kind != KindDocSync && p.snap.Claimed[s.ItemID] {
			if _, ok := explicit[s.ItemID]; !ok {
				explicit[s.ItemID] = nil
				order = append(order, s.ItemID)
			}
			continue
		}
		changed, err := p.paths(ctx, i)
		if err != nil {
			return err
		}
		observed := Observed{
			CommitSHA: s.CommitSHA, ItemID: s.ItemID, MatchKind: s.Kind.MatchKind(),
			ExternalTickets: p.tickets(s.ItemID), Subject: p.batch[i].Subject, ChangedPaths: changed,
		}
		if s.Kind == KindDocSync {
			move.Observed = append(move.Observed, observed)
			continue
		}
		if _, ok := explicit[s.ItemID]; !ok {
			order = append(order, s.ItemID)
		}
		explicit[s.ItemID] = append(explicit[s.ItemID], observed)
	}

	held := false
	for _, id := range order {
		if len(explicit[id]) == 0 {
			held = true
			continue
		}
		settled, err := p.fx.Settle(ctx, id, explicit[id])
		if err != nil {
			return fmt.Errorf("settling %s: %w", id, err)
		}
		held = held || !settled
	}
	if held {
		return nil
	}

	for _, c := range res.Candidates {
		move.Candidates = append(move.Candidates, CandidateSeen(c))
	}
	if res.Truncated {
		move.Truncated = &Truncated{CursorSHA: p.cursor, Tip: p.tip, ExternalCount: len(p.batch), Limit: MaxExternalCommitsPerPass}
	}
	return p.fx.Finish(ctx, move)
}

// paths returns the changed paths of batch commit i, reading them once.
func (p *pass) paths(ctx context.Context, i int) ([]string, error) {
	if p.batch[i].Paths != nil {
		return p.batch[i].Paths, nil
	}
	changed, err := p.fx.ChangedPaths(ctx, p.batch[i].SHA)
	if err != nil {
		return nil, fmt.Errorf("reading changed paths of %s: %w", p.batch[i].SHA, err)
	}
	p.batch[i].Paths = nonNil(changed)
	return p.batch[i].Paths, nil
}

// markDocumentCommits gives a batch too large for a per-commit path scan just the paths
// Tier 2 needs: on the latest external commit that touched each synced item's documents.
func (p *pass) markDocumentCommits(ctx context.Context) error {
	for _, d := range p.snap.Synced {
		if len(d.DocPaths) == 0 {
			continue
		}
		touching, err := p.fx.Touching(ctx, p.cursor, p.tip, d.DocPaths)
		if err != nil {
			return fmt.Errorf("finding the commits that changed %s's documents: %w", d.ItemID, err)
		}
		for _, sha := range touching {
			if i := p.index(sha); i >= 0 {
				if _, err := p.paths(ctx, i); err != nil {
					return err
				}
				break
			}
		}
	}
	return nil
}

func (p *pass) index(sha string) int {
	for i := range p.batch {
		if p.batch[i].SHA == sha {
			return i
		}
	}
	return -1
}

// tickets returns the external ticket ids actively linked to an item, in link order.
func (p *pass) tickets(itemID string) []string {
	out := []string{}
	for _, l := range p.snap.Links {
		if l.ItemID == itemID && l.ExternalID != "" {
			out = append(out, l.ExternalID)
		}
	}
	return out
}

// MatchKind is the kind's name in an ObservedKind event.
func (k Kind) MatchKind() string {
	if k == KindItemID {
		return "explicit-id"
	}
	return string(k)
}

// externalCommits returns the commits, in order, that are not in local.
func externalCommits(commits []Commit, local []string) []Commit {
	shas := make([]string, len(commits))
	bySHA := make(map[string]Commit, len(commits))
	for i, c := range commits {
		shas[i], bySHA[c.SHA] = c.SHA, c
	}
	var out []Commit
	for _, sha := range FilterLocalLandings(shas, local) {
		out = append(out, bySHA[sha])
	}
	return out
}

// PlanTask returns the task id of a sync-plan item from its body reference
// (<plan file>#task-<id>-<slug>), or "". A task id may itself contain hyphens, so the end of
// the item id, which carries the task id too, decides where the id stops; an item id that
// shares nothing with the anchor leaves the anchor's first segment.
func PlanTask(itemID, bodyRef string) string {
	_, anchor, _ := strings.Cut(bodyRef, "#")
	rest, ok := strings.CutPrefix(anchor, "task-")
	if !ok || rest == "" {
		return ""
	}
	for i := 0; i < len(itemID); i++ {
		if itemID[i] != '-' || i+1 == len(itemID) {
			continue
		}
		if id := itemID[i+1:]; rest == id || strings.HasPrefix(rest, id+"-") {
			return id
		}
	}
	id, _, _ := strings.Cut(rest, "-")
	return id
}

// LogFormat is the git log format ParseLog reads, for a log run with -z.
const LogFormat = "%H%x00%s%x00%b%x00%(trailers:only=true,unfold=true)"

// ParseLog parses the output of git log -z --format=LogFormat.
func ParseLog(out string) ([]Commit, error) {
	if out == "" {
		return nil, nil
	}
	const width = 4
	fields := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	if len(fields)%width != 0 {
		return nil, fmt.Errorf("git log printed %d fields, not a multiple of %d", len(fields), width)
	}
	var commits []Commit
	for i := 0; i < len(fields); i += width {
		c := Commit{SHA: fields[i], Subject: fields[i+1], Body: fields[i+2]}
		for _, line := range strings.Split(fields[i+3], "\n") {
			if key, value, ok := strings.Cut(line, ":"); ok {
				c.Trailers = append(c.Trailers, Trailer{Key: strings.TrimSpace(key), Value: strings.TrimSpace(value)})
			}
		}
		commits = append(commits, c)
	}
	return commits, nil
}

func nonNil(paths []string) []string {
	if paths == nil {
		return []string{}
	}
	return paths
}
