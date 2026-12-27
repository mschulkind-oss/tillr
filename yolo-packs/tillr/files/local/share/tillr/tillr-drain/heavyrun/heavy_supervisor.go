package heavyrun

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/siblings"

	"github.com/mschulkind-oss/tillr-drain/heavy"
	"github.com/mschulkind-oss/tillr-drain/internal/scratchclean"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

const HeavyNiceEnv = "TILLR_HEAVY_NICE"
const HeavyStepTmpEnv = "TILLR_HEAVY_STEP_TMPDIR"
const heavyStepLockFDEnv = "TILLR_HEAVY_STEP_LOCK_FD"
const HeavyStepArtifactsEnv = "TILLR_HEAVY_STEP_ARTIFACTS_DIR"
const MaxHeavyArtifactsBytes int64 = 16 << 20
const heavyCleanupDiagnosticFD = 5
const heavyCleanupStderrBytes = 512

// PreserveTmpArtifacts copies bounded diagnostic logs and artifacts from a
// failing check's private /tmp directory onto disk before /tmp/th-* teardown.
func PreserveTmpArtifacts(srcDir, destDir string, budget int64) int64 {
	if srcDir == "" || destDir == "" || budget <= 0 {
		return 0
	}
	type candidate struct {
		path string
		rel  string
		size int64
	}
	var candidates []candidate
	_ = filepath.WalkDir(srcDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, relErr := filepath.Rel(srcDir, path)
		if relErr != nil || rel == "." {
			return nil
		}
		if d.IsDir() {
			base := d.Name()
			if rel == "n" || strings.HasPrefix(base, "go-build") || strings.HasPrefix(base, ".go-link-cache-") || base == ".git" || base == "node_modules" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if rel == ".tillr-live.lock" || rel == ".lock" {
			return nil
		}
		switch strings.ToLower(filepath.Ext(d.Name())) {
		case ".test", ".a", ".o", ".so", ".dylib", ".exe":
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil {
			return nil
		}
		candidates = append(candidates, candidate{path: path, rel: rel, size: info.Size()})
		return nil
	})
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].size != candidates[j].size {
			return candidates[i].size < candidates[j].size
		}
		return candidates[i].rel < candidates[j].rel
	})
	remaining := budget
	for _, c := range candidates {
		if remaining <= 0 {
			break
		}
		src, openErr := os.Open(c.path)
		if openErr != nil {
			continue
		}
		var hdr [4]byte
		n, _ := io.ReadFull(src, hdr[:])
		if n == 4 && string(hdr[:]) == "\x7fELF" {
			_ = src.Close()
			continue
		}
		if _, seekErr := src.Seek(0, io.SeekStart); seekErr != nil {
			_ = src.Close()
			continue
		}
		target := filepath.Join(destDir, c.rel)
		if mkErr := os.MkdirAll(filepath.Dir(target), 0o755); mkErr != nil {
			_ = src.Close()
			continue
		}
		dst, createErr := os.Create(target)
		if createErr != nil {
			_ = src.Close()
			continue
		}
		written, copyErr := io.Copy(dst, io.LimitReader(src, remaining))
		_ = dst.Close()
		_ = src.Close()
		if copyErr != nil && written == 0 {
			_ = os.Remove(target)
			continue
		}
		remaining -= written
	}
	return budget - remaining
}

type HeavyOwnershipKey struct{}
type HeavyOwnership struct {
	Lock, Owner *os.File
	Guard       string
}

// HeavyCleanupGuard is the prefix of each run's cleanup guard. A run's guard is
// HeavyCleanupGuard + "." + a random token, so an unacknowledged earlier guard is
// never overwritten; the bare name is still recognised so a guard it left is recovered.
const HeavyCleanupGuard = "heavy.cleanup-pending"

const heavyStartErrorSuffix = ".start-error"

// newHeavyCleanupGuard names a fresh, per-run cleanup guard inside dir.
func newHeavyCleanupGuard(dir string) (string, error) {
	var token [8]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", err
	}
	return filepath.Join(dir, HeavyCleanupGuard+"."+hex.EncodeToString(token[:])), nil
}

