package scopelock

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/settings"
)

// DirName is the lock directory's name under the repository's git common directory.
const DirName = "tillr-scope-locks"

const (
	scanLockName = ".scan.lock"
	leaseSuffix  = ".lock"
)

// Lease is the JSON payload a live drain writes into its lease file.
type Lease struct {
	PID        int      `json:"pid"`
	Host       string   `json:"host"`
	DrainRoot  string   `json:"drain_root"`
	Tool       string   `json:"tool"`
	Owns       []string `json:"owns"`
	AcquiredAt string   `json:"acquired_at"`
}

// Conflict is a live lease whose owns overlap the drain asking for a lease.
type Conflict struct {
	Lease Lease
	// Mine and Theirs are the overlapping patterns of the asking drain and the lease.
	Mine, Theirs string
}

func (c *Conflict) Error() string {
	return fmt.Sprintf("scope lock conflict: tool %q in %s (pid %d) holds owns %s, which overlaps %s (owns %s)",
		c.Lease.Tool, c.Lease.DrainRoot, c.Lease.PID, c.Theirs, c.Mine, strings.Join(c.Lease.Owns, ", "))
}

// Lock is a drain's held lease. A drain with empty owns holds no lease and is unscoped.
type Lock struct {
	dir       string
	drainRoot string
	tool      string
	owns      []string
	file      *os.File
	path      string
}

// LeasePath answers the lease file a drain root and tool name hold.
func LeasePath(dir, drainRoot, tool string) string {
	sum := sha256.Sum256([]byte(drainRoot + "\n" + tool))
	return filepath.Join(dir, hex.EncodeToString(sum[:])[:16]+leaseSuffix)
}

// Acquire takes the drain's lease under dir. Empty owns acquires nothing. A live lease
// whose owns overlap owns refuses the start with a *Conflict; a lease whose file no
// process holds is stale and is reclaimed.
func Acquire(dir, drainRoot, tool string, owns []string) (*Lock, error) {
	if len(owns) == 0 {
		return &Lock{dir: dir, drainRoot: drainRoot, tool: tool}, nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("creating scope lock directory %s: %w", dir, err)
	}
	lock := &Lock{dir: dir, drainRoot: drainRoot, tool: tool, path: LeasePath(dir, drainRoot, tool)}
	scan, err := lockScan(dir)
	if err != nil {
		return nil, err
	}
	defer scan.release()
	if err := scan.check("", owns); err != nil {
		return nil, err
	}
	if err := lock.write(owns); err != nil {
		return nil, err
	}
	return lock, nil
}

// UpdateOwns re-points the held lease at owns after a settings reload. Empty owns
// releases the lease; an overlap with a live lease is refused and the held lease stays
// as it was.
func (l *Lock) UpdateOwns(owns []string) error {
	if len(owns) == 0 {
		return l.Close()
	}
	if err := os.MkdirAll(l.dir, 0o755); err != nil {
		return fmt.Errorf("creating scope lock directory %s: %w", l.dir, err)
	}
	if l.path == "" {
		l.path = LeasePath(l.dir, l.drainRoot, l.tool)
	}
	scan, err := lockScan(l.dir)
	if err != nil {
		return err
	}
	defer scan.release()
	self := l.path
	if !l.Held() {
		self = ""
	}
	if err := scan.check(self, owns); err != nil {
		return err
	}
	return l.write(owns)
}

// Close releases the lease and unlinks its file. Closing a drain with no lease is a no-op.
func (l *Lock) Close() error {
	if l.file == nil {
		return nil
	}
	scan, err := lockScan(l.dir)
	if err != nil {
		return err
	}
	defer scan.release()
	// Unlink while the lease is still flocked, so a concurrent scan never probes a
	// stale file that a new drain could re-create and lock under the same name.
	var rmErr error
	if err := os.Remove(l.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		rmErr = err
	}
	closeErr := l.file.Close()
	l.file = nil
	l.owns = nil
	if rmErr != nil {
		return rmErr
	}
	return closeErr
}

