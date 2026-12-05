package item

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// CompetitionNodeInput mirrors workflow.NodeInput for TILLR_INPUTS_FILE without
// importing tillr-drain.
type CompetitionNodeInput struct {
	Producer string `json:"producer"`
	Path     string `json:"path"`
}

// CompetitionSlotEntry records the true producer and bundle metadata for one blind slot.
type CompetitionSlotEntry struct {
	Slot           string `json:"slot"`
	EntryID        string `json:"entry_id"`
	Round          int    `json:"round"`
	ParentEntryID  string `json:"parent_entry_id,omitempty"`
	IsParent       bool   `json:"is_parent,omitempty"`
	NodeID         string `json:"node_id"`
	RunID          string `json:"run_id"`
	Seat           string `json:"seat"`
	Backend        string `json:"backend"`
	Model          string `json:"model"`
	BundleLocation string `json:"bundle_location"`
	BundleSHA256   string `json:"bundle_sha256"`
	Entrypoint     string `json:"entrypoint"`
	GitRef         string `json:"git_ref,omitempty"`
}

// CompetitionSlotMap is persisted at <loop-dir>/<run-id>/slot-map.json when staging a
// competition judge node so compete-select can join ratings back to entries without
// opening .tillr/state.db.
type CompetitionSlotMap struct {
	ItemID              string                 `json:"item_id"`
	Attempt             int                    `json:"attempt"`
	Round               int                    `json:"round"`
	AdvanceLimit        int                    `json:"advance_limit,omitempty"`
	VariationsPerWinner int                    `json:"variations_per_winner,omitempty"`
	JudgeNodeID         string                 `json:"judge_node_id"`
	JudgeRunID          string                 `json:"judge_run_id"`
	JudgeBackend        string                 `json:"judge_backend"`
	JudgeModel          string                 `json:"judge_model"`
	Slots               []CompetitionSlotEntry `json:"slots"`
}

// CompetitionRubricCriterion is one weighted criterion in a locked rubric JSON.
type CompetitionRubricCriterion struct {
	ID          string   `json:"id"`
	Title       string   `json:"title"`
	Description string   `json:"description,omitempty"`
	Weight      float64  `json:"weight"`
	MustHave    []string `json:"must_have,omitempty"`
}

// CompetitionRubric is the locked rubric JSON produced before judging.
type CompetitionRubric struct {
	Criteria []CompetitionRubricCriterion `json:"criteria"`
}

// CompetitionRatingEntry is one blind-slot rating written by judge-<r>.
type CompetitionRatingEntry struct {
	Slot              string                 `json:"slot"`
	Usable            *bool                  `json:"usable,omitempty"`
	OverallStars      json.Number            `json:"overall_stars"`
	Rank              json.Number            `json:"rank"`
	CriterionStars    map[string]json.Number `json:"criterion_stars"`
	Strengths         string                 `json:"strengths,omitempty"`
	Weaknesses        string                 `json:"weaknesses,omitempty"`
	VariationGuidance string                 `json:"variation_guidance,omitempty"`
}

// CompetitionRatings is the ratings JSON written by judge-<r>.
type CompetitionRatings struct {
	RubricSHA256 string                   `json:"rubric_sha256"`
	Round        int                      `json:"round"`
	Entries      []CompetitionRatingEntry `json:"entries"`
}

// CompetitionSelectedEntry is one joined entry in outputs.selection.
type CompetitionSelectedEntry struct {
	EntryID                 string         `json:"entry_id"`
	Round                   int            `json:"round"`
	ParentEntryID           string         `json:"parent_entry_id,omitempty"`
	IsParent                bool           `json:"is_parent,omitempty"`
	SlotLabel               string         `json:"slot_label"`
	NodeID                  string         `json:"node_id"`
	RunID                   string         `json:"run_id"`
	Seat                    string         `json:"seat"`
	Backend                 string         `json:"backend"`
	Model                   string         `json:"model"`
	BundleLocation          string         `json:"bundle_location"`
	BundleSHA256            string         `json:"bundle_sha256"`
	Entrypoint              string         `json:"entrypoint"`
	GitRef                  string         `json:"git_ref,omitempty"`
	OverallStars            int            `json:"overall_stars"`
	WeightedScore           float64        `json:"weighted_score"`
	CriterionStars          map[string]int `json:"criterion_stars"`
	Rank                    int            `json:"rank"`
	Usable                  bool           `json:"usable"`
	Advanced                bool           `json:"advanced"`
	ParentOutscoredChildren *bool          `json:"parent_outscored_children,omitempty"`
	Strengths               string         `json:"strengths,omitempty"`
	Weaknesses              string         `json:"weaknesses,omitempty"`
	VariationGuidance       string         `json:"variation_guidance,omitempty"`
}

