package contextdag

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/store"
)

const (
	// DefaultCacheDir is the repo-relative Tier-2 local context cache directory.
	DefaultCacheDir = ".tillr/context-cache"

	nodesSubdir   = "nodes"
	objectsSubdir = "objects"
)

// Snapshot is one cached context node output stored in the Tier-2 local cache.
type Snapshot struct {
	NodeID        string            `json:"node_id"`
	Params        map[string]string `json:"params,omitempty"`
	ParamsHash    string            `json:"params_hash,omitempty"`
	BaseSHA       string            `json:"base_sha"`
	BaseEventSeq  int64             `json:"base_event_seq"`
	WatchPaths    []string          `json:"watch_paths"`
	DepHashes     map[string]string `json:"dep_hashes,omitempty"`
	CreatedAt     time.Time         `json:"created_at"`
	ContentSHA256 string            `json:"content_sha256"`
	Body          string            `json:"-"`
}

// StalenessOptions supplies the DAG and store state at the requested head.
type StalenessOptions struct {
	// Upstream contains the current snapshots keyed by this node's direct
	// depends_on IDs; it does not contain transitive dependencies.
	Upstream map[string]Snapshot
	// RelevantEventKinds overrides the default SQL LIKE patterns used to find
	// mutations of the item and alert-episode state read by ops:open-defects.
	RelevantEventKinds []string
	StorePath          string
	HeadEventSeq       int64
}

// StalenessResult describes whether a cached snapshot is stale relative to headSHA.
type StalenessResult struct {
	Stale        bool
	ChangedFiles []string
	Reason       string
}

// Store manages content-addressed context snapshots under .tillr/context-cache/
// and reads .tillr/state.db read-only for staleness checks. It never writes state.db.
type Store struct {
	repoRoot string
	cacheDir string
}

// NewStore creates a Store rooted at repoRoot using DefaultCacheDir (.tillr/context-cache).
func NewStore(repoRoot string) *Store {
	return &Store{
		repoRoot: repoRoot,
		cacheDir: filepath.Join(repoRoot, DefaultCacheDir),
	}
}

// NewStoreAt creates a Store with an explicit cache directory.
func NewStoreAt(repoRoot, cacheDir string) *Store {
	return &Store{
		repoRoot: repoRoot,
		cacheDir: cacheDir,
	}
}

// CacheDir returns the root directory of the local context cache.
func (s *Store) CacheDir() string {
	return s.cacheDir
}

// Put writes a snapshot atomically to the Tier-2 cache.
// ContentSHA256 and CreatedAt are populated if empty.
func (s *Store) Put(snap Snapshot) (Snapshot, error) {
	if strings.TrimSpace(snap.NodeID) == "" {
		return Snapshot{}, errors.New("contextdag: node_id is required")
	}

	sum := sha256Hex([]byte(snap.Body))
	if snap.ContentSHA256 == "" {
		snap.ContentSHA256 = sum
	} else if snap.ContentSHA256 != sum {
		return Snapshot{}, fmt.Errorf("contextdag: content_sha256 mismatch: got %s, want %s", snap.ContentSHA256, sum)
	}
	if snap.CreatedAt.IsZero() {
		snap.CreatedAt = time.Now().UTC()
	}
	if snap.WatchPaths == nil {
		snap.WatchPaths = []string{}
	}

	// Write the content-addressed body before the node pointer so concurrent
	// readers never observe a node metadata file pointing to a missing object.
	objPath := s.objectPath(snap.ContentSHA256)
	if err := atomicWriteFile(objPath, []byte(snap.Body), 0o644); err != nil {
		return Snapshot{}, fmt.Errorf("contextdag: write object: %w", err)
	}

	metaBytes, err := json.MarshalIndent(snap, "", "  ")
	if err != nil {
		return Snapshot{}, fmt.Errorf("contextdag: marshal snapshot: %w", err)
	}
	metaBytes = append(metaBytes, '\n')

	nodePath := s.nodePath(snap.NodeID, snap.ParamsHash)
	if err := atomicWriteFile(nodePath, metaBytes, 0o644); err != nil {
		return Snapshot{}, fmt.Errorf("contextdag: write node: %w", err)
	}

	return snap, nil
}

