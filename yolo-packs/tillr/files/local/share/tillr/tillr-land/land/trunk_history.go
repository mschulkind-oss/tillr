package land

import (
	"bufio"
	"database/sql"
	"errors"
	"os/exec"
	"slices"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// This optional row belongs to the drain. Loop-observed requests reconcile it
// inside the landing transaction so an old argv cannot bypass a newer hold.
// Manual stores without the row still check the observation supplied on argv.
type trunkHistory struct{ observed, lost string }

// historySnapshot distinguishes a missing table or row from an initialized empty
// observation, so initialization racing preparation cannot bypass validation.
type historySnapshot struct {
	table, row bool
	history    trunkHistory
}

// landedHistory holds the landed commit SHAs and recorded rewrite aliases read
// during preparation, used to distinguish routine trunk divergence (where no
// landed candidate is lost) from a genuine rewrite that dropped a landing.
type landedHistory struct {
	landed   map[string]bool
	rewrites map[string]string
}

// trunkFirstParentWalkLimit bounds the Git work done while checking ordinary
// trunk movement. A cap-sized miss falls back to a bounded set of exact checks
// so correctness is never inferred from a truncated walk.
const trunkFirstParentWalkLimit = 1000

func readLandedHistory(r *store.Reader) (landedHistory, error) {
	lh := landedHistory{
		landed:   map[string]bool{},
		rewrites: map[string]string{},
	}
	var hasLandings bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='landings')`).Scan(&hasLandings); err != nil {
		return lh, Internalf("checking landings schema: %v", err)
	}
	if hasLandings {
		rows, err := r.Query(`SELECT trunk_after FROM landings WHERE result = ? AND trunk_after != ''`, ResultLanded)
		if err != nil {
			return lh, Internalf("reading landed trunk tips: %v", err)
		}
		for rows.Next() {
			var sha string
			if err := rows.Scan(&sha); err != nil {
				rows.Close()
				return lh, Internalf("scanning landed trunk tip: %v", err)
			}
			lh.landed[sha] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return lh, Internalf("iterating landed trunk tips: %v", err)
		}
		rows.Close()
	}
	hasRewrites, err := hasTrunkRewrites(r)
	if err != nil {
		return lh, err
	}
	if hasRewrites {
		rows, err := r.Query(`SELECT old_sha, new_sha FROM trunk_rewrites`)
		if err != nil {
			return lh, Internalf("reading trunk rewrites: %v", err)
		}
		for rows.Next() {
			var oldSHA, newSHA string
			if err := rows.Scan(&oldSHA, &newSHA); err != nil {
				rows.Close()
				return lh, Internalf("scanning trunk rewrite: %v", err)
			}
			lh.rewrites[oldSHA] = newSHA
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return lh, Internalf("iterating trunk rewrites: %v", err)
		}
		rows.Close()
	}
	return lh, nil
}

func (lh landedHistory) resolveRewrite(sha string) string {
	seen := map[string]bool{}
	cur := sha
	for {
		next, ok := lh.rewrites[cur]
		if !ok || next == "" || next == cur || seen[next] {
			return cur
		}
		seen[cur] = true
		cur = next
	}
}

func readHistory(r rowQueryer) (historySnapshot, error) {
	snapshot := historySnapshot{}
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='trunk_history')`).Scan(&snapshot.table); err != nil {
		return snapshot, Internalf("checking trunk history schema: %v", err)
	}
	if snapshot.table {
		err := r.QueryRow(`SELECT observed_tip,lost_tip FROM trunk_history WHERE id=1`).Scan(&snapshot.history.observed, &snapshot.history.lost)
		if err != nil && err != sql.ErrNoRows {
			return snapshot, Internalf("reading trunk history: %v", err)
		}
		snapshot.row = err == nil
	}
	return snapshot, nil
}

