// Package keep keeps the repository's drain loop alive without changing any item decision.
//
// It starts or adopts `tillr-drain loop` in this checkout, waits for exit, then restarts it.
// Short runs (under five minutes) wait 60s, 120s, 240s, ... up to 30 minutes.
// A run of at least five minutes resets the wait to 60s. --stop leaves the loop alive.
// Linux /proc supplies process names and identities. A process named tillr-drain is the
// loop only when its arguments are the loop face for this checkout: argv is parsed, never
// searched for a substring, so a `tillr-drain why` or `plan` beside the loop is not adopted.
package keep

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-drain/presence"
	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
	"golang.org/x/sys/unix"
	_ "modernc.org/sqlite"
)

// ProcInfo holds the kernel name, birth time (starttime from /proc/<pid>/stat), and state.
type ProcInfo struct {
	Comm  string
	Start string
	State string
}

var (
	// Matches tillr-drain, pack cached binaries (tillr-drain-<digest>),
	// pack fast-path symlinks (current-tillr-drain-<digest>), and versioned/suffixed copies.
	drainNameRE = regexp.MustCompile(`^(?:current-)?tillr-drain(?:-[0-9a-zA-Z._-]+)?$`)
	// Linux /proc/<pid>/comm is truncated to 15 bytes:
	// "tillr-drain", "tillr-drain-..." (up to 3 suffix bytes), or "current-tillr-d".
	drainCommRE = regexp.MustCompile(`^(?:tillr-drain(?:-.{1,3})?|current-tillr-d)$`)
)

// Process, LoopArgv, procCwdPath, procExeBase, listSameUIDPIDs, keeperSupported
// live in keep_linux.go / keep_darwin.go / keep_other.go.

// resolvePath mirrors Python's Path.resolve(): absolute path with symlinks resolved on the
// longest existing prefix, preserving any non-existent trailing components.
func resolvePath(p string) string {
	abs, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	// Resolve longest existing ancestor.
	var suffix []string
	cur := abs
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		suffix = append([]string{filepath.Base(cur)}, suffix...)
		cur = parent
		if resolved, err := filepath.EvalSymlinks(cur); err == nil {
			parts := append([]string{resolved}, suffix...)
			return filepath.Join(parts...)
		}
	}
	return filepath.Clean(abs)
}

// IsLoopFace reports whether pid's arguments are `tillr-drain loop` for root.
func IsLoopFace(pid int, root string) bool {
	procCwd := procCwdPath(pid)
	_, ok := isFaceForRoot(pid, procCwd, root, "loop")
	return ok
}

func isFaceForRoot(pid int, procCwd, root, wantFace string) ([]string, bool) {
	rest, ok := LoopArgv(pid)
	if !ok || len(rest) == 0 || rest[0] != wantFace {
		return nil, false
	}
	named := ""
	hasNamed := false
	for i := 1; i < len(rest); i++ {
		arg := rest[i]
		if wantFace == "keep" && arg == "--" {
			break
		}
		if wantFace == "keep" && (arg == "--stop" || arg == "-stop" || arg == "--restart" || arg == "-restart" || arg == "--help" || arg == "-help" || arg == "-h") {
			return nil, false
		}
		if (arg == "--root" || arg == "-root") && i+1 < len(rest) {
			named = rest[i+1]
			hasNamed = true
			i++
		} else if strings.HasPrefix(arg, "--root=") {
			named = strings.TrimPrefix(arg, "--root=")
			hasNamed = true
		} else if strings.HasPrefix(arg, "-root=") {
			named = strings.TrimPrefix(arg, "-root=")
			hasNamed = true
		}
	}
	resolvedRoot := resolvePath(root)
	if !hasNamed {
		return rest, procCwd != "" && procCwd == resolvedRoot
	}
	target := named
	if !filepath.IsAbs(target) {
		base := procCwd
		if base == "" {
			base = root
		}
		target = filepath.Join(base, target)
	}
	return rest, resolvePath(target) == resolvedRoot
}

func isDrainProcess(pid int, info ProcInfo) bool {
	if drainCommRE.MatchString(info.Comm) {
		return true
	}
	return drainNameRE.MatchString(procExeBase(pid))
}

// ExtractPolicyAndLanes extracts --policy and --max-agents/--lanes values from loop arguments.
// scopeFlagNames are the loop flags a keeper forwards and a restart preserves.
var scopeFlagNames = []string{"tool", "scope-lock-dir"}

// ExtractFlagValue answers the last value given to the named flag in args, in the --name
// value, -name value, --name=value and -name=value spellings.
func ExtractFlagValue(args []string, name string) (string, bool) {
	long, short := "--"+name, "-"+name
	var value string
	var found bool
	for i := 0; i < len(args); i++ {
		arg := args[i]
		switch {
		case (arg == long || arg == short) && i+1 < len(args):
			value, found = args[i+1], true
			i++
		case strings.HasPrefix(arg, long+"="):
			value, found = strings.TrimPrefix(arg, long+"="), true
		case strings.HasPrefix(arg, short+"="):
			value, found = strings.TrimPrefix(arg, short+"="), true
		}
	}
	return value, found
}

