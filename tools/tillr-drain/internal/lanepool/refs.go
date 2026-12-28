package lanepool

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/docintake"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/endeddispose"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/preserved"
	"github.com/mschulkind-oss/tillr-drain/remotesync"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// RetryPinLimit bounds obsolete examined attempts, not live or retained candidates.
const RetryPinLimit = 2

// RefSweepRequest names the repository and its store. DryRun reports without writes.
type RefSweepRequest struct {
	Root, Store string
	DryRun      bool
	At          time.Time
	GitEnv      []string
}

// RefDisposition explains one ref in the sweep, including operator-owned refs.
type RefDisposition struct {
	Ref, SHA, Reason string
	Symbolic         string
	// PruneReason names why an ended-work save was removed (trunk-contains, custody-transferred, or disposed-drop).
	PruneReason string
	Remove      bool
	ItemID      string
}

type refRun struct {
	item string
	at   int64
}
type refLanding struct{ item, head, after, resolved string }

type RefSweepMode uint8

const (
	SweepPreservedOnly RefSweepMode = 1 << iota
	SweepIfUnlocked
)

// PendingSweepWork summarizes one pending work record for ref-sweep planning.
type PendingSweepWork struct {
	RunID       string
	ItemID      string
	ParentRunID string
	InFlight    bool
}

// RefSweepHooks supplies loop-owned locking, git, and pending-work readers to SweepRefs.
type RefSweepHooks struct {
	AcquireTrunkHistory func(ctx context.Context, root, storePath string, now func() time.Time, block bool) (func(), error)
	Git                 func(ctx context.Context, root string, args ...string) (string, error)
	TrunkRef            func(root string) string
	ReadPending         func(r *store.Reader) ([]PendingSweepWork, error)
}