// CompetitionSelection is the canonical outputs.selection JSON written by compete-select.
type CompetitionSelection struct {
	ItemID              string                     `json:"item_id"`
	Attempt             int                        `json:"attempt"`
	Round               int                        `json:"round"`
	RubricSHA256        string                     `json:"rubric_sha256"`
	RubricJSON          string                     `json:"rubric_json"`
	EntrantCount        int                        `json:"entrant_count"`
	AdvanceLimit        int                        `json:"advance_limit"`
	VariationsPerWinner int                        `json:"variations_per_winner"`
	ViableCount         int                        `json:"viable_count"`
	AdvancedCount       int                        `json:"advanced_count"`
	JudgeNodeID         string                     `json:"judge_node_id"`
	JudgeRunID          string                     `json:"judge_run_id"`
	JudgeBackend        string                     `json:"judge_backend"`
	JudgeModel          string                     `json:"judge_model"`
	Entries             []CompetitionSelectedEntry `json:"entries"`
}

// UniqueJSON verifies that raw is a single valid JSON value with no duplicate object keys
// at any depth and no trailing tokens.
func UniqueJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value func() error
	value = func() error {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			keys := map[string]bool{}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok {
					return fmt.Errorf("expected object key")
				}
				if keys[name] {
					return fmt.Errorf("duplicate key %q", name)
				}
				keys[name] = true
				if err := value(); err != nil {
					return err
				}
			}
		case '[':
			for decoder.More() {
				if err := value(); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("unexpected delimiter %s", delim)
		}
		_, err = decoder.Token()
		return err
	}
	if err := value(); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		if err == nil {
			return fmt.Errorf("trailing json content")
		}
		return err
	}
	return nil
}

func parseStrictJSONInt(n json.Number) (int, error) {
	s := strings.TrimSpace(n.String())
	if s == "" {
		return 0, fmt.Errorf("empty number")
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, fmt.Errorf("non-integer number %q", s)
		}
	}
	v, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid integer %q: %w", s, err)
	}
	return v, nil
}

