package invariants

// This file is the checks: each reads one kind of state and answers the violations.

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

// The kinds of violation. A kind and a subject name one violation.
const (
	KindWorktreeMissing = "worktree-missing"
	KindLockDead        = "lock-dead-holder"
	KindRunDead         = "run-not-live"
	KindBlockedCycle    = "blocked-cycle"
	KindIdleLane        = "idle-lane"
	KindClosedStore     = "closed-store"
)

// IdleGrace is how long every lane must have sat idle, and the ready item unchanged,
// before an idle lane is a violation: a lane is idle for a moment between a settlement
// and the next dispatch, and that moment is not a stuck state.
const IdleGrace = 10 * time.Minute

// activeStates are the item states a live wait or a dependency can sit in.
var activeStates = []string{"in-queue", "blocked", "in-progress"}

// Violation is one observed breach: what kind, of what subject, the state as found, and
// the items stalled by it. Transient is true when the loop's own normal pass clears
// the state on its next pass, so the caller waits one full pass before acting.
type Violation struct {
	Kind      string
	Subject   string
	Observed  string
	Stalled   []string
	Transient bool
}

// AlertID answers the stable object identifier for alert deduplication and clearing.
func (v Violation) AlertID() string {
	return v.Kind + ":" + v.Subject
}

// ItemID answers the defect item for the violation: the prefix and the first twelve hex
// digits of the digest of its kind and subject, so the same breach files once however
// many times it is seen.
func (v Violation) ItemID(prefix string) string {
	sum := sha256.Sum256([]byte("invariant\x00" + v.Kind + "\x00" + v.Subject))
	return fmt.Sprintf("%s%x", prefix, sum[:6])
}

// Env is everything a check reads. Git, Holders and PidAlive are the process and
// repository the checks observe; each may be nil for the real one.
type Env struct {
	// Root is the repository checkout. Owned lists the path prefixes of the worktrees
	// the drain owns: a registered worktree outside them is not the drain's to check.
	// LaneRoot is the lane directory root (when set, unlocked missing worktrees under it
	// whose item has ended or been removed are treated as collected-lane transients).
	Root     string
	LaneRoot string
	Owned    []string
	Store    string
	Now      time.Time
	// Startup is true before the first pass reaper runs, marking run-not-live as transient.
	Startup bool
	// Held names the items the loop holds in memory, which an idle lane does not count
	// as ready.
	Held map[string]bool
	// Offered names the items the loop has offered a lane since it started. An item
	// never offered one has not been passed over yet, so it is not an idle-lane violation.
	Offered map[string]bool
	// Git answers the output of git run in dir.
	Git func(ctx context.Context, dir string, args ...string) (string, error)
	// Holders answers the live processes holding a worktree path.
	Holders func(paths ...string) ([]int, error)
	// PidAlive answers whether a process exists and has not become a zombie.
	PidAlive func(pid int) bool
}

// Check answers every violation of the drain's invariants, in a stable order. It reads
// and writes nothing. A source it cannot read (no store yet, no git) contributes no
// violation rather than a guess.
func Check(ctx context.Context, env Env) ([]Violation, error) {
	var out []Violation
	wt, err := checkWorktrees(ctx, env)
	if err != nil {
		return nil, err
	}
	out = append(out, wt...)
	st, err := checkStore(ctx, env)
	if err != nil {
		return nil, err
	}
	out = append(out, st...)
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Subject < out[j].Subject
	})
	return out, nil
}

type registration struct {
	path, lock string
	locked     bool
}

func parseWorktrees(porcelain string) []registration {
	var out []registration
	var cur *registration
	for _, line := range strings.Split(porcelain, "\n") {
		switch {
		case strings.HasPrefix(line, "worktree "):
			out = append(out, registration{path: strings.TrimPrefix(line, "worktree ")})
			cur = &out[len(out)-1]
		case cur == nil:
		case line == "locked" || strings.HasPrefix(line, "locked "):
			cur.locked = true
			cur.lock = strings.TrimSpace(strings.TrimPrefix(line, "locked"))
		}
	}
	return out
}

var lockPID = regexp.MustCompile(`(?i)\b(?:pid|process)[ :=]+(\d+)`)

func (e Env) owned(path string) bool {
	for _, prefix := range e.Owned {
		if prefix == "" {
			continue
		}
		rel, err := filepath.Rel(prefix, path)
		if err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return true
		}
	}
	return false
}