// Get reads the cached snapshot for (nodeID, paramsHash).
// Returns (Snapshot{}, false, nil) on cache miss.
func (s *Store) Get(nodeID, paramsHash string) (Snapshot, bool, error) {
	if strings.TrimSpace(nodeID) == "" {
		return Snapshot{}, false, errors.New("contextdag: node_id is required")
	}

	nodePath := s.nodePath(nodeID, paramsHash)
	metaBytes, err := os.ReadFile(nodePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Snapshot{}, false, nil
		}
		return Snapshot{}, false, fmt.Errorf("contextdag: read node: %w", err)
	}

	var snap Snapshot
	if err := json.Unmarshal(metaBytes, &snap); err != nil {
		return Snapshot{}, false, fmt.Errorf("contextdag: decode node: %w", err)
	}

	objPath := s.objectPath(snap.ContentSHA256)
	bodyBytes, err := os.ReadFile(objPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Snapshot{}, false, nil
		}
		return Snapshot{}, false, fmt.Errorf("contextdag: read object: %w", err)
	}

	if got := sha256Hex(bodyBytes); got != snap.ContentSHA256 {
		return Snapshot{}, false, fmt.Errorf("contextdag: corrupt object %s: sha256 %s != %s", snap.ContentSHA256, got, snap.ContentSHA256)
	}
	snap.Body = string(bodyBytes)
	return snap, true, nil
}

// CheckStaleness checks upstream hashes, store events and watched git paths at headSHA.
func (s *Store) CheckStaleness(ctx context.Context, snap Snapshot, headSHA string, options ...StalenessOptions) (StalenessResult, error) {
	var opts StalenessOptions
	if len(options) > 0 {
		opts = options[0]
	}
	if strings.TrimSpace(snap.BaseSHA) == "" || strings.TrimSpace(headSHA) == "" {
		return StalenessResult{Stale: true, Reason: "missing_sha"}, nil
	}
	for id, hash := range snap.DepHashes {
		upstream, ok := opts.Upstream[id]
		if !ok || strings.TrimSpace(hash) == "" || strings.TrimSpace(upstream.ContentSHA256) == "" || upstream.ContentSHA256 != hash {
			return StalenessResult{Stale: true, Reason: "dep_hash_mismatch"}, nil
		}
	}
	for id := range opts.Upstream {
		if _, ok := snap.DepHashes[id]; !ok {
			return StalenessResult{Stale: true, Reason: "dep_hash_mismatch"}, nil
		}
	}
	if snap.NodeID == LeafOpenDefects {
		storePath := opts.StorePath
		if storePath == "" {
			storePath = filepath.Join(s.repoRoot, ".tillr", "state.db")
		}
		changed, err := storeEventAfter(ctx, storePath, snap.BaseEventSeq, opts.HeadEventSeq, opts.RelevantEventKinds)
		if err != nil {
			return StalenessResult{Stale: true, Reason: "store_event_error"}, err
		}
		if changed {
			return StalenessResult{Stale: true, Reason: "store_event"}, nil
		}
	}
	if snap.BaseSHA == headSHA {
		return StalenessResult{Stale: false, Reason: "same_sha"}, nil
	}
	if len(snap.WatchPaths) == 0 {
		return StalenessResult{Stale: false, Reason: "no_watch_paths"}, nil
	}

	changed, err := diffNameOnly(ctx, s.repoRoot, snap.BaseSHA, headSHA)
	if err != nil {
		return StalenessResult{Stale: true, Reason: "git_diff_error"}, err
	}

	var matched []string
	for _, f := range changed {
		if MatchesWatchPaths(f, snap.WatchPaths) {
			matched = append(matched, f)
		}
	}
	if len(matched) > 0 {
		return StalenessResult{
			Stale:        true,
			ChangedFiles: matched,
			Reason:       "watched_paths_changed",
		}, nil
	}
	return StalenessResult{Stale: false, Reason: "fresh"}, nil
}

func storeEventAfter(ctx context.Context, storePath string, baseSeq, headSeq int64, relevantKinds []string) (bool, error) {
	if _, err := os.Stat(storePath); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("contextdag: stat store: %w", err)
	}
	db, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return false, fmt.Errorf("contextdag: open store: %w", err)
	}
	defer func() { _ = db.Close() }()
	changed := false
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		if !tableExists(r, "events") {
			return nil
		}
		if headSeq <= 0 {
			if err := r.QueryRow(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&headSeq); err != nil {
				return err
			}
		}
		if len(relevantKinds) == 0 {
			relevantKinds = []string{"item.%", "watch.alert.%"}
		}
		marks := make([]string, len(relevantKinds))
		args := []any{baseSeq, headSeq}
		for i, kind := range relevantKinds {
			marks[i] = "kind LIKE ?"
			args = append(args, kind)
		}
		return r.QueryRow(`SELECT EXISTS(SELECT 1 FROM events WHERE seq > ? AND seq <= ? AND (`+strings.Join(marks, " OR ")+`))`, args...).Scan(&changed)
	})
	if err != nil {
		return false, fmt.Errorf("contextdag: query store events: %w", err)
	}
	return changed, nil
}