// withForwardedFlag puts a keeper-level --name value in front of the loop arguments. A loop
// argument that names the same flag with another value is refused, since the two would
// disagree about one drain.
func withForwardedFlag(extra []string, name, value string) ([]string, error) {
	if value == "" {
		return extra, nil
	}
	if got, ok := ExtractFlagValue(extra, name); ok {
		if got != value {
			return nil, fmt.Errorf("--%s %s conflicts with the loop argument --%s %s", name, value, name, got)
		}
		return extra, nil
	}
	return append([]string{"--" + name, value}, extra...), nil
}

func ExtractPolicyAndLanes(args []string) (policy, lanes string, hasPolicy, hasLanes bool) {
	for i := 0; i < len(args); {
		arg := args[i]
		switch {
		case (arg == "--policy" || arg == "-policy") && i+1 < len(args):
			policy, hasPolicy = args[i+1], true
			i += 2
		case strings.HasPrefix(arg, "--policy="):
			policy, hasPolicy = strings.TrimPrefix(arg, "--policy="), true
			i++
		case strings.HasPrefix(arg, "-policy="):
			policy, hasPolicy = strings.TrimPrefix(arg, "-policy="), true
			i++
		case (arg == "--max-agents" || arg == "-max-agents" || arg == "--lanes" || arg == "-lanes") && i+1 < len(args):
			lanes, hasLanes = args[i+1], true
			i += 2
		case strings.HasPrefix(arg, "--max-agents="):
			lanes, hasLanes = strings.TrimPrefix(arg, "--max-agents="), true
			i++
		case strings.HasPrefix(arg, "-max-agents="):
			lanes, hasLanes = strings.TrimPrefix(arg, "-max-agents="), true
			i++
		case strings.HasPrefix(arg, "--lanes="):
			lanes, hasLanes = strings.TrimPrefix(arg, "--lanes="), true
			i++
		case strings.HasPrefix(arg, "-lanes="):
			lanes, hasLanes = strings.TrimPrefix(arg, "-lanes="), true
			i++
		default:
			i++
		}
	}
	return policy, lanes, hasPolicy, hasLanes
}

// StripLanes returns loop arguments with any --max-agents / -max-agents / --lanes / -lanes option removed.
func StripLanes(args []string) []string {
	cleaned := make([]string, 0, len(args))
	for i := 0; i < len(args); {
		arg := args[i]
		switch {
		case (arg == "--max-agents" || arg == "-max-agents" || arg == "--lanes" || arg == "-lanes") && i+1 < len(args):
			i += 2
		case strings.HasPrefix(arg, "--max-agents=") || strings.HasPrefix(arg, "-max-agents=") || strings.HasPrefix(arg, "--lanes=") || strings.HasPrefix(arg, "-lanes="):
			i++
		default:
			cleaned = append(cleaned, arg)
			i++
		}
	}
	return cleaned
}

// ReadSavedOrdinaryLanes reads (lanes, updatedAt) from .tillr/state.db without creating or mutating it.
func ReadSavedOrdinaryLanes(root string) (lanes string, updatedAt time.Time, hasLanes bool, hasUpdatedAt bool) {
	dbPath := filepath.Join(root, ".tillr", "state.db")
	info, err := os.Stat(dbPath)
	if err != nil || info.IsDir() {
		return "", time.Time{}, false, false
	}
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(1000)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return "", time.Time{}, false, false
	}
	defer db.Close()

	var valueRaw string
	var updatedRaw sql.NullString
	err = db.QueryRow(
		"SELECT value_json, updated_at FROM drain_runtime_config WHERE key='ordinary_lanes'",
	).Scan(&valueRaw, &updatedRaw)
	if err != nil {
		return "", time.Time{}, false, false
	}

	var parsed any
	if err := json.Unmarshal([]byte(valueRaw), &parsed); err != nil {
		return "", time.Time{}, false, false
	}
	var lanesInt int
	switch v := parsed.(type) {
	case float64:
		lanesInt = int(v)
	case string:
		n, err := strconv.Atoi(v)
		if err != nil {
			return "", time.Time{}, false, false
		}
		lanesInt = n
	default:
		return "", time.Time{}, false, false
	}
	lanes = strconv.Itoa(lanesInt)
	hasLanes = true

	if updatedRaw.Valid && updatedRaw.String != "" {
		if t, ok := parseISO8601(updatedRaw.String); ok {
			updatedAt = t
			hasUpdatedAt = true
		}
	}
	return lanes, updatedAt, hasLanes, hasUpdatedAt
}

