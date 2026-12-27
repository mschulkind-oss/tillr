package lanepool

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/boundary"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// ItemEdge represents a blocking or ordering dependency between items.
type ItemEdge struct {
	Target string
	Kind   string
}

// TrunkBranchFor returns the configured trunk branch for root, defaulting to
// settings.DefaultTrunkBranch.
func TrunkBranchFor(root string) string {
	if root == "" {
		return settings.DefaultTrunkBranch
	}
	s, err := settings.Read(root)
	if err != nil {
		return settings.DefaultTrunkBranch
	}
	return s.TrunkBranch()
}

func CheckAncestry(ctx context.Context, root, a, t string) (bool, error) {
	cmd := heavy.GitCommandContext(ctx, root, "merge-base", "--is-ancestor", a, t)
	raw, err := cmd.CombinedOutput()
	if err == nil {
		return true, nil
	}
	if exit, ok := err.(*exec.ExitError); ok && exit.ExitCode() == 1 {
		return false, nil
	}
	return false, drainmodel.Externalf("checking lane base ancestry: %v: %s", err, raw)
}

func IsFullHexSHA(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func notContainedCommits(ctx context.Context, root string, ancestors []string, tip string) (map[string]bool, error) {
	var stdin strings.Builder
	stdin.WriteString("--end-of-options\n^")
	stdin.WriteString(tip)
	stdin.WriteByte('\n')
	for _, a := range ancestors {
		stdin.WriteString(a)
		stdin.WriteByte('\n')
	}
	cmd := heavy.GitCommandContext(ctx, root, "rev-list", "--stdin")
	cmd.Stdin = strings.NewReader(stdin.String())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		return nil, drainmodel.Externalf("checking lane base ancestry: %v: %s", err, stderr.Bytes())
	}
	missing := make(map[string]bool)
	for _, sha := range strings.Fields(string(raw)) {
		missing[sha] = true
	}
	return missing, nil
}

func ContainsCommit(ctx context.Context, root, ancestor, tip string) (bool, error) {
	out, err := runhistory.Gather(ctx, GitKey("ancestry", root, []string{"merge-base", "--is-ancestor", ancestor, tip}), func(ctx context.Context) (string, error) {
		yes, err := CheckAncestry(ctx, root, ancestor, tip)
		if err != nil {
			return "", err
		}
		if !yes {
			// A commit the trunk's rewrite replaced is contained as the commit that
			// replaced it (trunk_rewrites); git itself no longer knows the old sha as
			// ancestry.
			a, t, err := fixer.RewriteTranslate(ctx, root, ancestor, tip)
			if err != nil {
				return "", err
			}
			if a != ancestor || t != tip {
				if yes, err = CheckAncestry(ctx, root, a, t); err != nil {
					return "", err
				}
			}
		}
		if yes {
			return "yes", nil
		}
		return "no", nil
	})
	return out == "yes", err
}

// ContainsCommits answers, for each commit in ancestors, whether tip contains it
// (directly or via a recorded trunk rewrite). Multiple full-SHA commits for the same
// tip are checked with one git process rather than one per commit.
func ContainsCommits(ctx context.Context, root string, ancestors []string, tip string) (map[string]bool, error) {
	result := make(map[string]bool, len(ancestors))
	if len(ancestors) == 0 {
		return result, nil
	}
	var fullSHAs, other []string
	seen := make(map[string]bool, len(ancestors))
	for _, a := range ancestors {
		if seen[a] {
			continue
		}
		seen[a] = true
		if IsFullHexSHA(a) {
			fullSHAs = append(fullSHAs, a)
		} else {
			other = append(other, a)
		}
	}
	slices.Sort(other)
	for _, a := range other {
		ok, err := ContainsCommit(ctx, root, a, tip)
		if err != nil {
			return nil, err
		}
		result[a] = ok
	}
	if len(fullSHAs) == 0 {
		return result, nil
	}
	if len(fullSHAs) == 1 {
		ok, err := ContainsCommit(ctx, root, fullSHAs[0], tip)
		if err != nil {
			return nil, err
		}
		result[fullSHAs[0]] = ok
		return result, nil
	}
	slices.Sort(fullSHAs)
	fullSet := make(map[string]bool, len(fullSHAs))
	for _, a := range fullSHAs {
		fullSet[a] = true
	}
	keyArgs := make([]string, 0, len(fullSHAs)+2)
	keyArgs = append(keyArgs, "rev-list", "^"+tip)
	keyArgs = append(keyArgs, fullSHAs...)
	out, err := runhistory.Gather(ctx, GitKey("ancestry-batch", root, keyArgs), func(ctx context.Context) (string, error) {
		origMissing, err := notContainedCommits(ctx, root, fullSHAs, tip)
		if err != nil {
			return "", err
		}
		stillMissing := make(map[string]bool)
		type translatedCheck struct {
			orig string
			a    string
		}
		byTip := map[string][]translatedCheck{}
		for _, a := range fullSHAs {
			if !origMissing[a] {
				continue
			}
			stillMissing[a] = true
			// A commit the trunk's rewrite replaced is contained as the commit that
			// replaced it (trunk_rewrites); git itself no longer knows the old sha as
			// ancestry.
			ta, tt, err := fixer.RewriteTranslate(ctx, root, a, tip)
			if err != nil {
				return "", err
			}
			if ta != a || tt != tip {
				if tt == tip && fullSet[ta] {
					if !origMissing[ta] {
						delete(stillMissing, a)
					}
					continue
				}
				byTip[tt] = append(byTip[tt], translatedCheck{orig: a, a: ta})
			}
		}
		for _, tt := range slices.Sorted(maps.Keys(byTip)) {
			checks := byTip[tt]
			var tFull, tOther []string
			tSeen := make(map[string]bool, len(checks))
			for _, c := range checks {
				if tSeen[c.a] {
					continue
				}
				tSeen[c.a] = true
				if IsFullHexSHA(c.a) {
					tFull = append(tFull, c.a)
				} else {
					tOther = append(tOther, c.a)
				}
			}
			var tMissing map[string]bool
			if len(tFull) > 0 {
				tMissing, err = notContainedCommits(ctx, root, tFull, tt)
				if err != nil {
					return "", err
				}
			}
			otherContained := map[string]bool{}
			for _, a := range tOther {
				ok, err := CheckAncestry(ctx, root, a, tt)
				if err != nil {
					return "", err
				}
				otherContained[a] = ok
			}
			for _, c := range checks {
				var ok bool
				if IsFullHexSHA(c.a) {
					ok = !tMissing[c.a]
				} else {
					ok = otherContained[c.a]
				}
				if ok {
					delete(stillMissing, c.orig)
				}
			}
		}
		var uncontained []string
		for _, a := range fullSHAs {
			if stillMissing[a] {
				uncontained = append(uncontained, a)
			}
		}
		return strings.Join(uncontained, "\n"), nil
	})
	if err != nil {
		return nil, err
	}
	uncontained := make(map[string]bool)
	for _, sha := range strings.Fields(out) {
		uncontained[sha] = true
	}
	for _, a := range fullSHAs {
		result[a] = !uncontained[a]
	}
	return result, nil
}