// MatchesWatchPaths reports whether file matches any pattern in watchPaths.
// Patterns may be exact repo-relative paths, directory prefixes, or globs (including **).
func MatchesWatchPaths(file string, watchPaths []string) bool {
	cleanFile := cleanRepoPath(file)
	if cleanFile == "" {
		return false
	}
	for _, pat := range watchPaths {
		if matchWatchPattern(cleanFile, pat) {
			return true
		}
	}
	return false
}

func matchWatchPattern(cleanFile, rawPattern string) bool {
	isDir := strings.HasSuffix(strings.TrimSpace(rawPattern), "/")
	cleanPat := cleanRepoPath(rawPattern)
	if cleanPat == "" {
		return false
	}
	if cleanPat == "." || cleanPat == "**" {
		return true
	}
	if isDir {
		return cleanFile == cleanPat || strings.HasPrefix(cleanFile, cleanPat+"/")
	}
	if strings.HasSuffix(cleanPat, "/**") {
		prefix := strings.TrimSuffix(cleanPat, "/**")
		if prefix == "" {
			return true
		}
		return cleanFile == prefix || strings.HasPrefix(cleanFile, prefix+"/")
	}
	if !strings.ContainsAny(cleanPat, "*?[") {
		return cleanFile == cleanPat || strings.HasPrefix(cleanFile, cleanPat+"/")
	}
	if strings.Contains(cleanPat, "**") {
		return matchGlobSegments(strings.Split(cleanPat, "/"), strings.Split(cleanFile, "/"))
	}
	ok, err := path.Match(cleanPat, cleanFile)
	return err == nil && ok
}

func matchGlobSegments(patSegs, fileSegs []string) bool {
	if len(patSegs) == 0 {
		return len(fileSegs) == 0
	}
	if patSegs[0] == "**" {
		for i := 0; i <= len(fileSegs); i++ {
			if matchGlobSegments(patSegs[1:], fileSegs[i:]) {
				return true
			}
		}
		return false
	}
	if len(fileSegs) == 0 {
		return false
	}
	ok, err := path.Match(patSegs[0], fileSegs[0])
	if err != nil || !ok {
		return false
	}
	return matchGlobSegments(patSegs[1:], fileSegs[1:])
}

func cleanRepoPath(p string) string {
	p = strings.TrimSpace(filepath.ToSlash(p))
	p = strings.TrimPrefix(p, "./")
	p = strings.TrimSuffix(p, "/")
	if p == "" {
		return ""
	}
	return path.Clean(p)
}

func diffNameOnly(ctx context.Context, repoRoot, baseSHA, headSHA string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git", "-C", repoRoot, "diff", "--name-only", baseSHA+".."+headSHA)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("git diff --name-only %s..%s: %w (%s)", baseSHA, headSHA, err, strings.TrimSpace(stderr.String()))
	}

	var files []string
	for _, line := range strings.Split(stdout.String(), "\n") {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\r"))
		if trimmed != "" {
			files = append(files, trimmed)
		}
	}
	return files, nil
}

func (s *Store) nodePath(nodeID, paramsHash string) string {
	return filepath.Join(s.cacheDir, nodesSubdir, nodeKey(nodeID, paramsHash)+".json")
}

func (s *Store) objectPath(contentSHA256 string) string {
	return filepath.Join(s.cacheDir, objectsSubdir, contentSHA256+".blob")
}

func nodeKey(nodeID, paramsHash string) string {
	keyInput := nodeID + "\x00" + paramsHash
	h := sha256Hex([]byte(keyInput))[:16]

	var b strings.Builder
	for _, r := range nodeID {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	prefix := b.String()
	if len(prefix) > 40 {
		prefix = prefix[:40]
	}
	if prefix == "" {
		prefix = "node"
	}
	return prefix + "-" + h
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func atomicWriteFile(targetPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	tmp, err := os.CreateTemp(dir, ".tmp-*")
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
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, targetPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}
