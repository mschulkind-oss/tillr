// Package redcap reads the repository's landing bound without changing refs or store state.
package redcap

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os/exec"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavy"
)

const Reason = "red-cap"
const GreenRef = "refs/tillr/green"

type Reader interface {
	Query(string, ...any) (*sql.Rows, error)
	QueryRow(string, ...any) *sql.Row
}

// LandedCommit describes one landed trunk commit and its changed file paths,
// ordered from oldest to newest.
type LandedCommit struct {
	SHA          string
	ChangedPaths []string
}

// Hold names the bound reached, the known red checks, and the item that can repair them.
// A pending proof has no failing check or fixer yet; Detail says so explicitly.
type Hold struct {
	GreenCommit       string   `json:"green_commit"`
	LandingsSince     int64    `json:"landings_since"`
	MinutesSince      int64    `json:"minutes_since"`
	CheckIDs          []string `json:"check_ids"`
	OverlappingChecks []string `json:"overlapping_checks,omitempty"`
	OverlappingPaths  []string `json:"overlapping_paths,omitempty"`
	FixerItem         string   `json:"fixer_item"`
	FixerItems        []string `json:"fixer_items,omitempty"`
	Detail            string   `json:"detail"`
}

func (h *Hold) Reason() string { return Reason + ": " + h.Detail }

// Exempt identifies fixer items and fork patch deliveries before resolving a trunk ref.
// An automatic revert (revert-main-) is a remedy too: holding it would keep the red it
// removes.
func Exempt(ref, itemID string) bool {
	return strings.HasPrefix(itemID, "fixer-main-") || strings.HasPrefix(itemID, "revert-main-") || strings.HasPrefix(itemID, "disable-main-") || strings.HasPrefix(ref, "patch/") || strings.HasPrefix(ref, "refs/heads/patch/")
}

// Check is retained as a compatibility stub; callers needing scope-aware red_cap
// evaluation use CheckScoped or CheckRepo.
func Check(_ context.Context, _ Reader, _, _, _, _ string, _ time.Time) (*Hold, error) {
	return nil, nil
}

// CheckScoped evaluates scope-aware per-check red_cap against watermarks and
// landedCommits (ordered oldest-to-newest). It is pure and never enforces a
// global binary freeze.
func CheckScoped(
	policy RedCapPolicy,
	watermarks heavy.CheckWatermarks,
	candidateScope []string,
	passedOnCandidate map[string]bool,
	landedCommits []LandedCommit,
	itemID, ref string,
	now time.Time,
) *Hold {
	if Exempt(ref, itemID) {
		return nil
	}
	if !policy.Enabled || (policy.Landings <= 0 && policy.Minutes <= 0) {
		return nil
	}
	if len(candidateScope) == 0 || len(watermarks.Checks) == 0 {
		return nil
	}

	checkIDs := make([]string, 0, len(watermarks.Checks))
	for id := range watermarks.Checks {
		checkIDs = append(checkIDs, id)
	}
	sort.Strings(checkIDs)

	var overlappingChecks []string
	pathSet := make(map[string]struct{})
	fixerSet := make(map[string]struct{})
	var maxLandings, maxMinutes int64
	var greenCommit string

	for _, id := range checkIDs {
		wm := watermarks.Checks[id]
		if wm.Status != "red" {
			continue
		}
		if passedOnCandidate[id] {
			continue
		}
		overlap, matchedPaths := heavy.WatermarkScopesOverlap(candidateScope, wm)
		if !overlap {
			continue
		}

		var landingsSince int64
		anchor := wm.GreenCommit
		if anchor == "" {
			anchor = wm.RedSinceCommit
		}
		if anchor != "" && len(landedCommits) > 0 {
			start := 0
			for i, c := range landedCommits {
				if c.SHA == anchor {
					start = i + 1
					break
				}
			}
			for _, c := range landedCommits[start:] {
				if commitOverlaps, _ := heavy.WatermarkScopesOverlap(c.ChangedPaths, wm); commitOverlaps {
					landingsSince++
				}
			}
		}

		var minutesSince int64
		if !wm.RedSinceAt.IsZero() && now.After(wm.RedSinceAt) {
			minutesSince = int64(now.Sub(wm.RedSinceAt).Minutes())
		}

		pastLandings := policy.Landings > 0 && landingsSince >= policy.Landings
		pastMinutes := policy.Minutes > 0 && minutesSince >= policy.Minutes
		if !pastLandings && !pastMinutes {
			continue
		}

		overlappingChecks = append(overlappingChecks, id)
		for _, p := range matchedPaths {
			pathSet[p] = struct{}{}
		}
		if wm.FixerItem != "" {
			fixerSet[wm.FixerItem] = struct{}{}
		}
		if landingsSince > maxLandings {
			maxLandings = landingsSince
		}
		if minutesSince > maxMinutes {
			maxMinutes = minutesSince
		}
		if greenCommit == "" {
			if wm.GreenCommit != "" {
				greenCommit = wm.GreenCommit
			} else {
				greenCommit = wm.RedSinceCommit
			}
		}
	}

	if len(overlappingChecks) == 0 {
		return nil
	}

	overlappingPaths := make([]string, 0, len(pathSet))
	for p := range pathSet {
		overlappingPaths = append(overlappingPaths, p)
	}
	sort.Strings(overlappingPaths)

	fixerItems := make([]string, 0, len(fixerSet))
	for f := range fixerSet {
		fixerItems = append(fixerItems, f)
	}
	sort.Strings(fixerItems)

	fixerItem := ""
	waitingOn := "heavy proof"
	if len(fixerItems) > 0 {
		fixerItem = fixerItems[0]
		waitingOn = strings.Join(fixerItems, ", ")
	}

	detail := fmt.Sprintf("red_cap(landings=%d, minutes=%d) (%d since green, %dm red); checks: %s; paths: %s; waiting on %s",
		policy.Landings, policy.Minutes, maxLandings, maxMinutes,
		strings.Join(overlappingChecks, ", "),
		strings.Join(overlappingPaths, ", "),
		waitingOn,
	)

	return &Hold{
		GreenCommit:       greenCommit,
		LandingsSince:     maxLandings,
		MinutesSince:      maxMinutes,
		CheckIDs:          slices.Clone(overlappingChecks),
		OverlappingChecks: overlappingChecks,
		OverlappingPaths:  overlappingPaths,
		FixerItem:         fixerItem,
		FixerItems:        fixerItems,
		Detail:            detail,
	}
}