// GitKey names one git command in one checkout, the key gathered I/O is answered by. The
// form names what the wrapper answers (stdout as written, output trimmed, an ancestry
// verdict, a blob), because two wrappers can run the same command and answer it
// differently: a key without its form let a trimmed rev-parse be answered with the
// newline-terminated stdout another wrapper had gathered.
func GitKey(form, root string, args []string) string {
	return form + ": git -C " + root + " " + strings.Join(args, " ")
}

// ProvedLaneBase returns empty only for the documented bootstrap case or tip
// policy. A malformed or rewritten pointer is an error, never a silent fallback.
func ProvedLaneBase(ctx context.Context, root, mode string) (string, error) {
	return ProvedLaneBaseAt(ctx, root, mode, "")
}

func ProvedLaneBaseAt(ctx context.Context, root, mode, tip string) (string, error) {
	if mode == "tip" || root == "" {
		return "", nil
	}
	green, err := gatespans.HeavyGreen(ctx, root)
	if err != nil || green == "" {
		return green, err
	}
	if tip == "" {
		tip, err = gatespans.HeavyGitOutput(ctx, root, "rev-parse", TrunkBranchFor(root))
		if err != nil {
			return "", err
		}
	}
	ok, err := ContainsCommit(ctx, root, green, tip)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", drainmodel.Externalf("%s is not an ancestor of trunk; trunk rewritten", gatespans.GreenRef)
	}
	return green, nil
}

func HasLandedBlocker(states map[string]string, edges map[string][]ItemEdge) bool {
	for id, blockers := range edges {
		if drainmodel.IsTrunkFixer(id) {
			continue
		}
		for _, edge := range blockers {
			if edge.Kind == "replaces" {
				continue
			}
			if states[edge.Target] == drainmodel.StateLanded {
				return true
			}
		}
	}
	return false
}

type LandedBlockerCommit struct {
	SHA string
	Ref string
}

