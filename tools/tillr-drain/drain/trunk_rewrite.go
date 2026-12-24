package drain

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	boundaryPkg "github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// rewriteAbsorbedKind records the loop absorbing a rewrite.
const rewriteAbsorbedKind = fixer.RewriteAbsorbedKind

func registerRewriteStore(root, storePath string) {
	fixer.RegisterRewriteStore(root, storePath)
}

func rewriteTranslate(ctx context.Context, root, ancestor, tip string) (string, string, error) {
	return fixer.RewriteTranslate(ctx, root, ancestor, tip)
}

func landingShas(r *store.Reader, sha string) ([]string, error) {
	return fixer.LandingShas(r, sha)
}

func rewriteReason(q heavy.Querier, h trunkHistory) string {
	return fixer.RewriteReason(q, h)
}

type rewriteAbsorption = fixer.RewriteAbsorption

func rawGit(ctx context.Context, dir string, stdin []byte, args ...string) (string, error) {
	if err := boundaryPkg.CheckRefsTillrWrite(dir, args); err != nil {
		return "", err
	}
	out, err := fixer.RawGit(ctx, dir, stdin, args...)
	return out, wrapFixerError(err)
}

func patchIDs(ctx context.Context, root, span string) ([]string, map[string]string, error) {
	commits, byCommit, err := fixer.PatchIDs(ctx, root, span)
	return commits, byCommit, wrapFixerError(err)
}

// proveRewrite matches every commit between the point the lost history diverged from the
// trunk and the lost tip to a commit of the same patch on the trunk since that point. The
// matching is one to one and keeps order, so a duplicated, dropped or changed commit is
// unmatched. It reads git only.
func (l *Loop) proveRewrite(ctx context.Context, lost, tip string) (*rewriteAbsorption, error) {
	root := l.cfg.Root
	a := &rewriteAbsorption{Lost: lost, Tip: tip, Pairs: map[string]string{}}
	base, err := rawGit(ctx, root, nil, "merge-base", lost, tip)
	if err != nil {
		// No common ancestor: nothing can be proved.
		listed, lerr := rawGit(ctx, root, nil, "rev-list", "--reverse", lost)
		if lerr != nil {
			return nil, err
		}
		a.Order = strings.Fields(listed)
		a.Unmatched = a.Order
		return a, nil
	}
	base = strings.TrimSpace(base)
	oldCommits, oldIDs, err := patchIDs(ctx, root, base+".."+lost)
	if err != nil {
		return nil, err
	}
	newCommits, newIDs, err := patchIDs(ctx, root, base+".."+tip)
	if err != nil {
		return nil, err
	}
	used := map[string]bool{}
	for _, old := range oldCommits {
		a.Order = append(a.Order, old)
		id := oldIDs[old]
		match := ""
		if id != "" {
			for _, c := range newCommits {
				if !used[c] && newIDs[c] == id {
					match = c
					break
				}
			}
		}
		if match == "" {
			a.Unmatched = append(a.Unmatched, old)
			continue
		}
		used[match] = true
		a.Pairs[old] = match
	}
	reflog, _ := rawGit(ctx, root, nil, "reflog", "show", "-n", "3", "--format=%gd: %gs", trunkBranchFor(root))
	evidence := "git patch-id --stable matched " + strconv.Itoa(len(a.Pairs)) + " commits between " + base + " and " + lost + " to the trunk " + tip
	if r := strings.Join(strings.Fields(strings.ReplaceAll(strings.TrimSpace(reflog), "\n", " | ")), " "); r != "" {
		evidence += "; reflog: " + r
	}
	a.Evidence = evidence
	return a, nil
}

