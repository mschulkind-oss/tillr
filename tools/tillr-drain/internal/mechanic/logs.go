package mechanic

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
)

const (
	// MaxLogReadBytes is the hard per-read byte cap (256 KiB) for mechanic-logs.
	MaxLogReadBytes = 262144
	// DefaultLogReadBytes is used when --max-bytes is omitted.
	DefaultLogReadBytes = 65536
)

// LogsOptions configures one read-only paged inspection by `tillr drain mechanic-logs`.
type LogsOptions struct {
	StorePath      string
	RootDir        string
	LaneRoot       string
	RunID          string
	ItemID         string
	Proof          bool
	CheckID        string
	File           string
	AfterByte      int64
	MaxBytes       int
	MaxBytesSet    bool
	MechanicRunID  string
	MechanicItemID string
}

// LogFileEntry describes one discoverable log/artifact file under the allowed roots.
type LogFileEntry struct {
	Path      string `json:"path"`
	Source    string `json:"source"`
	SizeBytes int64  `json:"size_bytes"`
}

// LogsResult is the JSON output of `tillr drain mechanic-logs`.
type LogsResult struct {
	Files     []LogFileEntry `json:"files,omitempty"`
	File      string         `json:"file,omitempty"`
	AfterByte int64          `json:"after_byte"`
	NextByte  int64          `json:"next_byte"`
	BytesRead int64          `json:"bytes_read"`
	TotalSize int64          `json:"total_size,omitempty"`
	EOF       bool           `json:"eof,omitempty"`
	Content   string         `json:"content,omitempty"`
}

type logRoot struct {
	source string
	path   string
}