func parseISO8601(s string) (time.Time, bool) {
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05Z07:00",
	} {
		if t, err := time.Parse(layout, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

// StripPolicyAndProfiles returns loop arguments with any --policy, --profile, or --profiles option removed.
func StripPolicyAndProfiles(args []string) []string {
	cleaned := make([]string, 0, len(args))
	for i := 0; i < len(args); {
		arg := args[i]
		switch {
		case (arg == "--policy" || arg == "-policy" || arg == "--profile" || arg == "-profile" || arg == "--profiles" || arg == "-profiles") && i+1 < len(args):
			i += 2
		case strings.HasPrefix(arg, "--policy=") || strings.HasPrefix(arg, "-policy=") ||
			strings.HasPrefix(arg, "--profile=") || strings.HasPrefix(arg, "-profile=") ||
			strings.HasPrefix(arg, "--profiles=") || strings.HasPrefix(arg, "-profiles="):
			i++
		default:
			cleaned = append(cleaned, arg)
			i++
		}
	}
	return cleaned
}

// ReadSavedSeatProfile reads (updatedAt, hasProfile, hasUpdatedAt) for 'seat_profile' from .tillr/state.db without creating or mutating it.
func ReadSavedSeatProfile(root string) (updatedAt time.Time, hasProfile bool, hasUpdatedAt bool) {
	dbPath := filepath.Join(root, ".tillr", "state.db")
	info, err := os.Stat(dbPath)
	if err != nil || info.IsDir() {
		return time.Time{}, false, false
	}
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(1000)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return time.Time{}, false, false
	}
	defer db.Close()

	var valueRaw string
	var updatedRaw sql.NullString
	err = db.QueryRow(
		"SELECT value_json, updated_at FROM drain_runtime_config WHERE key='seat_profile'",
	).Scan(&valueRaw, &updatedRaw)
	if err != nil {
		return time.Time{}, false, false
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(valueRaw), &parsed); err != nil || len(parsed) == 0 {
		return time.Time{}, false, false
	}
	hasProfile = true
	if updatedRaw.Valid && updatedRaw.String != "" {
		if t, ok := parseISO8601(updatedRaw.String); ok {
			updatedAt = t
			hasUpdatedAt = true
		}
	}
	return updatedAt, hasProfile, hasUpdatedAt
}

// LaunchExtraForAttempt returns loop extra args for launch; drops boot --lanes and
// boot --policy/--profile/--profiles once runtime config was seeded in this session.
func LaunchExtraForAttempt(root string, extra []string, sessionStart time.Time, adopted bool, launches int) []string {
	out := make([]string, len(extra))
	copy(out, extra)
	if adopted {
		out = StripLanes(out)
		if _, hasProfile, _ := ReadSavedSeatProfile(root); hasProfile {
			out = StripPolicyAndProfiles(out)
		}
		return out
	}
	if launches > 0 {
		_, updatedAt, hasLanes, hasUpdatedAt := ReadSavedOrdinaryLanes(root)
		if hasLanes && hasUpdatedAt && !updatedAt.Before(sessionStart) {
			out = StripLanes(out)
		}
		if profUpdatedAt, hasProfile, hasProfUpdatedAt := ReadSavedSeatProfile(root); hasProfile && hasProfUpdatedAt && !profUpdatedAt.Before(sessionStart) {
			out = StripPolicyAndProfiles(out)
		}
	}
	return out
}

func liveSessionLoopPIDs(root string) []int {
	dbPath := filepath.Join(root, ".tillr", "state.db")
	info, err := os.Stat(dbPath)
	if err != nil || info.IsDir() {
		return nil
	}
	here, err := presence.CurrentOwner()
	if err != nil {
		return nil
	}
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=busy_timeout(1000)", dbPath)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil
	}
	defer db.Close()

	rows, err := db.Query(`SELECT loop_owner FROM drain_sessions WHERE ended_at IS NULL AND loop_owner IS NOT NULL`)
	if err != nil {
		return nil
	}
	defer rows.Close()

	selfPID := os.Getpid()
	var pids []int
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			continue
		}
		var owner presence.Owner
		if err := json.Unmarshal(raw, &owner); err != nil {
			continue
		}
		if owner.PID <= 0 || owner.PID == selfPID || owner.Domain != here.Domain || owner.UID != here.UID {
			continue
		}
		dead, err := presence.OwnerDead(&owner, here)
		if err != nil || dead {
			continue
		}
		pids = append(pids, owner.PID)
	}
	return pids
}

func findDrainProcesses(root, face string) ([]int, error) {
	pids, err := listSameUIDPIDs(os.Getpid())
	if err != nil {
		return nil, err
	}
	resolvedRoot := resolvePath(root)
	seen := make(map[int]struct{})
	for _, pid := range pids {
		info, ok := Process(pid)
		if !ok || info.State == "Z" {
			continue
		}
		procCwd := procCwdPath(pid)
		if !isDrainProcess(pid, info) && procCwd != resolvedRoot {
			continue
		}
		if _, ok := isFaceForRoot(pid, procCwd, root, face); ok {
			seen[pid] = struct{}{}
		}
	}
	if face == "loop" {
		for _, pid := range liveSessionLoopPIDs(root) {
			seen[pid] = struct{}{}
		}
	}
	out := make([]int, 0, len(seen))
	for pid := range seen {
		out = append(out, pid)
	}
	sort.Ints(out)
	return out, nil
}

// FindLoops finds all of this user's drain loops running in this checkout,
// regardless of which binary path or pack launcher cache entry they run from.
func FindLoops(root string) ([]int, error) {
	return findDrainProcesses(root, "loop")
}

// FindKeepers finds all of this user's running drain keepers for this checkout
// (excluding the current process and one-shot --stop/--restart invocations).
func FindKeepers(root string) ([]int, error) {
	return findDrainProcesses(root, "keep")
}

// FindLoop finds this user's own-named drain in this checkout, not another repository.
func FindLoop(root string) (int, error) {
	found, err := FindLoops(root)
	if err != nil {
		return 0, err
	}
	if len(found) > 1 {
		return 0, fmt.Errorf("multiple tillr-drain processes in %s: %v; stop the extra loops first", root, found)
	}
	if len(found) == 1 {
		return found[0], nil
	}
	return 0, nil
}

