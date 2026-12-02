package drain

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/settings"
)

const (
	// FlakyRepairCriterion is the criterion id on a filed flaky-check repair item.
	FlakyRepairCriterion = "re-enable-check"
)

// FlakyRepairBaseID answers the primary item id (`flaky-<check-id>`) for checkID.
func FlakyRepairBaseID(checkID string) string {
	slug := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '.', r == '-', r == '_':
			return r
		default:
			return '-'
		}
	}, strings.TrimSpace(checkID))
	slug = strings.Trim(slug, "-")
	if slug == "" {
		slug = "check"
	}
	return FlakyRepairPrefix + slug
}

func (l *Loop) gateResultsStoreDir(ctx context.Context) (string, error) {
	if l.cfg.GateResultsStore != "" {
		return l.cfg.GateResultsStore, nil
	}
	if l.cfg.Root == "" {
		return "", nil
	}
	dotGit := filepath.Join(l.cfg.Root, ".git")
	if info, err := os.Stat(dotGit); err == nil && info.IsDir() {
		return filepath.Join(dotGit, "tillr-gate", "results"), nil
	}
	cmd := exec.CommandContext(ctx, "git", "-C", l.cfg.Root, "rev-parse", "--path-format=absolute", "--git-common-dir")
	raw, err := cmd.Output()
	if err != nil {
		return "", err
	}
	commonDir := strings.TrimSpace(string(raw))
	if commonDir == "" {
		return "", nil
	}
	return filepath.Join(commonDir, "tillr-gate", "results"), nil
}

func firstNonEmptyLine(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		if line := strings.TrimSpace(scanner.Text()); line != "" {
			return line
		}
	}
	return ""
}

