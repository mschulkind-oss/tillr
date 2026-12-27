package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
)

// buildEntry is one line of the tillr-build telemetry log.
type buildEntry struct {
	TS            string `json:"ts"`
	Binary        string `json:"binary"`
	ModuleTreeSHA string `json:"module_tree_sha"`
	CommitSHA     string `json:"commit_sha"`
	ProofHash     string `json:"proof_hash"`
	CgoEnabled    bool   `json:"cgo_enabled"`
	Trimpath      bool   `json:"trimpath"`
	Result        string `json:"result"`
	DurationMS    int64  `json:"duration_ms"`
	Workspace     string `json:"workspace"`
	LaunchID      string `json:"launch_id"`
}

// buildKey is the identity a rebuild is reconciled by: the same binary from the same module tree,
// at the same green commit with the same -ldflags proof and cgo setting, should be answered by the
// cache after its first build. The green commit is part of the key because the binary embeds it
// (the buildstamp greenRevision), so a build at a new commit is a new binary, not a duplicate.
type buildKey struct {
	Binary        string
	ModuleTreeSHA string
	CommitSHA     string
	ProofHash     string
	CgoEnabled    bool
}

type duplicateRebuild struct {
	Key      buildKey
	Rebuilds int
}

type auditReport struct {
	Entries    int
	Hits       int
	Rebuilds   int
	Duplicates []duplicateRebuild
	NoTrimpath []buildEntry
}

func (r auditReport) failed() bool {
	return len(r.Duplicates) > 0 || len(r.NoTrimpath) > 0
}

// readLogFile returns no entries for a missing file. Any other unreadable or malformed line
// stops the audit, so a damaged log cannot pass as a clean history.
func readLogFile(path string) ([]buildEntry, error) {
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return readLog(file)
}

func readLog(r io.Reader) ([]buildEntry, error) {
	var entries []buildEntry
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for line := 1; scanner.Scan(); line++ {
		text := scanner.Bytes()
		if len(text) == 0 {
			continue
		}
		var entry buildEntry
		if err := json.Unmarshal(text, &entry); err != nil {
			return nil, fmt.Errorf("telemetry line %d: %w", line, err)
		}
		if entry.Result != "cache_hit" && entry.Result != "rebuilt" {
			return nil, fmt.Errorf("telemetry line %d: unknown result %q", line, entry.Result)
		}
		entries = append(entries, entry)
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

func reconcile(entries []buildEntry) auditReport {
	report := auditReport{Entries: len(entries)}
	rebuilds := make(map[buildKey]int)
	for _, entry := range entries {
		if !entry.Trimpath {
			report.NoTrimpath = append(report.NoTrimpath, entry)
		}
		if entry.Result == "cache_hit" {
			report.Hits++
			continue
		}
		report.Rebuilds++
		rebuilds[buildKey{entry.Binary, entry.ModuleTreeSHA, entry.CommitSHA, entry.ProofHash, entry.CgoEnabled}]++
	}
	for key, count := range rebuilds {
		if count > 1 {
			report.Duplicates = append(report.Duplicates, duplicateRebuild{Key: key, Rebuilds: count})
		}
	}
	sort.Slice(report.Duplicates, func(i, j int) bool {
		a, b := report.Duplicates[i].Key, report.Duplicates[j].Key
		if a.Binary != b.Binary {
			return a.Binary < b.Binary
		}
		return a.ModuleTreeSHA < b.ModuleTreeSHA
	})
	return report
}

func writeReport(w io.Writer, path string, report auditReport) {
	fmt.Fprintf(w, "tillr-build-audit: %s\n", path)
	fmt.Fprintf(w, "builds: %d (cache hits %d, rebuilds %d)\n", report.Entries, report.Hits, report.Rebuilds)
	for _, dup := range report.Duplicates {
		fmt.Fprintf(w, "duplicate rebuild: %s module_tree_sha=%s commit_sha=%s proof_hash=%s cgo_enabled=%t rebuilt %d times\n",
			dup.Key.Binary, dup.Key.ModuleTreeSHA, dup.Key.CommitSHA, dup.Key.ProofHash, dup.Key.CgoEnabled, dup.Rebuilds)
	}
	for _, entry := range report.NoTrimpath {
		fmt.Fprintf(w, "built without -trimpath: %s at %s (launch %s)\n", entry.Binary, entry.TS, entry.LaunchID)
	}
	if !report.failed() {
		fmt.Fprintln(w, "no duplicate rebuilds")
	}
}