// RestartDelay computes the wait and next backoff delay in seconds.
func RestartDelay(delay, elapsed int) (int, int) {
	if elapsed >= 300 {
		return 60, 60
	}
	next := delay * 2
	if next > 1800 {
		next = 1800
	}
	return delay, next
}

// LoopChild represents either a child process started by this keeper or an adopted PID.
type LoopChild struct {
	Cmd      *exec.Cmd
	PID      int
	done     chan struct{}
	waitErr  error
	exitCode int
	waitOnce sync.Once
}

// NewOwnedChild wraps a started *exec.Cmd so ObserveLoop can wait on its exit without polling.
func NewOwnedChild(cmd *exec.Cmd) *LoopChild {
	c := &LoopChild{
		Cmd:  cmd,
		PID:  cmd.Process.Pid,
		done: make(chan struct{}),
	}
	go func() {
		err := cmd.Wait()
		c.waitErr = err
		if cmd.ProcessState != nil {
			c.exitCode = cmd.ProcessState.ExitCode()
		}
		close(c.done)
	}()
	return c
}

// NewAdoptedChild wraps an existing PID adopted from /proc.
func NewAdoptedChild(pid int) *LoopChild {
	return &LoopChild{PID: pid}
}

// ExitCode returns the exit code of an owned child after ObserveLoop returns true.
func (c *LoopChild) ExitCode() int {
	return c.exitCode
}

// Keep runs the supervision loop until stop is closed or an error occurs.
func Keep(
	stop <-chan struct{},
	find func() (*LoopChild, error),
	launch func() (*LoopChild, error),
	observe func(*LoopChild) bool,
	wait func(seconds int) bool,
	clock func() float64,
	out io.Writer,
) error {
	return keepWithHooks(stop, find, launch, observe, wait, clock, out, nil)
}

func keepWithHooks(
	stop <-chan struct{},
	find func() (*LoopChild, error),
	launch func() (*LoopChild, error),
	observe func(*LoopChild) bool,
	wait func(seconds int) bool,
	clock func() float64,
	out io.Writer,
	onBackoff func(seconds int),
) error {
	if clock == nil {
		start := time.Now()
		clock = func() float64 { return time.Since(start).Seconds() }
	}
	delay := 60
	for {
		select {
		case <-stop:
			return nil
		default:
		}
		child, err := find()
		if err != nil {
			return err
		}
		select {
		case <-stop:
			return nil
		default:
		}
		if child == nil {
			child, err = launch()
			if err != nil {
				return err
			}
		}
		started := clock()
		if !observe(child) {
			return nil
		}
		select {
		case <-stop:
			return nil
		default:
		}
		if child != nil && child.ExitCode() == 2 {
			err := errors.New("loop exited with status 2 (usage/configuration error); not restarting")
			fmt.Fprintf(out, "keeper: %v\n", err)
			return err
		}
		elapsed := int(clock() - started)
		seconds, nextDelay := RestartDelay(delay, elapsed)
		delay = nextDelay
		fmt.Fprintf(out, "keeper: loop exited; restart in %ds\n", seconds)
		if seconds >= 120 && onBackoff != nil {
			onBackoff(seconds)
		}
		if wait(seconds) {
			return nil
		}
	}
}

// ObserveLoop waits for a child or adopted process to exit without stopping it.
// Returns true if the process exited, false if stop was signaled first.
func ObserveLoop(stop <-chan struct{}, child *LoopChild, out io.Writer) bool {
	return observeLoopWithPoll(stop, child, out, time.Second)
}

func observeLoopWithPoll(stop <-chan struct{}, child *LoopChild, out io.Writer, poll time.Duration) bool {
	return observeLoopWatching(stop, child, out, poll, nil)
}

// observeLoopWatching is observeLoopWithPoll that also gives a closed-store watch each
// poll. With no watch an owned child is waited on without polling.
func observeLoopWatching(stop <-chan struct{}, child *LoopChild, out io.Writer, poll time.Duration, watch *ClosedStoreWatch) bool {
	owned := child.Cmd != nil
	pid := child.PID
	original, ok := Process(pid)
	fmt.Fprintf(out, "keeper: watching loop %d\n", pid)
	if !owned && !ok {
		return true
	}
	if owned && watch == nil {
		select {
		case <-child.done:
			return true
		case <-stop:
			return false
		}
	}
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	for {
		if !owned {
			current, ok := Process(pid)
			if !ok || current.State == "Z" || current.Comm != original.Comm || current.Start != original.Start {
				return true
			}
		}
		watch.Observe(context.Background(), pid)
		select {
		case <-stop:
			return false
		case <-child.done:
			return true
		case <-ticker.C:
		}
	}
}

func hasAnyFlag(args []string, name string) bool {
	long := "--" + name
	short := "-" + name
	longEq := long + "="
	shortEq := short + "="
	for _, arg := range args {
		if arg == long || arg == short || strings.HasPrefix(arg, longEq) || strings.HasPrefix(arg, shortEq) {
			return true
		}
	}
	return false
}