// ownerItem answers the item a worktree path belongs to: the first path component
// under the owned prefix that holds it, where the lane layout is <root>/<item-id>/worktree.
func (e Env) ownerItem(path string) string {
	for _, prefix := range e.Owned {
		if rel, err := filepath.Rel(prefix, path); err == nil && rel != "." && !strings.HasPrefix(rel, "..") {
			return strings.Split(filepath.ToSlash(rel), "/")[0]
		}
	}
	return ""
}

// isScratchPath answers whether a worktree path sits under a per-run scratch directory
// (.../scratch/<run>/worktrees/*): an ephemeral sub-worktree a live worker creates and removes.
func (e Env) isScratchPath(path string) bool {
	if e.Root == "" {
		return false
	}
	rel, err := filepath.Rel(e.Root, path)
	if err != nil || strings.HasPrefix(rel, "..") {
		return false
	}
	for _, part := range strings.Split(filepath.ToSlash(rel), "/") {
		if part == "scratch" {
			return true
		}
	}
	return false
}

func checkWorktrees(ctx context.Context, env Env) ([]Violation, error) {
	if env.Git == nil || env.Root == "" {
		return nil, nil
	}
	porcelain, err := env.Git(ctx, env.Root, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, nil
	}
	alive := env.PidAlive
	if alive == nil {
		alive = pidAlive
	}
	var collected map[string]bool
	collectedLoaded := false
	isCollected := func(path string) bool {
		if env.Store == "" {
			return false
		}
		if env.LaneRoot != "" {
			rel, err := filepath.Rel(env.LaneRoot, path)
			if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
				return false
			}
		}
		itemID := env.ownerItem(path)
		if itemID == "" {
			return false
		}
		if !collectedLoaded {
			collectedLoaded = true
			collected = loadActiveItems(ctx, env.Store)
		}
		return collected != nil && !collected[itemID]
	}
	var out []Violation
	for _, reg := range parseWorktrees(porcelain) {
		if !env.owned(reg.path) {
			continue
		}
		stalled := []string{env.ownerItem(reg.path)}
		if _, err := os.Stat(reg.path); errors.Is(err, os.ErrNotExist) && !env.isScratchPath(reg.path) {
			state := "registered in git and absent on disk"
			if reg.locked {
				state += fmt.Sprintf("; locked %q", reg.lock)
			}
			out = append(out, Violation{
				Kind:      KindWorktreeMissing,
				Subject:   reg.path,
				Observed:  state,
				Stalled:   stalled,
				Transient: !reg.locked && isCollected(reg.path),
			})
		}
		if !reg.locked {
			continue
		}
		if m := lockPID.FindStringSubmatch(reg.lock); m != nil {
			pid, _ := strconv.Atoi(m[1])
			if !alive(pid) {
				out = append(out, Violation{Kind: KindLockDead, Subject: reg.path, Observed: fmt.Sprintf("locked %q; process %d is not running", reg.lock, pid), Stalled: stalled})
			}
			continue
		}
		if reg.lock == "initializing" && env.Holders != nil {
			holders, err := env.Holders(reg.path)
			if err == nil && len(holders) == 0 {
				out = append(out, Violation{
					Kind:      KindLockDead,
					Subject:   reg.path,
					Observed:  `locked "initializing"; no live process holds the worktree`,
					Stalled:   stalled,
					Transient: true,
				})
			}
		}
	}
	return out, nil
}

// loadActiveItems returns the set of items in active (non-terminal) states, or nil if
// the store cannot be read.
func loadActiveItems(ctx context.Context, storePath string) map[string]bool {
	if _, err := os.Stat(storePath); err != nil {
		return nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil
	}
	defer s.Close()
	active := map[string]bool{}
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		if !tableExists(r, "items") {
			active = nil
			return nil
		}
		rows, err := r.Query(`SELECT item_id FROM items WHERE state IN ('in-queue','blocked','in-progress')`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			active[id] = true
		}
		return rows.Err()
	})
	if err != nil {
		return nil
	}
	return active
}

// pidAlive reads /proc: a process that is gone, or a zombie, holds nothing.
func pidAlive(pid int) bool {
	raw, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return false
	}
	text := string(raw)
	if i := strings.LastIndex(text, ")"); i >= 0 && i+2 < len(text) {
		return text[i+2] != 'Z'
	}
	return true
}