func SweepRefs(ctx context.Context, req RefSweepRequest, mode RefSweepMode, hooks RefSweepHooks) ([]RefDisposition, error) {
	if req.Root == "" || req.Store == "" {
		return nil, drainmodel.Usagef("sweep-refs needs --root <repository> and --store <path>")
	}
	if req.At.IsZero() {
		req.At = time.Now().UTC()
	}
	root, err := filepath.Abs(req.Root)
	if err != nil {
		return nil, err
	}
	req.Root = root
	nowFn := func() time.Time { return req.At }
	var unlock func()
	if hooks.AcquireTrunkHistory != nil {
		unlock, err = hooks.AcquireTrunkHistory(ctx, req.Root, req.Store, nowFn, mode&SweepIfUnlocked == 0)
		if err != nil || unlock == nil {
			return nil, err
		}
		defer unlock()
	}
	git := hooks.Git
	if git == nil {
		git = gatespans.HeavyGitOutput
	}
	trunkRef := TrunkBranchFor(req.Root)
	if hooks.TrunkRef != nil {
		trunkRef = hooks.TrunkRef(req.Root)
	}
	preservedOnly := mode&SweepPreservedOnly != 0
	forEachArgs := []string{"for-each-ref", "--format=%(refname) %(objectname) %(symref)"}
	if preservedOnly {
		forEachArgs = append(forEachArgs, PreservedPrefix)
	} else {
		forEachArgs = append(forEachArgs, "refs/tillr", "refs/heads/tillr")
	}
	raw, err := git(ctx, req.Root, forEachArgs...)
	if err != nil {
		return nil, err
	}
	var checkedOut map[string]bool
	if !preservedOnly {
		wtOut, err := git(ctx, req.Root, "worktree", "list", "--porcelain")
		if err != nil {
			return nil, err
		}
		checkedOut, err = checkedOutBranches(req.Root, wtOut)
		if err != nil {
			return nil, err
		}
	}
	var refs []RefDisposition
	operators := map[string][]string{}
	contained := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		ref := RefDisposition{Ref: fields[0], SHA: fields[1]}
		if len(fields) > 2 {
			ref.Symbolic = fields[2]
		}
		refs = append(refs, ref)
		if OperatorRef(fields[0]) {
			operators[fields[1]] = append(operators[fields[1]], fields[0])
			cmd := gitCommandContext(ctx, req.GitEnv, "-C", req.Root, "merge-base", "--is-ancestor", fields[1], TrunkBranchFor(req.Root))
			if err := cmd.Run(); err == nil {
				contained[fields[0]] = true
			} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 1 {
				return nil, drainmodel.Externalf("checking trunk containment of %s: %v", fields[0], err)
			}
		}
	}
	hasMergeCheckRefs := false
	for _, ref := range refs {
		if strings.HasPrefix(ref.Ref, "refs/tillr/runs/") ||
			strings.HasPrefix(ref.Ref, drainmodel.ItemPinPrefix) ||
			strings.HasPrefix(ref.Ref, drainmodel.ItemPinLongPrefix) ||
			strings.HasPrefix(ref.Ref, drainmodel.NodePinPrefix) ||
			strings.HasPrefix(ref.Ref, drainmodel.NodePinLongPrefix) {
			hasMergeCheckRefs = true
			break
		}
	}
	if !preservedOnly && hasMergeCheckRefs {
		merged, err := git(ctx, req.Root, "for-each-ref", "--merged="+trunkRef, "--format=%(refname) %(objectname)",
			"refs/tillr/runs/", drainmodel.ItemPinPrefix, drainmodel.ItemPinLongPrefix, drainmodel.NodePinPrefix, drainmodel.NodePinLongPrefix)
		if err != nil {
			return nil, err
		}
		mergedPins := map[string]string{}
		for _, line := range strings.Split(merged, "\n") {
			if ref, sha, ok := strings.Cut(line, " "); ok {
				mergedPins[ref] = sha
			}
		}
		for _, ref := range refs {
			if mergedPins[ref.Ref] == ref.SHA {
				contained[ref.Ref] = true
			}
		}
	}
	var s *store.Store
	if req.DryRun {
		s, err = store.OpenRead(ctx, req.Store)
	} else {
		s, err = store.Open(ctx, req.Store, true)
	}
	if err != nil {
		return nil, err
	}
	defer s.Close()
	plan := func(r *store.Reader) error {
		var err error
		refs, err = PlanRefSweepWithWorktrees(ctx, r, refs, operators, contained, checkedOut, req.Root, hooks.ReadPending)
		return err
	}
	if req.DryRun {
		err = s.ReadTx(ctx, plan)
	} else {
		var pending map[string]preserved.PreservedWork
		err = s.ReadTx(ctx, func(r *store.Reader) error {
			saved, err := preserved.ReadPreservedWork(r)
			if err != nil {
				return err
			}
			sampled := map[string]bool{}
			for _, ref := range refs {
				sampled[ref.Ref] = true
			}
			pending = map[string]preserved.PreservedWork{}
			for _, p := range saved {
				if p.Pruned || filepath.Clean(p.Repository) != req.Root || !strings.HasPrefix(p.Ref, PreservedPrefix) {
					continue
				}
				pending[p.Ref] = p
				if !sampled[p.Ref] {
					sampled[p.Ref] = true
					refs = append(refs, RefDisposition{Ref: p.Ref})
				}
			}
			return plan(r)
		})
		if err != nil {
			return refs, err
		}
		if err := deleteSettledRefsWithEnv(ctx, req.Root, refs, req.GitEnv); err != nil {
			return refs, err
		}
		var pruned []preserved.PreservedWork
		var endedPruned []endeddispose.Pruned
		for _, ref := range refs {
			if p, ok := pending[ref.Ref]; ok && ref.Remove {
				pruned = append(pruned, p)
			}
			if ref.Remove && ref.PruneReason != "" {
				endedPruned = append(endedPruned, endeddispose.Pruned{RunID: strings.TrimPrefix(ref.Ref, EndedWorkPrefix), ItemID: ref.ItemID, Ref: ref.Ref, EndedSHA: ref.SHA, PruneReason: ref.PruneReason})
			}
		}
		if len(pruned) > 0 || len(endedPruned) > 0 {
			err = s.WriteTx(ctx, func(tx *store.Tx) error {
				for _, p := range pruned {
					if err := runhistory.AppendEffect(tx, WorkPrunedKind, p.RunID, p, req.At); err != nil {
						return err
					}
				}
				for _, p := range endedPruned {
					if err := runhistory.AppendEffectOn(tx, endeddispose.PrunedKind, "run", p.RunID, p, req.At); err != nil {
						return err
					}
				}
				return nil
			})
		}
	}
	return refs, err
}