// LoopCommand composes the standard `tillr-drain loop` argv for root plus extra options.
// Default helper flags (--gate, --land, --verdict, and --brief-template from [brief] template)
// are supplied only when not already provided in extra, .tillr.toml [drain], or TILLR_DRAIN_*.
func LoopCommand(root string, extra []string) []string {
	cmd := []string{"tillr-drain", "loop", "--root", root}
	cfg, cfgErr := settings.Read(root)
	if !hasAnyFlag(extra, "gate") && !(cfgErr == nil && cfg.Drain.GateSet) {
		if _, ok := os.LookupEnv("TILLR_DRAIN_GATE"); !ok {
			cmd = append(cmd, "--gate", "tillr-loop gate")
		}
	}
	if !hasAnyFlag(extra, "land") && !(cfgErr == nil && cfg.Drain.LandSet) {
		if _, ok := os.LookupEnv("TILLR_DRAIN_LAND"); !ok {
			cmd = append(cmd, "--land", "tillr-loop land")
		}
	}
	if !hasAnyFlag(extra, "verdict") && !(cfgErr == nil && cfg.Drain.VerdictSet) {
		if _, ok := os.LookupEnv("TILLR_DRAIN_VERDICT"); !ok {
			cmd = append(cmd, "--verdict", "tillr-loop verdict")
		}
	}
	if !hasAnyFlag(extra, "brief-template") && cfgErr == nil && cfg.Brief.Template != "" && !cfg.Drain.BriefTemplateSet {
		if _, ok := os.LookupEnv("TILLR_DRAIN_BRIEF_TEMPLATE"); !ok {
			cmd = append(cmd, "--brief-template", filepath.Join(root, filepath.FromSlash(cfg.Brief.Template)))
		}
	}
	return append(cmd, extra...)
}

func isDrainLauncher(launcher string) bool {
	base := filepath.Base(launcher)
	if drainNameRE.MatchString(base) {
		return true
	}
	return base == "run" && drainNameRE.MatchString(filepath.Base(filepath.Dir(launcher)))
}

func siblingDrainLauncher(launcher string) string {
	if !strings.ContainsRune(launcher, filepath.Separator) {
		return ""
	}
	var cand string
	if filepath.Base(launcher) == "run" {
		cand = filepath.Join(filepath.Dir(filepath.Dir(launcher)), "tillr-drain", "run")
	} else {
		cand = filepath.Join(filepath.Dir(launcher), "tillr-drain")
	}
	info, err := os.Stat(cand)
	if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return ""
	}
	return cand
}

func isSelfRollingRepo(root string) bool {
	if root == "" {
		return false
	}
	if info, err := os.Stat(filepath.Join(root, "tools", "tillr-roll", "go.mod")); err == nil && !info.IsDir() {
		return true
	}
	if cfg, err := settings.Read(root); err == nil && strings.TrimSpace(cfg.Roll.Command) != "" {
		return true
	}
	return false
}

func liveDrainExecutable(root string) (exePath, binDir string, ok bool) {
	if !isSelfRollingRepo(root) {
		return "", "", false
	}
	durable := strings.TrimSpace(os.Getenv("YOLO_DURABLE_DIR"))
	if durable == "" {
		return "", "", false
	}
	binDir = filepath.Join(durable, "bin")
	exePath = filepath.Join(binDir, "tillr-drain")
	info, err := os.Stat(exePath)
	if err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
		return "", "", false
	}
	return exePath, binDir, true
}

func resolveDrainExecutable(root string) string {
	if exePath, _, ok := liveDrainExecutable(root); ok {
		return exePath
	}
	if launcher := strings.TrimSpace(os.Getenv("TILLR_LAUNCHER")); launcher != "" {
		if isDrainLauncher(launcher) {
			return launcher
		}
		if sibling := siblingDrainLauncher(launcher); sibling != "" {
			return sibling
		}
	}
	if _, err := exec.LookPath("tillr-drain"); err == nil {
		return "tillr-drain"
	}
	if exe, err := os.Executable(); err == nil {
		exe = strings.TrimSuffix(exe, " (deleted)")
		if drainNameRE.MatchString(filepath.Base(exe)) {
			return exe
		}
	}
	return "tillr-drain"
}

type recordedLaunch struct {
	Policy *string `json:"policy,omitempty"`
	Lanes  *string `json:"lanes,omitempty"`
}

// ReadRecordedLaunch reads the last recorded policy and lane count from .tillr/keeper.launch.json.
func ReadRecordedLaunch(root string) (policy, lanes string, hasPolicy, hasLanes bool, err error) {
	path := filepath.Join(root, ".tillr", "keeper.launch.json")
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", "", false, false, nil
		}
		return "", "", false, false, fmt.Errorf("unreadable recorded launch %s: %w", path, err)
	}
	var data recordedLaunch
	if err := json.Unmarshal(raw, &data); err != nil {
		return "", "", false, false, fmt.Errorf("unreadable recorded launch %s: %w", path, err)
	}
	if data.Policy != nil {
		policy, hasPolicy = *data.Policy, true
	}
	if data.Lanes != nil {
		lanes, hasLanes = *data.Lanes, true
	}
	return policy, lanes, hasPolicy, hasLanes, nil
}

// WriteRecordedLaunch records policy and lane count so a later restart can reuse them.
func WriteRecordedLaunch(root string, policy, lanes string, hasPolicy, hasLanes bool) error {
	path := filepath.Join(root, ".tillr", "keeper.launch.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	payload := make(map[string]string)
	if hasPolicy {
		payload["policy"] = policy
	}
	if hasLanes {
		payload["lanes"] = lanes
	}
	encoded, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(encoded, '\n'), 0o644)
}