// InspectLogs lists or reads paged byte ranges from allowed tillr log roots.
func InspectLogs(ctx context.Context, opts LogsOptions) (LogsResult, error) {
	if opts.MechanicRunID == "" {
		opts.MechanicRunID = os.Getenv("TILLR_RUN_ID")
	}
	if opts.MechanicItemID == "" {
		opts.MechanicItemID = os.Getenv("TILLR_ITEM_ID")
	}
	if opts.RootDir == "" {
		if opts.StorePath != "" {
			tillrDir := filepath.Dir(opts.StorePath)
			if filepath.Base(tillrDir) == ".tillr" {
				opts.RootDir = filepath.Dir(tillrDir)
			}
		}
		if opts.RootDir == "" {
			opts.RootDir = "."
		}
	}
	if opts.StorePath == "" {
		opts.StorePath = filepath.Join(opts.RootDir, ".tillr", "state.db")
	}
	if opts.LaneRoot == "" {
		opts.LaneRoot = filepath.Join(opts.RootDir, ".tillr", "lanes")
	}

	maxBytes := opts.MaxBytes
	if !opts.MaxBytesSet && maxBytes == 0 {
		maxBytes = DefaultLogReadBytes
	}

	refuse := func(reason string) error {
		_ = RecordAction(ctx, opts.StorePath, ActionPayload{
			MechanicRunID: opts.MechanicRunID,
			ItemID:        opts.MechanicItemID,
			Ability:       AbilityInspectLogs,
			Outcome:       OutcomeRefused,
			UsageInRun:    -1,
			LimitInRun:    0,
			Reason:        reason,
		})
		return drainmodel.Usagef("%s", reason)
	}

	if maxBytes <= 0 || maxBytes > MaxLogReadBytes {
		return LogsResult{}, refuse(fmt.Sprintf("--max-bytes %d must be between 1 and %d", maxBytes, MaxLogReadBytes))
	}
	if opts.AfterByte < 0 {
		return LogsResult{}, refuse(fmt.Sprintf("--after-byte %d must be >= 0", opts.AfterByte))
	}

	allowedRoots := discoverAllowedLogRoots(opts.RootDir, opts.LaneRoot)

	if opts.File != "" {
		resolved, source, err := validateLogFilePath(opts.File, opts.RootDir, allowedRoots)
		if err != nil {
			return LogsResult{}, refuse(err.Error())
		}
		res, err := readPagedLogFile(resolved, opts.AfterByte, maxBytes)
		if err != nil {
			return LogsResult{}, refuse(err.Error())
		}
		res.Files = []LogFileEntry{{Path: resolved, Source: source, SizeBytes: res.TotalSize}}
		if recErr := RecordAction(ctx, opts.StorePath, ActionPayload{
			MechanicRunID: opts.MechanicRunID,
			ItemID:        opts.MechanicItemID,
			Ability:       AbilityInspectLogs,
			Outcome:       OutcomeOK,
			UsageInRun:    -1,
			LimitInRun:    0,
			Targets:       []string{resolved},
			BytesRead:     res.BytesRead,
			Summary:       fmt.Sprintf("read %d bytes from %s", res.BytesRead, resolved),
		}); recErr != nil {
			return LogsResult{}, recErr
		}
		return res, nil
	}

	selectedRoots := filterLogRoots(allowedRoots, opts)
	entries, err := collectLogFiles(selectedRoots, opts)
	if err != nil {
		return LogsResult{}, err
	}

	res := LogsResult{
		Files:     entries,
		AfterByte: opts.AfterByte,
		NextByte:  opts.AfterByte,
	}
	var targets []string
	for _, e := range entries {
		targets = append(targets, e.Path)
	}
	if len(entries) == 1 || (opts.AfterByte > 0 && len(entries) > 0) {
		readRes, err := readPagedLogFile(entries[0].Path, opts.AfterByte, maxBytes)
		if err != nil {
			return LogsResult{}, refuse(err.Error())
		}
		res.File = readRes.File
		res.AfterByte = readRes.AfterByte
		res.NextByte = readRes.NextByte
		res.BytesRead = readRes.BytesRead
		res.TotalSize = readRes.TotalSize
		res.EOF = readRes.EOF
		res.Content = readRes.Content
		targets = []string{entries[0].Path}
	}

	if err := RecordAction(ctx, opts.StorePath, ActionPayload{
		MechanicRunID: opts.MechanicRunID,
		ItemID:        opts.MechanicItemID,
		Ability:       AbilityInspectLogs,
		Outcome:       OutcomeOK,
		UsageInRun:    -1,
		LimitInRun:    0,
		Targets:       targets,
		BytesRead:     res.BytesRead,
		Summary:       fmt.Sprintf("inspected %d log file(s), read %d bytes", len(entries), res.BytesRead),
	}); err != nil {
		return LogsResult{}, err
	}
	return res, nil
}

func discoverAllowedLogRoots(rootDir, laneRoot string) []logRoot {
	var roots []logRoot
	addIfDir := func(source, p string) {
		info, err := os.Stat(p)
		if err == nil && info.IsDir() {
			if real, err := filepath.EvalSymlinks(p); err == nil {
				p = real
			} else if abs, err := filepath.Abs(p); err == nil {
				p = abs
			}
			roots = append(roots, logRoot{source: source, path: filepath.Clean(p)})
		}
	}

	if laneEntries, err := os.ReadDir(laneRoot); err == nil {
		for _, ent := range laneEntries {
			if !ent.IsDir() {
				continue
			}
			name := ent.Name()
			if name == ".rolling" {
				addIfDir("rolling-logs", filepath.Join(laneRoot, ".rolling", "logs"))
				continue
			}
			addIfDir("lane-scratch", filepath.Join(laneRoot, name, "scratch"))
		}
	}

	loopDir := filepath.Join(rootDir, ".tillr", "loop")
	if loopEntries, err := os.ReadDir(loopDir); err == nil {
		for _, ent := range loopEntries {
			if ent.IsDir() && strings.HasPrefix(ent.Name(), "run-") {
				addIfDir("loop-run", filepath.Join(loopDir, ent.Name()))
			}
		}
	}

	addIfDir("heavy", filepath.Join(rootDir, ".tillr", "heavy"))
	return roots
}

