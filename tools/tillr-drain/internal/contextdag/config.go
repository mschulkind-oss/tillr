package contextdag

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	// TrackedConfigRelPath is the repo-tracked Context DAG override file.
	TrackedConfigRelPath = ".tillr/context-dag.json"
	// LocalConfigRelPath is the untracked per-operator Context DAG override file.
	LocalConfigRelPath = ".tillr/context-dag.local.json"

	// DefaultSeatMaxBytes is the default per-seat context bundle byte cap (24 KiB).
	DefaultSeatMaxBytes = 24 * 1024
	// DefaultReviewSeatMaxBytes is the default byte cap for review/compliance seats (48 KiB).
	DefaultReviewSeatMaxBytes = 48 * 1024
	// DefaultNodeMaxBytes is the default per-node byte cap.
	DefaultNodeMaxBytes = 4096
	// DefaultBytesPerToken is the deterministic byte-to-token ratio used for MaxTokens caps.
	DefaultBytesPerToken = 4
)

// Config holds layered Context DAG routing, node, and per-seat budget settings.
type Config struct {
	Version             int                     `json:"version,omitempty"`
	DefaultMaxBytes     int                     `json:"default_max_bytes,omitempty"`
	DefaultNodeMaxBytes int                     `json:"default_node_max_bytes,omitempty"`
	SeatBudgets         map[string]SeatBudget   `json:"seat_budgets,omitempty"`
	TopicRules          []TopicRule             `json:"topic_rules,omitempty"`
	Nodes               map[string]NodeOverride `json:"nodes,omitempty"`
}

// SeatBudget configures per-seat context bundle limits and node selection overrides.
type SeatBudget struct {
	MaxBytes      int      `json:"max_bytes,omitempty"`
	MaxTokens     int      `json:"max_tokens,omitempty"`
	AlwaysInclude []string `json:"always_include,omitempty"`
	ExcludeNodes  []string `json:"exclude_nodes,omitempty"`
}

// TopicRule maps path prefixes or keywords to a topic tag and context nodes.
type TopicRule struct {
	Tag          string   `json:"tag"`
	PathPrefixes []string `json:"path_prefixes,omitempty"`
	Keywords     []string `json:"keywords,omitempty"`
	Nodes        []string `json:"nodes,omitempty"`
	Priority     int      `json:"priority,omitempty"`
}

// NodeOverride overrides properties of a built-in or custom Context DAG node.
type NodeOverride struct {
	Kind       NodeKind `json:"kind,omitempty"`
	Question   string   `json:"question,omitempty"`
	WatchPaths []string `json:"watch_paths,omitempty"`
	DependsOn  []string `json:"depends_on,omitempty"`
	MaxBytes   int      `json:"max_bytes,omitempty"`
	Priority   int      `json:"priority,omitempty"`
	Disabled   *bool    `json:"disabled,omitempty"`
}

// DefaultConfig returns the built-in zero-config Context DAG configuration.
func DefaultConfig() Config {
	return Config{
		Version:             1,
		DefaultMaxBytes:     DefaultSeatMaxBytes,
		DefaultNodeMaxBytes: DefaultNodeMaxBytes,
		SeatBudgets: map[string]SeatBudget{
			"classify": {
				MaxBytes: DefaultSeatMaxBytes,
				AlwaysInclude: []string{
					LeafBuildContract,
					LeafTreeAndPackages,
					LeafDocsIndex,
					LeafIntakeRules,
				},
			},
			"triage": {
				MaxBytes: DefaultSeatMaxBytes,
				AlwaysInclude: []string{
					LeafBuildContract,
					LeafOpenDefects,
				},
			},
			"review": {
				MaxBytes:      DefaultReviewSeatMaxBytes,
				AlwaysInclude: []string{LeafBuildContract},
			},
			"compliance": {
				MaxBytes:      DefaultReviewSeatMaxBytes,
				AlwaysInclude: []string{LeafBuildContract},
			},
			"design": {
				MaxBytes:      DefaultSeatMaxBytes,
				AlwaysInclude: []string{LeafDocsIndex, LeafTreeAndPackages},
			},
			"plan": {
				MaxBytes:      DefaultSeatMaxBytes,
				AlwaysInclude: []string{LeafBuildContract, LeafTreeAndPackages, LeafDocsIndex},
			},
			"build": {
				MaxBytes:      DefaultSeatMaxBytes,
				AlwaysInclude: []string{LeafBuildContract},
			},
		},
		Nodes: make(map[string]NodeOverride),
	}
}

