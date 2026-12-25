package drain

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/gatehints"
	"github.com/mschulkind-oss/tillr-drain/internal/gatespans"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/disabledtests"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

const gateHintsFile = "gate.hints.json"

var errHintedGateNeedsFullRun = errors.New("hinted gate needs a full run before inheriting failures")

// ordinaryGateHintEnv collects only trunk evidence. All hints are optional: an
// unavailable source is ignored, and a write failure leaves the gate running in full.
func (s *ProcessSteps) ordinaryGateHintEnv(ctx context.Context, root, gateDir string, candidate Candidate) []string {
	if candidate.SkipGateHints || root == "" || candidate.BaseRef != "" || IsTrunkFixer(candidate.ItemID) || IsHeavyRepairItem(candidate.ItemID) || IsRevertItem(candidate.ItemID) || IsDisableItem(candidate.ItemID) {
		return nil
	}
	changed, err := s.changedPaths(candidate)
	if err != nil || len(changed) == 0 {
		return nil
	}
	declarations, err := gatespans.CheckScopeDeclarations(candidate.Worktree)
	if err != nil {
		return nil
	}
	var decls []gatehints.CheckDecl
	reads := map[string][]string{}
	for _, d := range declarations {
		decls = append(decls, gatehints.CheckDecl{ID: d.ID, Scope: d.Scope, Tier: d.Tier, Reads: d.Reads})
		reads[d.ID] = d.Reads
	}
	var wm heavy.CheckWatermarks
	if common, err := exec.CommandContext(ctx, "git", "-C", root, "rev-parse", "--git-common-dir").Output(); err == nil {
		dir := strings.TrimSpace(string(common))
		if !filepath.IsAbs(dir) {
			dir = filepath.Join(root, dir)
		}
		raw, err := os.ReadFile(filepath.Join(dir, "tillr-gate", heavy.CheckWatermarksFile))
		if err != nil || json.Unmarshal(raw, &wm) != nil || wm.Version != heavy.CheckWatermarksVersion {
			wm = heavy.CheckWatermarks{}
		}
	}
	cfg, cfgErr := settings.Read(candidate.Worktree)
	var disabled disabledtests.List
	disabledOK := false
	if cfgErr == nil {
		disabled, err = disabledtests.Load(filepath.Join(candidate.Worktree, filepath.FromSlash(cfg.DisabledTestsPath())))
		disabledOK = err == nil
	}
	var sources []gatehints.RedTrunkHintSource
	adapt := func(id string, source gatehints.RedTrunkHintSource) {
		if goSource, ok := gatehints.GoSelectorSource(id); ok {
			if !disabledOK {
				return
			}
			modulePath := ""
			if raw, err := os.ReadFile(filepath.Join(candidate.Worktree, filepath.FromSlash(goSource.ScopePaths[0]), "go.mod")); err == nil {
				for _, line := range strings.Split(string(raw), "\n") {
					fields := strings.Fields(line)
					if len(fields) >= 2 && fields[0] == "module" {
						modulePath = strings.Trim(fields[1], "\"")
						break
					}
				}
			}
			if gatehints.GoSelectorDisabled(id, modulePath, disabled) {
				return
			}
			source = goSource
		}
		sources = append(sources, source)
	}
	for id, w := range wm.Checks {
		if w.Status == "red" {
			adapt(id, gatehints.RedTrunkHintSource{SourceCheckID: id, ScopePaths: heavy.EffectiveCheckReads("red", w.Reads, w.ObservedReads), PriorityUnitsByCheck: map[string][]string{id: w.FailingUnits}})
		}
	}
	green, _ := resolveCommit(ctx, root, GreenRef)
	if s.Store != "" {
		if db, err := store.OpenRead(ctx, s.Store); err == nil {
			defer db.Close()
			repair := false
			var fixerSources []gatehints.RedTrunkHintSource
			// Do not retain a partial store read if its snapshot cannot be decoded.
			priorSources := sources
			err = db.ReadTx(ctx, func(r *store.Reader) error {
				var err error
				repair, err = isTrunkRepairItem(r, candidate.ItemID)
				if err != nil || repair {
					return err
				}
				d, err := definition.ForReader(r)
				if err != nil {
					return err
				}
				rows, err := r.Query(`SELECT i.item_id,i.state,i.allowed_paths,c.text FROM items i JOIN item_criteria c USING(item_id) WHERE i.item_id LIKE 'fixer-main-%' AND c.criterion_id='trunk-green' ORDER BY i.rank,i.item_id`)
				if err != nil {
					return err
				}
				type fixerRow struct{ id, state, fence, text string }
				var fixers []fixerRow
				for rows.Next() {
					var f fixerRow
					if err := rows.Scan(&f.id, &f.state, &f.fence, &f.text); err != nil {
						rows.Close()
						return err
					}
					fixers = append(fixers, f)
				}
				err = rows.Err()
				rows.Close()
				if err != nil {
					return err
				}
				for _, f := range fixers {
					if finishedState(d.Parsed, f.state) {
						continue
					}
					var log struct {
						RedSHA               string              `json:"red_sha"`
						FailingUnitsByCheck  map[string][]string `json:"failing_units_by_check"`
						FailingUnits         []string            `json:"failing_units"`
						ObservedReadsByCheck map[string][]string `json:"observed_reads_by_check"`
					}
					var raw string
					if err := r.QueryRow(`SELECT payload FROM events WHERE kind=? AND object_id=? ORDER BY seq DESC LIMIT 1`, FixerLogsKind, f.id).Scan(&raw); err == nil {
						if err := json.Unmarshal([]byte(raw), &log); err != nil {
							continue
						}
					}
					red := log.RedSHA
					if red == "" {
						red = TrunkFixerSHA(f.id)
					}
					if greenCoversRed(ctx, root, green, red) {
						continue
					}
					checks := fixerChecks(f.text)
					for _, id := range checks {
						w := wm.Checks[id]
						if w.Status == "green" && greenCoversRed(ctx, root, w.GreenCommit, red) {
							continue
						}
						scope := log.ObservedReadsByCheck[id]
						if len(scope) == 0 {
							scope = w.EffectiveReads
						}
						if len(scope) == 0 {
							scope = reads[id]
						}
						if len(scope) == 0 {
							_ = json.Unmarshal([]byte(f.fence), &scope)
						}
						units := log.FailingUnitsByCheck[id]
						if len(units) == 0 && len(checks) == 1 {
							units = log.FailingUnits
						}
						adapt(id, gatehints.RedTrunkHintSource{SourceCheckID: id, ScopePaths: scope, PriorityUnitsByCheck: map[string][]string{id: units}})
					}
				}
				fixerSources = sources[len(priorSources):]
				return nil
			})
			sources = priorSources
			if repair && err == nil {
				return nil
			}
			if err == nil {
				sources = append(sources, fixerSources...)
			}
		}
	}
	plan := gatehints.PlanOrdinaryCandidateGateHints(changed, sources, decls, false)
	if !plan.Active {
		return nil
	}
	ids := make([]string, 0, len(plan.CheckHints))
	for id := range plan.CheckHints {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	byCheck := map[string]string{}
	used := map[string]bool{}
	for _, id := range ids {
		units := plan.CheckHints[id].PriorityUnits
		if len(units) == 0 {
			continue
		}
		name := "candidate-priority-units-" + sanitizeLogComponent(id) + ".json"
		if used[name] {
			continue
		}
		used[name] = true
		file := filepath.Join(gateDir, name)
		if err := writeJSONAtomic(file, units); err != nil {
			return nil
		}
		byCheck[id] = file
	}
	env := []string{"TILLR_GATE_FAIL_FAST=1", "TILLR_GATE_HINT_CHECKS=" + strings.Join(ids, ",")}
	if len(byCheck) > 0 {
		file := filepath.Join(gateDir, "candidate-priority-units-by-check.json")
		if err := writeJSONAtomic(file, byCheck); err != nil {
			return nil
		}
		env = append(env, "TILLR_GATE_PRIORITY_UNITS_BY_CHECK="+file)
	}
	if err := writeJSONAtomic(filepath.Join(gateDir, gateHintsFile), ids); err != nil {
		return nil
	}
	return env
}

// greenCoversRed requires two resolvable commits, including for exact-commit parity.
func greenCoversRed(ctx context.Context, root, green, red string) bool {
	if green == "" || red == "" {
		return false
	}
	g, err := resolveCommit(ctx, root, green)
	if err != nil {
		return false
	}
	r, err := resolveCommit(ctx, root, red)
	if err != nil {
		return false
	}
	return g == r || exec.CommandContext(ctx, "git", "-C", root, "merge-base", "--is-ancestor", r, g).Run() == nil
}

func (l *Loop) checkHintedGateFailure(ctx context.Context, candidate Candidate, payload map[string]any) error {
	marker := filepath.Join(RunDir(l.cfg.Root, candidate.RunID), gateHintsFile)
	raw, err := os.ReadFile(marker)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		// An obstructed marker (a directory where the hints file belongs) is not a
		// hinted gate: ordinaryGateHintEnv cannot write hints onto it, so nothing
		// was exported and no full re-run is owed.
		if info, statErr := os.Stat(marker); statErr == nil && !info.Mode().IsRegular() {
			return nil
		}
		return errHintedGateNeedsFullRun
	}
	var ids []string
	if json.Unmarshal(raw, &ids) != nil {
		return errHintedGateNeedsFullRun
	}
	rows, _ := payload["checks"].([]any)
	for _, row := range rows {
		m, ok := row.(map[string]any)
		if !ok {
			continue
		}
		id, _ := m["check_id"].(string)
		word, _ := m["result"].(string)
		if slices.Contains(ids, id) && classifyCheckFromContext(ctx, checkresult.Observation{Check: id, Commit: candidate.HeadSHA, Worktree: candidate.Worktree, Source: checkresult.ResultWord, Word: word}).Outcome == checkresult.Fail {
			return errHintedGateNeedsFullRun
		}
	}
	return nil
}

func (l *Loop) checkHintedGateVerdict(ctx context.Context, candidate Candidate) error {
	payload, ok := readRecordPayload(filepath.Join(RunDir(l.cfg.Root, candidate.RunID), GateVerdictRecord))
	if !ok {
		return l.checkHintedGateFailure(ctx, candidate, nil)
	}
	var verdict map[string]any
	if json.Unmarshal(payload, &verdict) != nil {
		return nil
	}
	return l.checkHintedGateFailure(ctx, candidate, verdict)
}