func ReadLandedBlockerCommits(r *store.Reader, states map[string]string, edges map[string][]ItemEdge) (map[string]LandedBlockerCommit, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='landings')`).Scan(&exists); err != nil {
		return nil, err
	}
	commits := map[string]LandedBlockerCommit{}
	for id, blockers := range edges {
		if drainmodel.IsTrunkFixer(id) {
			continue
		}
		for _, edge := range blockers {
			if edge.Kind == "replaces" {
				continue
			}
			blocker := edge.Target
			if states[blocker] != drainmodel.StateLanded {
				continue
			}
			if _, seen := commits[blocker]; seen {
				continue
			}
			var sha, ref string
			if exists {
				err := r.QueryRow(`SELECT l.trunk_after, COALESCE(json_extract(e.payload, '$.base_ref'), '')
					FROM landings l LEFT JOIN events e ON e.seq=l.event_seq AND e.kind='land.landing'
					WHERE l.item_id=? AND l.result='landed' ORDER BY l.event_seq DESC LIMIT 1`, blocker).Scan(&sha, &ref)
				if err != nil && err != sql.ErrNoRows {
					return nil, err
				}
			}
			if sha != "" {
				if resolved, err := heavy.RewriteResolve(r, sha); err != nil {
					return nil, err
				} else if resolved != "" {
					sha = resolved
				}
			}
			commits[blocker] = LandedBlockerCommit{SHA: sha, Ref: ref}
		}
	}
	return commits, nil
}

func UnprovedBlockersFromCommits(ctx context.Context, root, green, tip string, states map[string]string, edges map[string][]ItemEdge, commits map[string]LandedBlockerCommit) (map[string]string, error) {
	waits := map[string]string{}
	if green == "" {
		return waits, nil
	}
	byTarget := map[string][]string{}
	seenTargetSHA := map[string]map[string]bool{}
	seenBlocker := map[string]bool{}
	for id, blockers := range edges {
		if drainmodel.IsTrunkFixer(id) {
			continue
		}
		for _, edge := range blockers {
			if edge.Kind == "replaces" {
				continue
			}
			blocker := edge.Target
			if states[blocker] != drainmodel.StateLanded || seenBlocker[blocker] {
				continue
			}
			seenBlocker[blocker] = true
			landing := commits[blocker]
			if landing.SHA == "" {
				continue
			}
			// A fork landing delivers an already judged commit to its patch
			// branch, not to main. Its recorded trunk_after must be retained
			// by that delivery branch; main's green pointer cannot contain it.
			target := green
			if strings.HasPrefix(landing.Ref, "refs/heads/patch/") {
				target = landing.Ref
			}
			if seenTargetSHA[target] == nil {
				seenTargetSHA[target] = map[string]bool{}
			}
			if !seenTargetSHA[target][landing.SHA] {
				seenTargetSHA[target][landing.SHA] = true
				byTarget[target] = append(byTarget[target], landing.SHA)
			}
		}
	}
	containedByTarget := make(map[string]map[string]bool, len(byTarget))
	for _, target := range slices.Sorted(maps.Keys(byTarget)) {
		contained, err := ContainsCommits(ctx, root, byTarget[target], target)
		if err != nil {
			return nil, err
		}
		containedByTarget[target] = contained
	}
	var onTrunk map[string]bool
	if tip != "" && tip != green {
		var unprovedGreen []string
		for _, sha := range byTarget[green] {
			if !containedByTarget[green][sha] {
				unprovedGreen = append(unprovedGreen, sha)
			}
		}
		if len(unprovedGreen) > 0 {
			var err error
			onTrunk, err = ContainsCommits(ctx, root, unprovedGreen, tip)
			if err != nil {
				return nil, err
			}
		}
	}
	reasons := map[string]string{}
	for id, blockers := range edges {
		if drainmodel.IsTrunkFixer(id) {
			continue
		}
		for _, edge := range blockers {
			if edge.Kind == "replaces" {
				continue
			}
			blocker := edge.Target
			if states[blocker] != drainmodel.StateLanded {
				continue
			}
			reason, seen := reasons[blocker]
			if !seen {
				reason = drainmodel.ReasonTrunkUnproved
				landing := commits[blocker]
				if landing.SHA != "" {
					target := green
					if strings.HasPrefix(landing.Ref, "refs/heads/patch/") {
						target = landing.Ref
					}
					if containedByTarget[target][landing.SHA] {
						reason = ""
					} else if tip != "" && target == green && !onTrunk[landing.SHA] {
						reason = fmt.Sprintf("%s: %s at %s", drainmodel.ReasonBlockerLandingNotOnTrunk, blocker, landing.SHA)
					}
				}
				reasons[blocker] = reason
			}
			if reason != "" {
				waits[id] = reason
				break
			}
		}
	}
	return waits, nil
}

// UnprovedBlockers checks whether any landed blocker is absent from green (or tip).
// A nonempty tip adds planner diagnostics. Claim and release checks only need
// to know whether the dependency is absent from the selected base.
func UnprovedBlockers(ctx context.Context, r *store.Reader, root, green, tip string, states map[string]string, edges map[string][]ItemEdge) (map[string]string, error) {
	if green == "" {
		return map[string]string{}, nil
	}
	commits, err := ReadLandedBlockerCommits(r, states, edges)
	if err != nil {
		return nil, err
	}
	return UnprovedBlockersFromCommits(ctx, root, green, tip, states, edges, commits)
}

// UnprovedBlockersPure checks landed blockers against the precomputed set of
// commits in green..tip without spawning any git subprocesses (D-SN1).
func UnprovedBlockersPure(r *store.Reader, green string, unprovedSet map[string]bool, states map[string]string, edges map[string][]ItemEdge) (map[string]string, error) {
	waits := map[string]string{}
	if green == "" {
		return waits, nil
	}
	commits, err := ReadLandedBlockerCommits(r, states, edges)
	if err != nil {
		return nil, err
	}
	for id, blockers := range edges {
		if drainmodel.IsTrunkFixer(id) {
			continue
		}
		for _, edge := range blockers {
			if edge.Kind == "replaces" {
				continue
			}
			blocker := edge.Target
			if states[blocker] != drainmodel.StateLanded {
				continue
			}
			landing := commits[blocker]
			if landing.SHA == "" {
				waits[id] = drainmodel.ReasonTrunkUnproved
				break
			}
			if strings.HasPrefix(landing.Ref, "refs/heads/patch/") {
				continue
			}
			if unprovedSet[landing.SHA] {
				waits[id] = drainmodel.ReasonTrunkUnproved
				break
			}
		}
	}
	return waits, nil
}

// LiveProofBlockersPure answers, for each item with an edge to a landed blocker
// that still owes a live-run proof, how the proof affects it. A blocked_by
// dependent is held with ReasonLiveProofOwed (holds); an after dependent is only
// flagged (flags, the owing blockers' ids) and stays dispatchable. Items with no
// edge to an owing blocker appear in neither map. owed holds the ids of landed
// items that owe a proof; it is read once per pass, so this does no I/O.
func LiveProofBlockersPure(owed map[string]bool, states map[string]string, edges map[string][]ItemEdge) (holds map[string]string, flags map[string][]string) {
	holds = map[string]string{}
	flags = map[string][]string{}
	for id, blockers := range edges {
		if drainmodel.IsTrunkFixer(id) {
			continue
		}
		for _, edge := range blockers {
			if !owed[edge.Target] || states[edge.Target] != drainmodel.StateLanded {
				continue
			}
			if edge.Kind == item.EdgeKindAfter {
				flags[id] = append(flags[id], edge.Target)
				continue
			}
			holds[id] = drainmodel.ReasonLiveProofOwed
		}
	}
	return holds, flags
}

// BlockSource is a cache of document blobs read from commits, keyed by
// "<sha>:<path>". A missing path is cached as nil.
type BlockSource map[string]*string

func isItemDefinitionFault(err error) bool {
	var ph *PreserveHoldError
	return errors.As(err, &ph) && ph.Reason == drainmodel.ReasonItemDefinitionFault
}

// BlockBodyAt reads an item's definition as committed at sha. A body reference
// outside the repository answers ok=false: no commit carries it. An unnamed or missing
// body source returns an item-definition-fault error.
func BlockBodyAt(ctx context.Context, root, sha, ref, itemID string, cache BlockSource) (body string, ok bool, err error) {
	if ref == "" {
		return "", false, &PreserveHoldError{
			Reason: drainmodel.ReasonItemDefinitionFault,
			Err:    fmt.Errorf("item %s has no body source named at %s", itemID, boundary.ShortSHA(sha)),
		}
	}
	file, _, _ := strings.Cut(ref, "#")
	if filepath.IsAbs(file) || strings.HasPrefix(filepath.Clean(file), "..") {
		return "", false, nil
	}
	key := sha + ":" + filepath.ToSlash(filepath.Clean(file))
	raw, seen := cache[key]
	if !seen {
		if _, err := gatespans.HeavyGitOutput(ctx, root, "rev-parse", "--verify", "--quiet", key); err == nil {
			text, err := runhistory.Gather(ctx, GitKey("blob", root, []string{"cat-file", "blob", key}), func(ctx context.Context) (string, error) {
				out, err := exec.CommandContext(ctx, "git", "-C", root, "cat-file", "blob", key).Output()
				if err != nil {
					return "", drainmodel.Externalf("reading %s: %v", key, err)
				}
				return string(out), nil
			})
			if err != nil {
				return "", false, err
			}
			raw = &text
		} else if runhistory.IsGatherMiss(err) {
			// Not an absent path: the answer has not been fetched yet.
			return "", false, err
		} else if _, err := gatespans.HeavyGitOutput(ctx, root, "rev-parse", "--verify", "--quiet", sha+"^{commit}"); err != nil {
			if runhistory.IsGatherMiss(err) {
				return "", false, err
			}
			return "", false, drainmodel.Externalf("reading %s: %s is not a commit: %v", key, sha, err)
		}
		cache[key] = raw
	}
	if raw == nil {
		return "", false, &PreserveHoldError{
			Reason: drainmodel.ReasonItemDefinitionFault,
			Err:    fmt.Errorf("item %s body source %s is missing at %s", itemID, ref, boundary.ShortSHA(sha)),
		}
	}
	return item.DefinitionBodyContent(ref, itemID, []byte(*raw)), true, nil
}

// BlockBase answers the commit a new lane for itemID is cut from when the proved
// commit is base: base itself when it carries the trunk tip's version of the item's
// block, else the oldest trunk commit after base that does. Sync reads blocks at the
// tip, so a lane cut from base alone would brief its worker on a definition its tree
// does not hold. Advancing only as far as that commit keeps the rest of the unproved
// range out of the lane, and the item never waits on a proof for its own block.
func BlockBase(ctx context.Context, r *store.Reader, root, base, itemID string) (string, error) {
	if base == "" {
		return base, nil
	}
	tip, err := gatespans.HeavyGitOutput(ctx, root, "rev-parse", TrunkBranchFor(root))
	if err != nil {
		return base, err
	}
	return BlockBaseAt(ctx, r, root, base, tip, itemID)
}

func BlockBaseAt(ctx context.Context, r *store.Reader, root, base, tip, itemID string) (string, error) {
	if base == "" || tip == base {
		return base, nil
	}
	var ref, designDoc, allowedRaw, intakeSource string
	if err := r.QueryRow(`SELECT COALESCE(body_ref, ''), COALESCE(design_doc, ''), COALESCE(allowed_paths, ''), COALESCE(intake_source, '') FROM items WHERE item_id=?`, itemID).Scan(&ref, &designDoc, &allowedRaw, &intakeSource); err != nil {
		return "", err
	}
	if landed, err := DesignAnswerLanded(ctx, r, root, tip, itemID); err != nil {
		return "", err
	} else if landed != "" && landed != base {
		// A design run's landed answer (a decision ledger under docs/, with no item block
		// to compare) is part of what the returned worker's base must contain, even when
		// the green pointer the base came from lags the trunk.
		if ok, err := ContainsCommit(ctx, root, base, landed); err != nil {
			return "", err
		} else if ok {
			base = landed
		}
	}
	if landed, err := PriorItemLanding(ctx, r, root, tip, itemID); err != nil {
		return "", err
	} else if landed != "" && landed != base {
		// Never cut a reopened item's lane from a commit older than its own prior
		// landing, even when refs/tillr/green lags behind that landing.
		if ok, err := ContainsCommit(ctx, root, base, landed); err != nil {
			return "", err
		} else if ok {
			base = landed
		}
	}
	base, err := AdvanceSplitParentLandingBase(ctx, r, root, base, tip, itemID)
	if err != nil {
		return "", err
	}
	base, err = advanceBlockedByLandingBase(ctx, r, root, base, tip, itemID)
	if err != nil {
		return "", err
	}
	if ref != "" {
		cache := BlockSource{}
		want, wantOK, err := BlockBodyAt(ctx, root, tip, ref, itemID, cache)
		if err != nil {
			return "", err
		}
		if wantOK {
			at, ok, err := BlockBodyAt(ctx, root, base, ref, itemID, cache)
			if err != nil && !isItemDefinitionFault(err) {
				return "", err
			}
			if err != nil || (ok && at != want) {
				file, _, _ := strings.Cut(ref, "#")
				list, err := gatespans.HeavyGitOutput(ctx, root, "rev-list", "--reverse", "--ancestry-path", base+".."+tip, "--", file)
				if err != nil {
					return "", err
				}
				found := ""
				for _, sha := range strings.Fields(list) {
					body, _, err := BlockBodyAt(ctx, root, sha, ref, itemID, cache)
					if err != nil {
						if isItemDefinitionFault(err) {
							continue
						}
						return "", err
					}
					if body == want {
						found = sha
						break
					}
				}
				if found == "" {
					return "", &PreserveHoldError{
						Reason: drainmodel.ReasonStaleBase,
						Err:    fmt.Errorf("no commit in %s..%s (%s) carries %s's block at %s", boundary.ShortSHA(base), boundary.ShortSHA(tip), file, itemID, boundary.ShortSHA(tip)),
					}
				}
				base = found
			}
		}
	}
	var docPaths []string
	if designDoc != "" {
		docPaths = append(docPaths, designDoc)
		if strings.HasSuffix(designDoc, ".md") && !strings.HasSuffix(designDoc, "-plan.md") {
			docPaths = append(docPaths, strings.TrimSuffix(designDoc, ".md")+"-plan.md")
		}
	}
	if (drainmodel.IsDefectItem(itemID) || intakeSource == "sync-design") && allowedRaw != "" {
		var allowed []string
		if err := json.Unmarshal([]byte(allowedRaw), &allowed); err == nil {
			docPaths = append(docPaths, allowed...)
		}
	}
	for _, p := range docPaths {
		var err error
		base, err = advanceBaseForDocPath(ctx, root, base, tip, itemID, p)
		if err != nil {
			return "", err
		}
	}
	return base, nil
}

func cleanRepoRelativePath(p string) (string, bool) {
	p, _, _ = strings.Cut(p, "#")
	p = strings.TrimSpace(p)
	p = strings.TrimSuffix(p, "/")
	if p == "" || filepath.IsAbs(p) {
		return "", false
	}
	cleaned := filepath.ToSlash(filepath.Clean(p))
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	return cleaned, true
}

func pathExistsAt(ctx context.Context, root, sha, cleanPath string) (bool, error) {
	_, err := gatespans.HeavyGitOutput(ctx, root, "rev-parse", "--verify", "--quiet", sha+":"+cleanPath)
	if err == nil {
		return true, nil
	}
	if runhistory.IsGatherMiss(err) {
		return false, err
	}
	return false, nil
}

func advanceBaseForDocPath(ctx context.Context, root, base, tip, itemID, docPath string) (string, error) {
	if base == "" || tip == base {
		return base, nil
	}
	cleanPath, ok := cleanRepoRelativePath(docPath)
	if !ok {
		return base, nil
	}
	atTip, err := pathExistsAt(ctx, root, tip, cleanPath)
	if err != nil {
		return "", err
	}
	if !atTip {
		return base, nil
	}
	atBase, err := pathExistsAt(ctx, root, base, cleanPath)
	if err != nil {
		return "", err
	}
	if atBase {
		return base, nil
	}
	list, err := gatespans.HeavyGitOutput(ctx, root, "rev-list", "--reverse", "--ancestry-path", base+".."+tip, "--", cleanPath)
	if err != nil {
		return "", err
	}
	for _, sha := range strings.Fields(list) {
		exists, err := pathExistsAt(ctx, root, sha, cleanPath)
		if err != nil {
			return "", err
		}
		if exists {
			return sha, nil
		}
	}
	return "", &PreserveHoldError{
		Reason: drainmodel.ReasonStaleBase,
		Err:    fmt.Errorf("no commit in %s..%s (%s) carries %s for %s", boundary.ShortSHA(base), boundary.ShortSHA(tip), cleanPath, cleanPath, itemID),
	}
}

// DesignAnswerLanded answers the trunk commit at which an item's answered (or closed)
// design conflict landed, or "" when it has none. It is the landing's trunk_after when the
// tip contains it, else the answer's head when the tip contains that, else the tip itself
// for a landed row whose commits were squashed away.
func DesignAnswerLanded(ctx context.Context, r *store.Reader, root, tip, itemID string) (string, error) {
	conflicts, err := item.ReadConflicts(r)
	if err != nil {
		return "", err
	}
	c, ok := conflicts[itemID]
	if !ok || (c.Status != "answered" && c.Status != "closed") || c.AnswerHead == "" || c.DesignRunID == "" {
		return "", nil
	}
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='landings')`).Scan(&exists); err != nil || !exists {
		return "", err
	}
	// AnswerHead records the candidate that actually answered the conflict, even when
	// a conflict-fix run landed it. DesignRunID still names the original dispatch.
	// For an owner answer, keep looking up the design run that landed the question:
	// AnswerHead in that case is the owner's commit, not a candidate head.
	var after string
	if c.QuestionRef != "" {
		err = r.QueryRow(`SELECT trunk_after FROM landings WHERE item_id=? AND run_id=? AND result='landed' ORDER BY event_seq DESC LIMIT 1`, itemID, c.DesignRunID).Scan(&after)
	} else {
		err = r.QueryRow(`SELECT trunk_after FROM landings WHERE item_id=? AND head_sha=? AND result='landed' ORDER BY event_seq DESC LIMIT 1`, itemID, c.AnswerHead).Scan(&after)
	}
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	for _, sha := range []string{after, c.AnswerHead} {
		if sha == "" {
			continue
		}
		if ok, err := ContainsCommit(ctx, root, sha, tip); err != nil {
			return "", err
		} else if ok {
			return sha, nil
		}
	}
	return "", &PreserveHoldError{
		Reason: drainmodel.ReasonStaleBase,
		Err:    fmt.Errorf("neither landing %s nor answer head %s for %s is contained in trunk %s", boundary.ShortSHA(after), boundary.ShortSHA(c.AnswerHead), itemID, boundary.ShortSHA(tip)),
	}
}

