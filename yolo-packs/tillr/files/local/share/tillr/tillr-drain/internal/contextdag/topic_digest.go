package contextdag

import (
	"context"
	"errors"
	"fmt"
	"strings"
)

// TopicOverviewSpec describes the configured question and inputs for one topic digest.
type TopicOverviewSpec struct {
	NodeID     string
	ParamsHash string
	Question   string
	DependsOn  []string
	WatchPaths []string
	MaxBytes   int
}

// ScoutRequest is a bounded, read-only request for the scout seat.
type ScoutRequest struct {
	Seat           string
	ReadOnly       bool
	Brief          string
	MaxOutputBytes int
}

// ScoutRunner runs a scout request and returns its generated digest.
type ScoutRunner interface {
	RunScout(context.Context, ScoutRequest) (string, error)
}

// TopicOverviewLeafLoader loads declared upstream leaves as of headSHA.
type TopicOverviewLeafLoader func(ctx context.Context, nodeIDs []string, headSHA string) ([]Snapshot, error)

// NewTopicOverviewCompactor creates the asynchronous digest callback used by Resolver.
// A non-ancestor base starts a cold rebuild rather than exposing the rewritten history.
func NewTopicOverviewCompactor(spec TopicOverviewSpec, load TopicOverviewLeafLoader, scout ScoutRunner) CompactionFunc {
	return func(ctx context.Context, prev Snapshot, delta GitDelta) (Snapshot, error) {
		if scout == nil {
			return Snapshot{}, errors.New("contextdag: topic overview scout runner is required")
		}
		nodeID := strings.TrimSpace(spec.NodeID)
		if nodeID == "" {
			return Snapshot{}, errors.New("contextdag: topic overview node_id is required")
		}
		maxBytes := spec.MaxBytes
		if maxBytes <= 0 {
			maxBytes = DefaultNodeMaxBytes
		}
		if strings.TrimSpace(delta.HeadSHA) == "" {
			return Snapshot{}, errors.New("contextdag: topic overview head_sha is required")
		}
		leaves, err := loadTopicOverviewLeaves(ctx, spec, delta.HeadSHA, load)
		if err != nil {
			return Snapshot{}, err
		}
		cold := prev.NodeID == "" || !delta.BaseIsAncestor
		brief := renderTopicOverviewBrief(spec, prev, delta, leaves, cold)
		body, err := scout.RunScout(ctx, ScoutRequest{
			Seat:           "scout",
			ReadOnly:       true,
			Brief:          brief,
			MaxOutputBytes: maxBytes,
		})
		if err != nil {
			return Snapshot{}, err
		}
		if len(body) > maxBytes {
			return Snapshot{}, fmt.Errorf("contextdag: topic overview %s exceeds max_bytes (%d > %d)", nodeID, len(body), maxBytes)
		}
		var depHashes map[string]string
		if len(leaves) > 0 {
			depHashes = make(map[string]string, len(leaves))
			for _, leaf := range leaves {
				hash := leaf.ContentSHA256
				if hash == "" {
					hash = sha256Hex([]byte(leaf.Body))
				}
				depHashes[leaf.NodeID] = hash
			}
		}
		return Snapshot{
			NodeID:     nodeID,
			ParamsHash: spec.ParamsHash,
			BaseSHA:    delta.HeadSHA,
			WatchPaths: append([]string(nil), spec.WatchPaths...),
			DepHashes:  depHashes,
			Body:       body,
		}, nil
	}
}

func loadTopicOverviewLeaves(ctx context.Context, spec TopicOverviewSpec, headSHA string, load TopicOverviewLeafLoader) ([]Snapshot, error) {
	if len(spec.DependsOn) == 0 {
		return nil, nil
	}
	if load == nil {
		return nil, errors.New("contextdag: topic overview upstream leaf loader is required")
	}
	loaded, err := load(ctx, append([]string(nil), spec.DependsOn...), headSHA)
	if err != nil {
		return nil, fmt.Errorf("contextdag: load topic overview upstream leaves: %w", err)
	}
	byID := make(map[string]Snapshot, len(loaded))
	for _, snap := range loaded {
		byID[snap.NodeID] = snap
	}
	ordered := make([]Snapshot, 0, len(spec.DependsOn))
	for _, id := range spec.DependsOn {
		snap, ok := byID[id]
		if !ok {
			return nil, fmt.Errorf("contextdag: topic overview upstream leaf %s is unavailable at %s", id, headSHA)
		}
		ordered = append(ordered, snap)
	}
	return ordered, nil
}

func renderTopicOverviewBrief(spec TopicOverviewSpec, prev Snapshot, delta GitDelta, leaves []Snapshot, cold bool) string {
	var b strings.Builder
	b.WriteString("Generate a concise topic-overview digest. Read-only: do not modify files or run write commands. Use only the context below.\n")
	if cold {
		b.WriteString("\nQuestion:\n")
		b.WriteString(strings.TrimSpace(spec.Question))
		b.WriteString("\n\ndepends_on: ")
		b.WriteString(strings.Join(spec.DependsOn, ", "))
		b.WriteString("\nwatch_paths: ")
		b.WriteString(strings.Join(spec.WatchPaths, ", "))
	} else {
		b.WriteString("\nCached digest:\n")
		b.WriteString(prev.Body)
		b.WriteString("\n\nScoped delta window (from ")
		b.WriteString(shortSHA(delta.BaseSHA))
		b.WriteString(" to ")
		b.WriteString(shortSHA(delta.HeadSHA))
		b.WriteString("):\n")
		b.WriteString(delta.Summary)
	}
	if len(leaves) > 0 {
		b.WriteString("\n\nUpdated upstream leaves:\n")
		for _, leaf := range leaves {
			b.WriteString("\n### ")
			b.WriteString(leaf.NodeID)
			b.WriteString("\n")
			b.WriteString(leaf.Body)
			b.WriteByte('\n')
		}
	}
	return b.String()
}
