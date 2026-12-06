package competition

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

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

// EntrantSandboxBriefNote is appended to competition entrant briefs so static HTML
// bundles do not rely on localStorage/sessionStorage inside the opaque sandbox.
const EntrantSandboxBriefNote = "Note: Static HTML bundles execute inside an opaque sandbox (`sandbox=\"allow-scripts\"` without `allow-same-origin`) where `localStorage` and `sessionStorage` throw `SecurityError`; keep any interactive state in memory."

// SlotSource describes one entrant or advancing Round r-1 parent bundle before blind
// slot assignment.
type SlotSource struct {
	EntryID        string
	Round          int
	ParentEntryID  string
	IsParent       bool
	NodeID         string
	RunID          string
	Seat           string
	Backend        string
	Model          string
	BundleLocation string
	BundleSHA256   string
	Entrypoint     string
	GitRef         string
}

// JudgeStaging carries resolved competition metadata for staging a judge-<r> node.
type JudgeStaging struct {
	Round               int
	Attempt             int
	AdvanceLimit        int
	VariationsPerWinner int
	JudgeBackend        string
	JudgeModel          string
	Sources             []SlotSource
}

// RoundFromStageID extracts the 1-based competition round number from a judge stage ID
// such as "judge-2" or "round-2/judge", defaulting to 1.
func RoundFromStageID(stageID string) int {
	if rest, ok := strings.CutPrefix(stageID, "judge-"); ok {
		if n, err := strconv.Atoi(rest); err == nil && n > 0 {
			return n
		}
	}
	for _, seg := range strings.Split(stageID, "/") {
		if rest, ok := strings.CutPrefix(seg, "round-"); ok {
			if n, err := strconv.Atoi(rest); err == nil && n > 0 {
				return n
			}
		}
	}
	return 1
}

// SlotOrderKey returns the deterministic sha256(item_id, round, entry_key) hex digest
// used to order blind slots.
func SlotOrderKey(itemID string, round int, entryKey string) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%d\x00%s", itemID, round, entryKey)
	return hex.EncodeToString(h.Sum(nil))
}

// BuildBlindSlots orders sources by sha256(item_id, round, entry_key) and assigns neutral
// slot-1..slot-N labels, returning the persisted SlotMap (without exposing producer
// metadata to the judge).
func BuildBlindSlots(itemID string, attempt, round, advanceLimit, variationsPerWinner int, judgeNodeID, judgeRunID, judgeBackend, judgeModel string, sources []SlotSource) CompetitionSlotMap {
	if round <= 0 {
		round = 1
	}
	type keyed struct {
		key string
		src SlotSource
	}
	items := make([]keyed, 0, len(sources))
	for _, s := range sources {
		ek := s.EntryID
		if ek == "" {
			ek = s.NodeID
		}
		s.EntryID = ek
		items = append(items, keyed{
			key: SlotOrderKey(itemID, round, ek),
			src: s,
		})
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].key != items[j].key {
			return items[i].key < items[j].key
		}
		return items[i].src.EntryID < items[j].src.EntryID
	})

	slots := make([]CompetitionSlotEntry, 0, len(items))
	for i, it := range items {
		s := it.src
		slots = append(slots, CompetitionSlotEntry{
			Slot:           fmt.Sprintf("slot-%d", i+1),
			EntryID:        s.EntryID,
			Round:          s.Round,
			ParentEntryID:  s.ParentEntryID,
			IsParent:       s.IsParent,
			NodeID:         s.NodeID,
			RunID:          s.RunID,
			Seat:           s.Seat,
			Backend:        s.Backend,
			Model:          s.Model,
			BundleLocation: s.BundleLocation,
			BundleSHA256:   s.BundleSHA256,
			Entrypoint:     s.Entrypoint,
			GitRef:         s.GitRef,
		})
	}
	return CompetitionSlotMap{
		ItemID:              itemID,
		Attempt:             attempt,
		Round:               round,
		AdvanceLimit:        advanceLimit,
		VariationsPerWinner: variationsPerWinner,
		JudgeNodeID:         judgeNodeID,
		JudgeRunID:          judgeRunID,
		JudgeBackend:        judgeBackend,
		JudgeModel:          judgeModel,
		Slots:               slots,
	}
}

// PersistSlotMap writes slotMap to <runDir>/slot-map.json deterministically.
func PersistSlotMap(runDir string, slotMap CompetitionSlotMap) error {
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(slotMap, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(runDir, "slot-map.json"), append(raw, '\n'), 0o644)
}
