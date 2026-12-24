// Package forwardprogress defines the bounded native stream clock shared by runners and viewers.
package forwardprogress

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

const (
	// SidecarSuffix names the snapshot tillr-run writes beside an append-only run log.
	SidecarSuffix = ".forward-progress.json"
	readTailBytes = int64(256 * 1024)
)

// Snapshot is the native four-field forward-progress contract. It intentionally carries
// no command arguments, output, tool target, or watchdog-derived observation.
type Snapshot struct {
	CurrentRequestAt *string `json:"currentRequestAt"`
	LastRequestAt    *string `json:"lastRequestAt"`
	LastProgressAt   *string `json:"lastProgressAt"`
	Phase            string  `json:"phase"`
}

// HasEvidence reports whether a native stream event supplied any part of the snapshot.
func (s Snapshot) HasEvidence() bool {
	return s.CurrentRequestAt != nil || s.LastRequestAt != nil || s.LastProgressAt != nil || s.Phase != ""
}

// Clock applies native stream events in wire order.
type Clock struct{ snapshot Snapshot }

// NewClock starts an empty clock, which reports no age until real stream evidence arrives.
func NewClock() *Clock { return &Clock{} }

// FromSnapshot resumes a clock from a previously persisted snapshot.
func FromSnapshot(s Snapshot) *Clock { return &Clock{snapshot: s} }

// Snapshot returns a copy of the current four-field value.
func (c *Clock) Snapshot() Snapshot {
	if c == nil {
		return Snapshot{}
	}
	return c.snapshot
}

// Observe applies one complete JSON event from a historical log. It uses only
// timestamps carried by the event, so a reader never invents an age from file state.
func (c *Clock) Observe(line []byte) bool { return c.ObserveAt(line, time.Time{}) }

// ObserveAt applies a live native event and uses observedAt only for LastProgressAt
// when that recognized event carries no native timestamp. Current and last request
// clocks still require the exact request_start timestamp.
func (c *Clock) ObserveAt(line []byte, observedAt time.Time) bool {
	if c == nil {
		return false
	}
	var event map[string]any
	if json.Unmarshal(line, &event) != nil || event == nil {
		return false
	}
	before := c.snapshot
	c.apply(event, observedAt)
	return !sameSnapshot(before, c.snapshot)
}

func sameSnapshot(a, b Snapshot) bool {
	return stringValue(a.CurrentRequestAt) == stringValue(b.CurrentRequestAt) &&
		stringValue(a.LastRequestAt) == stringValue(b.LastRequestAt) &&
		stringValue(a.LastProgressAt) == stringValue(b.LastProgressAt) &&
		a.Phase == b.Phase
}

