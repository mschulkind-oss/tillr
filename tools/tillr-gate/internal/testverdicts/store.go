package testverdicts

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-gate/internal/storage"
	"github.com/mschulkind-oss/tillr/checkresult"
)

// Format is the on-disk schema version of test-verdict entries and tombstones.
const Format = 1

const (
	ResultPass = "pass"
	ResultFail = "fail"
)

// Verdict is one content-keyed test unit pass or fail record under
// <git-common-dir>/tillr-gate/test-verdicts/.
type Verdict struct {
	Format       int      `json:"format"`
	Key          string   `json:"key"`
	Result       string   `json:"result"`
	Context      string   `json:"context,omitempty"`
	Module       string   `json:"module,omitempty"`
	Package      string   `json:"package"`
	BinaryDigest string   `json:"binary_digest,omitempty"`
	Tests        []string `json:"tests,omitempty"`
	Disabled     []string `json:"disabled,omitempty"`
	Landlock     bool     `json:"landlock,omitempty"`
	Time         string   `json:"time"`
	Commit       string   `json:"commit,omitempty"`
	Output       string   `json:"output,omitempty"`
}

// Tombstone marks a unit key forgotten at Time; any verdict written at or before
// Time is ignored without triggering a contradiction.
type Tombstone struct {
	Format int    `json:"format"`
	Key    string `json:"key"`
	Time   string `json:"time"`
}

// Store reads and writes lock-free atomic content-keyed test verdicts under
// <git-common-dir>/tillr-gate/test-verdicts/.
type Store struct {
	dir string
}

// Open resolves <git-common-dir> for root and returns the shared test-verdicts Store.
func Open(root string) (*Store, error) {
	cmd := exec.Command("git", "rev-parse", "--path-format=absolute", "--git-common-dir")
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("resolving git-common-dir for %s: %w", root, err)
	}
	common := strings.TrimSpace(string(out))
	if common == "" {
		return nil, fmt.Errorf("empty git-common-dir for %s", root)
	}
	base := storage.ResolveGateCacheRoot(common)
	_, _ = storage.MaybePruneGateCache(base)
	return &Store{dir: filepath.Join(base, "test-verdicts")}, nil
}

// OpenDir returns a Store rooted at dir.
func OpenDir(dir string) *Store {
	return &Store{dir: dir}
}

// Dir returns the store directory path.
func (s *Store) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

func validKey(key string) bool {
	if key == "" || strings.ContainsAny(key, "/\\") || strings.HasPrefix(key, ".") {
		return false
	}
	return true
}

func (s *Store) path(key, suffix string) string {
	return filepath.Join(s.dir, key+"."+suffix+".json")
}

func (s *Store) readTombstone(key string) (time.Time, error) {
	p := s.path(key, "forget")
	raw, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	var tomb Tombstone
	if err := json.Unmarshal(raw, &tomb); err != nil {
		return time.Time{}, fmt.Errorf("reading %s: %w", p, err)
	}
	if tomb.Format != Format {
		return time.Time{}, fmt.Errorf("invalid tombstone %s: format %d", p, tomb.Format)
	}
	when, err := time.Parse(time.RFC3339Nano, tomb.Time)
	if err != nil {
		return time.Time{}, fmt.Errorf("invalid time in %s: %w", p, err)
	}
	return when, nil
}

func (s *Store) readSide(key, suffix string, want checkresult.Outcome, forgot time.Time) (*Verdict, error) {
	p := s.path(key, suffix)
	raw, err := os.ReadFile(p)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var v Verdict
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, fmt.Errorf("reading %s: %w", p, err)
	}
	classified := checkresult.Classify(checkresult.Observation{
		Check:  v.Package,
		Commit: v.Commit,
		Source: checkresult.CachedRecord,
		Word:   v.Result,
	})
	if v.Format != Format || classified.Outcome != want || v.Key != key {
		return nil, fmt.Errorf("invalid verdict file %s", p)
	}
	written, err := time.Parse(time.RFC3339Nano, v.Time)
	if err != nil {
		return nil, fmt.Errorf("invalid time in %s: %w", p, err)
	}
	if !forgot.IsZero() && !written.After(forgot) {
		return nil, nil
	}
	return &v, nil
}

// Read returns the active (non-tombstoned) pass and fail records for key.
// Pass verdicts never expire on a wall-clock timer.
func (s *Store) Read(key string) (*Verdict, *Verdict, error) {
	if s == nil || !validKey(key) {
		return nil, nil, nil
	}
	forgot, err := s.readTombstone(key)
	if err != nil {
		return nil, nil, err
	}
	pass, err := s.readSide(key, ResultPass, checkresult.Pass, forgot)
	if err != nil {
		return nil, nil, err
	}
	fail, err := s.readSide(key, ResultFail, checkresult.Fail, forgot)
	if err != nil {
		return nil, nil, err
	}
	return pass, fail, nil
}

// HasReusablePass reports whether key has an active pass verdict and no active fail
// verdict (recorded failures are never reused, and a pass+fail pair is contradicted).
func (s *Store) HasReusablePass(key string) (bool, *Verdict, error) {
	pass, fail, err := s.Read(key)
	if err != nil {
		return false, nil, err
	}
	if pass == nil || fail != nil {
		return false, nil, nil
	}
	return true, pass, nil
}