// listHeavyCleanupGuards returns the cleanup guard names in dir, sorted: the bare
// guard and any per-run guards, but not their start-error companions.
func listHeavyCleanupGuards(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var names []string
	for _, e := range entries {
		name := e.Name()
		if strings.HasSuffix(name, heavyStartErrorSuffix) {
			continue
		}
		if name == HeavyCleanupGuard || strings.HasPrefix(name, HeavyCleanupGuard+".") {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names, nil
}

type HeavyCommandNotStarted struct{ detail string }

func (e *HeavyCommandNotStarted) Error() string { return e.detail }

type heavyCleanupUnconfirmed struct{ detail string }

func (e *heavyCleanupUnconfirmed) Error() string { return e.detail }
func CleanupLost(err error) bool                 { var lost *heavyCleanupUnconfirmed; return errors.As(err, &lost) }

// The internal subprocess entry is also usable by the module's test executable.
// It is not a public face: only the runner supplies its inherited lock and owner pipe.
func init() {
	if len(os.Args) > 1 && os.Args[1] == "--tillr-heavy-supervisor" {
		defer store.FlushSQLiteTraceAtExit()
		code := superviseHeavy(os.Args[2:])
		store.FlushSQLiteTraceAtExit()
		os.Exit(code)
	}
}
func superviseHeavy(args []string) int {
	if len(args) > 0 && args[0] == "step" {
		return superviseStep(args[1:])
	}
	if len(args) < 3 || (args[0] != "declaration" && args[0] != "legacy") {
		fmt.Fprintln(os.Stderr, "heavy supervisor needs a mode and command")
		return 2
	}
	lock := os.NewFile(3, "heavy ownership lock")
	owner := os.NewFile(4, "heavy owner pipe")
	syscall.CloseOnExec(heavyCleanupDiagnosticFD)
	diagnostic := os.NewFile(heavyCleanupDiagnosticFD, "heavy cleanup diagnostic pipe")
	defer lock.Close()
	defer owner.Close()
	defer diagnostic.Close()
	if stepLock := inheritedHeavyStepLock(); stepLock != nil {
		defer stepLock.Close()
	}
	stepTmp := os.Getenv(HeavyStepTmpEnv)
	artifactsDir := os.Getenv(HeavyStepArtifactsEnv)
	preserveArtifacts := false
	defer func() {
		if preserveArtifacts && artifactsDir != "" && stepTmp != "" && filepath.IsAbs(stepTmp) {
			PreserveTmpArtifacts(stepTmp, artifactsDir, MaxHeavyArtifactsBytes)
		}
		if stepTmp != "" && filepath.IsAbs(stepTmp) {
			_ = scratchclean.RemoveAllForce(stepTmp)
		}
	}()
	if _, err := lock.Stat(); err != nil {
		fmt.Fprintln(os.Stderr, "heavy supervisor missing inherited lock:", err)
		return 4
	}
	if _, err := owner.Stat(); err != nil {
		fmt.Fprintln(os.Stderr, "heavy supervisor missing owner pipe:", err)
		return 4
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// EOF means the drain owner ended, including SIGKILL. The supervisor survives
	// long enough to terminate and reap its judge, retaining the inherited flock.
	go func() { var b [1]byte; _, _ = owner.Read(b[:]); cancel() }()
	if err := PrepareHeavyTree(); err != nil {
		fmt.Fprintln(os.Stderr, "heavy lifetime supervision unavailable:", err)
		return 4
	}
	if err := applyHeavySupervisorNice(); err != nil {
		_ = os.WriteFile(args[1]+".start-error", []byte(err.Error()), 0600)
		return 4
	}
	pid, startTicks, err := HeavySupervisorIdentity()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 4
	}
	cwd, err := os.Getwd()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 4
	}
	guard, err := os.OpenFile(args[1], os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		reportHeavyCleanupFailure(diagnostic, "heavy cleanup guard:", err)
		return 4
	}
	marker := HeavyCleanupMarker{PID: pid, StartTicks: startTicks, Checkout: cwd}
	if _, err = guard.WriteString(marker.Format()); err != nil {
		guard.Close()
		reportHeavyCleanupFailure(diagnostic, "heavy cleanup guard write:", err)
		return 4
	}
	if err = guard.Close(); err != nil {
		reportHeavyCleanupFailure(diagnostic, "heavy cleanup guard close:", err)
		return 4
	}
	cmd := exec.CommandContext(ctx, args[2], args[3:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.ExtraFiles = []*os.File{lock}
	env := subprocenv.FromHost().WithStrip(HeavyNiceEnv, HeavyStepTmpEnv, HeavyStepArtifactsEnv, heavyStepLockFDEnv, "TILLR_HEAVY_LOCK_FD")
	if args[0] == "declaration" {
		env = env.WithSet("TILLR_HEAVY_LOCK_FD", "3")
	}
	env = env.WithSet(HeavyCleanupOwnerEnv, cleanupOwnerToken(marker))
	env.Apply(cmd)
	// The supervisor adopts every orphan the command leaves; it reaps them as they exit
	// rather than only after the command ends (reapWhileSupervising).
	started := make(chan int, 1)
	stopReaping := ReapWhileSupervising(started)
	notify := func(pid int) { started <- pid }
	if args[0] == "declaration" {
		err = RunHeavyDeclarationGroupStarted(cmd, notify)
	} else {
		err = RunCheckGroupStarted(cmd, notify)
	}
	stopReaping()
	if cmd.Process == nil && err != nil {
		if reportErr := os.WriteFile(args[1]+".start-error", []byte(err.Error()), 0600); reportErr != nil {
			reportHeavyCleanupFailure(diagnostic, "heavy startup diagnostic:", reportErr)
			return 4
		}
	}
	if cleanupErr := FinishHeavyTree(); cleanupErr != nil {
		reportHeavyCleanupFailure(diagnostic, "heavy cleanup unconfirmed:", cleanupErr)
		return 4
	}
	if cleanupErr := os.Remove(args[1]); cleanupErr != nil {
		reportHeavyCleanupFailure(diagnostic, "heavy cleanup acknowledgement:", cleanupErr)
		return 4
	}
	if err == nil {
		return 0
	}
	preserveArtifacts = true
	if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() >= 0 {
		return cmd.ProcessState.ExitCode()
	}
	fmt.Fprintln(os.Stderr, "heavy supervisor:", err)
	return 4
}

// Each failure writes once, below pipe capacity, so the owner can read after exit.
// This pipe is not inherited by the judge: a surviving descendant cannot hold it open.
func reportHeavyCleanupFailure(diagnostic *os.File, prefix string, err error) {
	message := fmt.Sprintln(prefix, err)
	tail := message[max(0, len(message)-heavyCleanupStderrBytes):]
	_, _ = io.WriteString(diagnostic, tail)
	_, _ = io.WriteString(os.Stderr, message)
}

func superviseStep(args []string) int {
	if len(args) < 2 {
		fmt.Fprintln(os.Stderr, "step supervisor needs a start-error path and command")
		return 2
	}
	owner := os.NewFile(3, "step owner pipe")
	defer owner.Close()
	if stepLock := inheritedHeavyStepLock(); stepLock != nil {
		defer stepLock.Close()
	}
	stepTmp := os.Getenv(HeavyStepTmpEnv)
	artifactsDir := os.Getenv(HeavyStepArtifactsEnv)
	preserveArtifacts := false
	defer func() {
		if preserveArtifacts && artifactsDir != "" && stepTmp != "" && filepath.IsAbs(stepTmp) {
			PreserveTmpArtifacts(stepTmp, artifactsDir, MaxHeavyArtifactsBytes)
		}
		if stepTmp != "" && filepath.IsAbs(stepTmp) {
			_ = scratchclean.RemoveAllForce(stepTmp)
		}
	}()
	if _, err := owner.Stat(); err != nil {
		fmt.Fprintln(os.Stderr, "step supervisor missing owner pipe:", err)
		return 4
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { var b [1]byte; _, _ = owner.Read(b[:]); cancel() }()
	if err := PrepareHeavyTree(); err != nil {
		fmt.Fprintln(os.Stderr, "step lifetime supervision unavailable:", err)
		return 4
	}
	if err := applyHeavySupervisorNice(); err != nil {
		_ = os.WriteFile(args[0], []byte(err.Error()), 0600)
		return 4
	}
	cmd := exec.CommandContext(ctx, args[1], args[2:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	subprocenv.FromHost().WithStrip(HeavyNiceEnv, HeavyStepTmpEnv, HeavyStepArtifactsEnv, heavyStepLockFDEnv).Apply(cmd)
	started := make(chan int, 1)
	stopReaping := ReapWhileSupervising(started)
	err := RunCheckGroupStarted(cmd, func(pid int) { started <- pid })
	stopReaping()
	if cmd.Process == nil && err != nil {
		if reportErr := os.WriteFile(args[0], []byte(err.Error()), 0600); reportErr != nil {
			fmt.Fprintln(os.Stderr, "step startup diagnostic:", reportErr)
			return 4
		}
	}
	if cleanupErr := FinishHeavyTree(); cleanupErr != nil {
		fmt.Fprintln(os.Stderr, "step cleanup unconfirmed:", cleanupErr)
		return 4
	}
	if err == nil {
		return 0
	}
	preserveArtifacts = true
	if cmd.ProcessState != nil && cmd.ProcessState.ExitCode() >= 0 {
		return cmd.ProcessState.ExitCode()
	}
	fmt.Fprintln(os.Stderr, "step supervisor:", err)
	return 4
}

type heavySupervisorStartedKey struct{}

// WithSupervisorStarted attaches a callback invoked with the heavy supervisor's
// PID (= PGID) immediately after the supervisor process starts.
func WithSupervisorStarted(ctx context.Context, fn func(pid int)) context.Context {
	if fn == nil {
		return ctx
	}
	return context.WithValue(ctx, heavySupervisorStartedKey{}, fn)
}

// TerminateHeavySupervisorGroup sends SIGTERM to a live supervisor process group and
// reports whether it has exited within grace. It never SIGKILLs the supervisor: the
// supervisor owns its descendants' cleanup, and killing it strands them and leaves a
// cleanup guard that no live process will acknowledge. An inspection error is not an
// exit, so it reports false. Callers that must wait for the lock repeat the call.
func TerminateHeavySupervisorGroup(pid int, startTicks string, grace time.Duration) bool {
	if pid <= 0 || startTicks == "" {
		return true
	}
	running, err := HeavySupervisorRunning(pid, startTicks)
	if err != nil {
		return false
	}
	if !running {
		return true
	}
	_ = procgroup.Signal(pid, syscall.SIGTERM)
	if grace <= 0 {
		grace = CheckGroupGrace
	}
	deadline := time.Now().Add(grace)
	for {
		running, err = HeavySupervisorRunning(pid, startTicks)
		if err != nil {
			return false
		}
		if !running {
			return true
		}
		if !time.Now().Before(deadline) {
			return false
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func stableTillrDrainExecutable() (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	// Go test binaries register the internal supervisor face in init. Re-exec the test
	// binary itself rather than resolving a production launcher from PATH, whose launch
	// machinery is outside the Landlock policy and cannot safely supervise the fixture.
	if strings.HasSuffix(filepath.Base(strings.TrimSuffix(self, " (deleted)")), ".test") {
		return self, nil
	}
	resolved, resolveErr := siblings.ResolveExecutable(self, "tillr-drain", exec.LookPath)
	if resolveErr == nil {
		return resolved, nil
	}
	return self, nil
}

func RunSupervisedTree(cmd *exec.Cmd) error {
	return runSupervisedTree(context.Background(), cmd, nil)
}

func runSupervisedTree(ctx context.Context, cmd *exec.Cmd, stepLock *os.File) error {
	self, err := stableTillrDrainExecutable()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "tillr-step-supervisor-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	startError := filepath.Join(tmp, "start-error")
	owner, life, err := os.Pipe()
	if err != nil {
		return err
	}
	defer life.Close()
	argv := append([]string{"--tillr-heavy-supervisor", "step", startError}, cmd.Args...)
	cmd.Path = self
	cmd.Args = append([]string{self}, argv...)
	cmd.ExtraFiles = append(cmd.ExtraFiles, owner)
	passHeavyStepLock(cmd, stepLock)
	err = func() error {
		defer owner.Close()
		return runHeavySupervisorGroupContext(ctx, cmd)
	}()
	if raw, readErr := os.ReadFile(startError); readErr == nil {
		return &HeavyCommandNotStarted{detail: string(raw)}
	} else if !os.IsNotExist(readErr) {
		return readErr
	}
	return err
}

// passHeavyStepLock keeps the proof root fenced even after the allocating
// process dies, until the supervisor has reaped the command tree and removed scratch.
func passHeavyStepLock(cmd *exec.Cmd, lock *os.File) {
	env := subprocenv.FromBase(cmd.Environ()).WithStrip(heavyStepLockFDEnv)
	if lock != nil {
		env = env.WithSet(heavyStepLockFDEnv, strconv.Itoa(3+len(cmd.ExtraFiles)))
		cmd.ExtraFiles = append(cmd.ExtraFiles, lock)
	}
	env.Apply(cmd)
}

func inheritedHeavyStepLock() *os.File {
	fd, err := strconv.Atoi(os.Getenv(heavyStepLockFDEnv))
	if err != nil || fd < 4 {
		return nil
	}
	syscall.CloseOnExec(fd)
	return os.NewFile(uintptr(fd), "heavy step scratch lock")
}

func RunOwnedHeavy(ctx context.Context, cmd *exec.Cmd, mode string, stepLocks ...*os.File) error {
	var stepLock *os.File
	if len(stepLocks) > 0 {
		stepLock = stepLocks[0]
	}
	// A required check at a candidate's gate is not the runner's: its subreaper
	// supervisor ends the whole tree before the call returns.
	if unowned, _ := ctx.Value(HeavyUnownedKey{}).(bool); unowned {
		return runSupervisedTree(ctx, cmd, stepLock)
	}
	ownership, ok := ctx.Value(HeavyOwnershipKey{}).(HeavyOwnership)
	if !ok {
		return Externalf("heavy judge has no runner ownership")
	}
	self, err := stableTillrDrainExecutable()
	if err != nil {
		return err
	}
	// Each run writes its own guard (see newHeavyCleanupGuard), so a guard that is
	// already present belongs to a run that has not reconciled it; never reuse it.
	if _, err := os.Lstat(ownership.Guard); err == nil {
		return &heavyCleanupUnconfirmed{detail: fmt.Sprintf("cleanup guard %s already exists for this run; independently recover descendants named by it before clearing that guard", ownership.Guard)}
	} else if !os.IsNotExist(err) {
		return err
	}
	startError := ownership.Guard + heavyStartErrorSuffix
	if err := os.Remove(startError); err != nil && !os.IsNotExist(err) {
		return err
	}
	diagnostic, diagnosticWriter, err := os.Pipe()
	if err != nil {
		return err
	}
	defer diagnostic.Close()
	argv := append([]string{"--tillr-heavy-supervisor", mode, ownership.Guard}, cmd.Args...)
	// Keep the original command's streams, environment and checkout, replacing only
	// its execution with the lifetime supervisor. The owner pipe has no writer in children.
	cmd.Path = self
	cmd.Args = append([]string{self}, argv...)
	cmd.ExtraFiles = append(cmd.ExtraFiles, ownership.Lock, ownership.Owner, diagnosticWriter)
	passHeavyStepLock(cmd, stepLock)
	err = runHeavySupervisorGroupContext(ctx, cmd)
	_ = diagnosticWriter.Close()
	if _, observeErr := os.Stat(ownership.Guard); observeErr == nil || !os.IsNotExist(observeErr) {
		markerState := "marker still exists"
		if observeErr != nil {
			markerState = fmt.Sprintf("marker stat error: %q", observeErr)
		}
		exitStatus := "exit status 0"
		if err != nil {
			exitStatus = err.Error()
		}
		raw, readErr := io.ReadAll(io.LimitReader(diagnostic, heavyCleanupStderrBytes))
		stderr := strings.Join(strings.Fields(string(raw)), " ")
		if readErr != nil {
			stderr = fmt.Sprintf("could not read cleanup stderr: %v", readErr)
		}
		return &heavyCleanupUnconfirmed{detail: fmt.Sprintf("cleanup not acknowledged; checkout retained; %s; supervisor: %q; cleanup stderr tail: %q; independently recover descendants named by %q before clearing that guard", markerState, exitStatus, stderr, ownership.Guard)}
	}
	if raw, readErr := os.ReadFile(startError); readErr == nil {
		return &HeavyCommandNotStarted{detail: string(raw)}
	} else if !os.IsNotExist(readErr) {
		return readErr
	}
	return err
}

// Cancellation requests cleanup; it does not impose a deadline on the process
// that owns and acknowledges that cleanup. Only its exit releases the checkout.
func runHeavySupervisorGroup(cmd *exec.Cmd) error {
	return runHeavySupervisorGroupContext(context.Background(), cmd)
}

func runHeavySupervisorGroupContext(ctx context.Context, cmd *exec.Cmd) error {
	preserveSetpgid(cmd)
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		err := procgroup.Signal(cmd.Process.Pid, syscall.SIGTERM)
		if err == syscall.ESRCH {
			return nil
		}
		return err
	}
	cmd.WaitDelay = 0
	started, _ := ctx.Value(heavySupervisorStartedKey{}).(func(int))
	return StartAndWait(cmd, started)
}

func applyHeavySupervisorNice() error {
	ioPol := procgroup.ResolvePriorityPolicy(0, nil, []string{"TILLR_DRAIN_IONICE"})
	_ = procgroup.ApplyIONiceBestEffort(0, ioPol.IONiceClass, ioPol.IONiceLevel)

	raw := strings.TrimSpace(os.Getenv(HeavyNiceEnv))
	if raw == "" {
		return nil
	}
	target, err := strconv.Atoi(raw)
	if err != nil {
		return fmt.Errorf("invalid %s=%q: %w", HeavyNiceEnv, raw, err)
	}
	if err := procgroup.ApplyNiceBestEffort(0, target); err != nil {
		return fmt.Errorf("setpriority(%d): %w", target, err)
	}
	return nil
}

type HeavyCleanupMarker struct {
	PID        int
	StartTicks string
	Checkout   string
}

func (m HeavyCleanupMarker) Format() string {
	return fmt.Sprintf("supervisor_pid=%d\nstart_ticks=%s\ncheckout=%q\ncleanup=pending\n", m.PID, m.StartTicks, m.Checkout)
}

func parseHeavyCleanupMarker(raw []byte) (HeavyCleanupMarker, error) {
	var m HeavyCleanupMarker
	var hasPID, hasStart, hasCheckout, hasPending bool
	text := strings.TrimSuffix(string(raw), "\n")
	if text == "" {
		return m, fmt.Errorf("empty cleanup marker")
	}
	for _, line := range strings.Split(text, "\n") {
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return m, fmt.Errorf("malformed line %q", line)
		}
		switch key {
		case "supervisor_pid":
			if hasPID {
				return m, fmt.Errorf("duplicate supervisor_pid")
			}
			pid, err := strconv.Atoi(val)
			if err != nil || pid <= 0 {
				return m, fmt.Errorf("invalid supervisor_pid %q", val)
			}
			m.PID, hasPID = pid, true
		case "start_ticks":
			if hasStart {
				return m, fmt.Errorf("duplicate start_ticks")
			}
			if _, err := strconv.ParseUint(val, 10, 64); err != nil {
				return m, fmt.Errorf("invalid start_ticks %q", val)
			}
			m.StartTicks, hasStart = val, true
		case "checkout":
			if hasCheckout {
				return m, fmt.Errorf("duplicate checkout")
			}
			checkout, err := strconv.Unquote(val)
			if err != nil || checkout == "" || !filepath.IsAbs(checkout) {
				return m, fmt.Errorf("invalid checkout %q", val)
			}
			m.Checkout, hasCheckout = filepath.Clean(checkout), true
		case "cleanup":
			if hasPending || val != "pending" {
				return m, fmt.Errorf("unexpected cleanup=%q", val)
			}
			hasPending = true
		default:
			return m, fmt.Errorf("unknown field %q", key)
		}
	}
	if !hasPID || !hasStart || !hasCheckout || !hasPending {
		return m, fmt.Errorf("incomplete cleanup marker")
	}
	return m, nil
}

// HeavyReplayGuard names the cleanup guard of the second checkout an earlier build's early
// recovery used. No run writes it now; recovery still finishes one a killed run left behind.
const HeavyReplayGuard = "heavy.replay-cleanup-pending"

// RecoverHeavyCleanupGuards inspects any cleanup guard a killed runner left in dir.
// When a guard names a supervisor incarnation (supervisor_pid and start_ticks) that
// is no longer running, it finishes the checkout and marker cleanup the guard
// describes and continues. When the supervisor is still running or its state cannot
// be confirmed, it leaves the checkout and guard in place and returns why.
func RecoverHeavyCleanupGuards(ctx context.Context, root, dir string) (string, error) {
	return RecoverHeavyCleanupGuardsWithLock(ctx, root, dir, nil)
}

func RecoverHeavyCleanupGuardsWithLock(ctx context.Context, root, dir string, withLock func(context.Context, string, func() error) error) (string, error) {
	unconfirmed, _, err := RecoverHeavyCleanupGuardsDetailed(ctx, root, dir, withLock)
	return unconfirmed, err
}

type HeavyCleanupRecovery struct {
	Guard  string
	Marker HeavyCleanupMarker
}

// RecoverHeavyCleanupGuardsDetailed returns the guards recovered during this call.
// The result excludes live or unconfirmed supervisors so callers can audit cleanup
// without treating an untouched marker as a recovery.
func RecoverHeavyCleanupGuardsDetailed(ctx context.Context, root, dir string, withLock func(context.Context, string, func() error) error) (string, []HeavyCleanupRecovery, error) {
	var recovered []HeavyCleanupRecovery
	names, err := listHeavyCleanupGuards(dir)
	if err != nil {
		return fmt.Sprintf("cannot list cleanup guards in %s: %v", dir, err), recovered, nil
	}
	names = append(names, HeavyReplayGuard)
	for _, name := range names {
		guard := filepath.Join(dir, name)
		raw, err := os.ReadFile(guard)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return fmt.Sprintf("cannot read %s: %v", guard, err), recovered, nil
		}
		marker, err := parseHeavyCleanupMarker(raw)
		if err != nil {
			return fmt.Sprintf("independent process recovery must inspect and clear %s (%v)", guard, err), recovered, nil
		}
		running, err := HeavySupervisorRunning(marker.PID, marker.StartTicks)
		if err != nil {
			return fmt.Sprintf("cannot confirm supervisor %d (start_ticks=%s) for %s: %v", marker.PID, marker.StartTicks, guard, err), recovered, nil
		}
		if running {
			return fmt.Sprintf("supervisor %d (start_ticks=%s) is still running for %s", marker.PID, marker.StartTicks, guard), recovered, nil
		}
		holders, err := checkoutHolders(marker)
		if err != nil {
			return fmt.Sprintf("cannot attribute processes in checkout %s for %s: %v", marker.Checkout, guard, err), recovered, nil
		}
		if len(holders) > 0 {
			return fmt.Sprintf("processes %v of supervisor %d still run in checkout %s; cleanup not confirmed for %s", holders, marker.PID, marker.Checkout, guard), recovered, nil
		}
		if err := finishHeavyCleanupGuard(ctx, root, dir, guard, marker, withLock); err != nil {
			if ctx.Err() != nil {
				return "", recovered, ctx.Err()
			}
			return fmt.Sprintf("finishing %s failed: %v", guard, err), recovered, nil
		}
		HeavyProgressReport(ctx, "loop: heavy recovered %s after supervisor %d (%s) exited\n", name, marker.PID, marker.StartTicks)
		recovered = append(recovered, HeavyCleanupRecovery{Guard: name, Marker: marker})
	}
	return "", recovered, nil
}

func finishHeavyCleanupGuard(ctx context.Context, root, dir, guard string, marker HeavyCleanupMarker, withLock func(context.Context, string, func() error) error) error {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	gitCommon := filepath.Clean(filepath.Dir(dir))
	if within(absRoot, []string{marker.Checkout}) || within(gitCommon, []string{marker.Checkout}) || within(marker.Checkout, []string{gitCommon}) {
		return fmt.Errorf("checkout %s overlaps repository %s", marker.Checkout, absRoot)
	}
	if realCheckout, err := filepath.EvalSymlinks(marker.Checkout); err == nil {
		if realRoot, err := filepath.EvalSymlinks(absRoot); err == nil && within(realRoot, []string{realCheckout}) {
			return fmt.Errorf("checkout %s overlaps repository %s", marker.Checkout, absRoot)
		}
		if realGitCommon, err := filepath.EvalSymlinks(gitCommon); err == nil {
			if within(realGitCommon, []string{realCheckout}) || within(realCheckout, []string{realGitCommon}) {
				return fmt.Errorf("checkout %s overlaps git directory %s", marker.Checkout, gitCommon)
			}
		}
	}
	if err := withRegistryLockOrDefault(ctx, root, withLock, func() error {
		_, _ = heavy.GitOutput(context.Background(), root, "worktree", "remove", "--force", marker.Checkout)
		return os.RemoveAll(marker.Checkout)
	}); err != nil {
		return err
	}
	if err := os.Remove(guard + heavyStartErrorSuffix); err != nil && !os.IsNotExist(err) {
		return err
	}
	if err := os.Remove(guard); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