func (t *Trunk) prepareHistory(snapshot historySnapshot, expected, baseSHA, tip string, lh landedHistory) (*trunkHistory, bool, error) {
	h := snapshot.history
	checkTip := func(old string, stored bool) (bool, error) {
		if old == "" {
			return true, nil
		}
		if stored {
			if err := t.storedTipExists(old, "observed"); err != nil {
				return false, err
			}
		} else if err := t.HasCommit(old); err != nil {
			return false, err
		}
		ancestor, err := t.historyAncestor(old, tip)
		if err != nil || ancestor {
			return ancestor, err
		}
		return t.cleanDivergence(old, tip, lh)
	}
	if h.lost == "" {
		for _, item := range []struct {
			sha    string
			stored bool
		}{{h.observed, true}, {expected, false}} {
			ok, err := checkTip(item.sha, item.stored)
			if err != nil {
				return nil, false, err
			}
			if !ok {
				h.lost = item.sha
				break
			}
		}
	}
	if h.lost != "" {
		if err := t.storedTipExists(h.lost, "lost"); err != nil {
			return nil, false, err
		}
		ancestor, err := t.historyAncestor(h.lost, tip)
		if err != nil {
			return nil, false, err
		}
		if ancestor {
			h.lost = ""
		} else {
			clean, err := t.cleanDivergence(h.lost, tip, lh)
			if err != nil {
				return nil, false, err
			}
			if clean {
				h.lost = ""
			}
		}
	}
	// Restoring an older durable hold does not waive this request's later
	// observation. A waiter may have seen more history than the held row.
	if h.lost == "" && expected != "" {
		ok, err := checkTip(expected, false)
		if err != nil {
			return nil, false, err
		}
		if !ok {
			h.lost = expected
		}
	}
	// Never block a brand-new candidate whose base_sha is already an ancestor of
	// current HEAD on a diverged lineage (not an ancestor of the stale tip) when
	// no landed candidate was lost.
	if h.lost != "" && baseSHA != "" && (expected == "" || expected != h.lost) {
		baseOnTip, err := t.historyAncestor(baseSHA, tip)
		if err != nil {
			return nil, false, err
		}
		if baseOnTip {
			baseOnLost, err := t.historyAncestor(baseSHA, h.lost)
			if err != nil {
				return nil, false, err
			}
			if !baseOnLost {
				lostLanded, err := t.hasLostLanding(h.lost, tip, lh)
				if err != nil {
					return nil, false, err
				}
				if !lostLanded {
					h.lost = ""
				}
			}
		}
	}
	h.observed = tip
	rewritten := h.lost != ""
	if !snapshot.table {
		return nil, rewritten, nil
	}
	return &h, rewritten, nil
}

// cleanDivergence reports whether old -> tip is a routine trunk divergence
// (such as git pull --rebase or CI [skip ci] commits) where no landed candidate
// is lost. Strict rewinds (where tip is an ancestor of old) and unrelated
// histories return false.
func (t *Trunk) cleanDivergence(old, tip string, lh landedHistory) (bool, error) {
	if _, same, err := t.IdentityRewrite(old, tip); err != nil {
		return false, err
	} else if same {
		return true, nil
	}
	base, ok, err := t.historyMergeBase(old, tip)
	if err != nil || !ok || base == "" {
		return false, err
	}
	// Strict rewind (git reset --hard <earlier>): tip did not advance past base.
	if base == tip {
		return false, nil
	}
	lostLanded, err := t.hasLostLandingInSpan(base, old, tip, lh)
	if err != nil {
		return false, err
	}
	return !lostLanded, nil
}

func (t *Trunk) hasLostLanding(old, tip string, lh landedHistory) (bool, error) {
	base, ok, err := t.historyMergeBase(old, tip)
	if err != nil {
		return true, err
	}
	if !ok || base == "" {
		return len(lh.landed) > 0, nil
	}
	return t.hasLostLandingInSpan(base, old, tip, lh)
}

func (t *Trunk) hasLostLandingInSpan(base, old, tip string, lh landedHistory) (bool, error) {
	if len(lh.landed) == 0 {
		return false, nil
	}
	listed, complete, err := t.firstParentSpan(base, old)
	if err != nil {
		return true, err
	}
	var landedInSpan []string
	for _, sha := range listed {
		if lh.landed[sha] {
			landedInSpan = append(landedInSpan, sha)
		}
	}
	// The normal walk is bounded. If it is truncated, compare the finite landing
	// receipts with the span instead of extending the history walk. Sorting makes
	// the fallback independent of map iteration and therefore deterministic.
	if !complete {
		landedInSpan, err = t.landedReceiptsInSpan(base, old, lh.landed)
		if err != nil {
			return true, err
		}
	}
	if len(landedInSpan) == 0 {
		return false, nil
	}
	var unmatched []string
	for _, sha := range landedInSpan {
		if resolved := lh.resolveRewrite(sha); resolved != sha {
			onTip, err := t.historyAncestor(resolved, tip)
			if err != nil {
				return true, err
			}
			if onTip {
				continue
			}
		}
		unmatched = append(unmatched, sha)
	}
	if len(unmatched) == 0 {
		return false, nil
	}
	_, oldIDs, err := t.patchIDsForCommits(unmatched)
	if err != nil {
		return true, err
	}
	newCommits, _, err := t.firstParentSpan(base, tip)
	if err != nil {
		return true, err
	}
	_, newIDs, err := t.patchIDsForCommits(newCommits)
	if err != nil {
		return true, err
	}
	used := map[string]bool{}
	for _, sha := range unmatched {
		id := oldIDs[sha]
		if id == "" {
			return true, nil
		}
		matched := false
		for _, c := range newCommits {
			if !used[c] && newIDs[c] == id {
				used[c] = true
				matched = true
				break
			}
		}
		if !matched {
			return true, nil
		}
	}
	return false, nil
}