type lockRecord struct {
	PID   int    `json:"pid"`
	Start string `json:"start"`
}

// Run executes the keeper CLI face, returning its process exit code (0 or 2).
func Run(args []string, stdout, stderr io.Writer) int {
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(stderr, "keeper: %v\n", err)
		return 2
	}

	fs := flag.NewFlagSet("tillr-drain keep", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	rootFlag := fs.String("root", cwd, "repository checkout (default: current directory)")
	stopFlag := fs.Bool("stop", false, "stop only the keeper for this checkout")
	withLoopFlag := fs.Bool("with-loop", false, "with --stop, also stop the running loop")
	restartFlag := fs.Bool("restart", false, "build from HEAD before stopping anything, then stand keeper down, stop loop, wait for exit, and restart onto built programs")
	toolFlag := fs.String("tool", "", "the [tools.<name>] profile the loop runs (forwarded to tillr-drain loop --tool)")
	scopeLockDirFlag := fs.String("scope-lock-dir", "", "the directory of cooperative [scope] owns leases (forwarded to tillr-drain loop --scope-lock-dir)")

	printUsage := func(w io.Writer) {
		fmt.Fprintln(w, "usage: tillr-drain keep [--root PATH] [--stop [--with-loop]] [--restart] [--tool NAME] [--scope-lock-dir DIR] [-- LOOP_ARGS...]")
		fmt.Fprintln(w, "")
		fmt.Fprintln(w, "Keep the repository's drain alive, without changing any item decision.")
		fmt.Fprintln(w, "")
		fmt.Fprintln(w, "options:")
		fmt.Fprintln(w, "  --root PATH   repository checkout (default: current directory)")
		fmt.Fprintln(w, "  --stop        stop only the keeper for this checkout")
		fmt.Fprintln(w, "  --with-loop   with --stop, also stop the running loop")
		fmt.Fprintln(w, "  --restart     build from HEAD before stopping anything (a failed build stops nothing), then stand keeper down, stop loop, wait for exit, and restart onto built programs")
		fmt.Fprintln(w, "  --tool NAME   the [tools.<name>] profile the loop runs")
		fmt.Fprintln(w, "  --scope-lock-dir DIR  the directory of cooperative [scope] owns leases")
		fmt.Fprintln(w, "  -- LOOP_ARGS  additional loop arguments after --")
	}

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			printUsage(stdout)
			return 0
		}
		fmt.Fprintf(stderr, "keeper: %v\n", err)
		return 2
	}

	extra := fs.Args()
	if len(extra) > 0 && extra[0] == "--" {
		extra = extra[1:]
	}

	// Discovery is scoped by cwd, so moving the child's root elsewhere would break
	// adoption. The keeper, not a passthrough option, owns that one value.
	for _, value := range extra {
		if value == "--root" || value == "-root" ||
			strings.HasPrefix(value, "--root=") || strings.HasPrefix(value, "-root=") {
			fmt.Fprintln(stderr, "keeper: name the checkout with the keeper's --root, not a loop override")
			return 2
		}
	}
	if *stopFlag && len(extra) > 0 {
		fmt.Fprintln(stderr, "keeper: --stop does not take loop arguments")
		return 2
	}
	if *stopFlag && (*toolFlag != "" || *scopeLockDirFlag != "") {
		fmt.Fprintln(stderr, "keeper: --stop does not take --tool or --scope-lock-dir")
		return 2
	}
	extra, err = withForwardedFlag(extra, "tool", *toolFlag)
	if err != nil {
		fmt.Fprintf(stderr, "keeper: %v\n", err)
		return 2
	}
	extra, err = withForwardedFlag(extra, "scope-lock-dir", *scopeLockDirFlag)
	if err != nil {
		fmt.Fprintf(stderr, "keeper: %v\n", err)
		return 2
	}
	if *stopFlag && *restartFlag {
		fmt.Fprintln(stderr, "keeper: --stop and --restart cannot be combined")
		return 2
	}
	if *withLoopFlag && !*stopFlag {
		fmt.Fprintln(stderr, "keeper: --with-loop requires --stop")
		return 2
	}
	if !keeperSupported() {
		fmt.Fprintln(stderr, "keeper: the keeper needs Linux /proc or Darwin process supervision")
		return 2
	}

	root := resolvePath(*rootFlag)
	lockPath := filepath.Join(root, ".tillr", "keeper.lock")

	if *stopFlag {
		if err := stopKeeper(lockPath, root, *withLoopFlag, stdout); err != nil {
			fmt.Fprintf(stderr, "keeper: %v\n", err)
			return 2
		}
		return 0
	}
	if *restartFlag {
		if err := RestartDrain(root, extra, lockPath, RestartOpts{}, stdout); err != nil {
			fmt.Fprintf(stderr, "keeper: %v\n", err)
			return 2
		}
		return 0
	}

	if err := runForeground(root, extra, lockPath, stdout, stderr); err != nil {
		fmt.Fprintf(stderr, "keeper: %v\n", err)
		return 2
	}
	return 0
}

