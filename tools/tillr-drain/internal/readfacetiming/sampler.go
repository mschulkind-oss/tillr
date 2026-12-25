package readfacetiming

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr-drain/internal/telemetrydb"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

const (
	// ObjectType is the store event object_type for drain.read-face-timing events.
	ObjectType = "read_face"

	DefaultInitialDelay  = 30 * time.Second
	DefaultCycleInterval = 5 * time.Minute
	DefaultCeiling       = 10 * time.Minute

	MaxStderrBytes  = 4 * 1024
	MaxErrorBytes   = 512
	TimeoutExitCode = 124
)

// MedianQuery reads at most the 11 newest earlier successful samples for one
// read face via events_by_object so its cost never grows with the event log.
const MedianQuery = `SELECT json_extract(payload, '$.wall_ms')
	FROM events INDEXED BY events_by_object
	WHERE object_id = ? AND object_type = 'read_face' AND kind = ?
	  AND json_extract(payload, '$.exit_code') = 0
	ORDER BY seq DESC LIMIT 11`

// DefaultFaces returns the default list of read faces sampled by the loop.
func DefaultFaces() []string {
	return []string{"drain.why"}
}

// Payload is the drain.read-face-timing event payload.
type Payload struct {
	Face           string `json:"face"`
	WallMS         int64  `json:"wall_ms"`
	ExitCode       int    `json:"exit_code"`
	TimedOut       bool   `json:"timed_out,omitempty"`
	OutputBytes    int64  `json:"output_bytes"`
	EventHeadSeq   int64  `json:"event_head_seq"`
	WALBytes       int64  `json:"wal_bytes"`
	Median12WallMS *int64 `json:"median12_wall_ms,omitempty"`
	Error          string `json:"error,omitempty"`
}

// Config configures the single-flight read-face timing sampler.
type Config struct {
	StorePath     string
	Root          string
	PolicyRef     string
	Faces         []string // nil uses DefaultFaces(); non-nil empty disables sampling
	InitialDelay  time.Duration
	CycleInterval time.Duration
	Ceiling       time.Duration
	Now           func() time.Time
	Timer         func(time.Duration) (<-chan time.Time, func())
	Executable    func() (string, error)
	Stderr        io.Writer
	OnSample      func(face string)
	ShouldSample  func(face string) bool
}

