package run

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// RebasedBaseFile is the durable receipt written by `tillr-run lane-rebase`
// inside the run's durable directory (run.DurableDir) when a worker advances
// its base commit onto an authorized <lane>/trunk-green.json target.
const RebasedBaseFile = "rebased-base.json"

// RebasedBase is the JSON payload stored in <durableDir>/rebased-base.json.
type RebasedBase struct {
	StagedBaseSHA        string `json:"staged_base_sha"`
	PreviousBaseSHA      string `json:"previous_base_sha"`
	EffectiveBaseSHA     string `json:"effective_base_sha"`
	EffectiveNodeBaseSHA string `json:"effective_node_base_sha,omitempty"`
	RebasedFromHead      string `json:"rebased_from_head"`
	RebasedToHead        string `json:"rebased_to_head"`
	TrunkGreenSeq        int    `json:"trunk_green_seq"`
	TrunkOverlapSeq      int    `json:"trunk_overlap_seq,omitempty"`
	Reconciled           bool   `json:"reconciled,omitempty"`
}

// ReadRebasedBase reads <durableDir>/rebased-base.json.
// Returns (RebasedBase{}, false, nil) when the file is absent.
func ReadRebasedBase(durableDir string) (RebasedBase, bool, error) {
	if strings.TrimSpace(durableDir) == "" {
		return RebasedBase{}, false, nil
	}
	raw, err := os.ReadFile(filepath.Join(durableDir, RebasedBaseFile))
	if err != nil {
		if os.IsNotExist(err) {
			return RebasedBase{}, false, nil
		}
		return RebasedBase{}, false, err
	}
	var rb RebasedBase
	if err := json.Unmarshal(raw, &rb); err != nil {
		return RebasedBase{}, false, fmt.Errorf("decoding %s: %w", RebasedBaseFile, err)
	}
	return rb, true, nil
}

// WriteRebasedBaseAtomic atomically writes <durableDir>/rebased-base.json.
func WriteRebasedBaseAtomic(durableDir string, rb RebasedBase) error {
	if strings.TrimSpace(durableDir) == "" {
		return fmt.Errorf("durable directory is required to write %s", RebasedBaseFile)
	}
	if err := os.MkdirAll(durableDir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(rb, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(durableDir, "."+RebasedBaseFile+".*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, filepath.Join(durableDir, RebasedBaseFile)); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// ResolveEffectiveBase returns the effective base SHA from <durableDir>/rebased-base.json
// when present and non-empty, otherwise falling back to fallbackBase.
func ResolveEffectiveBase(durableDir, fallbackBase string) string {
	rb, ok, err := ReadRebasedBase(durableDir)
	if err != nil || !ok {
		return strings.TrimSpace(fallbackBase)
	}
	if sha := strings.TrimSpace(rb.EffectiveBaseSHA); sha != "" {
		return sha
	}
	return strings.TrimSpace(fallbackBase)
}

// ResolveEffectiveNodeBase returns effective_node_base_sha from
// <durableDir>/rebased-base.json when present and non-empty, falling back to
// effective_base_sha, and then to fallbackBase.
func ResolveEffectiveNodeBase(durableDir, fallbackBase string) string {
	rb, ok, err := ReadRebasedBase(durableDir)
	if err != nil || !ok {
		return strings.TrimSpace(fallbackBase)
	}
	if sha := strings.TrimSpace(rb.EffectiveNodeBaseSHA); sha != "" {
		return sha
	}
	if sha := strings.TrimSpace(rb.EffectiveBaseSHA); sha != "" {
		return sha
	}
	return strings.TrimSpace(fallbackBase)
}
