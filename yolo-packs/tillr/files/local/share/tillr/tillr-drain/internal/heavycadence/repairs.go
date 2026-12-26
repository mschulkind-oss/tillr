package heavycadence

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/checkresult"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

// RepairInput holds the inputs needed to file deduplicated best-effort heavy repair items.
type RepairInput struct {
	Root         string
	StorePath    string
	TrunkRef     string
	TipSHA       string
	Checks       []heavy.HeavyCheck
	Now          time.Time
	LogPathFor   func(tip, checkID string) string
	ExpandPaths  func(ctx context.Context, tip string, watches []string) ([]string, error)
	FinishedFunc func(d definition.Definition, state string) bool
	Reportf      func(format string, args ...any)
}

// HeavyRepairBaseID answers the deterministic item id prefix (`heavy-repair-<slug>`)
// for a heavy check or failure scope key.
func HeavyRepairBaseID(key string) string {
	slug := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '.', r == '-', r == '_':
			return r
		default:
			return '-'
		}
	}, strings.ToLower(strings.TrimSpace(key)))
	for strings.Contains(slug, "--") {
		slug = strings.ReplaceAll(slug, "--", "-")
	}
	slug = strings.Trim(slug, "-")
	if slug == "" {
		slug = "check"
	}
	if len(slug) > 48 {
		slug = strings.TrimRight(slug[:48], "-")
	}
	return drainmodel.HeavyRepairPrefix + slug
}