// DeleteSettledRefs keeps the expected-old guard on every retry.
func DeleteSettledRefs(ctx context.Context, root string, refs []RefDisposition) error {
	return deleteSettledRefsWithEnv(ctx, root, refs, nil)
}

func deleteSettledRefsWithEnv(ctx context.Context, root string, refs []RefDisposition, gitEnv []string) error {
	var pending []int
	for i := range refs {
		ref := &refs[i]
		if !ref.Remove {
			continue
		}
		if ref.SHA != "" {
			pending = append(pending, i)
			continue
		}
		absent, err := refAbsentWithEnv(ctx, root, ref.Ref, gitEnv)
		if err != nil {
			return err
		}
		if absent {
			ref.Reason += "; already absent"
		} else {
			ref.Remove = false
			ref.Reason = "not sampled; retain for the next sweep"
		}
	}
	for _, i := range pending {
		if strings.HasPrefix(refs[i].Ref, "refs/tillr/") {
			if err := boundary.CheckRefsTillrWriteIn(root); err != nil {
				return err
			}
			break
		}
	}
	for len(pending) > 0 {
		var err error
		pending, err = recheckLaneBranches(ctx, root, refs, pending, gitEnv)
		if err != nil || len(pending) == 0 {
			return err
		}
		var commands strings.Builder
		for _, i := range pending {
			ref := refs[i]
			fmt.Fprintf(&commands, "option no-deref\ndelete %s %s\n", ref.Ref, ref.SHA)
		}
		cmd := gitCommandContext(ctx, gitEnv, "-C", root, "update-ref", "--stdin")
		cmd.Stdin = strings.NewReader("start\n" + commands.String() + "prepare\ncommit\n")
		out, err := cmd.CombinedOutput()
		if err == nil {
			return nil
		}
		remaining := pending[:0]
		for _, i := range pending {
			absent, checkErr := refAbsentWithEnv(ctx, root, refs[i].Ref, gitEnv)
			if checkErr == nil && absent {
				refs[i].Reason += "; already absent"
			} else {
				remaining = append(remaining, i)
			}
		}
		if len(remaining) == len(pending) {
			return drainmodel.Externalf("deleting settled refs: %v: %s", err, out)
		}
		pending = remaining
	}
	return nil
}

func RefAbsent(ctx context.Context, root, ref string) (bool, error) {
	return refAbsentWithEnv(ctx, root, ref, nil)
}

func refAbsentWithEnv(ctx context.Context, root, ref string, gitEnv []string) (bool, error) {
	out, err := gitCommandContext(ctx, gitEnv, "-C", root, "show-ref", "--exists", ref).CombinedOutput()
	if err == nil {
		return false, nil
	}
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 2 {
		return true, nil
	}
	return false, drainmodel.Externalf("checking existence of %s: %v: %s", ref, err, out)
}

func gitCommandContext(ctx context.Context, gitEnv []string, args ...string) *exec.Cmd {
	gitBin := "git"
	if len(gitEnv) > 0 {
		for i := len(gitEnv) - 1; i >= 0; i-- {
			if pathVal, ok := strings.CutPrefix(gitEnv[i], "PATH="); ok {
				for _, dir := range filepath.SplitList(pathVal) {
					if dir == "" {
						continue
					}
					cand := filepath.Join(dir, "git")
					if info, err := os.Stat(cand); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
						gitBin = cand
						break
					}
				}
				break
			}
		}
	}
	cmd := exec.CommandContext(ctx, gitBin, args...)
	subprocenv.Git(nil, "").WithMergeRaw(gitEnv...).Apply(cmd)
	return cmd
}

func OperatorRef(ref string) bool {
	return strings.HasPrefix(ref, "refs/tillr/held/") || strings.HasPrefix(ref, "refs/tillr/recovery/")
}