// PriorItemLanding answers the latest trunk commit at which itemID landed on the trunk
// (excluding fork landings), or "" when itemID has no prior trunk landing in tip.
func PriorItemLanding(ctx context.Context, r *store.Reader, root, tip, itemID string) (string, error) {
	var exists bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='landings')`).Scan(&exists); err != nil || !exists {
		return "", err
	}
	var sha, ref string
	err := r.QueryRow(`SELECT l.trunk_after, COALESCE(json_extract(e.payload, '$.base_ref'), '')
		FROM landings l LEFT JOIN events e ON e.seq=l.event_seq AND e.kind='land.landing'
		WHERE l.item_id=? AND l.result='landed' AND COALESCE(json_extract(e.payload, '$.base_ref'), '') NOT LIKE 'refs/heads/patch/%'
		ORDER BY l.event_seq DESC, l.rowid DESC LIMIT 1`, itemID).Scan(&sha, &ref)
	if err == sql.ErrNoRows {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if sha == "" || strings.HasPrefix(ref, "refs/heads/patch/") {
		return "", nil
	}
	if resolved, err := heavy.RewriteResolve(r, sha); err != nil {
		return "", err
	} else if resolved != "" {
		sha = resolved
	}
	ok, err := ContainsCommit(ctx, root, sha, tip)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", nil
	}
	return sha, nil
}

// AdvanceSplitParentLandingBase uses the split receipt, not a dependency edge:
// the parent can wait on the child even though its design already landed.
func AdvanceSplitParentLandingBase(ctx context.Context, r *store.Reader, root, base, tip, itemID string) (string, error) {
	part, err := item.SplitPartContext(r, itemID)
	if err != nil || part == nil {
		return base, err
	}
	for _, landing := range []func(context.Context, *store.Reader, string, string, string) (string, error){PriorItemLanding, DesignAnswerLanded} {
		sha, err := landing(ctx, r, root, tip, part.ParentID)
		if err != nil {
			return "", err
		}
		if sha == "" || sha == base {
			continue
		}
		if includes, err := ContainsCommit(ctx, root, sha, base); err != nil {
			return "", err
		} else if includes {
			continue
		}
		if advances, err := ContainsCommit(ctx, root, base, sha); err != nil {
			return "", err
		} else if advances {
			base = sha
		} else {
			base = tip
		}
	}
	return base, nil
}

// advanceBlockedByLandingBase advances base to at least the newest trunk landing commit
// among itemID's already-landed blocked_by dependencies when base predates them.
func advanceBlockedByLandingBase(ctx context.Context, r *store.Reader, root, base, tip, itemID string) (string, error) {
	rows, err := r.Query(`SELECT e.blocked_by
		FROM item_edges e
		JOIN items i ON i.item_id = e.blocked_by
		WHERE e.item_id = ?
		  AND COALESCE(NULLIF(e.kind, ''), ?) = ?
		  AND i.state = ?
		ORDER BY e.blocked_by`,
		itemID, item.EdgeKindBlockedBy, item.EdgeKindBlockedBy, drainmodel.StateLanded)
	if err != nil {
		return "", err
	}
	var blockers []string
	for rows.Next() {
		var blocker string
		if err := rows.Scan(&blocker); err != nil {
			rows.Close()
			return "", err
		}
		blockers = append(blockers, blocker)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return "", err
	}
	rows.Close()
	for _, blocker := range blockers {
		landed, err := PriorItemLanding(ctx, r, root, tip, blocker)
		if err != nil {
			return "", err
		}
		if landed == "" || landed == base {
			continue
		}
		if ok, err := ContainsCommit(ctx, root, base, landed); err != nil {
			return "", err
		} else if ok {
			base = landed
		} else if hasLanded, err := ContainsCommit(ctx, root, landed, base); err != nil {
			return "", err
		} else if !hasLanded {
			return "", &PreserveHoldError{
				Reason: drainmodel.ReasonStaleBase,
				Err:    fmt.Errorf("base %s does not contain landed dependency %s (%s) and cannot advance to it", boundary.ShortSHA(base), blocker, boundary.ShortSHA(landed)),
			}
		}
	}
	return base, nil
}

// treeEntryAt answers the blob oid of cleanPath at sha and whether the path is present
// there. Every git failure is an error: only exit 0 with empty output means absent.
// A path holding a pathspec wildcard is refused, so a pattern never stands in for a path.
func treeEntryAt(ctx context.Context, root, sha, cleanPath string) (string, bool, error) {
	if strings.ContainsAny(cleanPath, "*?[\\") {
		return "", false, fmt.Errorf("tree entry at %s: %q holds a pathspec wildcard", boundary.ShortSHA(sha), cleanPath)
	}
	cmd := heavy.GitCommandContext(ctx, root, "ls-tree", "-z", "--full-tree", sha, "--", cleanPath)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", false, drainmodel.Externalf("reading %s at %s: %v: %s", cleanPath, boundary.ShortSHA(sha), err, stderr.Bytes())
	}
	if len(out) == 0 {
		return "", false, nil
	}
	for rec := range strings.SplitSeq(string(out), "\x00") {
		if rec == "" {
			continue
		}
		meta, path, ok := strings.Cut(rec, "\t")
		if !ok {
			return "", false, drainmodel.Externalf("reading %s at %s: unparsable ls-tree record", cleanPath, boundary.ShortSHA(sha))
		}
		if path != cleanPath {
			continue
		}
		fields := strings.Fields(meta)
		if len(fields) != 3 {
			return "", false, drainmodel.Externalf("reading %s at %s: unparsable ls-tree record", cleanPath, boundary.ShortSHA(sha))
		}
		if fields[1] != "blob" {
			return "", false, drainmodel.Externalf("reading %s at %s: entry is a %s, not a blob", cleanPath, boundary.ShortSHA(sha), fields[1])
		}
		return fields[2], true, nil
	}
	return "", false, drainmodel.Externalf("reading %s at %s: ls-tree named no exact match", cleanPath, boundary.ShortSHA(sha))
}

// resolveDonorCommit resolves sha to a commit SHA. Any failure is an error.
func resolveDonorCommit(ctx context.Context, root, sha string) (string, error) {
	out, err := gatespans.HeavyGitOutput(ctx, root, "rev-parse", "--verify", "--quiet", sha+"^{commit}")
	if err != nil {
		if runhistory.IsGatherMiss(err) {
			return "", err
		}
		return "", drainmodel.Externalf("%s is not a commit: %v", sha, err)
	}
	return strings.TrimSpace(out), nil
}

// donorBlob reads a blob's raw, untrimmed bytes. Any failure is an error.
func donorBlob(ctx context.Context, root, oid string) ([]byte, error) {
	cmd := heavy.GitCommandContext(ctx, root, "cat-file", "blob", oid)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, drainmodel.Externalf("reading blob %s: %v: %s", oid, err, stderr.Bytes())
	}
	return out, nil
}

// DonorPredatesTrunkUpdate reports whether a donor committed on donorBase (with head
// donorHead) predates an update that has landed on trunk tip for itemID: a trunk-mode
// conflict-answer, a landed rewrite-call design commit, a new or changed body_ref block,
// or a changed design_doc / companion *-plan.md. Any lookup or ancestry error is returned
// as an error with false, and a caller must not read the boolean then: a failed lookup is
// never evidence that the donor is stale.
func DonorPredatesTrunkUpdate(ctx context.Context, r *store.Reader, root, donorBase, donorHead, tip, itemID string) (bool, error) {
	if donorBase == "" || tip == "" {
		return false, nil
	}
	base, err := resolveDonorCommit(ctx, root, donorBase)
	if err != nil {
		return false, fmt.Errorf("donor base of %s: %w", itemID, err)
	}
	trunk, err := resolveDonorCommit(ctx, root, tip)
	if err != nil {
		return false, fmt.Errorf("trunk tip for %s: %w", itemID, err)
	}
	if base == trunk {
		return false, nil
	}
	conflicts, err := item.ReadConflicts(r)
	if err != nil {
		return false, fmt.Errorf("reading conflicts of %s: %w", itemID, err)
	}
	c, hasConflict := conflicts[itemID]
	// D-EL1 carve-out: a live branch-mode answer whose branch head is the donor already
	// carries the answer, so it is not a stale pre-amendment donor.
	branch := hasConflict && (c.Status == "answered" || c.Status == "closed") && c.DesignBranchHeadSHA != "" && c.AnswerHead == c.DesignBranchHeadSHA
	if branch && donorHead != "" && donorHead == c.DesignBranchHeadSHA {
		return false, nil
	}
	if !branch {
		landed, err := DesignAnswerLanded(ctx, r, root, trunk, itemID)
		if err != nil {
			return false, fmt.Errorf("reading landed answer of %s: %w", itemID, err)
		}
		if landed != "" {
			contained, err := ContainsCommit(ctx, root, landed, base)
			if err != nil {
				return false, fmt.Errorf("answer %s of %s against donor base: %w", boundary.ShortSHA(landed), itemID, err)
			}
			if !contained {
				return true, nil
			}
		}
	}
	stale, err := donorRewriteLanded(ctx, r, root, base, trunk, itemID)
	if err != nil {
		return false, fmt.Errorf("rewrite calls of %s between donor base %s and trunk %s: %w", itemID, boundary.ShortSHA(base), boundary.ShortSHA(trunk), err)
	}
	if stale {
		return true, nil
	}
	var ref, designDoc string
	if err := r.QueryRow(`SELECT COALESCE(body_ref, ''), COALESCE(design_doc, '') FROM items WHERE item_id=?`, itemID).Scan(&ref, &designDoc); err != nil {
		return false, fmt.Errorf("reading definition of %s: %w", itemID, err)
	}
	bodyFile := ""
	if ref != "" {
		file, _, _ := strings.Cut(ref, "#")
		if clean, ok := cleanRepoRelativePath(file); ok {
			bodyFile = clean
			stale, err := donorBodyChanged(ctx, root, base, trunk, clean, ref, itemID)
			if err != nil {
				return false, fmt.Errorf("body source %s of %s between donor base %s and trunk %s: %w", clean, itemID, boundary.ShortSHA(base), boundary.ShortSHA(trunk), err)
			}
			if stale {
				return true, nil
			}
		}
	}
	if clean, ok := cleanRepoRelativePath(designDoc); ok {
		paths := []string{clean}
		if strings.HasSuffix(clean, ".md") && !strings.HasSuffix(clean, "-plan.md") {
			paths = append(paths, strings.TrimSuffix(clean, ".md")+"-plan.md")
		}
		for _, p := range paths {
			if p == bodyFile {
				continue
			}
			tipOID, inTip, err := treeEntryAt(ctx, root, trunk, p)
			if err != nil {
				return false, fmt.Errorf("design document %s of %s at trunk %s: %w", p, itemID, boundary.ShortSHA(trunk), err)
			}
			baseOID, inBase, err := treeEntryAt(ctx, root, base, p)
			if err != nil {
				return false, fmt.Errorf("design document %s of %s at donor base %s: %w", p, itemID, boundary.ShortSHA(base), err)
			}
			if inTip && (!inBase || tipOID != baseOID) {
				return true, nil
			}
		}
	}
	return false, nil
}

// donorRewriteLanded reports a landed rewrite-call design commit that the donor's base
// does not contain but trunk does. Missing tables mean no rewrite calls exist.
func donorRewriteLanded(ctx context.Context, r *store.Reader, root, base, trunk, itemID string) (bool, error) {
	var hasCalls, hasLandings bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='request_rewrite_calls')`).Scan(&hasCalls); err != nil {
		return false, err
	}
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='landings')`).Scan(&hasLandings); err != nil {
		return false, err
	}
	if !hasCalls || !hasLandings {
		return false, nil
	}
	rows, err := r.Query(`SELECT DISTINCT design_run_id FROM request_rewrite_calls WHERE item_id=? AND status = 'amended' AND design_run_id != ''`, itemID)
	if err != nil {
		return false, err
	}
	var runs []string
	for rows.Next() {
		var run string
		if err := rows.Scan(&run); err != nil {
			rows.Close()
			return false, err
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return false, err
	}
	rows.Close()
	for _, run := range runs {
		var after string
		err := r.QueryRow(`SELECT trunk_after FROM landings WHERE item_id=? AND run_id=? AND result='landed' AND trunk_after != '' ORDER BY event_seq DESC LIMIT 1`, itemID, run).Scan(&after)
		if err == sql.ErrNoRows {
			continue
		}
		if err != nil {
			return false, err
		}
		onTrunk, err := ContainsCommit(ctx, root, after, trunk)
		if err != nil {
			return false, err
		}
		if !onTrunk {
			continue
		}
		inBase, err := ContainsCommit(ctx, root, after, base)
		if err != nil {
			return false, err
		}
		if !inBase {
			return true, nil
		}
	}
	return false, nil
}

// donorBodyChanged applies the body_ref trigger: a body source new on trunk counts only
// when it declares itemID, and a file present at both commits counts when the item's
// block is added, or its definition scope changes between them.
func donorBodyChanged(ctx context.Context, root, base, trunk, file, ref, itemID string) (bool, error) {
	tipOID, inTip, err := treeEntryAt(ctx, root, trunk, file)
	if err != nil {
		return false, err
	}
	if !inTip {
		return false, &PreserveHoldError{
			Reason: drainmodel.ReasonItemDefinitionFault,
			Err:    fmt.Errorf("item %s body source %s is missing at %s", itemID, ref, boundary.ShortSHA(trunk)),
		}
	}
	rawTip, err := donorBlob(ctx, root, tipOID)
	if err != nil {
		return false, err
	}
	tipHas := item.DefinitionBlockExists(file, itemID, rawTip)
	baseOID, inBase, err := treeEntryAt(ctx, root, base, file)
	if err != nil {
		return false, err
	}
	if !inBase {
		return tipHas, nil
	}
	if baseOID == tipOID {
		return false, nil
	}
	rawBase, err := donorBlob(ctx, root, baseOID)
	if err != nil {
		return false, err
	}
	if tipHas && !item.DefinitionBlockExists(file, itemID, rawBase) {
		return true, nil
	}
	return item.DefinitionBodyContent(ref, itemID, rawTip) != item.DefinitionBodyContent(ref, itemID, rawBase), nil
}