// Held reports whether the drain currently holds a lease.
func (l *Lock) Held() bool { return l.file != nil }

// write (re)writes the held lease's payload, taking its flock on first use. The caller
// holds the scan lock, so no other drain can observe a half-written payload.
func (l *Lock) write(owns []string) error {
	if l.file == nil {
		f, err := os.OpenFile(l.path, os.O_CREATE|os.O_RDWR, 0o644)
		if err != nil {
			return fmt.Errorf("opening scope lease %s: %w", l.path, err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			f.Close()
			return fmt.Errorf("taking scope lease %s: %w", l.path, err)
		}
		l.file = f
	}
	host, _ := os.Hostname()
	payload, err := json.Marshal(Lease{
		PID: os.Getpid(), Host: host, DrainRoot: l.drainRoot, Tool: l.tool,
		Owns: owns, AcquiredAt: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		return fmt.Errorf("encoding scope lease: %w", err)
	}
	if err := l.file.Truncate(0); err != nil {
		return fmt.Errorf("truncating scope lease %s: %w", l.path, err)
	}
	if _, err := l.file.WriteAt(payload, 0); err != nil {
		return fmt.Errorf("writing scope lease %s: %w", l.path, err)
	}
	if err := l.file.Sync(); err != nil {
		return fmt.Errorf("syncing scope lease %s: %w", l.path, err)
	}
	l.owns = append([]string(nil), owns...)
	return nil
}

// scanLock is the blocking .scan.lock that serializes lease scans and writes.
type scanLock struct {
	dir  string
	file *os.File
}

func lockScan(dir string) (*scanLock, error) {
	f, err := os.OpenFile(filepath.Join(dir, scanLockName), os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return nil, fmt.Errorf("opening scope scan lock: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, fmt.Errorf("taking scope scan lock: %w", err)
	}
	return &scanLock{dir: dir, file: f}, nil
}

func (s *scanLock) release() {
	_ = syscall.Flock(int(s.file.Fd()), syscall.LOCK_UN)
	_ = s.file.Close()
}

// check answers a *Conflict for the first live lease other than self whose owns overlap
// owns, reclaiming every lease file no process holds. Leases are visited in name order so
// the same state always names the same conflict.
func (s *scanLock) check(self string, owns []string) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return fmt.Errorf("reading scope lock directory %s: %w", s.dir, err)
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		if name == scanLockName || !strings.HasSuffix(name, leaseSuffix) || entry.IsDir() {
			continue
		}
		names = append(names, filepath.Join(s.dir, name))
	}
	sort.Strings(names)
	for _, path := range names {
		if path == self {
			continue
		}
		lease, live, err := probe(path)
		if err != nil {
			return err
		}
		if !live {
			continue
		}
		if mine, theirs, overlap := settings.ScopeSetsOverlap(owns, lease.Owns); overlap {
			return &Conflict{Lease: lease, Mine: mine, Theirs: theirs}
		}
	}
	return nil
}

// probe answers a lease file's payload and whether a live drain holds it. An unlocked
// file is stale: it is unlinked, and it answers no lease.
func probe(path string) (Lease, bool, error) {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if errors.Is(err, os.ErrNotExist) {
		return Lease{}, false, nil
	}
	if err != nil {
		return Lease{}, false, fmt.Errorf("opening scope lease %s: %w", path, err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		if rmErr := os.Remove(path); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return Lease{}, false, fmt.Errorf("reclaiming stale scope lease %s: %w", path, rmErr)
		}
		return Lease{}, false, nil
	} else if !errors.Is(err, syscall.EWOULDBLOCK) {
		return Lease{}, false, fmt.Errorf("probing scope lease %s: %w", path, err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return Lease{}, false, fmt.Errorf("reading live scope lease %s: %w", path, err)
	}
	var lease Lease
	if err := json.Unmarshal(body, &lease); err != nil {
		return Lease{}, false, fmt.Errorf("parsing live scope lease %s: %w", path, err)
	}
	return lease, true, nil
}