// CheckRepo reads gate-policy.json and check-watermarks.json for root, gathers
// overlapping landed trunk commits up to tip, and evaluates CheckScoped.
// Unreadable or corrupt check-watermarks.json surfaces an error instead of
// fabricating a hold or silently bypassing an active policy.
func CheckRepo(
	ctx context.Context,
	root, storePath, ref, tip string,
	candidateScope []string,
	passedOnCandidate map[string]bool,
	itemID string,
	now time.Time,
) (*Hold, error) {
	if Exempt(ref, itemID) {
		return nil, nil
	}
	policy, _, err := ReadGatePolicy(root)
	if err != nil {
		return nil, err
	}
	if !policy.RedCap.Enabled || (policy.RedCap.Landings <= 0 && policy.RedCap.Minutes <= 0) {
		return nil, nil
	}
	if len(candidateScope) == 0 {
		return nil, nil
	}
	dir, err := heavy.Directory(ctx, root)
	if err != nil {
		return nil, err
	}
	activeChecks, _ := heavy.ReadActiveHeavyDeclarations(root)
	wm, err := heavy.ReadCheckWatermarks(ctx, root, dir, storePath, activeChecks)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", heavy.CheckWatermarksFile, err)
	}
	var anchors []string
	seenAnchor := make(map[string]struct{})
	hasRed := false
	for _, c := range wm.Checks {
		if c.Status != "red" {
			continue
		}
		hasRed = true
		anchor := c.GreenCommit
		if anchor == "" {
			anchor = c.RedSinceCommit
		}
		if anchor != "" && anchor != tip {
			if _, ok := seenAnchor[anchor]; !ok {
				seenAnchor[anchor] = struct{}{}
				anchors = append(anchors, anchor)
			}
		}
	}
	if !hasRed {
		return nil, nil
	}
	var landedCommits []LandedCommit
	if policy.RedCap.Landings > 0 && len(anchors) > 0 && tip != "" {
		oldest, ok := oldestAnchor(ctx, root, tip, anchors)
		if ok {
			landedCommits, err = readLandedCommits(ctx, root, oldest, tip)
			if err != nil {
				return nil, err
			}
		}
	}
	return CheckScoped(policy.RedCap, wm, candidateScope, passedOnCandidate, landedCommits, itemID, ref, now), nil
}

func oldestAnchor(ctx context.Context, root, tip string, anchors []string) (string, bool) {
	best := ""
	bestCount := -1
	for _, anchor := range anchors {
		out, err := runGit(ctx, root, "rev-list", "--first-parent", "--count", anchor+".."+tip)
		if err != nil {
			continue
		}
		n, err := strconv.Atoi(strings.TrimSpace(out))
		if err != nil {
			continue
		}
		if n > bestCount {
			bestCount = n
			best = anchor
		}
	}
	return best, bestCount >= 0
}

func readLandedCommits(ctx context.Context, root, since, tip string) ([]LandedCommit, error) {
	out, err := runGit(ctx, root, "log", "-m", "--first-parent", "--reverse", "--name-only", "--pretty=format:COMMIT:%H", since+".."+tip)
	if err != nil {
		return nil, err
	}
	var commits []LandedCommit
	var cur *LandedCommit
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "COMMIT:") {
			if cur != nil {
				commits = append(commits, *cur)
			}
			cur = &LandedCommit{SHA: strings.TrimPrefix(line, "COMMIT:")}
			continue
		}
		if cur != nil {
			cur.ChangedPaths = append(cur.ChangedPaths, line)
		}
	}
	if cur != nil {
		commits = append(commits, *cur)
	}
	return commits, nil
}

func runGit(ctx context.Context, root string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = root
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w (%s)", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