func runForeground(root string, extra []string, lockPath string, stdout, stderr io.Writer) error {
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return err
	}
	lockFile, err := os.OpenFile(lockPath, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return err
	}
	defer lockFile.Close()

	if err := unix.Flock(int(lockFile.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return errors.New("keeper already running; use --stop to stop only it")
		}
		return err
	}

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	triggerStop := func() { stopOnce.Do(func() { close(stopCh) }) }

	// The handler stays installed until the process exits; it is never stopped
	// on return. A restart waits only for this lock to be released, then its
	// sweep for extra keepers can find this process still alive and send it
	// another SIGTERM. With the handler stopped, that signal's default action
	// would end a keeper that has already stopped cleanly. Later signals land
	// in, or are dropped by, the buffered channel.
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		select {
		case <-sigCh:
			triggerStop()
		case <-stopCh:
		}
	}()

	selfInfo, ok := Process(os.Getpid())
	if !ok {
		return errors.New("could not read own process identity")
	}
	recBytes, err := json.Marshal(lockRecord{PID: os.Getpid(), Start: selfInfo.Start})
	if err != nil {
		return err
	}
	if err := lockFile.Truncate(0); err != nil {
		return err
	}
	if _, err := lockFile.Seek(0, io.SeekStart); err != nil {
		return err
	}
	if _, err := lockFile.Write(recBytes); err != nil {
		return err
	}

	extraPolicy, extraLanes, hasExtraPolicy, hasExtraLanes := ExtractPolicyAndLanes(extra)
	if hasExtraPolicy || hasExtraLanes {
		if err := WriteRecordedLaunch(root, extraPolicy, extraLanes, hasExtraPolicy, hasExtraLanes); err != nil {
			return err
		}
	}

	sessionStart := time.Now().UTC()
	adopted := false
	launches := 0

	launch := func() (*LoopChild, error) {
		// Record an operator-initiated start only on the keeper's first launch when
		// no loop was adopted; restarts after a loop exit must remain unrequested so
		// drain-unrequested-start still fires on crashes or unexpected exits.
		if launches == 0 && !adopted {
			if err := recordOperatorStartRequest(root, extra, "operator start (tillr-drain keep)"); err != nil {
				return nil, err
			}
		} else if launches > 0 {
			recordKeeperEvent(root, extra, "keeper.restart", map[string]any{
				"attempt": launches,
			})
		}
		reapStaleLockfiles(root, stdout)
		// A separate session keeps terminal Ctrl-C and --stop away from the
		// loop. Never terminate or authorize a retry here.
		attemptExtra := LaunchExtraForAttempt(root, extra, sessionStart, adopted, launches)
		launches++
		exe, liveBinDir, usingLive := liveDrainExecutable(root)
		if !usingLive {
			exe = resolveDrainExecutable(root)
		}
		argv := LoopCommand(root, attemptExtra)
		cmd := exec.Command(exe, argv[1:]...)
		cmd.Dir = root
		cmd.Stdout = stdout
		cmd.Stderr = stderr
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
		if usingLive {
			subprocenv.FromHost().WithStrip("TILLR_LAUNCHER", "TILLR_INSTALL_ROOT").WithPathPrepend(liveBinDir).Apply(cmd)
		} else if launcher := strings.TrimSpace(os.Getenv("TILLR_LAUNCHER")); launcher != "" && !isDrainLauncher(launcher) {
			subprocenv.FromHost().WithStrip("TILLR_LAUNCHER").Apply(cmd)
		}
		if err := cmd.Start(); err != nil {
			return nil, err
		}
		fmt.Fprintf(stdout, "keeper: started loop %d\n", cmd.Process.Pid)
		return NewOwnedChild(cmd), nil
	}

	findAndRecord := func() (*LoopChild, error) {
		pid, err := FindLoop(root)
		if err != nil {
			return nil, err
		}
		if pid == 0 {
			return nil, nil
		}
		adopted = true
		if rest, ok := LoopArgv(pid); ok && len(rest) > 0 && rest[0] == "loop" {
			p, l, hasP, hasL := ExtractPolicyAndLanes(rest[1:])
			savedLanes, _, hasSaved, _ := ReadSavedOrdinaryLanes(root)
			effectiveLanes, hasEffLanes := l, hasL
			if hasSaved {
				effectiveLanes, hasEffLanes = savedLanes, true
			}
			if hasP || hasEffLanes {
				if err := WriteRecordedLaunch(root, p, effectiveLanes, hasP, hasEffLanes); err != nil {
					return nil, err
				}
			}
		}
		return NewAdoptedChild(pid), nil
	}

	waitFn := func(seconds int) bool {
		timer := time.NewTimer(time.Duration(seconds) * time.Second)
		defer timer.Stop()
		select {
		case <-stopCh:
			return true
		case <-timer.C:
			return false
		}
	}

	err = keepWithHooks(
		stopCh,
		findAndRecord,
		launch,
		func(child *LoopChild) bool {
			return observeLoopWatching(stopCh, child, stdout, time.Second, &ClosedStoreWatch{Root: root, Store: storePathForLaunch(root, extra), Out: stdout})
		},
		waitFn,
		nil,
		stdout,
		func(seconds int) {
			fmt.Fprintf(stdout, "keeper: backoff reached %ds; check lockfiles or infrastructure\n", seconds)
			recordKeeperEvent(root, extra, "keeper.backoff", map[string]any{
				"delay_seconds": seconds,
			})
		},
	)
	if err != nil {
		return err
	}
	if pid, _ := FindLoop(root); pid != 0 {
		fmt.Fprintln(stdout, "keeper: stopped; loop left running")
	} else {
		fmt.Fprintln(stdout, "keeper: stopped; no loop running")
	}
	return nil
}

