package heavycadence

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-drain/fixer"
	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/cutoffadmission"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbudgets"
)

// RepairInput holds the inputs needed to file deduplicated best-effort heavy repair items.
type RepairInput struct {
	Root            string
	StorePath       string
	TrunkRef        string
	TipSHA          string
	Checks          []heavy.HeavyCheck
	Now             time.Time
	LogPathFor      func(tip, checkID string) string
	ExpandPaths     func(ctx context.Context, tip string, watches []string) ([]string, error)
	FinishedFunc    func(d definition.Definition, state string) bool
	LinkObligations func(*store.Tx, string, []string) error
	Reportf         func(format string, args ...any)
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
		// Hash the raw key so distinct scope keys sharing a long prefix never share a base id.
		sum := sha256.Sum256([]byte(strings.TrimSpace(key)))
		slug = strings.TrimRight(slug[:35], "-") + "-" + hex.EncodeToString(sum[:])[:12]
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
				if in.LinkObligations != nil {
					if err := in.LinkObligations(tx, activeID, sc.Checks); err != nil {
						return err
					}
				}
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
			if _, err := item.PlaceWhy(ctx, tx, itemID, item.Destination{To: "first"}, in.Now.UTC(), drainmodel.Utility, "tillr-drain", item.PlaceBlockerToFront); err != nil {
				return err
			}
			if in.LinkObligations != nil {
				if err := in.LinkObligations(tx, itemID, sc.Checks); err != nil {
					return err
				}
			}
			if in.Reportf != nil {
				in.Reportf("loop: filed best-effort heavy repair %s for %s at %s\n", itemID, strings.Join(sc.Checks, ", "), short)
			}
		}
		return nil
	})
}

const (
	NamedRecoveryRequired = "named-selector-recovery-required"
	NamedRecoverySettled  = "named-selectors-settled"
)

func hasNamedDebt(ctx context.Context, run heavy.HeavyRun) bool {
	return slices.ContainsFunc(run.Checks, func(check heavy.HeavyCheck) bool {
		return fixer.IsNamedGoTestSelector(check.CheckID) && heavyrun.UnresolvedRedCheck(ctx, check)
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
			if run.Result == "red" || (run.Result == "unknown" && ((st.LastResult == "red" && hasUnresolvedCheck(ctx, run)) || hasNamedDebt(ctx, run))) {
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
	if redRun && !cleared && hasNamedDebt(ctx, run) {
		return false, NamedRecoveryRequired
	}
	if cleared && slices.ContainsFunc(run.Checks, func(check heavy.HeavyCheck) bool { return check.ParentCheckID != "" }) {
		// Closed parents return to ordinary cadence. Preserve the actual last
		// suite run's time rather than claiming that a suite ran at closure.
		// Other required checks may still hold the global ref behind this tip.
		// Do not respond by repeating the suite whose named debt just closed.
		wm, _ := heavy.ReadCheckWatermarks(ctx, root, dir, storePath, nil)
		if slices.ContainsFunc(run.Checks, func(check heavy.HeavyCheck) bool {
			parent := wm.Checks[check.ParentCheckID]
			return parent.Status == "green" && parent.GreenCommit == tip
		}) {
			return false, NamedRecoverySettled
		}
		st.LastResult = "green"
		cleared = false
	}
	due, reason, err := ShouldRun(ctx, root, policy, st, greenSHA, tip, cleared, now)
	if err != nil {
		return true, "cadence-error"
	}
	return due, reason
}

// PlanRedReproof chooses exact-selector recovery or aggregate reproof for unresolved red evidence.
func PlanRedReproof(ctx context.Context, root, storePath, tip string) (heavyrun.RedReproof, error) {
	dir, err := heavy.Directory(ctx, root)
	if err != nil {
		return heavyrun.RedReproof{}, err
	}
	return heavyrun.PlanRedReproof(ctx, root, dir, storePath, tip)
}

// hasUnresolvedCheck reports whether a heavy run recorded any failed or errored check.
func hasUnresolvedCheck(ctx context.Context, run heavy.HeavyRun) bool {
	for _, check := range run.Checks {
		if heavyrun.UnresolvedRedCheck(ctx, check) {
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
		if !heavyrun.UnresolvedRedCheck(ctx, check) {
			continue
		}
		found = true
		if !heavyrun.ReceiptRedCheckProved(ctx, root, tip, run.TipSHA, check, wm.Checks) {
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