// absorbRoutineDivergence checks whether the unmatched commits in a diverged
// trunk (not a strict rewind) are all non-landed routine commits (CI [skip ci]
// / [ci skip] commits, merge commits, or empty commits) so no landed candidate
// is lost. When true, it clears a.Unmatched so observeTrunkLocked re-anchors
// observed_tip to tip without raising a false trunk-rewritten hold.
func (l *Loop) absorbRoutineDivergence(ctx context.Context, s *store.Store, lost, tip string, a *rewriteAbsorption) (bool, error) {
	if a == nil || a.Proved() || len(a.Unmatched) == 0 {
		return false, nil
	}
	base, ok, err := tryMergeBase(ctx, l.cfg.Root, lost, tip)
	if err != nil || !ok || base == "" || base == tip {
		return false, err
	}
	// A same-tree rewrite rejected by IdentityRewrite (for example an edited commit
	// message on an empty commit) is a genuine history rewrite, not routine divergence.
	if len(a.Pairs) == 0 {
		lostTree, lErr := rawGit(ctx, l.cfg.Root, nil, "rev-parse", lost+"^{tree}")
		tipTree, tErr := rawGit(ctx, l.cfg.Root, nil, "rev-parse", tip+"^{tree}")
		if lErr == nil && tErr == nil && strings.TrimSpace(lostTree) != "" && strings.TrimSpace(lostTree) == strings.TrimSpace(tipTree) {
			return false, nil
		}
	}
	landed := map[string]bool{}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var hasLandings bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='landings')`).Scan(&hasLandings); err != nil {
			return err
		}
		if !hasLandings {
			return nil
		}
		rows, err := r.Query(`SELECT trunk_after FROM landings WHERE result = 'landed' AND trunk_after != ''`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var sha string
			if err := rows.Scan(&sha); err != nil {
				return err
			}
			landed[sha] = true
		}
		return rows.Err()
	}); err != nil {
		return false, err
	}
	for _, sha := range a.Unmatched {
		if landed[sha] {
			return false, nil
		}
		routine, err := l.isRoutineNonLandedCommit(ctx, sha)
		if err != nil || !routine {
			return false, err
		}
	}
	skipped := len(a.Unmatched)
	a.Unmatched = nil
	a.Evidence += "; skipped " + strconv.Itoa(skipped) + " non-landed routine commit(s)"
	return true, nil
}

func (l *Loop) isRoutineNonLandedCommit(ctx context.Context, sha string) (bool, error) {
	parentsOut, err := rawGit(ctx, l.cfg.Root, nil, "log", "-1", "--format=%P", sha)
	if err != nil {
		return false, err
	}
	if len(strings.Fields(parentsOut)) > 1 {
		return true, nil
	}
	msgOut, err := rawGit(ctx, l.cfg.Root, nil, "log", "-1", "--format=%B", sha)
	if err != nil {
		return false, err
	}
	lower := strings.ToLower(msgOut)
	if strings.Contains(lower, "[skip ci]") || strings.Contains(lower, "[ci skip]") {
		return true, nil
	}
	pid, err := singleCommitPatchID(ctx, l.cfg.Root, sha)
	if err != nil {
		return false, err
	}
	return pid == "", nil
}

// absorbAlreadyApplied absorbs the unmatched commits of an open proof when every one of
// them is already applied on tip (design D-RQR1): one parent, not a recorded trunk landing,
// and a merge of its change onto tip that leaves tip's tree unchanged. It changes a only
// when every commit passes, and it writes no pair for them.
func (l *Loop) absorbAlreadyApplied(ctx context.Context, s *store.Store, a *rewriteAbsorption, tip string) error {
	if a == nil || a.Proved() {
		return nil
	}
	landed, err := recordedTrunkLandings(ctx, s)
	if err != nil {
		return err
	}
	tipTree, err := rawGit(ctx, l.cfg.Root, nil, "rev-parse", tip+"^{tree}")
	if err != nil {
		return err
	}
	tipTree = strings.TrimSpace(tipTree)
	for _, sha := range a.Unmatched {
		if landed[sha] {
			return nil
		}
		parents, err := rawGit(ctx, l.cfg.Root, nil, "log", "-1", "--format=%P", sha)
		if err != nil {
			return err
		}
		if len(strings.Fields(parents)) != 1 {
			return nil
		}
		// A message-only rewrite of the tip's own change keeps its tree and its parent's
		// tree. That is an edit to the history, not a dropped change, so it stays held.
		// Equal trees alone do not show it: a squash can leave the tree equal while the
		// lost commit's parent differs, and that commit is already applied (design D-RQR1).
		lostTree, err := rawGit(ctx, l.cfg.Root, nil, "rev-parse", sha+"^{tree}")
		if err != nil {
			return err
		}
		if strings.TrimSpace(lostTree) == tipTree {
			lostParent, err := rawGit(ctx, l.cfg.Root, nil, "rev-parse", sha+"^1^{tree}")
			if err != nil {
				return err
			}
			tipParent, err := rawGit(ctx, l.cfg.Root, nil, "rev-parse", tip+"^1^{tree}")
			if err != nil {
				return nil
			}
			if strings.TrimSpace(lostParent) == strings.TrimSpace(tipParent) {
				return nil
			}
		}
		// A conflicting merge exits non-zero, which leaves the proof open.
		merged, err := rawGit(ctx, l.cfg.Root, nil, "merge-tree", "--write-tree", "--merge-base="+sha+"^", tip, sha)
		if err != nil {
			return nil
		}
		fields := strings.Fields(merged)
		if len(fields) == 0 || fields[0] != tipTree {
			return nil
		}
	}
	applied := len(a.Unmatched)
	a.AlreadyApplied = append(a.AlreadyApplied, a.Unmatched...)
	a.Unmatched = nil
	a.Evidence += "; absorbed " + strconv.Itoa(applied) + " already-applied commit(s) whose change the trunk tip holds"
	return nil
}

// absorbAmended pairs the unmatched commits of an open proof with their amendments when
// every one of them has one. `git commit --amend` keeps the parent, the author, the author
// date and the message, so a trunk commit that shares all of them and still changes every
// path the lost commit changed is that commit, edited by its author. A recorded trunk
// landing never qualifies: its content is work the drain accepted. It changes a only when
// every commit passes.
func (l *Loop) absorbAmended(ctx context.Context, s *store.Store, a *rewriteAbsorption, tip string) error {
	if a == nil || a.Proved() {
		return nil
	}
	base, ok, err := tryMergeBase(ctx, l.cfg.Root, a.Lost, tip)
	if err != nil || !ok {
		return err
	}
	landed, err := recordedTrunkLandings(ctx, s)
	if err != nil {
		return err
	}
	lost, err := l.commitIdentities(ctx, base+".."+a.Lost)
	if err != nil {
		return err
	}
	current, err := l.commitIdentities(ctx, base+".."+tip)
	if err != nil {
		return err
	}
	used := map[string]bool{}
	for _, now := range a.Pairs {
		used[now] = true
	}
	amended := map[string]string{}
	for _, old := range a.Unmatched { // oldest first, so an amended parent is paired before its child
		want, ok := lost[old]
		if !ok || landed[old] || len(strings.Fields(want.parents)) != 1 {
			return nil
		}
		if now := a.Pairs[want.parents]; now != "" {
			want.parents = now
		} else if now := amended[want.parents]; now != "" {
			want.parents = now
		}
		match := ""
		for sha, id := range current {
			if !used[sha] && id == want {
				match = sha
				break
			}
		}
		if match == "" {
			return nil
		}
		kept, err := l.changesEveryPathOf(ctx, old, match)
		if err != nil || !kept {
			return err
		}
		used[match] = true
		amended[old] = match
	}
	for old, now := range amended {
		a.Pairs[old] = now
	}
	a.Amended = a.Unmatched
	a.Unmatched = nil
	a.Evidence += "; paired " + strconv.Itoa(len(amended)) + " amended hand-made commit(s) by parent, author, author date and message"
	return nil
}

// commitIdentity is what git commit --amend keeps by default.
type commitIdentity struct{ parents, author, message string }

func (l *Loop) commitIdentities(ctx context.Context, span string) (map[string]commitIdentity, error) {
	out, err := rawGit(ctx, l.cfg.Root, nil, "log", "-z", "--format=%H%n%P%n%an <%ae> %at%n%B", span)
	if err != nil {
		return nil, err
	}
	ids := map[string]commitIdentity{}
	for _, entry := range strings.Split(out, "\x00") {
		if f := strings.SplitN(entry, "\n", 4); len(f) == 4 {
			ids[f[0]] = commitIdentity{parents: f[1], author: f[2], message: strings.TrimSpace(f[3])}
		}
	}
	return ids, nil
}

// changesEveryPathOf reports whether now changes at least the paths old changed.
func (l *Loop) changesEveryPathOf(ctx context.Context, old, now string) (bool, error) {
	paths := func(sha string) ([]string, error) {
		out, err := rawGit(ctx, l.cfg.Root, nil, "diff-tree", "--root", "--no-commit-id", "--no-renames", "--name-only", "-r", "-z", sha)
		return strings.Split(strings.Trim(out, "\x00"), "\x00"), err
	}
	before, err := paths(old)
	if err != nil {
		return false, err
	}
	after, err := paths(now)
	if err != nil {
		return false, err
	}
	for _, path := range before {
		if !slices.Contains(after, path) {
			return false, nil
		}
	}
	return true, nil
}

// recordedTrunkLandings is the set reconcileRewrittenLandings maps: landed, non-patch-ref
// trunk landings, each trunk_after resolved through the recorded rewrites, and each raw
// trunk_after as well.
func recordedTrunkLandings(ctx context.Context, s *store.Store) (map[string]bool, error) {
	out := map[string]bool{}
	err := s.ReadTx(ctx, func(r *store.Reader) error {
		var exists bool
		if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='landings')`).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return nil
		}
		rows, err := r.Query(`SELECT DISTINCT l.trunk_after
			FROM landings l LEFT JOIN events e ON e.seq=l.event_seq AND e.kind='land.landing'
			WHERE l.result='landed' AND l.trunk_after != ''
			  AND COALESCE(json_extract(e.payload, '$.base_ref'), '') NOT LIKE 'refs/heads/patch/%'`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var raw []string
		for rows.Next() {
			var sha string
			if err := rows.Scan(&sha); err != nil {
				return err
			}
			raw = append(raw, sha)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, sha := range raw {
			// The landing's own sha stays a landing even after a rewrite maps it onward.
			out[sha] = true
			resolved, err := heavy.RewriteResolve(r, sha)
			if err != nil {
				return err
			}
			if resolved != "" {
				out[resolved] = true
			}
		}
		return nil
	})
	return out, err
}