// An unchanged SHA does not prove the branch is still unused. The sweep holds
// land.lock across this fresh worktree check and the expected-old transaction.
func recheckLaneBranches(ctx context.Context, root string, refs []RefDisposition, pending []int, gitEnv []string) ([]int, error) {
	if !slices.ContainsFunc(pending, func(i int) bool { return strings.HasPrefix(refs[i].Ref, "refs/heads/tillr/") }) {
		return pending, nil
	}
	out, err := gitCommandContext(ctx, gitEnv, "-C", root, "worktree", "list", "--porcelain").Output()
	if err != nil {
		return nil, drainmodel.Externalf("rechecking worktrees before ref deletion: %v", err)
	}
	checkedOut, err := checkedOutBranches(root, string(out))
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(pending, func(i int) bool {
		if !checkedOut[refs[i].Ref] {
			return false
		}
		refs[i].Remove = false
		refs[i].Reason = "lane branch; attached to active worktree"
		return true
	}), nil
}

func checkedOutBranches(root, porcelain string) (map[string]bool, error) {
	out := map[string]bool{}
	for _, line := range strings.Split(porcelain, "\n") {
		if branch, ok := strings.CutPrefix(strings.TrimSpace(line), "branch "); ok && branch != "" {
			out[branch] = true
		}
	}
	if !strings.Contains(porcelain, "\ndetached") {
		return out, nil
	}
	// Rebase detaches HEAD but still owns the branch recorded in head-name.
	// `worktree list` already gives the bounded live checkout set; derive each
	// registry from its checkout's .git file instead of enumerating the entire
	// registry (which can retain historical prunable registrations).
	common, ok := boundary.GitCommonDirFast(root)
	if !ok {
		return nil, drainmodel.Externalf("locating worktree rebase state in %s", root)
	}
	dirs := []string{common}
	for _, line := range strings.Split(porcelain, "\n") {
		checkout, found := strings.CutPrefix(strings.TrimSpace(line), "worktree ")
		if !found || checkout == "" {
			continue
		}
		gitFile, err := os.ReadFile(filepath.Join(checkout, ".git"))
		if err != nil {
			continue // A listed checkout may disappear between list and read.
		}
		gitDir, found := strings.CutPrefix(strings.TrimSpace(string(gitFile)), "gitdir: ")
		if !found || gitDir == "" {
			continue
		}
		if !filepath.IsAbs(gitDir) {
			gitDir = filepath.Join(checkout, gitDir)
		}
		dirs = append(dirs, filepath.Clean(gitDir))
	}
	for _, dir := range dirs {
		// An abort can restore HEAD and remove head-name after worktree list.
		// Read HEAD last so that transition cannot hide both names.
		for _, path := range []string{"rebase-merge/head-name", "rebase-apply/head-name", "HEAD"} {
			name, err := os.ReadFile(filepath.Join(dir, path))
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if branch := strings.TrimPrefix(strings.TrimSpace(string(name)), "ref: "); strings.HasPrefix(branch, "refs/heads/") {
				out[branch] = true
			}
		}
	}
	return out, nil
}

func PlanRefSweep(ctx context.Context, r *store.Reader, refs []RefDisposition, operators map[string][]string, contained map[string]bool, root string, readPending func(*store.Reader) ([]PendingSweepWork, error)) ([]RefDisposition, error) {
	return PlanRefSweepWithWorktrees(ctx, r, refs, operators, contained, nil, root, readPending)
}