// Run runs the single-flight sampler until ctx is cancelled. It returns
// immediately without arming a timer when the resolved face list is empty.
func Run(ctx context.Context, cfg Config) {
	faces := cfg.Faces
	if faces == nil {
		faces = DefaultFaces()
	}
	if len(faces) == 0 {
		return
	}
	if cfg.StorePath == "" {
		<-ctx.Done()
		return
	}

	initialDelay := cfg.InitialDelay
	if initialDelay <= 0 {
		initialDelay = DefaultInitialDelay
	}
	cycleInterval := cfg.CycleInterval
	if cycleInterval <= 0 {
		cycleInterval = DefaultCycleInterval
	}
	ceiling := cfg.Ceiling
	if ceiling <= 0 {
		ceiling = DefaultCeiling
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	timerFn := cfg.Timer
	if timerFn == nil {
		timerFn = func(d time.Duration) (<-chan time.Time, func()) {
			t := time.NewTimer(d)
			return t.C, func() { t.Stop() }
		}
	}
	stderrOut := cfg.Stderr
	if stderrOut == nil {
		stderrOut = os.Stderr
	}

	if !waitTimer(ctx, timerFn, initialDelay) {
		return
	}

	for {
		for _, face := range faces {
			if ctx.Err() != nil {
				return
			}
			if cfg.ShouldSample != nil && !cfg.ShouldSample(face) {
				continue
			}
			p, ok := sampleOne(ctx, face, cfg, ceiling, now)
			if !ok || ctx.Err() != nil {
				return
			}
			if err := AppendTiming(ctx, cfg.StorePath, p, now().UTC()); err != nil && ctx.Err() == nil {
				fmt.Fprintf(stderrOut, "drain: could not publish read-face timing for %s: %v\n", face, err)
			}
			if cfg.OnSample != nil {
				cfg.OnSample(face)
			}
		}
		if !waitTimer(ctx, timerFn, cycleInterval) {
			return
		}
	}
}

func waitTimer(ctx context.Context, timerFn func(time.Duration) (<-chan time.Time, func()), d time.Duration) bool {
	ch, stop := timerFn(d)
	defer stop()
	select {
	case <-ctx.Done():
		return false
	case <-ch:
		return true
	}
}

func sampleOne(ctx context.Context, face string, cfg Config, ceiling time.Duration, now func() time.Time) (Payload, bool) {
	start := now()
	binPath, args, err := resolveFaceCommand(face, cfg)
	if err != nil {
		if ctx.Err() != nil {
			return Payload{}, false
		}
		wallMS := max(now().Sub(start).Milliseconds(), 0)
		return Payload{
			Face:     face,
			WallMS:   wallMS,
			ExitCode: -1,
			Error:    truncateError(err.Error()),
		}, true
	}

	sampleCtx, cancel := context.WithTimeout(ctx, ceiling)
	defer cancel()

	cmd := exec.CommandContext(sampleCtx, binPath, args...)
	subprocenv.Tool(nil).Apply(cmd)
	if cfg.Root != "" {
		cmd.Dir = cfg.Root
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := procgroup.Kill(cmd.Process.Pid); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return err
		}
		return nil
	}

	var stdout countingDiscard
	stderr := &cappedBuffer{limit: MaxStderrBytes}
	cmd.Stdout = &stdout
	cmd.Stderr = stderr

	runErr := cmd.Run()
	if ctx.Err() != nil {
		return Payload{}, false
	}

	wallMS := max(now().Sub(start).Milliseconds(), 0)
	p := Payload{
		Face:        face,
		WallMS:      wallMS,
		OutputBytes: stdout.n.Load(),
	}

	switch {
	case errors.Is(sampleCtx.Err(), context.DeadlineExceeded):
		p.ExitCode = TimeoutExitCode
		p.TimedOut = true
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = fmt.Sprintf("read-face %s timed out after %s", face, ceiling)
		}
		p.Error = truncateError(msg)
	case runErr == nil:
		p.ExitCode = 0
	default:
		var exitErr *exec.ExitError
		if errors.As(runErr, &exitErr) {
			p.ExitCode = exitErr.ExitCode()
		} else {
			p.ExitCode = -1
		}
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(runErr.Error())
		}
		p.Error = truncateError(msg)
	}
	return p, true
}

func resolveFaceCommand(face string, cfg Config) (string, []string, error) {
	utility, subcmd, ok := strings.Cut(face, ".")
	if !ok || utility == "" || subcmd == "" {
		return "", nil, fmt.Errorf("invalid read face %q", face)
	}
	exeFn := cfg.Executable
	if exeFn == nil {
		exeFn = os.Executable
	}
	selfExe, err := exeFn()
	if err != nil {
		return "", nil, fmt.Errorf("resolving loop executable: %w", err)
	}
	var binPath string
	if utility == "drain" {
		binPath = selfExe
	} else {
		binPath = filepath.Join(filepath.Dir(selfExe), "tillr-"+utility)
	}
	if !filepath.IsAbs(binPath) {
		return "", nil, fmt.Errorf("resolved executable %q is not absolute", binPath)
	}
	info, err := os.Stat(binPath)
	if err != nil {
		return "", nil, fmt.Errorf("resolving %s executable %s: %w", face, binPath, err)
	}
	if info.IsDir() {
		return "", nil, fmt.Errorf("resolved %s executable %s is a directory", face, binPath)
	}

	root := cfg.Root
	if root == "" {
		root = "."
	}
	args := []string{subcmd, "--store", cfg.StorePath, "--root", root}
	if cfg.PolicyRef != "" {
		args = append(args, "--policy", cfg.PolicyRef)
	}
	args = append(args, "--json")
	return binPath, args, nil
}