func singleCommitPatchID(ctx context.Context, root, sha string) (string, error) {
	id, err := fixer.SingleCommitPatchID(ctx, root, sha)
	return id, wrapFixerError(err)
}

func nonMergePatchIDs(ctx context.Context, root, span string) ([]string, map[string]string, error) {
	commits, byCommit, err := fixer.NonMergePatchIDs(ctx, root, span)
	return commits, byCommit, wrapFixerError(err)
}

func tryMergeBase(ctx context.Context, root, a, b string) (string, bool, error) {
	base, ok, err := fixer.TryMergeBase(ctx, root, a, b)
	return base, ok, wrapFixerError(err)
}

func updateLandedMarkers(ctx context.Context, root string, mapped map[string]string) error {
	return wrapFixerError(fixer.UpdateLandedMarkers(ctx, root, mapped))
}

func (l *Loop) landingRewriteIsChecked(old, tip string) bool {
	return l.trunkState.RewriteChecked(old, tip)
}

func (l *Loop) markLandingRewriteChecked(old, tip string) {
	l.trunkState.MarkRewriteChecked(old, tip)
}

// reconcileRewrittenLandings maps unmapped trunk landings whose recorded trunk_after is no
// longer an ancestor of main to their unique git patch-id --stable match in
// merge-base(old, main)..main. It opens the store writer only when at least one pair is
// matched, and caches checked (old_sha, main_tip) pairs in memory so unmatchable commits
// do not re-scan git history on unchanged tips.
func (l *Loop) reconcileRewrittenLandings(ctx context.Context) error {
	if l.nonLanding || l.cfg.Root == "" || l.cfg.Store == "" {
		return nil
	}
	registerRewriteStore(l.cfg.Root, l.cfg.Store)
	tip, err := l.revParse(ctx, l.cfg.Root, l.trunkRef())
	if err != nil {
		return err
	}
	r, err := store.OpenRead(ctx, l.cfg.Store)
	if err != nil {
		return err
	}
	var resolvedShas []string
	var activeLost string
	err = r.ReadTx(ctx, func(tx *store.Reader) error {
		h, err := readTrunkHistory(tx)
		if err != nil {
			return err
		}
		activeLost = h.Lost
		if activeLost != "" {
			return nil
		}
		var exists bool
		if err := tx.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='landings')`).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return nil
		}
		rows, err := tx.Query(`SELECT DISTINCT l.trunk_after
			FROM landings l LEFT JOIN events e ON e.seq=l.event_seq AND e.kind='land.landing'
			WHERE l.result='landed' AND l.trunk_after != ''
			  AND COALESCE(json_extract(e.payload, '$.base_ref'), '') NOT LIKE 'refs/heads/patch/%'
			ORDER BY l.trunk_after`)
		if err != nil {
			return err
		}
		defer rows.Close()
		var rawShas []string
		for rows.Next() {
			var sha string
			if err := rows.Scan(&sha); err != nil {
				return err
			}
			rawShas = append(rawShas, sha)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		seen := map[string]bool{}
		for _, sha := range rawShas {
			resolved, err := heavy.RewriteResolve(tx, sha)
			if err != nil {
				return err
			}
			if resolved != "" && !seen[resolved] {
				seen[resolved] = true
				resolvedShas = append(resolvedShas, resolved)
			}
		}
		return nil
	})
	r.Close()
	if err != nil || activeLost != "" || len(resolvedShas) == 0 {
		return err
	}

	type landingCandidate struct {
		old  string
		base string
	}
	var candidates []landingCandidate
	for _, old := range resolvedShas {
		if l.landingRewriteIsChecked(old, tip) {
			continue
		}
		if _, err := rawGit(ctx, l.cfg.Root, nil, "rev-parse", "--verify", "--quiet", old+"^{commit}"); err != nil {
			l.markLandingRewriteChecked(old, tip)
			continue
		}
		onTrunk, err := trunkAncestor(ctx, l.cfg.Root, old, tip)
		if err != nil {
			return err
		}
		if onTrunk {
			l.markLandingRewriteChecked(old, tip)
			continue
		}
		base, ok, err := tryMergeBase(ctx, l.cfg.Root, old, tip)
		if err != nil {
			return err
		}
		if !ok || base == "" {
			l.markLandingRewriteChecked(old, tip)
			continue
		}
		candidates = append(candidates, landingCandidate{old: old, base: base})
	}
	if len(candidates) == 0 {
		return nil
	}

	oldestBase := candidates[0].base
	uniqueBases := map[string]bool{oldestBase: true}
	for _, c := range candidates[1:] {
		if uniqueBases[c.base] {
			continue
		}
		uniqueBases[c.base] = true
		mb, ok, err := tryMergeBase(ctx, l.cfg.Root, oldestBase, c.base)
		if err != nil {
			return err
		}
		if ok && mb != "" {
			oldestBase = mb
		}
	}

	_, trunkIDs, err := nonMergePatchIDs(ctx, l.cfg.Root, oldestBase+".."+tip)
	if err != nil {
		return err
	}
	byPatchID := make(map[string]map[string][]string, len(uniqueBases))
	for b := range uniqueBases {
		listed, err := rawGit(ctx, l.cfg.Root, nil, "rev-list", "--no-merges", "--reverse", b+".."+tip)
		if err != nil {
			return err
		}
		index := map[string][]string{}
		for _, c := range strings.Fields(listed) {
			if id := trunkIDs[c]; id != "" {
				index[id] = append(index[id], c)
			}
		}
		byPatchID[b] = index
	}

	type pair struct{ old, replacement string }
	var tentative []pair
	newCounts := map[string]int{}
	for _, c := range candidates {
		oldID, err := singleCommitPatchID(ctx, l.cfg.Root, c.old)
		if err != nil {
			return err
		}
		if oldID == "" {
			l.markLandingRewriteChecked(c.old, tip)
			continue
		}
		hits := byPatchID[c.base][oldID]
		if len(hits) != 1 {
			l.markLandingRewriteChecked(c.old, tip)
			continue
		}
		tentative = append(tentative, pair{old: c.old, replacement: hits[0]})
		newCounts[hits[0]]++
	}

	var matched []pair
	matchedMap := map[string]string{}
	for _, p := range tentative {
		if newCounts[p.replacement] != 1 {
			l.markLandingRewriteChecked(p.old, tip)
			continue
		}
		matched = append(matched, p)
		matchedMap[p.old] = p.replacement
	}
	if len(matched) == 0 {
		return nil
	}

	if err := updateLandedMarkers(ctx, l.cfg.Root, matchedMap); err != nil {
		return err
	}
	s, err := store.Open(ctx, l.cfg.Store, true)
	if err != nil {
		return err
	}
	defer s.Close()
	at := l.cfg.Now().UTC()
	stamp := at.Format(time.RFC3339)
	evidence := fmt.Sprintf("git patch-id --stable matched %d rewritten trunk landings to %s", len(matched), tip)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(heavy.RewritesDDL); err != nil {
			return err
		}
		for _, p := range matched {
			if _, err := tx.Exec(`INSERT OR REPLACE INTO trunk_rewrites(old_sha, new_sha, recorded_at, evidence) VALUES(?, ?, ?, ?)`, p.old, p.replacement, stamp, evidence); err != nil {
				return err
			}
		}
		body, err := json.Marshal(map[string]any{
			"tip":      tip,
			"commits":  len(matched),
			"evidence": evidence,
			"landings": matchedMap,
		})
		if err != nil {
			return err
		}
		_, err = tx.Append(event.Event{Kind: rewriteAbsorbedKind, ObjectType: "trunk", ObjectID: &tip, Payload: body, At: at})
		return err
	}); err != nil {
		return err
	}
	for _, p := range matched {
		l.markLandingRewriteChecked(p.old, tip)
	}
	return nil
}
