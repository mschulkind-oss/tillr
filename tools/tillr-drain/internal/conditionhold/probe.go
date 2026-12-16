package conditionhold

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mschulkind-oss/tillr/subprocenv"
	"os"
	"os/exec"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/notify"
	"github.com/mschulkind-oss/tillr/procgroup"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
)

// ConditionProbeFailedKind is appended when a declared condition probe exits >= 2, fails
// to spawn, or times out (D-OC4). Registered in internal/storelog/events.go and
// tools/tillr/eventcontract/contract.json.
const ConditionProbeFailedKind = "drain.condition-probe-failed"

func init() {
	if err := event.Register(ConditionProbeFailedKind, "drain"); err != nil {
		panic(err)
	}
}

const maxProbeOutputBytes = 4096

// ProbeOptions configures one pass of condition probe evaluation.
type ProbeOptions struct {
	Root            string
	Condition       string
	Configs         map[string]settings.Condition
	Now             time.Time
	RespectInterval bool
}

// ProbeResult reports the outcome of evaluating one declared condition probe.
type ProbeResult struct {
	ConditionKey string `json:"condition_key"`
	Status       string `json:"status"` // "ok", "absent", "error", "skipped"
	ExitCode     int    `json:"exit_code,omitempty"`
	Detail       string `json:"detail,omitempty"`
	Waiters      int    `json:"waiters"`
	Released     int    `json:"released,omitempty"`
	At           string `json:"at,omitempty"`
}

// ProbeConditions evaluates repository-declared shell-less condition probes strictly while
// waiters > 0, implementing the three-way exit contract (D-OC4).
func ProbeConditions(ctx context.Context, s *store.Store, opts ProbeOptions) ([]ProbeResult, error) {
	if opts.Now.IsZero() {
		opts.Now = time.Now().UTC()
	}
	if len(opts.Configs) == 0 {
		if opts.Condition != "" {
			return nil, item.Usagef("condition %q has no declared probe in .tillr.toml", opts.Condition)
		}
		return nil, nil
	}

	var waiterCounts map[string]int
	var meta map[string]ConditionMeta
	var hasTables bool
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var n int
		if err := r.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN ('item_condition_waits','outside_conditions')`).Scan(&n); err != nil {
			return err
		}
		if n < 2 {
			return nil
		}
		hasTables = true
		waiterCounts = map[string]int{}
		rows, err := r.Query(`SELECT condition_key, COUNT(*) FROM item_condition_waits GROUP BY condition_key`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var k string
			var c int
			if err := rows.Scan(&k, &c); err != nil {
				rows.Close()
				return err
			}
			waiterCounts[k] = c
		}
		if err := rows.Close(); err != nil {
			return err
		}
		meta, err = LoadMeta(r)
		return err
	}); err != nil {
		return nil, err
	}

	var targets []string
	if opts.Condition != "" {
		key, _, err := item.NormalizeConditionKey(opts.Condition)
		if err != nil {
			return nil, err
		}
		cfg, ok := opts.Configs[key]
		if !ok || len(cfg.Probe) == 0 {
			return nil, item.Usagef("condition %q has no declared probe in .tillr.toml", key)
		}
		if !hasTables || waiterCounts[key] == 0 {
			return []ProbeResult{{
				ConditionKey: key,
				Status:       "skipped",
				Detail:       "no items waiting",
				Waiters:      0,
				At:           opts.Now.UTC().Format(time.RFC3339Nano),
			}}, nil
		}
		targets = []string{key}
	} else {
		if !hasTables {
			return nil, nil
		}
		keys := make([]string, 0, len(opts.Configs))
		for k, cfg := range opts.Configs {
			if len(cfg.Probe) > 0 && waiterCounts[k] > 0 {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			if opts.RespectInterval {
				m := meta[k]
				if m.LastProbeStatus == "error" {
					continue
				}
				if m.LastProbeStatus == "absent" && m.LastProbeAt != "" {
					if lastAt, err := time.Parse(time.RFC3339Nano, m.LastProbeAt); err == nil {
						if opts.Now.Sub(lastAt) < opts.Configs[k].Interval {
							continue
						}
					}
				}
			}
			targets = append(targets, k)
		}
	}

	if len(targets) == 0 {
		return nil, nil
	}

	results := make([]ProbeResult, 0, len(targets))
	for _, key := range targets {
		cfg := opts.Configs[key]
		res, err := evaluateOneProbe(ctx, s, opts.Root, key, cfg, waiterCounts[key], opts.Now)
		if err != nil {
			return results, err
		}
		results = append(results, res)
	}
	return results, nil
}

// ProbeStore opens storePath and runs due declared condition probes while waiters > 0.
func ProbeStore(ctx context.Context, root, storePath string, configs map[string]settings.Condition, nowFn func() time.Time) error {
	if len(configs) == 0 || storePath == "" {
		return nil
	}
	var now time.Time
	if nowFn != nil {
		now = nowFn().UTC()
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	_, err = ProbeConditions(ctx, s, ProbeOptions{
		Root:            root,
		Configs:         configs,
		Now:             now,
		RespectInterval: true,
	})
	return err
}

// ResetPausedProbesAtStore clears error-paused status on probed conditions when .tillr.toml reloads.
func ResetPausedProbesAtStore(ctx context.Context, storePath string, configs map[string]settings.Condition) {
	if storePath == "" || len(configs) == 0 {
		return
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return
	}
	defer s.Close()
	_ = ResetPausedProbes(ctx, s, configs)
}

// ResetPausedProbes clears error-paused status on probed conditions when .tillr.toml
// reloads, allowing periodic polling to resume on the next pass.
func ResetPausedProbes(ctx context.Context, s *store.Store, configs map[string]settings.Condition) error {
	if s == nil || len(configs) == 0 {
		return nil
	}
	return s.WriteTx(ctx, func(tx *store.Tx) error {
		var n int
		if err := tx.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='outside_conditions'`).Scan(&n); err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
		changed := false
		for key, cfg := range configs {
			if len(cfg.Probe) == 0 {
				continue
			}
			res, err := tx.Exec(`UPDATE outside_conditions SET last_probe_status = '' WHERE condition_key = ? AND last_probe_status = 'error'`, key)
			if err != nil {
				return err
			}
			if rows, err := res.RowsAffected(); err == nil && rows > 0 {
				changed = true
			}
		}
		if changed {
			tx.Notify(notify.TopicQueueChanged)
		}
		return nil
	})
}