func recordKeeperEvent(root string, extra []string, kind string, payload map[string]any) {
	dbPath := storePathForLaunch(root, extra)
	if _, err := os.Stat(dbPath); err != nil {
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s, err := store.Open(ctx, dbPath, false)
	if err != nil {
		return
	}
	defer s.Close()
	_ = s.WriteTx(ctx, func(tx *store.Tx) error {
		objID := "keeper"
		_, err := tx.Append(event.Event{
			Kind:       kind,
			ObjectType: "keeper",
			ObjectID:   &objID,
			Payload:    raw,
			At:         time.Now().UTC(),
		})
		return err
	})
}

func reapStaleLockfiles(root string, out io.Writer) {
	commonDir := filepath.Join(root, ".git")
	if raw, err := exec.Command("git", "-C", root, "rev-parse", "--git-common-dir").Output(); err == nil {
		if trimmed := strings.TrimSpace(string(raw)); trimmed != "" {
			if !filepath.IsAbs(trimmed) {
				trimmed = filepath.Join(root, trimmed)
			}
			commonDir = filepath.Clean(trimmed)
		}
	}
	candidates := []string{
		filepath.Join(commonDir, "worktree-registry.lock"),
		filepath.Join(commonDir, "land.lock"),
		filepath.Join(root, ".tillr", "loop.lock"),
	}
	hostname, _ := os.Hostname()
	for _, lockPath := range candidates {
		data, err := os.ReadFile(lockPath)
		if err != nil {
			continue
		}
		pid, start, host, ok := parseLockMeta(data)
		if !ok {
			continue
		}
		if host != "" && hostname != "" && host != hostname {
			continue
		}
		if pidAliveForLock(pid, start) {
			continue
		}
		f, err := os.OpenFile(lockPath, os.O_RDWR, 0o644)
		if err != nil {
			continue
		}
		flockErr := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		_ = f.Close()
		if flockErr != nil {
			continue
		}
		if err := os.Remove(lockPath); err == nil && out != nil {
			fmt.Fprintf(out, "keeper: reaped stale lock %s (dead pid %d)\n", lockPath, pid)
		}
	}
}

func parseLockMeta(data []byte) (pid int, start, host string, ok bool) {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" {
		return 0, "", "", false
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(trimmed), &m); err == nil && m != nil {
		switch v := m["pid"].(type) {
		case float64:
			pid = int(v)
		case int:
			pid = v
		}
		start, _ = m["starttime"].(string)
		if start == "" {
			start, _ = m["start"].(string)
		}
		host, _ = m["host"].(string)
		return pid, start, host, pid > 0
	}
	if p, err := strconv.Atoi(trimmed); err == nil && p > 0 {
		return p, "", "", true
	}
	return 0, "", "", false
}

func pidAliveForLock(pid int, start string) bool {
	if pid <= 0 {
		return false
	}
	if err := syscall.Kill(pid, 0); err != nil {
		return err != syscall.ESRCH
	}
	if info, ok := Process(pid); ok {
		if start != "" && info.Start != start {
			return false
		}
		if info.State == "Z" {
			return false
		}
	}
	return true
}

func storePathForLaunch(root string, extra []string) string {
	for i := 0; i < len(extra); i++ {
		arg := extra[i]
		var val string
		switch {
		case (arg == "--store" || arg == "-store") && i+1 < len(extra):
			val = extra[i+1]
		case strings.HasPrefix(arg, "--store="):
			val = strings.TrimPrefix(arg, "--store=")
		case strings.HasPrefix(arg, "-store="):
			val = strings.TrimPrefix(arg, "-store=")
		default:
			continue
		}
		if val == "" {
			continue
		}
		if filepath.IsAbs(val) {
			return val
		}
		return filepath.Join(root, val)
	}
	return filepath.Join(root, ".tillr", "state.db")
}

// recordOperatorStartRequest files a drain.restart-request recording who asked and why
// when the store exists with an events table and has no newer pending drain request.
// Fresh stores without state.db are left alone because the loop marks its first start initial.
func recordOperatorStartRequest(root string, extra []string, why string) error {
	storePath := storePathForLaunch(root, extra)
	info, err := os.Stat(storePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if info.IsDir() {
		return nil
	}
	ctx := context.Background()
	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		// Partial or uninitialized databases (such as synthetic test fixtures without
		// a tillr schema) have no restart log to append to.
		return nil
	}
	if version, verr := s.SchemaVersion(); verr == nil && (version < 1 || version > store.SchemaVersion) {
		s.Close()
		return fmt.Errorf("the store %s: schema version %d is outside supported range 1..%d", storePath, version, store.SchemaVersion)
	}
	var hasEventsTable bool
	var alreadyPending bool
	readErr := s.ReadTx(ctx, func(r *store.Reader) error {
		var name string
		err := r.QueryRow(`SELECT name FROM sqlite_master WHERE type='table' AND name='events'`).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		hasEventsTable = true
		_, alreadyPending, err = restart.PendingAfterBuild(r, restart.RoleDrain)
		return err
	})
	s.Close()
	if readErr != nil || !hasEventsTable || alreadyPending {
		return readErr
	}
	_, err = restart.FileWithReason(ctx, storePath, restart.RoleDrain, "operator", why, time.Now())
	return err
}
