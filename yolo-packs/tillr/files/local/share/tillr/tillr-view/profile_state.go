package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr-drain/quota"
	"github.com/mschulkind-oss/tillr/settings"
)

type skippedProfileQuota struct {
	Profile         string              `json:"profile"`
	Backend         string              `json:"backend"`
	Windows         []quota.QuotaWindow `json:"windows,omitempty"`
	Reserve         float64             `json:"reserve"`
	ReopenThreshold float64             `json:"reopen_threshold,omitempty"`
	ResetAt         *time.Time          `json:"reset_at,omitempty"`
}

type profileSummary struct {
	Profile         string                `json:"profile,omitempty"`
	Profiles        []string              `json:"profiles,omitempty"`
	ProfileIndex    int                   `json:"profile_index"`
	Ref             string                `json:"ref,omitempty"`
	Source          string                `json:"source,omitempty"`
	Summary         string                `json:"summary,omitempty"`
	Why             string                `json:"why,omitempty"`
	SwitchedFrom    string                `json:"switched_from,omitempty"`
	SwitchedAt      *time.Time            `json:"switched_at,omitempty"`
	SkippedProfiles []skippedProfileQuota `json:"skipped_profiles,omitempty"`
	Refusal         string                `json:"refusal,omitempty"`
}

func (p *profileSummary) activeName() string {
	if p == nil {
		return ""
	}
	if p.Profile != "" {
		return p.Profile
	}
	if p.ProfileIndex >= 0 && p.ProfileIndex < len(p.Profiles) && p.Profiles[p.ProfileIndex] != "" {
		return p.Profiles[p.ProfileIndex]
	}
	if len(p.Profiles) > 0 && p.Profiles[0] != "" {
		return p.Profiles[0]
	}
	if p.Ref != "" {
		return fmt.Sprintf("custom (%s)", p.Ref)
	}
	return ""
}

func (p *profileSummary) isFallback() bool {
	return p != nil && p.ProfileIndex > 0
}

func (p *profileSummary) preferredName() string {
	if p == nil {
		return ""
	}
	if len(p.Profiles) > 0 && p.Profiles[0] != "" {
		return p.Profiles[0]
	}
	return p.SwitchedFrom
}

func (p *profileSummary) primaryResetAt() *time.Time {
	if p == nil || len(p.SkippedProfiles) == 0 {
		return nil
	}
	preferred := p.preferredName()
	if preferred != "" {
		for _, sp := range p.SkippedProfiles {
			if sp.Profile == preferred && sp.ResetAt != nil {
				return sp.ResetAt
			}
		}
	}
	for _, sp := range p.SkippedProfiles {
		if sp.ResetAt != nil {
			return sp.ResetAt
		}
	}
	return nil
}

func readProfileState(root string) (*profileSummary, map[string]bool, error) {
	if root == "" {
		return nil, nil, nil
	}
	return readProfileStateFile(filepath.Join(settings.EffectiveLoopDir(root), "backend-policy.json"))
}

func readProfileStateFromLoopDir(loopDir string) (*profileSummary, map[string]bool, error) {
	if loopDir == "" {
		return nil, nil, nil
	}
	return readProfileStateFile(filepath.Join(loopDir, "backend-policy.json"))
}

func readProfileStateFile(path string) (*profileSummary, map[string]bool, error) {
	raw, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	var state struct {
		Profile         string                `json:"profile,omitempty"`
		Profiles        []string              `json:"profiles,omitempty"`
		ProfileIndex    int                   `json:"profile_index"`
		Ref             string                `json:"ref,omitempty"`
		Source          string                `json:"source,omitempty"`
		Summary         string                `json:"summary,omitempty"`
		Why             string                `json:"why,omitempty"`
		SwitchedFrom    string                `json:"switched_from,omitempty"`
		SwitchedAt      *time.Time            `json:"switched_at,omitempty"`
		SkippedProfiles []skippedProfileQuota `json:"skipped_profiles,omitempty"`
		Refusal         string                `json:"refusal,omitempty"`
		Content         string                `json:"content"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, nil, err
	}
	var backends map[string]bool
	if state.Content != "" {
		var pol struct {
			Backends map[string]json.RawMessage `json:"backends"`
		}
		if err := json.Unmarshal([]byte(state.Content), &pol); err == nil && len(pol.Backends) > 0 {
			backends = make(map[string]bool, len(pol.Backends))
			for name := range pol.Backends {
				backends[name] = true
			}
		}
	}
	if state.Profile == "" && len(state.Profiles) == 0 && state.Source == "" && state.Ref == "" && state.Refusal == "" {
		return nil, backends, nil
	}
	return &profileSummary{
		Profile:         state.Profile,
		Profiles:        state.Profiles,
		ProfileIndex:    state.ProfileIndex,
		Ref:             state.Ref,
		Source:          state.Source,
		Summary:         state.Summary,
		Why:             state.Why,
		SwitchedFrom:    state.SwitchedFrom,
		SwitchedAt:      state.SwitchedAt,
		SkippedProfiles: state.SkippedProfiles,
		Refusal:         state.Refusal,
	}, backends, nil
}