func stringValue(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func (c *Clock) apply(event map[string]any, observedAt time.Time) {
	kind, _ := event["type"].(string)
	at := eventTimestamp(event)
	progressAt := at
	if progressAt == nil && !observedAt.IsZero() {
		observed := observedAt.UTC().Format(time.RFC3339Nano)
		progressAt = &observed
	}
	progress := func(phase string) {
		if phase != "" {
			c.snapshot.Phase = phase
		}
		if progressAt != nil {
			c.snapshot.LastProgressAt = progressAt
		}
	}

	switch kind {
	case "request_start":
		if at != nil {
			c.snapshot.CurrentRequestAt = at
			c.snapshot.LastRequestAt = at
		}
		progress("waiting")
	case "message_start":
		if assistantGeneration(event) {
			c.snapshot.Phase = "streaming"
		}
	case "message_update":
		if assistantGeneration(event) {
			progress("streaming")
		}
	case "message_end":
		if assistantGeneration(event) {
			progress("quiet")
			c.snapshot.CurrentRequestAt = nil
		}
	case "turn_end", "result":
		progress("quiet")
		c.snapshot.CurrentRequestAt = nil
	case "assistant":
		// Claude Code's assistant item is a completed native generation result.
		progress("quiet")
	case "tool_execution_start", "tool_execution_update":
		progress("tool")
	case "tool_execution_end":
		progress("waiting")
	}
}

func assistantGeneration(event map[string]any) bool {
	if _, ok := event["assistantMessageEvent"]; ok {
		return true
	}
	message, ok := event["message"].(map[string]any)
	if !ok {
		return false
	}
	role, _ := message["role"].(string)
	return role == "assistant"
}

func eventTimestamp(event map[string]any) *string {
	if at := timestampValue(event["timestamp"]); at != nil {
		return at
	}
	if message, ok := event["message"].(map[string]any); ok {
		return timestampValue(message["timestamp"])
	}
	return nil
}

func timestampValue(raw any) *string {
	switch value := raw.(type) {
	case float64:
		if value <= 0 || math.IsNaN(value) || math.IsInf(value, 0) {
			return nil
		}
		out := time.UnixMilli(int64(value)).UTC().Format(time.RFC3339Nano)
		return &out
	case json.Number:
		ms, err := value.Int64()
		if err != nil || ms <= 0 {
			return nil
		}
		out := time.UnixMilli(ms).UTC().Format(time.RFC3339Nano)
		return &out
	case string:
		if parsed, err := time.Parse(time.RFC3339Nano, value); err == nil {
			out := parsed.UTC().Format(time.RFC3339Nano)
			return &out
		}
	case nil:
		return nil
	default:
		if n, err := strconv.ParseInt(fmt.Sprint(value), 10, 64); err == nil && n > 0 {
			out := time.UnixMilli(n).UTC().Format(time.RFC3339Nano)
			return &out
		}
	}
	return nil
}

// SidecarPath is the one path spelling shared by the writer and all readers.
func SidecarPath(logPath string) string {
	if logPath == "" {
		return ""
	}
	return logPath + SidecarSuffix
}

// LoadSidecar reads a runner-produced snapshot without repairing or inventing evidence.
func LoadSidecar(logPath string) (Snapshot, bool, error) {
	path := SidecarPath(logPath)
	if path == "" {
		return Snapshot{}, false, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Snapshot{}, false, nil
	}
	if err != nil {
		return Snapshot{}, false, err
	}
	var snapshot Snapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return Snapshot{}, false, err
	}
	return snapshot, snapshot.HasEvidence(), nil
}

// WriteSidecar atomically publishes the bounded snapshot beside the run log.
func WriteSidecar(logPath string, snapshot Snapshot) error {
	path := SidecarPath(logPath)
	if path == "" {
		return nil
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".forward-progress-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(raw); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpPath, path)
}

// ReadLog prefers the native sidecar and falls back to a bounded tail for old runs.
func ReadLog(logPath string) (Snapshot, bool) {
	if snapshot, ok, err := LoadSidecar(logPath); err == nil && ok {
		return snapshot, true
	}
	f, err := os.Open(logPath)
	if err != nil {
		return Snapshot{}, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return Snapshot{}, false
	}
	start := info.Size() - readTailBytes
	if start < 0 {
		start = 0
	}
	if _, err := f.Seek(start, io.SeekStart); err != nil {
		return Snapshot{}, false
	}
	reader := bufio.NewReader(io.LimitReader(f, readTailBytes))
	if start > 0 {
		_, _ = reader.ReadBytes('\n')
	}
	clock := NewClock()
	for {
		line, err := reader.ReadBytes('\n')
		if len(bytes.TrimSpace(line)) > 0 {
			clock.Observe(line)
		}
		if err != nil {
			break
		}
	}
	snapshot := clock.Snapshot()
	return snapshot, snapshot.HasEvidence()
}

// FormatCell renders the bounded 5-column age and 9-column phase slot. Missing native
// timestamps produce blank age rather than an age from a poll or file modification.
func FormatCell(snapshot Snapshot, now time.Time) string {
	if !snapshot.HasEvidence() {
		return ""
	}
	age := ""
	if snapshot.LastProgressAt != nil {
		if at, err := time.Parse(time.RFC3339Nano, *snapshot.LastProgressAt); err == nil {
			age = compactAge(now.Sub(at))
		}
	}
	phase := snapshot.Phase
	if len(phase) > 9 {
		phase = phase[:9]
	}
	return fmt.Sprintf("%5s %-9s", age, phase)
}

func compactAge(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	seconds := int64(d / time.Second)
	switch {
	case seconds < 60:
		return fmt.Sprintf("%ds", seconds)
	case seconds < 10*60:
		return fmt.Sprintf("%dm%02ds", seconds/60, seconds%60)
	case seconds < 60*60:
		return fmt.Sprintf("%dm", seconds/60)
	case seconds < 24*60*60:
		return fmt.Sprintf("%dh", seconds/(60*60))
	default:
		days := seconds / (24 * 60 * 60)
		if days > 9999 {
			days = 9999
		}
		return fmt.Sprintf("%dd", days)
	}
}