func filterLogRoots(roots []logRoot, opts LogsOptions) []logRoot {
	hasScope := opts.Proof || opts.RunID != "" || opts.ItemID != ""
	if !hasScope {
		return roots
	}
	var out []logRoot
	for _, r := range roots {
		switch r.source {
		case "heavy", "rolling-logs":
			if opts.Proof {
				out = append(out, r)
			}
		case "loop-run":
			base := filepath.Base(r.path)
			if opts.RunID != "" && (base == opts.RunID || strings.Contains(base, opts.RunID)) {
				out = append(out, r)
				continue
			}
			if opts.ItemID != "" && strings.Contains(base, opts.ItemID) {
				out = append(out, r)
			}
		case "lane-scratch":
			laneName := filepath.Base(filepath.Dir(r.path))
			if opts.ItemID != "" && laneName == opts.ItemID {
				out = append(out, r)
				continue
			}
			if opts.RunID != "" {
				// Include lane-scratch roots; collectLogFiles will filter by RunID subpath.
				out = append(out, r)
				continue
			}
			if opts.ItemID != "" {
				// Also check if <lane-root>/<lane>/scratch/*<item-id>* exists.
				out = append(out, r)
			}
		}
	}
	return out
}

func collectLogFiles(roots []logRoot, opts LogsOptions) ([]LogFileEntry, error) {
	var entries []LogFileEntry
	seen := map[string]bool{}
	for _, r := range roots {
		err := filepath.WalkDir(r.path, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			rel, relErr := filepath.Rel(r.path, p)
			if relErr != nil {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			if r.source == "lane-scratch" {
				laneName := filepath.Base(filepath.Dir(r.path))
				if opts.RunID != "" && !strings.Contains(relSlash, opts.RunID) {
					return nil
				}
				if opts.ItemID != "" && laneName != opts.ItemID && !strings.Contains(relSlash, opts.ItemID) {
					return nil
				}
			}
			if opts.CheckID != "" && !strings.Contains(relSlash, opts.CheckID) {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return nil
			}
			if seen[p] {
				return nil
			}
			seen[p] = true
			entries = append(entries, LogFileEntry{
				Path:      p,
				Source:    r.source,
				SizeBytes: info.Size(),
			})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Path < entries[j].Path
	})
	return entries, nil
}

func validateLogFilePath(file, rootDir string, allowed []logRoot) (string, string, error) {
	cand := file
	if !filepath.IsAbs(cand) {
		cand = filepath.Join(rootDir, cand)
	}
	real, err := filepath.EvalSymlinks(cand)
	if err != nil {
		return "", "", fmt.Errorf("cannot resolve log file %q: %w", file, err)
	}
	real = filepath.Clean(real)
	info, err := os.Stat(real)
	if err != nil {
		return "", "", fmt.Errorf("cannot stat log file %q: %w", file, err)
	}
	if info.IsDir() {
		return "", "", fmt.Errorf("log path %q is a directory, not a file", file)
	}
	for _, r := range allowed {
		rel, err := filepath.Rel(r.path, real)
		if err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return real, r.source, nil
		}
	}
	return "", "", fmt.Errorf("log path %q is outside the allowed mechanic-logs roots", file)
}

func readPagedLogFile(path string, afterByte int64, maxBytes int) (LogsResult, error) {
	f, err := os.Open(path)
	if err != nil {
		return LogsResult{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return LogsResult{}, err
	}
	total := info.Size()
	if afterByte > total {
		afterByte = total
	}
	sr := io.NewSectionReader(f, afterByte, int64(maxBytes))
	buf, err := io.ReadAll(sr)
	if err != nil {
		return LogsResult{}, err
	}
	next := afterByte + int64(len(buf))
	return LogsResult{
		File:      path,
		AfterByte: afterByte,
		NextByte:  next,
		BytesRead: int64(len(buf)),
		TotalSize: total,
		EOF:       next >= total,
		Content:   string(buf),
	}, nil
}
