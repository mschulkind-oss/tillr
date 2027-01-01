package dirgc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/lanelock"
	"github.com/mschulkind-oss/tillr-drain/internal/scratchclean"
	"github.com/mschulkind-oss/tillr/store"
)

type terminalArtifactCandidate struct {
	entry Entry
}

// ReadProofArtifactRefs reads the paths retained by durable proof records.
// Logs and scratch locations alone are not proof references; only proof-like run
// artifact kinds and verdict event payload paths are returned.
func ReadProofArtifactRefs(ctx context.Context, storePath string) (map[string]bool, error) {
	out := map[string]bool{}
	if strings.TrimSpace(storePath) == "" {
		return out, nil
	}
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return nil, err
	}
	defer s.Close()
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		if hasTable(r, "runs") && hasColumn(r, "runs", "artifact_refs") {
			rows, err := r.Query(`SELECT COALESCE(artifact_refs, '[]') FROM runs`)
			if err != nil {
				return err
			}
			for rows.Next() {
				var raw string
				if err := rows.Scan(&raw); err != nil {
					rows.Close()
					return err
				}
				if err := addProofArtifactRefs(out, raw); err != nil {
					rows.Close()
					return err
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}
		if hasTable(r, "events") && hasColumn(r, "events", "payload") {
			rows, err := r.Query(`SELECT payload FROM events WHERE kind IN ('item.verdict', 'gate.verdict', 'drain.gate-verdict')`)
			if err != nil {
				return err
			}
			for rows.Next() {
				var raw []byte
				if err := rows.Scan(&raw); err != nil {
					rows.Close()
					return err
				}
				if err := addProofPayloadRefs(out, raw); err != nil {
					rows.Close()
					return err
				}
			}
			if err := rows.Err(); err != nil {
				rows.Close()
				return err
			}
			rows.Close()
		}
		return nil
	})
	return out, err
}

func addProofArtifactRefs(dst map[string]bool, raw string) error {
	var refs []struct {
		Kind string `json:"kind"`
		Ref  string `json:"ref"`
	}
	if err := json.Unmarshal([]byte(raw), &refs); err != nil {
		return err
	}
	for _, ref := range refs {
		if isProofArtifactKind(ref.Kind) {
			addProtectedArtifactPath(dst, ref.Ref)
		}
	}
	return nil
}

func isProofArtifactKind(kind string) bool {
	kind = strings.ToLower(strings.TrimSpace(kind))
	return kind == "proof" || kind == "evidence" || kind == "verdict" || kind == "report" ||
		strings.HasPrefix(kind, "proof-") || strings.HasPrefix(kind, "proof_") ||
		strings.HasPrefix(kind, "evidence-") || strings.HasPrefix(kind, "evidence_") ||
		strings.HasPrefix(kind, "verdict-") || strings.HasPrefix(kind, "verdict_")
}

func addProofPayloadRefs(dst map[string]bool, raw []byte) error {
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return err
	}
	var visit func(any)
	visit = func(v any) {
		switch typed := v.(type) {
		case string:
			addProtectedArtifactPath(dst, typed)
		case []any:
			for _, child := range typed {
				visit(child)
			}
		case map[string]any:
			for _, child := range typed {
				visit(child)
			}
		}
	}
	visit(payload)
	return nil
}

func addProtectedArtifactPath(dst map[string]bool, ref string) {
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return
	}
	if strings.HasPrefix(ref, "file://") {
		ref = strings.TrimPrefix(ref, "file://")
	}
	// Verdict evidence may use a store-relative path. Keeping it as a suffix
	// match is conservative: a false positive retains data, while no match can
	// delete a referenced proof.
	if strings.Contains(ref, "/") || strings.Contains(ref, string(filepath.Separator)) || strings.Contains(ref, ".") {
		dst[filepath.Clean(ref)] = true
	}
}

// proofEventAccumulator belongs to one Run. Only append-only event refs survive
// across snapshots; run artifact refs are rebuilt from each fresh transaction.
type proofEventAccumulator struct {
	paths     protectedPathIndex
	watermark int64
	decode    func(map[string]bool, []byte) error
	err       error
}

func (events *proofEventAccumulator) readDelta(r *store.Reader) (map[string]bool, int64, error) {
	var hasEvents bool
	if err := r.QueryRow(`SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'events')`).Scan(&hasEvents); err != nil {
		return nil, 0, fmt.Errorf("dirgc: checking proof event table: %w", err)
	}
	if !hasEvents {
		return nil, events.watermark, nil
	}
	var watermark int64
	if err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&watermark); err != nil {
		return nil, 0, fmt.Errorf("dirgc: reading proof event watermark: %w", err)
	}
	if watermark == events.watermark {
		return nil, watermark, nil
	}
	rows, err := r.Query(`SELECT payload FROM events WHERE kind IN ('item.verdict', 'gate.verdict', 'drain.gate-verdict') AND seq > ?`, events.watermark)
	if err != nil {
		return nil, 0, fmt.Errorf("dirgc: querying proof events: %w", err)
	}
	defer rows.Close()
	decode := events.decode
	if decode == nil {
		decode = addProofPayloadRefs
	}
	delta := map[string]bool{}
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			return nil, 0, fmt.Errorf("dirgc: reading proof event: %w", err)
		}
		if err := decode(delta, payload); err != nil {
			return nil, 0, fmt.Errorf("dirgc: decoding proof event: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("dirgc: reading proof events: %w", err)
	}
	return delta, watermark, nil
}

