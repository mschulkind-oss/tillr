// Package siblings finds the other tillr programs that were built and delivered with the one
// that is running.
//
// A tillr binary that needs `tillr-drain`, `tillr-gate` and the rest used to look each up on
// PATH by bare name. A shell whose PATH held a stale copy ahead of the fresh build then ran
// the stale program, and a bundle directory missing one program silently fell through to
// whatever PATH held. Resolve closes both: the program beside the running executable wins,
// and an incomplete bundle is refused instead of mixed with PATH.
package siblings

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"

	"github.com/mschulkind-oss/tillr/record"
)

const (
	// SchemaStage is the directory prefix of a staged schema-roll companion directory, which
	// holds the next build's siblings beside the live executable until the running image
	// has migrated the store.
	SchemaStage = ".tillr-schema-roll-"

	deletedSuffix = " (deleted)"
)

// Error is a refusal to resolve a sibling. Code is the exit code the caller answers with:
// always record.ExitExternal, because the invocation was well formed and a program is
// missing.
type Error struct {
	Code int
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

// Resolve returns the path of the program target for the process whose executable is selfExe.
// The order is:
//
//  1. explicit, when set and different from the bare default name target: a path is used as
//     given and another bare name is looked up with lookPath;
//  2. the staged `<dir>/.tillr-schema-roll-<digest of selfExe>/<target>` companion, when that
//     directory exists;
//  3. `<dir>/<target>`;
//  4. `<dir>/<target>-<64 hex>` when selfExe is a pack launcher's `<name>-<64 hex>` cache file;
//  5. lookPath(target), unless selfExe is a plain tillr program in a bundle directory that
//     holds other plain tillr programs: that is a partial bundle and is refused with a
//     *Error naming `<dir>/<target>`.
//
// dir is the directory of selfExe after a trailing " (deleted)" (what Linux appends to the
// path of a replaced running executable) is dropped and symlinks are followed. A lone
// standalone or `*.test` binary has no bundle and resolves through lookPath.
func ResolveExecutable(selfExe, canonicalName string, lookPath func(string) (string, error)) (string, error) {
	return Resolve("", selfExe, canonicalName, lookPath)
}

func Resolve(explicit, selfExe, target string, lookPath func(string) (string, error)) (string, error) {
	if explicit != "" && explicit != target {
		if strings.ContainsRune(explicit, filepath.Separator) {
			return explicit, nil
		}
		return lookPath(explicit)
	}
	if selfExe == "" {
		return lookPath(target)
	}
	deleted := strings.HasSuffix(selfExe, deletedSuffix)
	exe := strings.TrimSuffix(selfExe, deletedSuffix)
	origDir, origBase := filepath.Dir(exe), filepath.Base(exe)
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	dir, base := filepath.Dir(exe), filepath.Base(exe)

	if isBackupExecutable(base) {
		if plain := filepath.Join(dir, target); executableFile(plain) {
			return plain, nil
		}
	}
	if hasStagedCandidate(dir, target) {
		if digest := selfDigest(exe, deleted); digest != "" {
			staged := filepath.Join(dir, SchemaStage+digest, target)
			if executableFile(staged) {
				return staged, nil
			}
		}
	}
	if plain := filepath.Join(dir, target); executableFile(plain) {
		return plain, nil
	}
	lazy := LazyDigest(base)
	if lazy != "" {
		if cached := filepath.Join(dir, target+"-"+lazy); executableFile(cached) {
			return cached, nil
		}
	}
	if cur := currentDigest(base); cur != "" {
		if cached := filepath.Join(dir, "current-"+target+"-"+cur); executableFile(cached) {
			return cached, nil
		}
	}
	if cur := currentDigest(origBase); cur != "" {
		if cached := filepath.Join(origDir, "current-"+target+"-"+cur); executableFile(cached) {
			return cached, nil
		}
	}
	if lazy == "" && plainTillr(base) && hasOtherPlainTillr(dir, base) {
		return "", &Error{Code: record.ExitExternal, Msg: fmt.Sprintf(
			"%s is missing: %s sits in a bundle directory with other tillr programs, so it will not fall back to PATH; install the whole bundle or the missing program beside it",
			filepath.Join(dir, target), base)}
	}
	return lookPath(target)
}

// LazyDigest is the 64-hex source digest in a pack launcher's `<program>-<digest>` cache
// file name, or "" for any other name.
func isBackupExecutable(base string) bool {
	return strings.HasPrefix(base, ".tillr-") && strings.Contains(base, ".backup-")
}

func LazyDigest(base string) string {
	i := strings.LastIndexByte(base, '-')
	if i < 0 {
		return ""
	}
	suffix := base[i+1:]
	if len(suffix) != sha256.Size*2 {
		return ""
	}
	for _, r := range suffix {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return ""
		}
	}
	return suffix
}