// SelectCompetitionRound validates rubric and ratings against slotMap, computes
// weighted scores, deterministic advancement (K' = min(K, viable)), and
// parent_outscored_children, and returns the canonical CompetitionSelection.
func SelectCompetitionRound(rubricRaw, ratingsRaw []byte, slotMap CompetitionSlotMap) (CompetitionSelection, error) {
	if err := UniqueJSON(rubricRaw); err != nil {
		return CompetitionSelection{}, Usagef("rubric is not valid unique JSON: %v", err)
	}
	if err := UniqueJSON(ratingsRaw); err != nil {
		return CompetitionSelection{}, Usagef("ratings is not valid unique JSON: %v", err)
	}

	sum := sha256.Sum256(rubricRaw)
	rubricSHA := hex.EncodeToString(sum[:])

	var rubric CompetitionRubric
	if err := json.Unmarshal(rubricRaw, &rubric); err != nil {
		return CompetitionSelection{}, Usagef("decoding rubric: %v", err)
	}
	if len(rubric.Criteria) == 0 {
		return CompetitionSelection{}, Usagef("rubric must declare at least one criterion")
	}
	weights := make(map[string]float64, len(rubric.Criteria))
	weightSum := 0.0
	for _, c := range rubric.Criteria {
		if strings.TrimSpace(c.ID) == "" {
			return CompetitionSelection{}, Usagef("rubric criterion id must not be empty")
		}
		if _, dup := weights[c.ID]; dup {
			return CompetitionSelection{}, Usagef("duplicate rubric criterion %q", c.ID)
		}
		if c.Weight <= 0 {
			return CompetitionSelection{}, Usagef("rubric criterion %q weight must be positive", c.ID)
		}
		weights[c.ID] = c.Weight
		weightSum += c.Weight
	}
	if math.Abs(weightSum-1.0) > 1e-6 {
		return CompetitionSelection{}, Usagef("rubric criterion weights must sum to 1.0, got %.6f", weightSum)
	}

	var ratings CompetitionRatings
	if err := json.Unmarshal(ratingsRaw, &ratings); err != nil {
		return CompetitionSelection{}, Usagef("decoding ratings: %v", err)
	}
	if ratings.RubricSHA256 != rubricSHA {
		return CompetitionSelection{}, Usagef("ratings rubric_sha256 %q does not match rubric sha256 %q", ratings.RubricSHA256, rubricSHA)
	}
	n := len(slotMap.Slots)
	if n == 0 {
		return CompetitionSelection{}, Usagef("slot-map contains no slots")
	}
	slotByLabel := make(map[string]CompetitionSlotEntry, n)
	for _, s := range slotMap.Slots {
		if _, dup := slotByLabel[s.Slot]; dup {
			return CompetitionSelection{}, Usagef("duplicate slot %q in slot-map", s.Slot)
		}
		slotByLabel[s.Slot] = s
	}
	for i := 1; i <= n; i++ {
		want := fmt.Sprintf("slot-%d", i)
		if _, ok := slotByLabel[want]; !ok {
			return CompetitionSelection{}, Usagef("slot-map is missing %s", want)
		}
	}
	if len(ratings.Entries) != n {
		return CompetitionSelection{}, Usagef("ratings covers %d entries, want %d slots", len(ratings.Entries), n)
	}

	seenSlots := make(map[string]bool, n)
	seenRanks := make(map[int]bool, n)
	selected := make([]CompetitionSelectedEntry, 0, n)

	for _, re := range ratings.Entries {
		slotMeta, ok := slotByLabel[re.Slot]
		if !ok {
			return CompetitionSelection{}, Usagef("ratings references unknown slot %q", re.Slot)
		}
		if seenSlots[re.Slot] {
			return CompetitionSelection{}, Usagef("ratings duplicates slot %q", re.Slot)
		}
		seenSlots[re.Slot] = true

		stars, err := parseStrictJSONInt(re.OverallStars)
		if err != nil || stars < 1 || stars > 5 {
			return CompetitionSelection{}, Usagef("slot %s overall_stars must be an integer in 1..5", re.Slot)
		}
		rank, err := parseStrictJSONInt(re.Rank)
		if err != nil || rank < 1 || rank > n {
			return CompetitionSelection{}, Usagef("slot %s rank must be an integer in 1..%d", re.Slot, n)
		}
		if seenRanks[rank] {
			return CompetitionSelection{}, Usagef("duplicate rank %d in ratings", rank)
		}
		seenRanks[rank] = true

		if len(re.CriterionStars) != len(weights) {
			return CompetitionSelection{}, Usagef("slot %s criterion_stars count %d does not match rubric criteria %d", re.Slot, len(re.CriterionStars), len(weights))
		}
		critStars := make(map[string]int, len(weights))
		weighted := 0.0
		for cid, w := range weights {
			num, ok := re.CriterionStars[cid]
			if !ok {
				return CompetitionSelection{}, Usagef("slot %s is missing criterion_stars[%q]", re.Slot, cid)
			}
			cs, err := parseStrictJSONInt(num)
			if err != nil || cs < 1 || cs > 5 {
				return CompetitionSelection{}, Usagef("slot %s criterion_stars[%q] must be an integer in 1..5", re.Slot, cid)
			}
			critStars[cid] = cs
			weighted += w * float64(cs)
		}
		weighted = math.Round(weighted*100) / 100

		usable := re.Usable == nil || *re.Usable
		selected = append(selected, CompetitionSelectedEntry{
			EntryID:           slotMeta.EntryID,
			Round:             slotMeta.Round,
			ParentEntryID:     slotMeta.ParentEntryID,
			IsParent:          slotMeta.IsParent,
			SlotLabel:         re.Slot,
			NodeID:            slotMeta.NodeID,
			RunID:             slotMeta.RunID,
			Seat:              slotMeta.Seat,
			Backend:           slotMeta.Backend,
			Model:             slotMeta.Model,
			BundleLocation:    slotMeta.BundleLocation,
			BundleSHA256:      slotMeta.BundleSHA256,
			Entrypoint:        slotMeta.Entrypoint,
			GitRef:            slotMeta.GitRef,
			OverallStars:      stars,
			WeightedScore:     weighted,
			CriterionStars:    critStars,
			Rank:              rank,
			Usable:            usable,
			Strengths:         re.Strengths,
			Weaknesses:        re.Weaknesses,
			VariationGuidance: re.VariationGuidance,
		})
	}

	for i := 1; i <= n; i++ {
		if !seenRanks[i] {
			return CompetitionSelection{}, Usagef("ratings is missing rank %d", i)
		}
	}

	// Sort for deterministic advancement: usable first, then higher overall_stars,
	// higher weighted_score, lower rank.
	sort.Slice(selected, func(i, j int) bool {
		if selected[i].Usable != selected[j].Usable {
			return selected[i].Usable
		}
		if selected[i].OverallStars != selected[j].OverallStars {
			return selected[i].OverallStars > selected[j].OverallStars
		}
		if selected[i].WeightedScore != selected[j].WeightedScore {
			return selected[i].WeightedScore > selected[j].WeightedScore
		}
		if selected[i].Rank != selected[j].Rank {
			return selected[i].Rank < selected[j].Rank
		}
		return selected[i].SlotLabel < selected[j].SlotLabel
	})

	k := slotMap.AdvanceLimit
	if k <= 0 {
		k = 1
	}
	viable := 0
	for _, e := range selected {
		if e.Usable {
			viable++
		}
	}
	kPrime := min(k, viable)
	for i := 0; i < kPrime; i++ {
		selected[i].Advanced = true
	}

	// Compute parent_outscored_children: rank(parent) < min(rank(children)).
	childrenByParent := map[string][]int{}
	for _, e := range selected {
		if e.ParentEntryID != "" {
			childrenByParent[e.ParentEntryID] = append(childrenByParent[e.ParentEntryID], e.Rank)
		}
	}
	for i := range selected {
		if !selected[i].IsParent && selected[i].Round >= slotMap.Round {
			continue
		}
		childRanks := childrenByParent[selected[i].EntryID]
		if len(childRanks) == 0 {
			continue
		}
		minChild := childRanks[0]
		for _, r := range childRanks[1:] {
			if r < minChild {
				minChild = r
			}
		}
		outscored := selected[i].Rank < minChild
		selected[i].ParentOutscoredChildren = &outscored
	}

	// Canonical output ordering by rank ascending.
	sort.Slice(selected, func(i, j int) bool {
		if selected[i].Rank != selected[j].Rank {
			return selected[i].Rank < selected[j].Rank
		}
		return selected[i].SlotLabel < selected[j].SlotLabel
	})

	var compactRubric bytes.Buffer
	if err := json.Compact(&compactRubric, rubricRaw); err != nil {
		return CompetitionSelection{}, Usagef("compacting rubric: %v", err)
	}

	round := slotMap.Round
	if round <= 0 {
		round = ratings.Round
	}
	if round <= 0 {
		round = 1
	}

	return CompetitionSelection{
		ItemID:              slotMap.ItemID,
		Attempt:             slotMap.Attempt,
		Round:               round,
		RubricSHA256:        rubricSHA,
		RubricJSON:          compactRubric.String(),
		EntrantCount:        n,
		AdvanceLimit:        k,
		VariationsPerWinner: slotMap.VariationsPerWinner,
		ViableCount:         viable,
		AdvancedCount:       kPrime,
		JudgeNodeID:         slotMap.JudgeNodeID,
		JudgeRunID:          slotMap.JudgeRunID,
		JudgeBackend:        slotMap.JudgeBackend,
		JudgeModel:          slotMap.JudgeModel,
		Entries:             selected,
	}, nil
}