// LoadConfig loads built-in conventions layered with optional .tillr/context-dag.json
// and .tillr/context-dag.local.json under repoRoot (local > tracked > built-in).
func LoadConfig(repoRoot string) (Config, error) {
	if strings.TrimSpace(repoRoot) == "" {
		return DefaultConfig(), nil
	}
	return LoadConfigFromFiles(
		filepath.Join(repoRoot, filepath.FromSlash(TrackedConfigRelPath)),
		filepath.Join(repoRoot, filepath.FromSlash(LocalConfigRelPath)),
	)
}

// LoadConfigFromFiles loads built-in conventions layered with optional trackedPath
// and localPath JSON override files (local > tracked > built-in).
func LoadConfigFromFiles(trackedPath, localPath string) (Config, error) {
	cfg := DefaultConfig()
	for _, p := range []string{trackedPath, localPath} {
		if strings.TrimSpace(p) == "" {
			continue
		}
		layer, ok, err := readConfigFile(p)
		if err != nil {
			return Config{}, err
		}
		if ok {
			cfg = LayerConfigs(cfg, layer)
		}
	}
	return cfg, nil
}

func readConfigFile(path string) (Config, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Config{}, false, nil
		}
		return Config{}, false, fmt.Errorf("contextdag: read config %s: %w", path, err)
	}
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return Config{}, false, fmt.Errorf("contextdag: parse config %s: %w", path, err)
	}
	return cfg, true, nil
}

// LayerConfigs merges override layers onto base in order (later layers win).
func LayerConfigs(base Config, layers ...Config) Config {
	out := cloneConfig(base)
	for _, layer := range layers {
		if layer.Version > 0 {
			out.Version = layer.Version
		}
		if layer.DefaultMaxBytes > 0 {
			out.DefaultMaxBytes = layer.DefaultMaxBytes
		}
		if layer.DefaultNodeMaxBytes > 0 {
			out.DefaultNodeMaxBytes = layer.DefaultNodeMaxBytes
		}
		for seat, sb := range layer.SeatBudgets {
			out.SeatBudgets[seat] = mergeSeatBudget(out.SeatBudgets[seat], sb)
		}
		for nodeID, ov := range layer.Nodes {
			out.Nodes[nodeID] = mergeNodeOverride(out.Nodes[nodeID], ov)
		}
		out.TopicRules = mergeTopicRules(out.TopicRules, layer.TopicRules)
	}
	return out
}

func cloneConfig(c Config) Config {
	out := Config{
		Version:             c.Version,
		DefaultMaxBytes:     c.DefaultMaxBytes,
		DefaultNodeMaxBytes: c.DefaultNodeMaxBytes,
		SeatBudgets:         make(map[string]SeatBudget, len(c.SeatBudgets)),
		TopicRules:          make([]TopicRule, 0, len(c.TopicRules)),
		Nodes:               make(map[string]NodeOverride, len(c.Nodes)),
	}
	for k, v := range c.SeatBudgets {
		out.SeatBudgets[k] = SeatBudget{
			MaxBytes:      v.MaxBytes,
			MaxTokens:     v.MaxTokens,
			AlwaysInclude: slices.Clone(v.AlwaysInclude),
			ExcludeNodes:  slices.Clone(v.ExcludeNodes),
		}
	}
	for _, r := range c.TopicRules {
		out.TopicRules = append(out.TopicRules, cloneTopicRule(r))
	}
	for k, v := range c.Nodes {
		out.Nodes[k] = cloneNodeOverride(v)
	}
	return out
}

func cloneTopicRule(r TopicRule) TopicRule {
	return TopicRule{
		Tag:          r.Tag,
		PathPrefixes: slices.Clone(r.PathPrefixes),
		Keywords:     slices.Clone(r.Keywords),
		Nodes:        slices.Clone(r.Nodes),
		Priority:     r.Priority,
	}
}