func evaluateOneProbe(ctx context.Context, s *store.Store, root, key string, cfg settings.Condition, waiters int, now time.Time) (ProbeResult, error) {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = settings.DefaultConditionTimeout
	}
	exitCode, stdout, stderr, timedOut, spawnErr := runConditionProbe(ctx, root, cfg.Probe, timeout)
	stamp := now.UTC().Format(time.RFC3339Nano)
	label := cfg.Label
	if label == "" {
		label = key
	}

	switch {
	case spawnErr == nil && !timedOut && exitCode == 0:
		detail := firstNonEmptyLine(stdout)
		if detail == "" {
			detail = "probe exited 0"
		}
		var released int
		err := s.WriteTx(ctx, func(tx *store.Tx) error {
			env, err := item.AnswerCondition(ctx, tx, item.AnswerConditionRequest{
				Condition: key,
				By:        "tillr-drain/probe",
				Why:       detail,
				Via:       item.ConditionViaProbe,
				At:        now,
			})
			if err != nil {
				return err
			}
			released = waiters
			_ = env
			if _, err := tx.Exec(`UPDATE outside_conditions SET probe_declared = 1, last_probe_status = 'ok', last_probe_at = ?, last_probe_detail = ? WHERE condition_key = ?`,
				stamp, detail, key); err != nil {
				return err
			}
			tx.Notify(notify.TopicQueueChanged)
			return nil
		})
		if err != nil {
			return ProbeResult{}, err
		}
		return ProbeResult{
			ConditionKey: key,
			Status:       "ok",
			ExitCode:     0,
			Detail:       detail,
			Waiters:      waiters,
			Released:     released,
			At:           stamp,
		}, nil

	case spawnErr == nil && !timedOut && exitCode == 1:
		detail := firstNonEmptyLine(stderr, stdout)
		if detail == "" {
			detail = "probe exited 1"
		}
		err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO outside_conditions(condition_key, label, probe_declared, last_probe_status, last_probe_at, last_probe_detail, created_at)
				VALUES(?,?,1,'absent',?,?,?)
				ON CONFLICT(condition_key) DO UPDATE SET
					probe_declared = 1,
					last_probe_status = 'absent',
					last_probe_at = excluded.last_probe_at,
					last_probe_detail = excluded.last_probe_detail`,
				key, label, stamp, detail, stamp); err != nil {
				return err
			}
			tx.Notify(notify.TopicQueueChanged)
			return nil
		})
		if err != nil {
			return ProbeResult{}, err
		}
		return ProbeResult{
			ConditionKey: key,
			Status:       "absent",
			ExitCode:     1,
			Detail:       detail,
			Waiters:      waiters,
			At:           stamp,
		}, nil

	default:
		var detail string
		switch {
		case timedOut:
			detail = fmt.Sprintf("probe timed out after %s", timeout)
		case spawnErr != nil:
			detail = fmt.Sprintf("probe failed to start: %v", spawnErr)
		default:
			detail = firstNonEmptyLine(stderr, stdout)
			if detail == "" {
				detail = fmt.Sprintf("probe exited %d", exitCode)
			}
		}
		payloadBytes, err := json.Marshal(map[string]any{
			"condition_key": key,
			"exit_code":     exitCode,
			"detail":        detail,
			"probe":         cfg.Probe,
		})
		if err != nil {
			return ProbeResult{}, err
		}
		err = s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`INSERT INTO outside_conditions(condition_key, label, probe_declared, last_probe_status, last_probe_at, last_probe_detail, created_at)
				VALUES(?,?,1,'error',?,?,?)
				ON CONFLICT(condition_key) DO UPDATE SET
					probe_declared = 1,
					last_probe_status = 'error',
					last_probe_at = excluded.last_probe_at,
					last_probe_detail = excluded.last_probe_detail`,
				key, label, stamp, detail, stamp); err != nil {
				return err
			}
			objID := key
			if _, err := tx.Append(event.Event{
				Kind:       ConditionProbeFailedKind,
				ObjectType: "condition",
				ObjectID:   &objID,
				Payload:    payloadBytes,
				At:         now,
			}); err != nil {
				return err
			}
			tx.Notify(notify.TopicQueueChanged)
			return nil
		})
		if err != nil {
			return ProbeResult{}, err
		}
		return ProbeResult{
			ConditionKey: key,
			Status:       "error",
			ExitCode:     exitCode,
			Detail:       detail,
			Waiters:      waiters,
			At:           stamp,
		}, nil
	}
}

func runConditionProbe(ctx context.Context, root string, argv []string, timeout time.Duration) (exitCode int, stdout, stderr string, timedOut bool, spawnErr error) {
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, argv[0], argv[1:]...)
	if root != "" {
		cmd.Dir = root
	}
	subprocenv.WorkerIsolated(nil).Apply(cmd)
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 200 * time.Millisecond
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if err := procgroup.Kill(cmd.Process.Pid); err != nil && !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return nil
	}

	outBuf := &limitedBuffer{limit: maxProbeOutputBytes}
	errBuf := &limitedBuffer{limit: maxProbeOutputBytes}
	cmd.Stdout = outBuf
	cmd.Stderr = errBuf

	err := cmd.Run()
	stdout = outBuf.buf.String()
	stderr = errBuf.buf.String()
	if err == nil {
		return 0, stdout, stderr, false, nil
	}
	if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		return -1, stdout, stderr, true, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return exitErr.ExitCode(), stdout, stderr, false, nil
	}
	return -1, stdout, stderr, false, err
}

func firstNonEmptyLine(chunks ...string) string {
	for _, chunk := range chunks {
		for _, line := range strings.Split(chunk, "\n") {
			trimmed := strings.TrimSpace(line)
			if trimmed != "" {
				return trimmed
			}
		}
	}
	return ""
}

type limitedBuffer struct {
	limit int
	buf   bytes.Buffer
}

func (l *limitedBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if l.buf.Len() >= l.limit {
		return n, nil
	}
	rem := l.limit - l.buf.Len()
	if len(p) > rem {
		p = p[:rem]
	}
	_, err := l.buf.Write(p)
	if err != nil {
		return 0, err
	}
	return n, nil
}