func PlanRefSweepWithWorktrees(ctx context.Context, r *store.Reader, refs []RefDisposition, operators map[string][]string, contained map[string]bool, checkedOut map[string]bool, root string, readPending func(*store.Reader) ([]PendingSweepWork, error)) ([]RefDisposition, error) {
	declared, err := definition.ForReader(r)
	if err != nil {
		return nil, err
	}
	states := map[string]string{}
	rows, err := r.Query(`SELECT item_id, state FROM items`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id, state string
		if err := rows.Scan(&id, &state); err != nil {
			rows.Close()
			return nil, err
		}
		states[id] = state
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	runs := map[string]refRun{}
	rows, err = r.Query(`SELECT run_id,item_id,started_at FROM runs WHERE item_id IS NOT NULL AND item_id != '' UNION ALL SELECT run_id,item_id,dispatched_at FROM dispatches WHERE run_id IS NOT NULL AND item_id IS NOT NULL AND item_id != '' ORDER BY 3`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var run refRun
		if err := rows.Scan(&id, &run.item, &run.at); err != nil {
			rows.Close()
			return nil, err
		}
		runs[id] = run
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	landings := map[string]refLanding{}
	rows, err = r.Query(`SELECT run_id,item_id,head_sha,trunk_after FROM landings WHERE result='landed'`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var land refLanding
		if err := rows.Scan(&id, &land.item, &land.head, &land.after); err != nil {
			rows.Close()
			return nil, err
		}
		landings[id] = land
		if _, ok := runs[id]; !ok {
			runs[id] = refRun{item: land.item}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	var pendingWork []PendingSweepWork
	if readPending != nil {
		pendingWork, err = readPending(r)
		if err != nil {
			return nil, err
		}
	}
	needed := map[string]bool{}
	examined := map[string]bool{}
	superseded := map[string]bool{}
	baseRefs := map[string]string{}
	events, err := r.EventsOfKind(0, "run.allocate", runhistory.ExaminationDoneKind, "drain.candidate-superseded", "land.landing")
	if err != nil {
		return nil, err
	}
	for _, e := range events {
		if e.Kind == "run.allocate" {
			var claim struct {
				RunID  string `json:"run_id"`
				ItemID string `json:"item_id"`
			}
			if err := json.Unmarshal(e.Payload, &claim); err != nil {
				return nil, err
			}
			if _, known := runs[claim.RunID]; !known && claim.RunID != "" && claim.ItemID != "" {
				runs[claim.RunID] = refRun{item: claim.ItemID, at: e.At.UnixMilli()}
			}
		}
		if e.ObjectID != nil && e.ObjectType == "run" && e.Kind == runhistory.ExaminationDoneKind {
			examined[*e.ObjectID] = true
		}
		if e.ObjectID != nil && e.ObjectType == "run" && e.Kind == "drain.candidate-superseded" {
			superseded[*e.ObjectID] = true
		}
		if e.Kind == "land.landing" {
			var receipt struct {
				RunID   string `json:"run_id"`
				BaseRef string `json:"base_ref"`
				Result  string `json:"result"`
			}
			if err := json.Unmarshal(e.Payload, &receipt); err != nil {
				return nil, err
			}
			if receipt.Result == "landed" && receipt.BaseRef != "" {
				baseRefs[receipt.RunID] = receipt.BaseRef
			}
		}
	}
	inFlight := false
	for _, work := range pendingWork {
		runs[work.RunID] = refRun{item: work.ItemID, at: runs[work.RunID].at}
		if work.InFlight {
			inFlight = true
			needed[work.RunID] = true
			if work.ParentRunID != "" {
				needed[work.ParentRunID] = true
			}
		}
	}
	live := map[string]bool{}
	liveItems := map[string]bool{}
	rows, err = r.Query(`SELECT run_id FROM lanes WHERE state='leased'`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id sql.NullString
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		inFlight = true
		if id.Valid {
			live[id.String] = true
			if owner, known := runs[id.String]; known {
				liveItems[owner.item] = true
			}
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	splitDonors := map[string]bool{}
	donorRefs, err := item.ReadSplitDonorRefs(r)
	if err != nil {
		return nil, err
	}
	for _, dr := range donorRefs {
		protect := dr.Status == item.SplitCallStatusPending ||
			((dr.Status == item.SplitCallStatusSplit || dr.Status == item.SplitCallStatusAmended) && states[dr.ItemID] != "" && !docintake.FinishedState(declared.Parsed, states[dr.ItemID]))
		if !protect {
			continue
		}
		if dr.RunID != "" {
			splitDonors[dr.RunID] = true
		}
		if strings.HasPrefix(dr.DonorRef, "refs/tillr/runs/") {
			splitDonors[strings.TrimPrefix(dr.DonorRef, "refs/tillr/runs/")] = true
		}
	}
	byItem := map[string][]string{}
	for _, ref := range refs {
		if strings.HasPrefix(ref.Ref, "refs/tillr/runs/") {
			id := strings.TrimPrefix(ref.Ref, "refs/tillr/runs/")
			if run, ok := runs[id]; ok && examined[id] && !needed[id] && !live[id] && !splitDonors[id] {
				byItem[run.item] = append(byItem[run.item], id)
			}
		}
	}
	recent := map[string]bool{}
	for _, ids := range byItem {
		sort.Slice(ids, func(i, j int) bool {
			if runs[ids[i]].at == runs[ids[j]].at {
				return ids[i] > ids[j]
			}
			return runs[ids[i]].at > runs[ids[j]].at
		})
		for i, id := range ids {
			if i < RetryPinLimit {
				recent[id] = true
			}
		}
	}
	saved, err := preserved.ReadPreservedWork(r)
	if err != nil {
		return nil, err
	}
	preservedMap := map[string]preserved.PreservedWork{}
	for _, p := range saved {
		preservedMap[p.Ref] = p
	}
	endedSaves := map[string]preserved.EndedWorkSaved{}
	disposed := map[string]endeddispose.Disposed{}
	if HasEndedRef(refs) {
		ended, err := preserved.ReadEndedWork(r)
		if err != nil {
			return nil, err
		}
		for _, e := range ended {
			endedSaves[e.Ref] = e
		}
		if disposed, err = endeddispose.ReadDisposed(r); err != nil {
			return nil, err
		}
	}
	activeLongItemPins := map[string]bool{}
	liveLongItemPins := map[string]bool{}
	for id, st := range states {
		if liveItems[id] || (st != "" && !docintake.FinishedState(declared.Parsed, st)) {
			if pin := drainmodel.ItemPinRef(id); strings.HasPrefix(pin, drainmodel.ItemPinLongPrefix) {
				activeLongItemPins[pin] = true
			}
		}
	}
	for id := range liveItems {
		if pin := drainmodel.ItemPinRef(id); strings.HasPrefix(pin, drainmodel.ItemPinLongPrefix) {
			activeLongItemPins[pin] = true
			liveLongItemPins[pin] = true
		}
	}
	const supersededHeadSuffix = "-superseded-head"
	for i := range refs {
		ref := &refs[i]
		switch {
		case OperatorRef(ref.Ref):
			_, id, _ := strings.Cut(strings.TrimPrefix(ref.Ref, "refs/tillr/"), "/")
			state := states[id]
			if state == "" {
				state = "unknown"
			}
			ref.Reason = fmt.Sprintf("operator owns this ref; item state=%s; trunk contains commit=%t", state, contained[ref.Ref])
		case ref.Symbolic != "":
			ref.Reason = "unexpected symbolic ref; retain for diagnosis; target=" + ref.Symbolic
		case strings.HasPrefix(ref.Ref, "refs/tillr/runs/"):
			id := strings.TrimPrefix(ref.Ref, "refs/tillr/runs/")
			if _, known := runs[id]; !known && strings.HasSuffix(id, "-set-aside-base") {
				id = strings.TrimSuffix(id, "-set-aside-base")
			}
			if _, known := runs[id]; !known && strings.HasSuffix(id, supersededHeadSuffix) {
				id = strings.TrimSuffix(id, supersededHeadSuffix)
			}
			run, known := runs[id]
			switch {
			case superseded[id]:
				ref.Reason = "candidate superseded by a retry; retained"
			case splitDonors[id]:
				ref.Reason = "split donor pin; pending call or open split parent"
			case live[id] || liveItems[run.item]:
				ref.Reason = "live lane may need this item's attempt history"
			case !known:
				ref.Reason = "unknown run; ownership cannot be proved"
			case needed[id]:
				ref.Reason = "pending examination needs this pin for settlement or retry"
			case landings[id].head == ref.SHA:
				ref.Remove = true
				ref.Reason = "run has a recorded landing"
			case states[run.item] == "" || docintake.FinishedState(declared.Parsed, states[run.item]):
				// A never-landed head stays reachable until trunk contains it.
				if states[run.item] != "" && !contained[ref.Ref] {
					ref.Reason = "item finished; unlanded head stays reachable"
					break
				}
				ref.Remove = true
				ref.Reason = "item finished or removed"
			case !examined[id]:
				ref.Reason = "retryable unexamined or pending run needs this pin"
			case recent[id]:
				ref.Reason = fmt.Sprintf("retryable item; newest %d examined attempt pins", RetryPinLimit)
			default:
				ref.Remove = true
				ref.Reason = fmt.Sprintf("retryable item; older than newest %d examined attempt pins", RetryPinLimit)
			}
			if ref.Remove && len(operators[ref.SHA]) > 0 {
				ref.Reason += "; operator ref still holds commit: " + strings.Join(operators[ref.SHA], ", ")
			}
		case strings.HasPrefix(ref.Ref, "refs/tillr/landed/"):
			id := strings.TrimPrefix(ref.Ref, "refs/tillr/landed/")
			land, recorded := landings[id]
			if recorded && land.after != ref.SHA {
				if land.resolved, err = heavy.RewriteResolve(r, land.after); err != nil {
					return nil, err
				}
			}
			switch {
			case !recorded:
				ref.Reason = "no durable landed row; crash retry needs marker"
			case land.after != ref.SHA && land.resolved != ref.SHA:
				ref.Reason = "marker differs from durable landing; retain for diagnosis"
			case inFlight && (strings.HasPrefix(baseRefs[id], "refs/heads/patch/") || (baseRefs[id] == "" && land.head == land.after)):
				ref.Reason = "fork delivery; in-flight boundary comparisons still need marker"
			default:
				ref.Remove = true
				ref.Reason = "durable landed row; no boundary reader needs marker"
			}
		case strings.HasPrefix(ref.Ref, PreservedPrefix):
			p, known := preservedMap[ref.Ref]
			switch {
			case !known || filepath.Clean(p.Repository) != root:
				ref.Reason = "saved edits; no preservation record for this repository"
			case live[p.RunID]:
				ref.Reason = "live lane needs saved edits"
			case p.Pruned || states[p.ItemID] == "" || docintake.FinishedState(declared.Parsed, states[p.ItemID]):
				ref.Remove = true
				ref.Reason = "saved edits; item finished or removed"
			default:
				ref.Reason = "saved edits; item can still be retried"
			}
		case strings.HasPrefix(ref.Ref, "refs/heads/tillr/"):
			if checkedOut[ref.Ref] {
				ref.Reason = "lane branch; attached to active worktree"
			} else {
				ref.Remove = true
				ref.Reason = "lane branch; no worktree attached"
			}
		case strings.HasPrefix(ref.Ref, drainmodel.ItemPinPrefix):
			id := strings.TrimPrefix(ref.Ref, drainmodel.ItemPinPrefix)
			switch {
			case !liveItems[id] && (states[id] == "" || docintake.FinishedState(declared.Parsed, states[id])):
				ref.Remove = true
				ref.Reason = "item branch head pin; item finished or removed"
			case !liveItems[id] && contained[ref.Ref]:
				ref.Remove = true
				ref.Reason = "item branch head pin; already on trunk"
			default:
				ref.Reason = "item branch head pin; item active"
			}
		case strings.HasPrefix(ref.Ref, drainmodel.ItemPinLongPrefix):
			switch {
			case !activeLongItemPins[ref.Ref]:
				ref.Remove = true
				ref.Reason = "item branch head pin; item finished or removed"
			case !liveLongItemPins[ref.Ref] && contained[ref.Ref]:
				ref.Remove = true
				ref.Reason = "item branch head pin; already on trunk"
			default:
				ref.Reason = "item branch head pin; item active"
			}
		case strings.HasPrefix(ref.Ref, drainmodel.NodePinPrefix):
			id, _, _ := strings.Cut(strings.TrimPrefix(ref.Ref, drainmodel.NodePinPrefix), "/")
			switch {
			case !liveItems[id] && (states[id] == "" || docintake.FinishedState(declared.Parsed, states[id])):
				ref.Remove = true
				ref.Reason = "item node branch head pin; item finished or removed"
			case !liveItems[id] && contained[ref.Ref]:
				ref.Remove = true
				ref.Reason = "item node branch head pin; already on trunk"
			default:
				ref.Reason = "item node branch head pin; item active"
			}
		case strings.HasPrefix(ref.Ref, drainmodel.NodePinLongPrefix):
			switch {
			case len(activeLongItemPins) == 0:
				ref.Remove = true
				ref.Reason = "item node branch head pin; item finished or removed"
			case len(liveLongItemPins) == 0 && contained[ref.Ref]:
				ref.Remove = true
				ref.Reason = "item node branch head pin; already on trunk"
			default:
				ref.Reason = "item node branch head pin; item active"
			}
		case strings.HasPrefix(ref.Ref, EndedWorkPrefix):
			PlanEndedRef(ctx, ref, root, endedSaves, disposed, states, func(id string) bool {
				return states[id] == "" || docintake.FinishedState(declared.Parsed, states[id])
			})
		case strings.HasPrefix(ref.Ref, remotesync.RemoteSyncRefPrefix):
			id := strings.TrimPrefix(ref.Ref, remotesync.RemoteSyncRefPrefix)
			if states[id] == "" || docintake.FinishedState(declared.Parsed, states[id]) {
				ref.Remove = true
				ref.Reason = "remote-sync repair finished or removed"
			} else {
				ref.Reason = "active remote-sync repair needs this base pin"
			}
		default:
			ref.Reason = "outside run-pin and landing-marker cleanup ownership"
		}
	}
	return refs, nil
}

func HasEndedRef(refs []RefDisposition) bool {
	for _, ref := range refs {
		if strings.HasPrefix(ref.Ref, EndedWorkPrefix) {
			return true
		}
	}
	return false
}

// PlanEndedRef decides one refs/tillr/ended/<run> save.
func PlanEndedRef(ctx context.Context, ref *RefDisposition, root string, saves map[string]preserved.EndedWorkSaved, disposed map[string]endeddispose.Disposed, states map[string]string, finished func(string) bool) {
	save, known := saves[ref.Ref]
	if !known || ref.SHA == "" {
		ref.Reason = "ended-work save; no saved record; retained"
		return
	}
	ref.ItemID = save.ItemID
	if states[save.ItemID] != "" && !finished(save.ItemID) {
		ref.Reason = "ended-work save; item active"
		return
	}
	if ok, err := endeddispose.TrunkContains(ctx, root, ref.SHA, TrunkBranchFor(root)); err == nil && ok {
		ref.Remove, ref.PruneReason = true, endeddispose.ReasonTrunkContains
		ref.Reason = "ended-work save; item finished; " + ref.PruneReason
		return
	}
	d, ok := disposed[save.RunID]
	switch {
	case !ok || d.EndedSHA != ref.SHA:
		ref.Reason = "awaiting disposition"
	case d.Disposition == endeddispose.Promote && finished(d.TargetItem):
		ref.Remove, ref.PruneReason = true, endeddispose.ReasonCustodyTransferred
		ref.Reason = "ended-work save; item finished; " + ref.PruneReason
	case d.Disposition == endeddispose.Promote:
		ref.Reason = "promoted to " + d.TargetItem
	case d.Disposition == endeddispose.Hold && endeddispose.RefAt(ctx, root, d.HoldRef, ref.SHA):
		ref.Remove, ref.PruneReason = true, endeddispose.ReasonCustodyTransferred
		ref.Reason = "ended-work save; item finished; " + ref.PruneReason
	case d.Disposition == endeddispose.Drop && endeddispose.ValidDrop(d):
		ref.Remove, ref.PruneReason = true, endeddispose.ReasonDisposedDrop
		ref.Reason = "ended item's saved work disposed as drop by " + strings.TrimSpace(d.By)
	case d.Disposition == endeddispose.Drop:
		ref.Reason = "awaiting valid drop disposition"
	default:
		ref.Reason = "awaiting disposition; hold ref " + d.HoldRef + " does not hold the save"
	}
}
