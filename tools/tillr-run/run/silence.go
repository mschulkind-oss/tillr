package run

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DefaultSilenceTimeout is how long a run's parent output stream (run.log) may
// remain silent (zero new bytes written) before the silence watchdog terminates
// the child process group and marked descendants.
const DefaultSilenceTimeout = 15 * time.Minute

// IsBufferedEnvelopeBackend reports whether backend or adapter uses a buffered
// single-envelope dialect (writing one JSON object only when the run finishes,
// leaving run.log at 0 bytes during execution) rather than a streaming log.
func IsBufferedEnvelopeBackend(backend, adapter string) bool {
	b := strings.ToLower(strings.TrimSpace(backend))
	if b == "agy" || strings.HasPrefix(b, "agy-") {
		return true
	}
	base := strings.ToLower(filepath.Base(strings.TrimSpace(adapter)))
	return base == "run-agy"
}

// readWorktreeHead returns the resolved commit SHA of HEAD in workDir using
// direct file reads (supporting both regular repositories and git worktrees).
// Returns "" if workDir is empty or not a git repository.
func readWorktreeHead(workDir string) string {
	if workDir == "" {
		return ""
	}
	dotGit := filepath.Join(workDir, ".git")
	info, err := os.Stat(dotGit)
	if err != nil {
		return ""
	}
	gitDir := dotGit
	if !info.IsDir() {
		raw, err := os.ReadFile(dotGit)
		if err != nil {
			return ""
		}
		line := strings.TrimSpace(string(raw))
		const prefix = "gitdir:"
		if !strings.HasPrefix(line, prefix) {
			return ""
		}
		target := strings.TrimSpace(strings.TrimPrefix(line, prefix))
		if !filepath.IsAbs(target) {
			target = filepath.Join(workDir, target)
		}
		gitDir = filepath.Clean(target)
	}
	headRaw, err := os.ReadFile(filepath.Join(gitDir, "HEAD"))
	if err != nil {
		return ""
	}
	head := strings.TrimSpace(string(headRaw))
	const refPrefix = "ref:"
	if !strings.HasPrefix(head, refPrefix) {
		return head
	}
	ref := strings.TrimSpace(strings.TrimPrefix(head, refPrefix))
	if refRaw, err := os.ReadFile(filepath.Join(gitDir, ref)); err == nil {
		return strings.TrimSpace(string(refRaw))
	}
	if commonRaw, err := os.ReadFile(filepath.Join(gitDir, "commondir")); err == nil {
		common := strings.TrimSpace(string(commonRaw))
		if !filepath.IsAbs(common) {
			common = filepath.Join(gitDir, common)
		}
		if refRaw, err := os.ReadFile(filepath.Join(filepath.Clean(common), ref)); err == nil {
			return strings.TrimSpace(string(refRaw))
		}
	}
	return head
}

// progressFileSignature returns a lightweight size/mtime signature for the
// run's progress file so buffered-envelope liveness checks detect new progress
// events without parsing the whole file.
func progressFileSignature(durableDir string) string {
	if durableDir == "" {
		return ""
	}
	return progressFileSignatureAt(filepath.Join(durableDir, "progress"))
}

func progressFileSignatureAt(path string) string {
	if path == "" {
		return ""
	}
	info, err := os.Stat(path)
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%d:%d", info.Size(), info.ModTime().UnixNano())
}

type silenceWatchdog struct {
	threshold    time.Duration
	after        func(time.Duration) <-chan time.Time
	timer        *time.Timer
	ch           <-chan time.Time
	lastRevision int64
	timedOut     bool
	paused       bool
}

func newSilenceWatchdog(threshold time.Duration, after func(time.Duration) <-chan time.Time, initialRevision int64) *silenceWatchdog {
	if threshold < 0 {
		return nil
	}
	if threshold == 0 {
		threshold = DefaultSilenceTimeout
	}
	w := &silenceWatchdog{
		threshold:    threshold,
		after:        after,
		lastRevision: initialRevision,
	}
	if after != nil {
		w.ch = after(threshold)
	} else {
		w.timer = time.NewTimer(threshold)
		w.ch = w.timer.C
	}
	return w
}

func (w *silenceWatchdog) stop() {
	if w == nil {
		return
	}
	w.ch = nil
	if w.timer == nil {
		return
	}
	if !w.timer.Stop() {
		select {
		case <-w.timer.C:
		default:
		}
	}
}

func (w *silenceWatchdog) reset() {
	if w == nil {
		return
	}
	if w.after != nil {
		w.ch = w.after(w.threshold)
		return
	}
	if !w.timer.Stop() {
		select {
		case <-w.timer.C:
		default:
		}
	}
	w.timer.Reset(w.threshold)
	w.ch = w.timer.C
}

func (w *silenceWatchdog) pause() {
	if w == nil || w.paused {
		return
	}
	w.paused = true
	w.stop()
}

func (w *silenceWatchdog) resume() {
	if w == nil || !w.paused {
		return
	}
	w.paused = false
	w.reset()
}

func (w *silenceWatchdog) noteProgress(revision int64) bool {
	if w == nil {
		return false
	}
	if revision > w.lastRevision {
		w.lastRevision = revision
		if !w.paused {
			w.reset()
		}
		return true
	}
	return false
}