// RunCompeteSelect executes the compete-select command using TILLR_INPUTS_FILE and
// TILLR_OUTPUTS_DIR (never opening .tillr/state.db) and writes canonical outputs.selection.
func RunCompeteSelect(inputsFile, outputsDir string) (CompetitionSelection, string, error) {
	if strings.TrimSpace(inputsFile) == "" {
		return CompetitionSelection{}, "", Usagef("TILLR_INPUTS_FILE is required")
	}
	if strings.TrimSpace(outputsDir) == "" {
		return CompetitionSelection{}, "", Usagef("TILLR_OUTPUTS_DIR is required")
	}
	inputsRaw, err := os.ReadFile(inputsFile)
	if err != nil {
		return CompetitionSelection{}, "", Externalf("reading TILLR_INPUTS_FILE %s: %v", inputsFile, err)
	}
	var inputs map[string][]CompetitionNodeInput
	if err := json.Unmarshal(inputsRaw, &inputs); err != nil {
		return CompetitionSelection{}, "", Usagef("decoding TILLR_INPUTS_FILE: %v", err)
	}

	rubricInputs := inputs["rubric"]
	if len(rubricInputs) != 1 || strings.TrimSpace(rubricInputs[0].Path) == "" {
		return CompetitionSelection{}, "", Usagef("TILLR_INPUTS_FILE must contain exactly one rubric input")
	}
	ratingsInputs := inputs["ratings"]
	if len(ratingsInputs) != 1 || strings.TrimSpace(ratingsInputs[0].Path) == "" {
		return CompetitionSelection{}, "", Usagef("TILLR_INPUTS_FILE must contain exactly one ratings input")
	}

	rubricRaw, err := os.ReadFile(rubricInputs[0].Path)
	if err != nil {
		return CompetitionSelection{}, "", Externalf("reading rubric %s: %v", rubricInputs[0].Path, err)
	}
	ratingsRaw, err := os.ReadFile(ratingsInputs[0].Path)
	if err != nil {
		return CompetitionSelection{}, "", Externalf("reading ratings %s: %v", ratingsInputs[0].Path, err)
	}

	slotMapPath := ""
	if sm := inputs["slot_map"]; len(sm) == 1 && strings.TrimSpace(sm[0].Path) != "" {
		slotMapPath = sm[0].Path
	} else {
		slotMapPath = filepath.Join(filepath.Dir(filepath.Dir(ratingsInputs[0].Path)), "slot-map.json")
	}
	slotMapRaw, err := os.ReadFile(slotMapPath)
	if err != nil {
		return CompetitionSelection{}, "", Externalf("reading slot-map %s: %v", slotMapPath, err)
	}
	var slotMap CompetitionSlotMap
	if err := json.Unmarshal(slotMapRaw, &slotMap); err != nil {
		return CompetitionSelection{}, "", Usagef("decoding slot-map %s: %v", slotMapPath, err)
	}

	sel, err := SelectCompetitionRound(rubricRaw, ratingsRaw, slotMap)
	if err != nil {
		return CompetitionSelection{}, "", err
	}

	if err := os.MkdirAll(outputsDir, 0o755); err != nil {
		return CompetitionSelection{}, "", Externalf("creating outputs dir %s: %v", outputsDir, err)
	}
	outPath := filepath.Join(outputsDir, "selection")
	encoded, err := json.MarshalIndent(sel, "", "  ")
	if err != nil {
		return CompetitionSelection{}, "", Internalf("encoding selection: %v", err)
	}
	if err := os.WriteFile(outPath, append(encoded, '\n'), 0o644); err != nil {
		return CompetitionSelection{}, "", Externalf("writing selection %s: %v", outPath, err)
	}
	return sel, outPath, nil
}