// currentDigest is the hex root-key suffix in a pack launcher's `current-<program>-<digest>`
// cache file or symlink name, or "" for any other name.
func currentDigest(base string) string {
	if !strings.HasPrefix(base, "current-") {
		return ""
	}
	i := strings.LastIndexByte(base, '-')
	if i < 0 {
		return ""
	}
	suffix := base[i+1:]
	if len(suffix) < 8 || len(suffix) > sha256.Size*2 {
		return ""
	}
	for _, r := range suffix {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return ""
		}
	}
	return suffix
}

// plainTillr reports whether base names a `tillr` or `tillr-*` program that is neither a
// lazy launcher cache file nor a `go test` binary.
func plainTillr(base string) bool {
	if base != "tillr" && !strings.HasPrefix(base, "tillr-") {
		return false
	}
	return !strings.HasSuffix(base, ".test") && LazyDigest(base) == ""
}

func hasOtherPlainTillr(dir, self string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Name() == self || !plainTillr(e.Name()) {
			continue
		}
		if executableFile(filepath.Join(dir, e.Name())) {
			return true
		}
	}
	return false
}

// hasStagedCandidate reports whether dir may hold a staged schema-roll companion for target.
// Skipping selfDigest when no staged directory for target exists avoids reading and hashing
// the running executable on every startup or short-lived CLI invocation.
func hasStagedCandidate(dir, target string) bool {
	f, err := os.Open(dir)
	if err != nil {
		// If dir is execute-only (searchable but not readable), fall back to checking selfDigest.
		return true
	}
	names, err := f.Readdirnames(-1)
	f.Close()
	if err != nil {
		return true
	}
	for _, name := range names {
		if strings.HasPrefix(name, SchemaStage) && executableFile(filepath.Join(dir, name, target)) {
			return true
		}
	}
	return false
}

type digestCacheKey struct {
	path    string
	size    int64
	modTime int64
	dev     uint64
	ino     uint64
}

const maxDigestCacheEntries = 64

var (
	digestCacheMu   sync.Mutex
	digestCache     = make(map[digestCacheKey]string)
	deletedSelfOnce sync.Once
	deletedSelfSum  string
	fileDigestCalls atomic.Int64
)

// selfDigest is the SHA-256 of the running image, which names its staged schema-roll
// directory. A replaced executable can no longer be read by path, so the process's own image
// stands in for it. Results are cached in-process by file stat identity (or process-wide for
// /proc/self/exe) so resolving multiple siblings does not re-hash the binary.
func selfDigest(exe string, deleted bool) string {
	if deleted {
		deletedSelfOnce.Do(func() {
			if d, err := fileDigest("/proc/self/exe"); err == nil {
				deletedSelfSum = d
			}
		})
		return deletedSelfSum
	}
	info, err := os.Stat(exe)
	if err != nil {
		return ""
	}
	key := digestCacheKey{
		path:    exe,
		size:    info.Size(),
		modTime: info.ModTime().UnixNano(),
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		key.dev = uint64(st.Dev)
		key.ino = uint64(st.Ino)
	}
	digestCacheMu.Lock()
	if d, ok := digestCache[key]; ok {
		digestCacheMu.Unlock()
		return d
	}
	digestCacheMu.Unlock()

	d, err := fileDigest(exe)
	if err != nil {
		return ""
	}
	digestCacheMu.Lock()
	if len(digestCache) >= maxDigestCacheEntries {
		clear(digestCache)
	}
	digestCache[key] = d
	digestCacheMu.Unlock()
	return d
}

func fileDigest(path string) (string, error) {
	fileDigestCalls.Add(1)
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func executableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}