func cloneNodeOverride(n NodeOverride) NodeOverride {
	var disabledCopy *bool
	if n.Disabled != nil {
		v := *n.Disabled
		disabledCopy = &v
	}
	return NodeOverride{
		Kind:       n.Kind,
		Question:   n.Question,
		WatchPaths: slices.Clone(n.WatchPaths),
		DependsOn:  slices.Clone(n.DependsOn),
		MaxBytes:   n.MaxBytes,
		Priority:   n.Priority,
		Disabled:   disabledCopy,
	}
}

func mergeSeatBudget(base, over SeatBudget) SeatBudget {
	out := SeatBudget{
		MaxBytes:      base.MaxBytes,
		MaxTokens:     base.MaxTokens,
		AlwaysInclude: slices.Clone(base.AlwaysInclude),
		ExcludeNodes:  slices.Clone(base.ExcludeNodes),
	}
	if over.MaxBytes > 0 {
		out.MaxBytes = over.MaxBytes
	}
	if over.MaxTokens > 0 {
		out.MaxTokens = over.MaxTokens
	}
	if over.AlwaysInclude != nil {
		out.AlwaysInclude = slices.Clone(over.AlwaysInclude)
	}
	if over.ExcludeNodes != nil {
		out.ExcludeNodes = slices.Clone(over.ExcludeNodes)
	}
	return out
}

func mergeNodeOverride(base, over NodeOverride) NodeOverride {
	out := cloneNodeOverride(base)
	if over.Kind != "" {
		out.Kind = over.Kind
	}
	if over.Question != "" {
		out.Question = over.Question
	}
	if over.WatchPaths != nil {
		out.WatchPaths = slices.Clone(over.WatchPaths)
	}
	if over.DependsOn != nil {
		out.DependsOn = slices.Clone(over.DependsOn)
	}
	if over.MaxBytes > 0 {
		out.MaxBytes = over.MaxBytes
	}
	if over.Priority != 0 {
		out.Priority = over.Priority
	}
	if over.Disabled != nil {
		v := *over.Disabled
		out.Disabled = &v
	}
	return out
}

func mergeTopicRules(base, over []TopicRule) []TopicRule {
	if len(over) == 0 {
		return base
	}
	out := make([]TopicRule, len(base))
	copy(out, base)
	byTag := make(map[string]int, len(out))
	for i, r := range out {
		byTag[r.Tag] = i
	}
	for _, r := range over {
		if idx, ok := byTag[r.Tag]; ok {
			out[idx] = cloneTopicRule(r)
		} else {
			byTag[r.Tag] = len(out)
			out = append(out, cloneTopicRule(r))
		}
	}
	return out
}

// EffectiveSeatMaxBytes returns the enforced bundle byte ceiling for seat.
// When both MaxBytes and MaxTokens are positive, the stricter (smaller) limit applies.
func (c Config) EffectiveSeatMaxBytes(seat string) int {
	sb := c.SeatBudgets[seat]
	tokenBytes := 0
	if sb.MaxTokens > 0 {
		tokenBytes = sb.MaxTokens * DefaultBytesPerToken
	}
	switch {
	case sb.MaxBytes > 0 && tokenBytes > 0:
		if tokenBytes < sb.MaxBytes {
			return tokenBytes
		}
		return sb.MaxBytes
	case sb.MaxBytes > 0:
		return sb.MaxBytes
	case tokenBytes > 0:
		return tokenBytes
	case c.DefaultMaxBytes > 0:
		return c.DefaultMaxBytes
	default:
		return DefaultSeatMaxBytes
	}
}

// EffectiveNodeMaxBytes returns the byte cap for nodeID.
func (c Config) EffectiveNodeMaxBytes(nodeID string) int {
	if ov, ok := c.Nodes[nodeID]; ok && ov.MaxBytes > 0 {
		return ov.MaxBytes
	}
	if c.DefaultNodeMaxBytes > 0 {
		return c.DefaultNodeMaxBytes
	}
	return DefaultNodeMaxBytes
}

// IsNodeDisabled reports whether nodeID is disabled globally or excluded for seat.
func (c Config) IsNodeDisabled(seat, nodeID string) bool {
	if ov, ok := c.Nodes[nodeID]; ok && ov.Disabled != nil && *ov.Disabled {
		return true
	}
	if sb, ok := c.SeatBudgets[seat]; ok {
		if slices.Contains(sb.ExcludeNodes, nodeID) {
			return true
		}
	}
	return false
}
