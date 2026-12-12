package contextdag

import (
	"context"
	"fmt"
	"strings"

	"github.com/mschulkind-oss/tillr/store"
)

// NoDecisionOutcome is the explicit bail-out outcome a classify seat emits instead of
// guessing when the preloaded bundle leaves cross-package ambiguity (OQ-PC3).
const NoDecisionOutcome = "no-decision"

const (
	evidenceMaxEvents = 15
	evidenceMaxRuns   = 10
)

// ClassifyLeafIDs lists the deterministic leaves injected into classify briefs, in order.
func ClassifyLeafIDs() []string {
	return []string{LeafBuildContract, LeafTreeAndPackages, LeafDocsIndex, LeafIntakeRules}
}

// BuildLeafBundle builds the named deterministic leaves and packs them into the seat's byte budget.
// A leaf that fails to build is skipped with a warning; the bundle never fails the seat.
func BuildLeafBundle(ctx context.Context, seat string, leafIDs []string, opts LeafOptions, cfg Config) Bundle {
	var entries []BundleEntry
	var warnings []string
	for i, id := range leafIDs {
		if cfg.IsNodeDisabled(seat, id) {
			continue
		}
		snap, err := BuildDeterministicLeaf(ctx, id, opts)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("skipped node %s: %v", id, err))
			continue
		}
		entries = append(entries, BundleEntry{
			NodeID:   id,
			Priority: len(leafIDs) - i,
			Required: true,
			Content:  snap.Body,
			BaseSHA:  snap.BaseSHA,
		})
	}
	b := AssembleBundle(seat, cfg, entries)
	b.Warnings = append(b.Warnings, warnings...)
	return b
}

// ClassifyContextSection renders the "Precomputed context" brief section for the classify seat,
// including tool-free single-shot guidance and the explicit "no-decision" bail-out.
// It returns "" when no context could be built.
func ClassifyContextSection(ctx context.Context, repoRoot, baseSHA string) string {
	cfg, err := LoadConfig(repoRoot)
	if err != nil {
		cfg = DefaultConfig()
	}
	b := BuildLeafBundle(ctx, "classify", ClassifyLeafIDs(), LeafOptions{RepoRoot: repoRoot, BaseSHA: baseSHA}, cfg)
	if strings.TrimSpace(b.Rendered) == "" {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("## Precomputed context\n\n")
	sb.WriteString("The repository digest below was computed deterministically for this base. When the declared targets resolve from it, classify tool-free in one turn: do not re-read files the digest already shows.\n\n")
	sb.WriteString("If cross-package ambiguity remains and the digest cannot settle the delivery, do not guess: write the delivery file as only `{\"outcome\": \"" + NoDecisionOutcome + "\", \"reason\": \"<missing context>\"}` (no `kind`), so the drain refuses the classification and expands targeted context or falls back to the `plan` seat.\n\n")
	sb.WriteString(b.Rendered)
	if !strings.HasSuffix(b.Rendered, "\n") {
		sb.WriteByte('\n')
	}
	sb.WriteByte('\n')
	return sb.String()
}

// AlertEvidenceInput names one alert episode for the deterministic Alert Evidence Bundle.
type AlertEvidenceInput struct {
	RepoRoot  string
	BaseSHA   string
	StorePath string
	AlertID   string
	// EpisodeMetadata is the already-rendered episode summary the triage brief carries.
	EpisodeMetadata string
}

// BuildAlertEvidenceBundle renders the deterministic Alert Evidence Bundle for a triage seat:
// the episode row, a recent runs/events excerpt, ops:open-defects, and repo:build-contract.
// Missing tables or an absent store degrade to omitted sections; it never fails.
func BuildAlertEvidenceBundle(ctx context.Context, in AlertEvidenceInput) string {
	var b strings.Builder
	b.WriteString("## Alert Evidence Bundle\n\n")
	b.WriteString("Deterministic, precomputed evidence for this episode. Use it before any store or log CLI probing; probe only for a detail this bundle lacks.\n\n")
	if strings.TrimSpace(in.EpisodeMetadata) != "" {
		b.WriteString("### Episode\n\n" + strings.TrimSpace(in.EpisodeMetadata) + "\n\n")
	}
	b.WriteString(alertStoreExcerpt(ctx, in))
	opts := LeafOptions{RepoRoot: in.RepoRoot, BaseSHA: in.BaseSHA, StorePath: in.StorePath}
	for _, id := range []string{LeafOpenDefects, LeafBuildContract} {
		snap, err := BuildDeterministicLeaf(ctx, id, opts)
		if err != nil || strings.TrimSpace(snap.Body) == "" {
			continue
		}
		b.WriteString(strings.TrimRight(formatBundleSection(BundleEntry{NodeID: id, Content: snap.Body, BaseSHA: snap.BaseSHA}), "\n") + "\n\n")
	}
	return b.String()
}

func alertStoreExcerpt(ctx context.Context, in AlertEvidenceInput) string {
	if in.StorePath == "" {
		return ""
	}
	s, err := store.OpenRead(ctx, in.StorePath)
	if err != nil {
		return ""
	}
	defer func() { _ = s.Close() }()
	var b strings.Builder
	_ = s.ReadTx(ctx, func(r *store.Reader) error {
		if tableExists(r, "runs") {
			rows, err := r.Query(`SELECT run_id, COALESCE(item_id,''), backend, state FROM runs ORDER BY started_at DESC, run_id ASC LIMIT ?`, evidenceMaxRuns)
			if err == nil {
				var lines []string
				for rows.Next() {
					var id, item, backend, state string
					if rows.Scan(&id, &item, &backend, &state) == nil {
						lines = append(lines, fmt.Sprintf("- `%s` item=`%s` backend=`%s` state=%s", id, item, backend, state))
					}
				}
				_ = rows.Close()
				if len(lines) > 0 {
					b.WriteString("### Recent runs\n\n" + strings.Join(lines, "\n") + "\n\n")
				}
			}
		}
		if tableExists(r, "events") {
			rows, err := r.Query(`SELECT seq, ts, kind, COALESCE(object_type,''), COALESCE(object_id,'') FROM events ORDER BY seq DESC LIMIT ?`, evidenceMaxEvents)
			if err == nil {
				var lines []string
				for rows.Next() {
					var seq, ts int64
					var kind, ot, oid string
					if rows.Scan(&seq, &ts, &kind, &ot, &oid) == nil {
						lines = append(lines, fmt.Sprintf("- seq=%d ts=%d kind=%s %s `%s`", seq, ts, kind, ot, oid))
					}
				}
				_ = rows.Close()
				if len(lines) > 0 {
					b.WriteString("### Recent events (newest first)\n\n" + strings.Join(lines, "\n") + "\n\n")
				}
			}
		}
		return nil
	})
	return b.String()
}