// FileBestEffortRepairs files deduplicated best-effort repair items (`heavy-repair-*`)
// for heavy-suite failures in normal mode without marking trunk red or blocking ordinary lanes.
func FileBestEffortRepairs(ctx context.Context, in RepairInput) error {
	if in.StorePath == "" || len(in.Checks) == 0 {
		return nil
	}
	tip := in.TipSHA
	if in.Root != "" && in.TrunkRef != "" {
		if cur, err := heavy.GitOutput(ctx, in.Root, "rev-parse", in.TrunkRef); err == nil && cur != "" {
			tip = cur
		}
	}
	readCheckLog := func(check heavy.HeavyCheck) string {
		var refs []string
		refs = append(refs, check.LogRef, check.LogPath)
		if in.LogPathFor != nil {
			refs = append(refs, in.LogPathFor(tip, check.CheckID))
		}
		for _, ref := range refs {
			if ref == "" {
				continue
			}
			p := ref
			if !filepath.IsAbs(p) && in.Root != "" {
				if _, statErr := os.Stat(p); statErr != nil {
					p = filepath.Join(in.Root, p)
				}
			}
			if raw, readErr := os.ReadFile(p); readErr == nil && strings.TrimSpace(string(raw)) != "" {
				return string(raw)
			}
		}
		return ""
	}
	byID := make(map[string]heavy.HeavyCheck, len(in.Checks))
	var inputs []fixer.FailureInput
	for _, check := range in.Checks {
		byID[check.CheckID] = check
		inputs = append(inputs, fixer.FailureInput{
			CheckID: check.CheckID,
			LogText: readCheckLog(check),
			Detail:  check.Detail,
		})
	}
	scopes := fixer.GroupFailureScopes(inputs)
	if len(scopes) == 0 {
		return nil
	}
	s, err := store.Open(ctx, in.StorePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		declared, err := definition.ForReader(tx.Reader())
		if err != nil {
			return err
		}
		for _, sc := range scopes {
			baseID := HeavyRepairBaseID(sc.Key)
			rows, err := tx.Query(`SELECT item_id, state FROM items WHERE item_id = ? OR item_id LIKE ? ORDER BY item_id`, baseID, baseID+"-%")
			if err != nil {
				return err
			}
			existing := map[string]bool{}
			activeID := ""
			for rows.Next() {
				var id, state string
				if err := rows.Scan(&id, &state); err != nil {
					rows.Close()
					return err
				}
				existing[id] = true
				if in.FinishedFunc != nil && !in.FinishedFunc(declared.Parsed, state) && activeID == "" {
					activeID = id
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
			if activeID != "" {
				continue
			}
			itemID := baseID
			for n := 2; existing[itemID]; n++ {
				itemID = baseID + "-" + strconv.Itoa(n)
			}
			var watches []string
			var notes []string
			for _, id := range sc.Checks {
				chk := byID[id]
				watches = append(watches, chk.Reads...)
				if strings.TrimSpace(chk.Detail) != "" {
					notes = append(notes, id+": "+strings.TrimSpace(chk.Detail))
				}
				if chk.LogPath != "" {
					notes = append(notes, "log: "+chk.LogPath)
				}
			}
			fence := []string{}
			if in.ExpandPaths != nil && tip != "" {
				if paths, pErr := in.ExpandPaths(ctx, tip, watches); pErr == nil && len(paths) > 0 {
					fence = paths
				}
			}
			short := tip
			if len(short) > 12 {
				short = short[:12]
			}
			criteriaText := fmt.Sprintf("heavy check(s) %s pass on trunk (observed failing at %s)", strings.Join(sc.Checks, ", "), short)
			if len(notes) > 0 {
				criteriaText += ". " + strings.Join(notes, "; ")
			}
			payload, err := json.Marshal(map[string]any{
				"item_id":       itemID,
				"title":         fmt.Sprintf("repair heavy check %s at %s", strings.Join(sc.Checks, ", "), short),
				"state":         drainmodel.StateInQueue,
				"blocked_by":    []string{},
				"rank":          "",
				"allowed_paths": fence,
				"seat":          item.SeatBuild,
				"trunk_repair":  true,
				"criteria": []map[string]string{{
					"criterion_id": "heavy-repair",
					"text":         criteriaText,
					"state":        "not-done",
				}},
			})
			if err != nil {
				return err
			}
			env := record.Envelope{
				RecordVersion: 1,
				Kind:          item.RecordKind,
				ID:            "item-" + itemID,
				Producer:      record.Producer{System: "tillr", Utility: drainmodel.Utility, Version: drainmodel.Version},
				CreatedAt:     in.Now.UTC(),
				Payload:       payload,
			}
			if _, err := item.ApplyFiledAsRepair(ctx, tx, env, drainmodel.Utility, cutoffadmission.RepairHeavyCheck); err != nil {
				return err
			}
			if in.Reportf != nil {
				in.Reportf("loop: filed best-effort heavy repair %s for %s at %s\n", itemID, strings.Join(sc.Checks, ", "), short)
			}
		}
		return nil
	})
}

// CheckDue evaluates whether heavy proof should run for tip under policy and store state.
func CheckDue(ctx context.Context, root, storePath string, policy testbudgets.HeavyCadencePolicy, tip string, now time.Time) (bool, string) {
	if root == "" {
		return true, "no-root"
	}
	if skip, err := heavy.IsTrunkProofDisableCommit(ctx, root, tip); err == nil && skip {
		return false, "trunk-proof-disable-commit"
	}
	dir, err := heavy.Directory(ctx, root)
	if err != nil {
		return true, "dir-unavailable"
	}
	st, stateErr := ReadState(dir)
	var run heavy.HeavyRun
	redRun := false
	if raw, err := os.ReadFile(filepath.Join(dir, "heavy.json")); err == nil {
		if json.Unmarshal(raw, &run) == nil && run.TipSHA != "" {
			// A red run always becomes the red record. An unknown run does too when cadence is
			// already red: RecordRun skips unknown runs, so without this the red record stays at an
			// older tip and the gate can never see the failed or errored checks it recorded.
			if run.Result == "red" || (run.Result == "unknown" && st.LastResult == "red" && hasUnresolvedCheck(ctx, run)) {
				st.LastResult, st.LastTipSHA = "red", run.TipSHA
				redRun = true
			}
		}
	}
	if st.LastResult != "red" && stateErr != nil {
		return true, "state-unreadable"
	}
	greenSHA, err := heavy.Green(ctx, root)
	if err != nil && st.LastResult != "red" {
		return true, "green-unavailable"
	}
	cleared := st.LastResult == "red" && redRun && run.TipSHA == st.LastTipSHA &&
		redChecksProved(ctx, root, dir, storePath, tip, run)
	due, reason, err := ShouldRun(ctx, root, policy, st, greenSHA, tip, cleared, now)
	if err != nil {
		return true, "cadence-error"
	}
	return due, reason
}

// unresolvedCheck reports whether a heavy check word records a failure or an error:
// the checks a red record must see proved green before the gate clears.
func unresolvedCheck(ctx context.Context, check heavy.HeavyCheck) bool {
	result := drainmodel.ClassifyCheckFromContext(ctx, checkresult.Observation{
		Check: check.CheckID, Source: checkresult.HeavyCheckWord, Word: check.Result,
	})
	return result.Outcome == checkresult.Fail || result.Detail == checkresult.DetailError
}

// hasUnresolvedCheck reports whether a heavy run recorded any failed or errored check.
func hasUnresolvedCheck(ctx context.Context, run heavy.HeavyRun) bool {
	for _, check := range run.Checks {
		if unresolvedCheck(ctx, check) {
			return true
		}
	}
	return false
}

// redChecksProved requires a green proof after the red run, on the ancestry of
// the proposed tip, for each failed or errored check in the durable run record.
func redChecksProved(ctx context.Context, root, dir, storePath, tip string, run heavy.HeavyRun) bool {
	wm, err := heavy.ReadCheckWatermarks(ctx, root, dir, storePath, nil)
	if err != nil {
		return false
	}
	found := false
	for _, check := range run.Checks {
		if !unresolvedCheck(ctx, check) {
			continue
		}
		found = true
		proof := wm.Checks[check.CheckID]
		if proof.Status != "green" || proof.GreenCommit == "" {
			return false
		}
		if proof.GreenCommit == run.TipSHA {
			runTree, err := heavy.GitOutput(ctx, root, "rev-parse", run.TipSHA+"^{tree}")
			currentTree, currentErr := heavy.GitOutput(ctx, root, "rev-parse", tip+"^{tree}")
			if err != nil || currentErr != nil || proof.GreenTreeSHA == "" || proof.GreenTreeSHA != runTree || runTree != currentTree {
				return false
			}
		} else if _, err := heavy.GitOutput(ctx, root, "merge-base", "--is-ancestor", run.TipSHA, proof.GreenCommit); err != nil {
			return false
		}
		if _, err := heavy.GitOutput(ctx, root, "merge-base", "--is-ancestor", proof.GreenCommit, tip); err != nil {
			return false
		}
	}
	return found
}

// RecordRun persists the completed heavy run timestamp and tip for cadence tracking.
func RecordRun(ctx context.Context, root, tip, result string, now time.Time) {
	if root == "" || tip == "" || result == "" || result == "unknown" {
		return
	}
	dir, err := heavy.Directory(ctx, root)
	if err != nil {
		return
	}
	_ = WriteState(dir, State{LastRunAt: now, LastTipSHA: tip, LastResult: result})
}
