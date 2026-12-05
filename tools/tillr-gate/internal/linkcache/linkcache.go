// Package linkcache implements the `-toolexec` link-cache wrapper used by `tillr-gate`
// (`shards` and `go-affected`) to deduplicate multi-shard `cmd/link` actions by `-buildid`.
package linkcache

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	// Flag is the internal `-toolexec` subcommand flag used by `tillr-gate shards --link-cache`.
	Flag = "--link-cache"

	// DirEnv names the directory holding cached linked test binaries for one package.
	DirEnv = "TILLR_GATE_LINK_CACHE_DIR"

	// CopyOnHitEnv, when set to "1", copies cached binaries instead of hardlinking
	// so concurrent `go test` processes updating build IDs never hit ETXTBSY.
	CopyOnHitEnv = "TILLR_GATE_LINK_CACHE_COPY"
)

// QuotedCommand returns the `-toolexec` command string invoking `<exePath> shards --link-cache`.
func QuotedCommand(exePath string) string {
	if strings.ContainsAny(exePath, " \t\n\"'\\") {
		escaped := strings.ReplaceAll(exePath, `\`, `\\`)
		escaped = strings.ReplaceAll(escaped, `"`, `\"`)
		return `"` + escaped + `" shards ` + Flag
	}
	return exePath + " shards " + Flag
}

// Main implements `tillr-gate shards --link-cache <tool> [args...]` as a Go
// `-toolexec` wrapper. Non-link tools and `link` invocations without both `-o` and `-buildid`
// pass straight through. Matching `link` invocations synchronize on `<cacheDir>/<sha256(buildid)>.lock`,
// hardlinking the cached binary into `-o` on hit or running `link` and populating the cache on miss.
func Main(args []string) int {
	if len(args) == 0 {
		return 2
	}
	tool := args[0]
	cacheDir := os.Getenv(DirEnv)
	base := strings.TrimSuffix(filepath.Base(tool), ".exe")
	if cacheDir == "" || base != "link" {
		return execToolDirect(tool, args)
	}

	var outPath, buildID string
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-o" && i+1 < len(args):
			outPath = args[i+1]
			i++
		case strings.HasPrefix(a, "-o="):
			outPath = strings.TrimPrefix(a, "-o=")
		case a == "-buildid" && i+1 < len(args):
			buildID = args[i+1]
			i++
		case strings.HasPrefix(a, "-buildid="):
			buildID = strings.TrimPrefix(a, "-buildid=")
		}
	}
	if outPath == "" || buildID == "" {
		return execToolDirect(tool, args)
	}

	sum := sha256.Sum256([]byte(buildID))
	key := hex.EncodeToString(sum[:])
	cacheBin := filepath.Join(cacheDir, key)
	lockPath := cacheBin + ".lock"

	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		return execToolDirect(tool, args)
	}
	lockFD, err := syscall.Open(lockPath, syscall.O_CREAT|syscall.O_RDWR, 0o600)
	if err != nil {
		return execToolDirect(tool, args)
	}
	defer func() {
		_ = syscall.Flock(lockFD, syscall.LOCK_UN)
		_ = syscall.Close(lockFD)
	}()
	if err := syscall.Flock(lockFD, syscall.LOCK_EX); err != nil {
		return execToolDirect(tool, args)
	}

	if fi, err := os.Stat(cacheBin); err == nil && fi.Mode().IsRegular() {
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err == nil {
			_ = os.Remove(outPath)
			if os.Getenv(CopyOnHitEnv) == "1" {
				if copyFile(cacheBin, outPath) == nil {
					return 0
				}
			} else if os.Link(cacheBin, outPath) == nil || copyFile(cacheBin, outPath) == nil {
				return 0
			}
		}
	}

	cmd := exec.Command(tool, args[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return exitCodeFromErr(err)
	}

	tmpCache := fmt.Sprintf("%s.tmp.%d", cacheBin, os.Getpid())
	_ = os.Remove(tmpCache)
	if os.Getenv(CopyOnHitEnv) == "1" {
		if copyFile(outPath, tmpCache) != nil {
			_ = os.Remove(tmpCache)
			return 0
		}
	} else if os.Link(outPath, tmpCache) != nil {
		if copyFile(outPath, tmpCache) != nil {
			_ = os.Remove(tmpCache)
			return 0
		}
	}
	if os.Rename(tmpCache, cacheBin) != nil {
		_ = os.Remove(tmpCache)
	}
	return 0
}

func execToolDirect(tool string, args []string) int {
	_ = syscall.Exec(tool, args, os.Environ())
	cmd := exec.Command(tool, args[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return exitCodeFromErr(err)
	}
	return 0
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = os.Remove(dst)
		return err
	}
	return out.Close()
}

func exitCodeFromErr(err error) int {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		return ee.ExitCode()
	}
	return 1
}