// migrateDisabledMarkers moves any pre-existing `<results-store>/disabled/*.json`
// whole-check markers into the trunk tip's `[gate] disabled_tests` list once, then
// deletes the store markers, copied logs, and legacy `enabled/` / `resolved/` directories.
func (l *Loop) migrateDisabledMarkers(ctx context.Context) {
	if l == nil || l.nonLanding || l.cfg.Root == "" || l.isRestartReplaced() {
		return
	}
	migrateCtx := context.WithoutCancel(ctx)
	storeDir, err := l.gateResultsStoreDir(migrateCtx)
	if err != nil || storeDir == "" {
		return
	}
	disabledDir := filepath.Join(storeDir, "disabled")
	dirEntries, err := os.ReadDir(disabledDir)
	if err != nil || len(dirEntries) == 0 {
		return
	}
	var jsonNames []string
	for _, entry := range dirEntries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") || !strings.HasSuffix(name, ".json") {
			continue
		}
		jsonNames = append(jsonNames, name)
	}
	if len(jsonNames) == 0 {
		return
	}
	sort.Strings(jsonNames)

	type pendingMarker struct {
		path   string
		marker checkresult.DisabledMarker
		entry  disabledtests.Entry
	}
	var pending []pendingMarker
	for _, name := range jsonNames {
		fullPath := filepath.Join(disabledDir, name)
		raw, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		var marker checkresult.DisabledMarker
		if err := json.Unmarshal(raw, &marker); err != nil {
			l.reportf("loop: ignoring unreadable disabled marker %s: %v\n", name, err)
			continue
		}
		marker.CheckID = strings.TrimSpace(marker.CheckID)
		if marker.CheckID == "" || !disabledtests.ValidSelector(marker.CheckID) {
			continue
		}
		pending = append(pending, pendingMarker{
			path:   fullPath,
			marker: marker,
			entry: disabledtests.Entry{
				Selector:  marker.CheckID,
				Source:    disabledtests.SourceTrunkProof,
				FirstLine: firstNonEmptyLine(marker.FailLogRef),
			},
		})
	}
	if len(pending) == 0 {
		return
	}

	tip, err := heavyGitOutput(migrateCtx, l.cfg.Root, "rev-parse", l.trunkRef()+"^{commit}")
	if err != nil {
		return
	}
	tipCfg := settings.Settings{}
	if tomlBytes, terr := exec.CommandContext(migrateCtx, "git", "-C", l.cfg.Root, "show", tip+":.tillr.toml").Output(); terr == nil {
		if tmpDir, derr := os.MkdirTemp("", "tillr-migrate-cfg-"); derr == nil {
			if os.WriteFile(filepath.Join(tmpDir, ".tillr.toml"), tomlBytes, 0o644) == nil {
				if parsedCfg, rerr := settings.Read(tmpDir); rerr == nil {
					tipCfg = parsedCfg
				}
			}
			_ = os.RemoveAll(tmpDir)
		}
	}
	tipList, err := disabledListAt(migrateCtx, l.cfg.Root, tip, filepath.ToSlash(tipCfg.DisabledTestsPath()))
	if err != nil {
		l.reportf("loop: migrating disabled markers: reading %s at %s: %v\n", tipCfg.DisabledTestsPath(), shortSHA(tip), err)
		return
	}
	toAdd := make([]disabledtests.Entry, 0, len(pending))
	for _, p := range pending {
		toAdd = append(toAdd, p.entry)
	}
	_, added := tipList.Add(toAdd)

	if len(added) > 0 {
		if l.cfg.LaneRoot == "" || l.cfg.Steps == nil {
			return
		}
		l.revertMu.Lock()
		tip, err = heavyGitOutput(migrateCtx, l.cfg.Root, "rev-parse", l.trunkRef()+"^{commit}")
		if err != nil {
			l.revertMu.Unlock()
			l.reportf("loop: migrating disabled markers: reading %s: %v\n", l.trunkRef(), err)
			return
		}
		work := filepath.Join(l.cfg.LaneRoot, ".disable", "migrate-worktree")
		_ = l.removeRevertTree(work)
		if mkErr := os.MkdirAll(filepath.Dir(work), 0o755); mkErr != nil {
			l.revertMu.Unlock()
			l.reportf("loop: migrating disabled markers: %v\n", mkErr)
			return
		}
		if wtErr := withWorktreeRegistryLock(migrateCtx, l.cfg.Root, func() error {
			_, addErr := heavyGitOutput(migrateCtx, l.cfg.Root, "worktree", "add", "--detach", work, tip)
			return addErr
		}); wtErr != nil {
			l.revertMu.Unlock()
			l.reportf("loop: migrating disabled markers: checking out %s: %v\n", shortSHA(tip), wtErr)
			return
		}
		cleanupWork := func() {
			_ = l.removeRevertTree(work)
			l.revertMu.Unlock()
		}
		cfg, cfgErr := settings.Read(work)
		if cfgErr != nil {
			cleanupWork()
			l.reportf("loop: migrating disabled markers: reading settings at %s: %v\n", shortSHA(tip), cfgErr)
			return
		}
		listPath := filepath.Join(work, filepath.FromSlash(cfg.DisabledTestsPath()))
		list, loadErr := disabledtests.Load(listPath)
		if loadErr != nil {
			cleanupWork()
			l.reportf("loop: migrating disabled markers: %v\n", loadErr)
			return
		}
		next, addedNow := list.Add(toAdd)
		if len(addedNow) > 0 {
			data, mErr := next.Marshal()
			if mErr != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: %v\n", mErr)
				return
			}
			if mkErr := os.MkdirAll(filepath.Dir(listPath), 0o755); mkErr != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: %v\n", mkErr)
				return
			}
			if wErr := os.WriteFile(listPath, data, 0o644); wErr != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: %v\n", wErr)
				return
			}
			var body strings.Builder
			for _, e := range addedNow {
				body.WriteString("- " + e.Selector)
				if e.FirstLine != "" {
					body.WriteString(": " + e.FirstLine)
				}
				body.WriteString("\n")
			}
			message := fmt.Sprintf("chore(gate): disable tests that failed the trunk proof of %s\n\n%s\n%s: trunk-proof %s\n", shortSHA(tip), body.String(), DisableTrailer, tip)
			if _, aErr := heavyGitOutput(migrateCtx, work, "add", "--", filepath.ToSlash(cfg.DisabledTestsPath())); aErr != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: staging list: %v\n", aErr)
				return
			}
			if _, cErr := heavyGitOutput(migrateCtx, work, "commit", "-q", "-m", message); cErr != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: committing list: %v\n", cErr)
				return
			}
			head, hErr := heavyGitOutput(migrateCtx, work, "rev-parse", "HEAD")
			if hErr != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: %v\n", hErr)
				return
			}
			candidate := Candidate{
				ItemID:   DisableItemID(tip),
				LaneID:   "disable",
				RunID:    "run-disable-" + shortSHA(tip) + "-" + shortSHA(tip),
				Worktree: work,
				BaseSHA:  tip,
				HeadSHA:  head,
			}
			gate, gErr := l.cfg.Steps.Gate(migrateCtx, candidate)
			if gErr != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: fast gate error: %v\n", gErr)
				return
			}
			if gate.Outcome != GatePassed && gate.Outcome != GatePassedInherited {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: fast gate did not pass (%s)\n", gate.Outcome)
				return
			}
			if candidate.ObservedTrunk, err = heavyGitOutput(migrateCtx, l.cfg.Root, "rev-parse", l.trunkRef()); err != nil {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: %v\n", err)
				return
			}
			landed, lErr := l.landWithActions(migrateCtx, candidate)
			if lErr != nil || landed.Result != LandLanded {
				cleanupWork()
				l.reportf("loop: migrating disabled markers: landing failed (%v / %s)\n", lErr, landed.Result)
				return
			}
			l.reportf("loop: migrated %d store disabled marker(s) into %s\n", len(addedNow), shortSHA(landed.TrunkAfter))
		}
		cleanupWork()
	}

	// All readable markers' CheckIDs are now on the trunk tip's list: delete the
	// store markers, copied logs, and legacy enabled/ and resolved/ directories.
	for _, p := range pending {
		_ = os.Remove(p.path)
		for _, logRef := range []string{p.marker.PassLogRef, p.marker.FailLogRef} {
			if logRef != "" && isSubpath(logRef, disabledDir) {
				_ = os.Remove(logRef)
			}
		}
	}
	if remaining, err := os.ReadDir(disabledDir); err == nil {
		for _, entry := range remaining {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".log") {
				_ = os.Remove(filepath.Join(disabledDir, entry.Name()))
			}
		}
	}
	_ = os.Remove(disabledDir)
	_ = os.RemoveAll(filepath.Join(storeDir, "enabled"))
	_ = os.RemoveAll(filepath.Join(storeDir, "resolved"))
}

func isSubpath(path, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(dir), filepath.Clean(path))
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