// RecordPass atomically writes a passing verdict for key. It refuses to write when
// Landlock is false.
func (s *Store) RecordPass(key string, v Verdict) error {
	if s == nil {
		return nil
	}
	if !validKey(key) {
		return fmt.Errorf("invalid verdict key %q", key)
	}
	if !v.Landlock {
		return fmt.Errorf("refusing to store un-sandboxed pass verdict for %q", key)
	}
	v.Format = Format
	v.Key = key
	v.Result = ResultPass
	if v.Time == "" {
		v.Time = time.Now().UTC().Format(time.RFC3339Nano)
	}
	return publishAtomicJSON(s.path(key, ResultPass), v)
}

// RecordFail atomically writes a failing verdict for key (never reused as a cached
// result) and reports whether an active pass verdict already exists for key
// (contradiction under D-GR21).
func (s *Store) RecordFail(key string, v Verdict) (bool, error) {
	if s == nil {
		return false, nil
	}
	if !validKey(key) {
		return false, fmt.Errorf("invalid verdict key %q", key)
	}
	v.Format = Format
	v.Key = key
	v.Result = ResultFail
	if v.Time == "" {
		v.Time = time.Now().UTC().Format(time.RFC3339Nano)
	}
	if err := publishAtomicJSON(s.path(key, ResultFail), v); err != nil {
		return false, err
	}
	pass, _, err := s.Read(key)
	if err != nil {
		return false, err
	}
	return pass != nil, nil
}

// Forget writes a tombstone for key so prior pass and fail records stop counting.
func (s *Store) Forget(key string) error {
	if s == nil {
		return nil
	}
	if !validKey(key) {
		return fmt.Errorf("invalid verdict key %q", key)
	}
	tomb := Tombstone{
		Format: Format,
		Key:    key,
		Time:   time.Now().UTC().Format(time.RFC3339Nano),
	}
	return publishAtomicJSON(s.path(key, "forget"), tomb)
}

// UnitKey computes the canonical content-keyed test unit identifier from a package
// verdict digest and optional shard/subset metadata. When packageDigest is non-empty
// it already encodes the package, Go toolchain/env, files, edges, activeTests, and
// disabled selectors, so UnitKey binds the sandbox policy version on top.
func UnitKey(packageDigest, sandboxPolicyVersion string) string {
	if packageDigest == "" {
		return ""
	}
	if sandboxPolicyVersion == "" {
		sandboxPolicyVersion = "landlock-v1"
	}
	h := sha256.New()
	h.Write([]byte("unit-verdict-v1\x00"))
	h.Write([]byte(packageDigest))
	h.Write([]byte{0})
	h.Write([]byte(sandboxPolicyVersion))
	return hex.EncodeToString(h.Sum(nil))
}

// UnitKeyWithBinary computes the canonical content-keyed test unit identifier from a
// package verdict digest, an optional compiled test binary digest, and sandbox policy version.
func UnitKeyWithBinary(packageDigest, binaryDigest, sandboxPolicyVersion string) string {
	if packageDigest == "" {
		return ""
	}
	if binaryDigest == "" {
		return UnitKey(packageDigest, sandboxPolicyVersion)
	}
	if sandboxPolicyVersion == "" {
		sandboxPolicyVersion = "landlock-v1"
	}
	h := sha256.New()
	h.Write([]byte("unit-verdict-v2\x00"))
	h.Write([]byte(packageDigest))
	h.Write([]byte{0})
	h.Write([]byte(binaryDigest))
	h.Write([]byte{0})
	h.Write([]byte(sandboxPolicyVersion))
	return hex.EncodeToString(h.Sum(nil))
}

// NormalizeStrings returns a sorted, deduplicated copy of items.
func NormalizeStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, s := range items {
		if _, ok := seen[s]; !ok {
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	sort.Strings(out)
	return out
}

func publishAtomicJSON(dst string, value any) error {
	dir := filepath.Dir(dst)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".verdict-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return err
	}
	// Rebuildable cache entry: rely on atomic rename rather than per-file fsync
	// to avoid btrfs tree-log lock storms under concurrent gates.
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// ContradictedTest is one test whose pass and fail disagree on one unit key.
type ContradictedTest struct {
	Selector  string `json:"selector"`
	FirstLine string `json:"first_line,omitempty"`
	Output    string `json:"output,omitempty"`
}

// Contradiction is the outbox record a gate or replay leaves when it saw a pass and a fail
// on the identical unit key (D-GR21). The drain reads it, disables each selector in the
// tracked disabled list, files the repair and removes the record.
type Contradiction struct {
	Format int                `json:"format"`
	Key    string             `json:"key"`
	Time   string             `json:"time"`
	Tests  []ContradictedTest `json:"tests"`
}

// ContradictionSuffix is the file-name suffix of an outbox record in the store directory.
const ContradictionSuffix = "contradiction"

// PublishContradiction atomically writes the outbox record for key.
func (s *Store) PublishContradiction(key string, tests []ContradictedTest) error {
	if s == nil || len(tests) == 0 {
		return nil
	}
	if !validKey(key) {
		return fmt.Errorf("invalid verdict key %q", key)
	}
	return publishAtomicJSON(s.path(key, ContradictionSuffix), Contradiction{
		Format: Format,
		Key:    key,
		Time:   time.Now().UTC().Format(time.RFC3339Nano),
		Tests:  tests,
	})
}