func (snap *storeSnapshot) artifactPathProtected(path string) bool {
	return snap.proofEvents.paths.contains(path) || snap.mutableProofPaths.contains(path)
}

type protectedPathIndex struct {
	exact             map[string]bool
	absoluteRefs      map[string]bool
	absoluteAncestors map[string]bool
	relative          relativePathNode
}

type relativePathNode struct {
	children map[string]*relativePathNode
	end      bool
}

func (index *protectedPathIndex) addAll(refs map[string]bool) {
	if len(refs) == 0 {
		return
	}
	if index.exact == nil {
		index.exact = make(map[string]bool, len(refs))
		index.absoluteRefs = map[string]bool{}
		index.absoluteAncestors = map[string]bool{}
	}
	for ref := range refs {
		if index.exact[ref] {
			continue
		}
		index.exact[ref] = true
		if filepath.IsAbs(ref) {
			path := filepath.Clean(ref)
			index.absoluteRefs[path] = true
			for parent := filepath.Dir(path); parent != path; path, parent = parent, filepath.Dir(parent) {
				if index.absoluteAncestors[parent] {
					break
				}
				index.absoluteAncestors[parent] = true
			}
			continue
		}
		node := &index.relative
		for _, part := range splitPathComponents(ref) {
			if node.children == nil {
				node.children = map[string]*relativePathNode{}
			}
			if node.children[part] == nil {
				node.children[part] = &relativePathNode{}
			}
			node = node.children[part]
		}
		node.end = true
	}
}

func (index *protectedPathIndex) contains(path string) bool {
	if len(index.exact) == 0 {
		return false
	}
	path = filepath.Clean(path)
	if index.exact[path] || index.absoluteAncestors[path] {
		return true
	}
	if filepath.IsAbs(path) && len(index.absoluteRefs) != 0 {
		for child, parent := path, filepath.Dir(path); parent != child; child, parent = parent, filepath.Dir(parent) {
			if index.absoluteRefs[parent] {
				return true
			}
		}
	}
	if len(index.relative.children) != 0 {
		parts := splitPathComponents(path)
		// A relative reference can start at any component. Either it or
		// the candidate's remaining components may be the shorter prefix.
		for start := range parts {
			node := &index.relative
			for i := start; i < len(parts); i++ {
				node = node.children[parts[i]]
				if node == nil {
					break
				}
				if node.end || i == len(parts)-1 {
					return true
				}
			}
		}
	}
	return false
}

func splitPathComponents(path string) []string {
	parts := strings.Split(filepath.Clean(path), string(filepath.Separator))
	out := parts[:0]
	for _, part := range parts {
		if part != "" && part != "." {
			out = append(out, part)
		}
	}
	return out
}

func pruneTerminalItemArtifacts(
	ctx context.Context,
	pending PendingCheckoutReader,
	laneRoot, laneID string,
	cutoff time.Time,
	snap *storeSnapshot,
	opts Options,
	rep *Report,
	prunedTotal *int,
	withinBudget func() bool,
) error {
	laneDir := filepath.Join(laneRoot, laneID)
	if snap.terminalItems[laneID] == "" || snap.activeLanes[laneID] || snap.activeItems[laneID] {
		return nil
	}
	candidates, err := terminalArtifactCandidates(laneDir, laneID, cutoff, opts.Now, &rep.NextExpiry)
	if err != nil || len(candidates) == 0 {
		return err
	}

	if !opts.DryRun {
		unlock, acquired, err := lanelock.TryCollect(laneRoot, laneID)
		if err != nil {
			return err
		}
		if !acquired {
			rep.Skipped = append(rep.Skipped, Entry{Kind: "lane", Name: laneID, Path: laneDir, Reason: "lane-busy"})
			return nil
		}
		defer unlock()
		fresh, err := snap.proofEvents.readStoreSnapshot(ctx, pending, opts.Store, nil, nil, laneID)
		if err != nil {
			return err
		}
		if fresh.activeLanes[laneID] || fresh.activeItems[laneID] || fresh.terminalItems[laneID] == "" {
			rep.Skipped = append(rep.Skipped, Entry{Kind: "lane", Name: laneID, Path: laneDir, Reason: "active-item"})
			return nil
		}
		snap = fresh
	}
	if opts.HasLiveProcess != nil && opts.HasLiveProcess(laneDir) {
		rep.Skipped = append(rep.Skipped, Entry{Kind: "lane", Name: laneID, Path: laneDir, Reason: "live-process"})
		return nil
	}

	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !withinBudget() {
			rep.DeferredCount++
			continue
		}
		entry := candidate.entry
		if snap.artifactPathProtected(entry.Path) {
			rep.Skipped = append(rep.Skipped, Entry{Kind: "artifact", Name: entry.Name, Path: entry.Path, Reason: "proof-referenced", Bytes: entry.Bytes, ModTime: entry.ModTime})
			continue
		}
		info, err := os.Lstat(entry.Path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			rep.Errors = append(rep.Errors, err.Error())
			continue
		}
		if info.ModTime().UTC().After(cutoff) {
			continue
		}
		if !opts.DryRun {
			batch, err := scratchclean.StageRemoval(laneRoot, entry.Path)
			if errors.Is(err, syscall.EXDEV) {
				err = scratchclean.RemoveAllForce(entry.Path)
				batch = ""
			}
			if err != nil {
				rep.Errors = append(rep.Errors, err.Error())
				continue
			}
			if batch != "" {
				if opts.AsyncRemove != nil {
					opts.AsyncRemove(laneRoot, batch)
				} else if err := scratchclean.RemoveAllForce(batch); err != nil {
					rep.Errors = append(rep.Errors, err.Error())
					continue
				}
			}
		}
		*prunedTotal++
		rep.FreedBytes += entry.Bytes
		rep.PrunedArtifacts = append(rep.PrunedArtifacts, entry)
	}
	return nil
}