// firstParentSpan returns the bounded, oldest-first first-parent commits in
// base..tip. complete is false when one more commit exists beyond the cap.
func (t *Trunk) firstParentSpan(base, tip string) ([]string, bool, error) {
	out, err := t.git("rev-list", "--first-parent", "--reverse",
		"--max-count="+strconv.Itoa(trunkFirstParentWalkLimit+1), base+".."+tip)
	if err != nil {
		return nil, false, Externalf("reading bounded trunk history: %v", err)
	}
	commits := strings.Fields(out)
	if len(commits) > trunkFirstParentWalkLimit {
		start := len(commits) - trunkFirstParentWalkLimit
		return commits[start:], false, nil
	}
	return commits, true, nil
}

func (t *Trunk) landedReceiptsInSpan(base, tip string, landed map[string]bool) ([]string, error) {
	commits := make([]string, 0, len(landed))
	for sha := range landed {
		commits = append(commits, sha)
	}
	slices.Sort(commits)
	var inSpan []string
	for _, sha := range commits {
		if sha == base {
			continue
		}
		afterBase, err := t.historyAncestor(base, sha)
		if err != nil || !afterBase {
			if err != nil {
				return nil, err
			}
			continue
		}
		inTip, err := t.historyAncestor(sha, tip)
		if err != nil {
			return nil, err
		}
		if inTip {
			inSpan = append(inSpan, sha)
		}
	}
	return inSpan, nil
}

func (t *Trunk) historyMergeBase(a, b string) (string, bool, error) {
	out, stderr, err := t.runGit(nil, "merge-base", a, b)
	if t.ctx != nil && t.ctx.Err() != nil {
		return "", false, t.ctx.Err()
	}
	if err == nil {
		return strings.TrimSpace(out), true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return "", false, nil
	}
	return "", false, Externalf("finding trunk merge-base: %s", failureText(stderr, err))
}

func (t *Trunk) patchIDsForCommits(commits []string) ([]string, map[string]string, error) {
	if len(commits) == 0 {
		return nil, map[string]string{}, nil
	}
	args := []string{"log", "--no-walk", "-p", "--format=%H"}
	args = append(args, commits...)
	patches, stderr, err := t.runGit(nil, args...)
	if t.ctx != nil && t.ctx.Err() != nil {
		return nil, nil, t.ctx.Err()
	}
	if err != nil {
		return nil, nil, Externalf("reading patches for bounded trunk commits: %s", failureText(stderr, err))
	}
	out, stderr, err := t.runGitStdin(t.repo, []byte(patches), nil, "patch-id", "--stable")
	if t.ctx != nil && t.ctx.Err() != nil {
		return nil, nil, t.ctx.Err()
	}
	if err != nil {
		return nil, nil, Externalf("computing patch-ids for bounded trunk commits: %s", failureText(stderr, err))
	}
	byCommit := make(map[string]string, len(commits))
	scanner := bufio.NewScanner(strings.NewReader(out))
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) >= 2 {
			byCommit[fields[1]] = fields[0]
		}
	}
	return commits, byCommit, nil
}

// storedTipExists refuses a trunk tip the store recorded and the repository no longer has.
// It is the reverse of a lost receipt: the store committed a landing and its observation,
// and Git lost the commit — Git's defaults flush neither refs nor loose objects, so an OS
// crash can drop a landing the store kept. That is not a malformed request and not a
// rewrite to wait out; it is a loss a person has to repair, so it is an external failure
// that names the commit, and no landing proceeds over it.
//
// Only a missing object is that loss. `git cat-file -e` exits 1 for exactly that and 128
// for anything else (an unreadable object store, a bad repository), so any other failure
// is reported as the Git failure it is, and an operator is not sent to restore a commit
// that may still be there.
func (t *Trunk) storedTipExists(sha, which string) error {
	_, stderr, err := t.runGit(nil, "cat-file", "-e", sha)
	if t.ctx != nil && t.ctx.Err() != nil {
		return t.ctx.Err()
	}
	if err == nil {
		if _, stderr, err := t.runGit(nil, "cat-file", "-e", sha+"^{commit}"); err != nil {
			return Externalf("the store's trunk history records %s as the %s trunk tip, but in %s that object is not a commit: %s", sha, which, t.repo, failureText(stderr, err))
		}
		return nil
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return Externalf("reading the %s trunk tip %s that the store's trunk history records: %s", which, sha, failureText(stderr, err))
	}
	return Externalf("the store's trunk history records %s as the %s trunk tip, but %s no longer has that commit: Git lost a landing the store recorded (an OS crash before Git flushed it), or the commit was pruned; nothing was moved. Restore %s (fetch it from a clone or remote that has it and fast-forward the trunk to it) before landing again; if it cannot be restored, the trunk_history row and the landings row naming it have to be corrected by hand",
		sha, which, t.repo, sha)
}