func tableExists(r *store.Reader, name string) bool {
	var n int
	return r.QueryRow(`SELECT count(*) FROM sqlite_master WHERE type='table' AND name = ?`, name).Scan(&n) == nil && n > 0
}

func checkStore(ctx context.Context, env Env) ([]Violation, error) {
	if env.Store == "" {
		return nil, nil
	}
	if _, err := os.Stat(env.Store); err != nil {
		return nil, nil
	}
	s, err := store.OpenRead(ctx, env.Store)
	if err != nil {
		return nil, nil
	}
	defer s.Close()
	var out []Violation
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		if !tableExists(r, "items") {
			return nil
		}
		runs, err := deadRuns(r, env.Now, env.Startup)
		if err != nil {
			return err
		}
		cycles, err := blockedCycles(r)
		if err != nil {
			return err
		}
		idle, err := idleLanes(r, env)
		if err != nil {
			return err
		}
		out = append(append(append(out, runs...), cycles...), idle...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// deadRuns answers each in-progress item whose latest allocated run is neither live
// (a lane leased to it that has not expired, a quota pause, an unsettled read-only run)
// nor ended on record (a runs row).
func deadRuns(r *store.Reader, now time.Time, startup bool) ([]Violation, error) {
	if !tableExists(r, "events") || !tableExists(r, "runs") || !tableExists(r, "lanes") {
		return nil, nil
	}
	rows, err := r.Query(`SELECT i.item_id, COALESCE((SELECT json_extract(e.payload, '$.run_id') FROM events e WHERE e.kind = 'run.allocate' AND json_valid(e.payload) AND json_extract(e.payload, '$.item_id') = i.item_id ORDER BY e.seq DESC LIMIT 1), '') FROM items i WHERE i.state = 'in-progress' ORDER BY i.item_id`)
	if err != nil {
		return nil, err
	}
	type pair struct{ item, run string }
	var active []pair
	for rows.Next() {
		var p pair
		if err := rows.Scan(&p.item, &p.run); err != nil {
			rows.Close()
			return nil, err
		}
		if p.run != "" {
			active = append(active, p)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	hasPauses, hasReadOnly := tableExists(r, "quota_pauses"), tableExists(r, "read_only_runs")
	var out []Violation
	for _, p := range active {
		var n int
		if err := r.QueryRow(`SELECT count(*) FROM runs WHERE run_id = ?`, p.run).Scan(&n); err != nil {
			return nil, err
		}
		if n > 0 {
			continue
		}
		var lane string
		var until sql.NullInt64
		err := r.QueryRow(`SELECT lane_id, leased_until FROM lanes WHERE run_id = ? AND state = 'leased'`, p.run).Scan(&lane, &until)
		switch {
		case err == nil && (!until.Valid || until.Int64 > now.UnixMilli()):
			continue
		case err != nil && !errors.Is(err, sql.ErrNoRows):
			return nil, err
		}
		if hasPauses {
			if err := r.QueryRow(`SELECT count(*) FROM quota_pauses WHERE run_id = ?`, p.run).Scan(&n); err != nil {
				return nil, err
			}
			if n > 0 {
				continue
			}
		}
		if hasReadOnly {
			if err := r.QueryRow(`SELECT count(*) FROM read_only_runs WHERE (run_id = ? OR group_id = ?) AND settled = 0`, p.run, p.run).Scan(&n); err != nil {
				return nil, err
			}
			if n > 0 {
				continue
			}
		}
		observed := fmt.Sprintf("item %s is in-progress and waits on run %s, which has no runs row and no live lease", p.item, p.run)
		if err == nil {
			observed = fmt.Sprintf("item %s is in-progress and waits on run %s, whose lease on lane %s expired at %s and which has no runs row", p.item, p.run, lane, time.UnixMilli(until.Int64).UTC().Format(time.RFC3339))
		}
		out = append(out, Violation{Kind: KindRunDead, Subject: p.run, Observed: observed, Stalled: []string{p.item}, Transient: startup})
	}
	return out, nil
}

// blockedCycles answers each strongly connected set of unfinished items whose blocked_by
// edges lead around to themselves: none of them can be released first.
func blockedCycles(r *store.Reader) ([]Violation, error) {
	if !tableExists(r, "item_edges") {
		return nil, nil
	}
	rows, err := r.Query(`SELECT e.item_id, e.blocked_by FROM item_edges e JOIN items a ON a.item_id = e.item_id JOIN items b ON b.item_id = e.blocked_by WHERE COALESCE(NULLIF(e.kind, ''), 'blocked_by') = 'blocked_by' AND a.state IN ('in-queue','blocked','in-progress') AND b.state IN ('in-queue','blocked','in-progress') ORDER BY 1, 2`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	graph := map[string][]string{}
	for rows.Next() {
		var from, to string
		if err := rows.Scan(&from, &to); err != nil {
			return nil, err
		}
		graph[from] = append(graph[from], to)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	var out []Violation
	for _, scc := range stronglyConnected(graph) {
		if len(scc) < 2 && !(len(scc) == 1 && contains(graph[scc[0]], scc[0])) {
			continue
		}
		sort.Strings(scc)
		var edges []string
		for _, from := range scc {
			for _, to := range graph[from] {
				if contains(scc, to) {
					edges = append(edges, from+" blocked_by "+to)
				}
			}
		}
		out = append(out, Violation{Kind: KindBlockedCycle, Subject: strings.Join(scc, ","), Observed: "blocked_by edges lead around to themselves: " + strings.Join(edges, "; "), Stalled: scc})
	}
	return out, nil
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// stronglyConnected is Tarjan's algorithm over a graph given as adjacency lists.
func stronglyConnected(graph map[string][]string) [][]string {
	nodes := map[string]bool{}
	for from, tos := range graph {
		nodes[from] = true
		for _, to := range tos {
			nodes[to] = true
		}
	}
	names := make([]string, 0, len(nodes))
	for n := range nodes {
		names = append(names, n)
	}
	sort.Strings(names)
	index, low := map[string]int{}, map[string]int{}
	on := map[string]bool{}
	var stack []string
	var out [][]string
	next := 0
	var visit func(string)
	visit = func(v string) {
		index[v], low[v] = next, next
		next++
		stack = append(stack, v)
		on[v] = true
		for _, w := range graph[v] {
			if _, seen := index[w]; !seen {
				visit(w)
				low[v] = min(low[v], low[w])
			} else if on[w] {
				low[v] = min(low[v], index[w])
			}
		}
		if low[v] == index[v] {
			var scc []string
			for {
				w := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				on[w] = false
				scc = append(scc, w)
				if w == v {
					break
				}
			}
			out = append(out, scc)
		}
	}
	for _, n := range names {
		if _, seen := index[n]; !seen {
			visit(n)
		}
	}
	return out
}

// idleLanes answers, when the store has lanes and none is leased, each in-queue item that
// nothing holds back and that has sat unchanged past IdleGrace beside an equally old last
// run: an unheld ready item no lane takes.
func idleLanes(r *store.Reader, env Env) ([]Violation, error) {
	if !tableExists(r, "lanes") {
		return nil, nil
	}
	var lanes, leased int
	if err := r.QueryRow(`SELECT count(*), COALESCE(SUM(state = 'leased'), 0) FROM lanes`).Scan(&lanes, &leased); err != nil {
		return nil, err
	}
	if lanes == 0 || leased > 0 {
		return nil, nil
	}
	cutoff := env.Now.Add(-IdleGrace).UnixMilli()
	if tableExists(r, "runs") {
		var last int64
		if err := r.QueryRow(`SELECT COALESCE(MAX(finished_at), 0) FROM runs`).Scan(&last); err != nil {
			return nil, err
		}
		if last > cutoff {
			return nil, nil
		}
	}
	hasEdges := tableExists(r, "item_edges")
	query := `SELECT i.item_id FROM items i WHERE i.state = 'in-queue' AND i.waiting_on = '' AND i.updated_at <= ?`
	if hasEdges {
		query += ` AND NOT EXISTS (SELECT 1 FROM item_edges e JOIN items b ON b.item_id = e.blocked_by WHERE e.item_id = i.item_id AND COALESCE(NULLIF(e.kind, ''), 'blocked_by') != 'derived_from' AND b.state IN ('in-queue','blocked','in-progress'))`
	}
	rows, err := r.Query(query+` ORDER BY i.item_id`, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Violation
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		if env.Held[id] || !env.Offered[id] {
			continue
		}
		out = append(out, Violation{Kind: KindIdleLane, Subject: id, Observed: fmt.Sprintf("%d lane(s) idle, none leased, and item %s is in-queue with no open blocker and no hold, unchanged for over %s", lanes, id, IdleGrace), Stalled: []string{id}})
	}
	return out, rows.Err()
}