// AppendTiming reads state metadata and appends one drain.read-face-timing sample
// to the isolated telemetry database.
func AppendTiming(ctx context.Context, storePath string, p Payload, at time.Time) error {
	if info, err := os.Stat(storePath + "-wal"); err == nil {
		p.WALBytes = info.Size()
	} else {
		p.WALBytes = 0
	}

	s, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return err
	}
	defer s.Close()
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		headSeq, err := r.EventHeadSeq()
		if err != nil {
			return err
		}
		p.EventHeadSeq = headSeq
		return nil
	}); err != nil {
		return err
	}
	if p.ExitCode == 0 {
		median, err := median12Telemetry(ctx, storePath, p.Face, p.WallMS)
		if err != nil {
			return err
		}
		p.Median12WallMS = median
	}
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = telemetrydb.AppendSample(ctx, storePath, telemetrydb.Sample{
		TS: at.UnixMilli(), Kind: storelog.ReadFaceTimingKind, ObjectType: ObjectType,
		ObjectID: p.Face, SubjectKey: p.Face, Payload: body,
	})
	return err
}

// Median12 computes the rolling median of the 12 newest successful samples
// (the 11 newest earlier successful samples in tx plus wallMS) for face. It
// returns nil until 12 successful samples exist.
func Median12(tx *store.Tx, face string, wallMS int64) (*int64, error) {
	return median12(tx.Query, face, wallMS)
}

func median12Telemetry(ctx context.Context, storePath, face string, wallMS int64) (*int64, error) {
	r, err := telemetrydb.OpenRead(ctx, telemetrydb.SiblingPath(storePath))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	samples, err := r.ReadByKind(ctx, storelog.ReadFaceTimingKind)
	if err != nil {
		return nil, err
	}
	window := make([]int64, 1, 12)
	window[0] = wallMS
	for i := len(samples) - 1; i >= 0 && len(window) < 12; i-- {
		var p Payload
		if err := json.Unmarshal(samples[i].Payload, &p); err != nil {
			return nil, err
		}
		if p.Face == face && p.ExitCode == 0 {
			window = append(window, p.WallMS)
		}
	}
	if len(window) < 12 {
		return nil, nil
	}
	slices.Sort(window)
	median := window[5] + (window[6]-window[5])/2
	return &median, nil
}

func median12(query func(string, ...any) (*sql.Rows, error), face string, wallMS int64) (*int64, error) {
	rows, err := query(MedianQuery, face, storelog.ReadFaceTimingKind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	window := make([]int64, 1, 12)
	window[0] = wallMS
	for rows.Next() {
		var ms int64
		if err := rows.Scan(&ms); err != nil {
			return nil, err
		}
		window = append(window, ms)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(window) < 12 {
		return nil, nil
	}
	slices.Sort(window)
	median := window[5] + (window[6]-window[5])/2
	return &median, nil
}

func truncateError(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= MaxErrorBytes {
		return s
	}
	n := MaxErrorBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.TrimSpace(s[:n])
}

type countingDiscard struct {
	n atomic.Int64
}

func (w *countingDiscard) Write(p []byte) (int, error) {
	w.n.Add(int64(len(p)))
	return len(p), nil
}

type cappedBuffer struct {
	limit int
	buf   bytes.Buffer
}

func (w *cappedBuffer) Write(p []byte) (int, error) {
	if w.buf.Len() < w.limit {
		rem := w.limit - w.buf.Len()
		if len(p) <= rem {
			w.buf.Write(p)
		} else {
			w.buf.Write(p[:rem])
		}
	}
	return len(p), nil
}

func (w *cappedBuffer) String() string {
	return w.buf.String()
}