// Exit 1 is a negative ancestry answer; cancellation and Git failures are errors,
// never evidence that history was rewritten.
func (t *Trunk) historyAncestor(old, tip string) (bool, error) {
	if old == tip {
		return true, nil
	}
	// Recent fast-forwards are the normal path. This bounded first-parent walk
	// avoids asking merge-base to inspect the whole reachable graph; a miss is
	// inconclusive because the ancestor may be older than the cap, so preserve
	// the exact result with the merge-base fallback.
	out, err := t.git("rev-list", "--first-parent", "--max-count="+strconv.Itoa(trunkFirstParentWalkLimit), tip)
	if err != nil {
		return false, err
	}
	for _, sha := range strings.Fields(out) {
		if sha == old {
			return true, nil
		}
	}
	_, stderr, err := t.runGit(nil, "merge-base", "--is-ancestor", old, tip)
	if t.ctx != nil && t.ctx.Err() != nil {
		return false, t.ctx.Err()
	}
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, Externalf("checking trunk ancestry: %s", failureText(stderr, err))
}

// pinHistory points the trunk-history retention refs at the tips h names, before the row
// that names them is written and with no store write open. The observed and lost refs retain
// objects independently of reflogs. Pin the lost object first; overwriting observed must
// never make stored history dangling. The lost ref is removed only after the row stops
// naming a lost tip (dropLostHistoryRef).
func (t *Trunk) pinHistory(h *trunkHistory) error {
	if h.lost != "" {
		if _, err := t.git("update-ref", "refs/tillr/trunk-history/lost", h.lost); err != nil {
			return err
		}
	}
	_, err := t.git("update-ref", "refs/tillr/trunk-history/observed", h.observed)
	return err
}

// dropLostHistoryRef removes the lost-tip retention ref once the stored row names none.
func (t *Trunk) dropLostHistoryRef() error {
	_, err := t.git("update-ref", "-d", "refs/tillr/trunk-history/lost")
	return err
}

// writeHistoryRow writes the trunk history row inside the caller's write. It runs no git:
// pinHistory has already pinned what the row names.
func writeHistoryRow(tx *store.Tx, h *trunkHistory) error {
	_, err := tx.Exec(`INSERT INTO trunk_history(id,observed_tip,lost_tip) VALUES(1,?,?) ON CONFLICT(id) DO UPDATE SET observed_tip=excluded.observed_tip,lost_tip=excluded.lost_tip`, h.observed, h.lost)
	if err != nil {
		return Internalf("writing trunk history: %v", err)
	}
	return nil
}

// IdentityRewrite compares the full ordered parent graph. Only author and committer
// headers may differ: trees, messages, other headers and parent order must survive.
// The returned mapping also carries proof pointers onto their unchanged trees.
func (t *Trunk) IdentityRewrite(old, current string) (map[string]string, bool, error) {
	mapped := map[string]string{}
	reverse := map[string]string{}
	var compare func(string, string) (bool, error)
	compare = func(a, b string) (bool, error) {
		if prior, ok := mapped[a]; ok {
			return prior == b, nil
		}
		if prior, ok := reverse[b]; ok && prior != a {
			return false, nil
		}
		if a == b {
			mapped[a], reverse[b] = b, a
			return true, nil
		}
		// A commit retained on both sides cannot also be substituted by an
		// identity twin elsewhere. That would collapse or reorder the graph.
		for _, pair := range [][2]string{{a, current}, {b, old}} {
			shared, err := t.historyAncestor(pair[0], pair[1])
			if err != nil || shared {
				return false, err
			}
		}
		x, err := t.git("cat-file", "commit", a)
		if err != nil {
			return false, err
		}
		y, err := t.git("cat-file", "commit", b)
		if err != nil {
			return false, err
		}
		strip := func(raw string) (string, []string) {
			header, msg, _ := strings.Cut(raw, "\n\n")
			var keep, parents []string
			for _, line := range strings.Split(header, "\n") {
				switch {
				case strings.HasPrefix(line, "author "), strings.HasPrefix(line, "committer "):
				case strings.HasPrefix(line, "parent "):
					parents = append(parents, strings.TrimPrefix(line, "parent "))
				default:
					keep = append(keep, line)
				}
			}
			return strings.Join(keep, "\n") + "\n\n" + msg, parents
		}
		xx, ap := strip(x)
		yy, bp := strip(y)
		if xx != yy || len(ap) != len(bp) {
			return false, nil
		}
		mapped[a] = b
		reverse[b] = a
		for i := range ap {
			ok, err := compare(ap[i], bp[i])
			if err != nil || !ok {
				return ok, err
			}
		}
		return true, nil
	}
	ok, err := compare(old, current)
	return mapped, ok, err
}