func terminalArtifactCandidates(laneDir, laneID string, cutoff, now time.Time, nextExpiry *time.Time) ([]terminalArtifactCandidate, error) {
	var out []terminalArtifactCandidate
	add := func(path string) error {
		info, err := os.Lstat(path)
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return nil
		}
		if info.ModTime().After(cutoff) {
			noteNextExpiry(nextExpiry, now.Add(info.ModTime().Sub(cutoff)))
			return nil
		}
		rel, err := filepath.Rel(laneDir, path)
		if err != nil {
			return err
		}
		out = append(out, terminalArtifactCandidate{entry: Entry{
			Kind: "artifact", Name: laneID + ":" + rel, Path: path,
			Reason: "expired-terminal-artifact", Bytes: dirBytes(path), ModTime: info.ModTime().UTC(),
		}})
		return nil
	}
	entries, err := os.ReadDir(laneDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, entry := range entries {
		name := entry.Name()
		path := filepath.Join(laneDir, name)
		if entry.IsDir() {
			switch name {
			case "scratch", "durable":
				children, err := os.ReadDir(path)
				if err != nil {
					return nil, err
				}
				for _, child := range children {
					if child.IsDir() && !strings.HasPrefix(child.Name(), ".") {
						if err := add(filepath.Join(path, child.Name())); err != nil {
							return nil, err
						}
					}
				}
			case "artifacts", "outputs", "transcripts":
				if err := add(path); err != nil {
					return nil, err
				}
			case "nodes":
				nodes, err := os.ReadDir(path)
				if err != nil {
					return nil, err
				}
				for _, node := range nodes {
					if !node.IsDir() || strings.HasPrefix(node.Name(), ".") {
						continue
					}
					nodeDir := filepath.Join(path, node.Name())
					nodeEntries, err := os.ReadDir(nodeDir)
					if err != nil {
						return nil, err
					}
					for _, nodeEntry := range nodeEntries {
						childPath := filepath.Join(nodeDir, nodeEntry.Name())
						if nodeEntry.IsDir() {
							switch nodeEntry.Name() {
							case "scratch", "durable":
								children, err := os.ReadDir(childPath)
								if err != nil {
									return nil, err
								}
								for _, child := range children {
									if child.IsDir() && !strings.HasPrefix(child.Name(), ".") {
										if err := add(filepath.Join(childPath, child.Name())); err != nil {
											return nil, err
										}
									}
								}
							case "artifacts", "outputs", "transcripts":
								if err := add(childPath); err != nil {
									return nil, err
								}
							}
						} else if isTerminalArtifactFile(nodeEntry.Name()) {
							if err := add(childPath); err != nil {
								return nil, err
							}
						}
					}
				}
			}
		} else if isTerminalArtifactFile(name) {
			if err := add(path); err != nil {
				return nil, err
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].entry.ModTime.Equal(out[j].entry.ModTime) {
			return out[i].entry.ModTime.Before(out[j].entry.ModTime)
		}
		return out[i].entry.Name < out[j].entry.Name
	})
	return out, nil
}

func isTerminalArtifactFile(name string) bool {
	return (strings.HasPrefix(name, "run-") && (strings.HasSuffix(name, ".log") || strings.HasSuffix(name, ".jsonl") || strings.HasSuffix(name, ".transcript"))) ||
		strings.HasSuffix(name, ".report.md") || name == "brief.md"
}
