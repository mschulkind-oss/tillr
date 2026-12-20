package policy

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"math/rand"
	"net/http"
	"os/exec"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-drain/heavyrun"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/internal/runhistory"
	"github.com/mschulkind-oss/tillr-drain/quota"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/subprocenv"
)

// QuotaProbeInterval is the maximum age of a reading used for new dispatches.
// A window reset or changed command also invalidates a cached reading.
const QuotaProbeInterval = quota.ProbeInterval
const quotaCommandTimeout = 15 * time.Second
const quotaBodyLimit = 64 * 1024

// Consecutive probe failures back off from quotaBackoffBase, doubling to quotaBackoffCap.
// quotaBackoffHistory bounds how many recent readings a failure streak is counted over.
const (
	quotaBackoffBase    = time.Minute
	quotaBackoffCap     = 15 * time.Minute
	quotaBackoffHistory = 16
)

// quotaBackoffJitter spreads one backoff step over [0, span); tests replace it.
var quotaBackoffJitter = func(span time.Duration) time.Duration {
	if span <= 0 {
		return 0
	}
	return time.Duration(rand.Int63n(int64(span)))
}

var retryAfterProbeText = regexp.MustCompile(`(?i)retry-after:\s*([^;]+)`)

const BackendQuotaDDL = quota.DDL

type QuotaWindow = quota.QuotaWindow
type QuotaStatus = quota.QuotaStatus

func DecodeQuota(raw []byte, at time.Time) ([]QuotaWindow, error) {
	var doc struct {
		Windows []struct {
			Kind     string     `json:"kind"`
			Fraction *float64   `json:"fraction"`
			ResetAt  *time.Time `json:"reset_at"`
		} `json:"windows"`
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(&doc); err != nil {
		return nil, fmt.Errorf("invalid quota JSON: %w", err)
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("invalid quota: expected one JSON document")
	}
	if len(doc.Windows) == 0 {
		return nil, fmt.Errorf("invalid quota: windows must not be empty")
	}
	seen := map[string]bool{}
	out := make([]QuotaWindow, 0, len(doc.Windows))
	for _, w := range doc.Windows {
		if w.Kind == "" || seen[w.Kind] || w.Fraction == nil || math.IsNaN(*w.Fraction) || math.IsInf(*w.Fraction, 0) || *w.Fraction < 0 || (w.ResetAt == nil && *w.Fraction != 0) || (w.ResetAt != nil && !w.ResetAt.After(at)) {
			return nil, fmt.Errorf("invalid quota: each window needs a unique kind, nonnegative fraction and future reset_at")
		}
		seen[w.Kind] = true
		if w.ResetAt != nil {
			utc := w.ResetAt.UTC()
			w.ResetAt = &utc
		}
		out = append(out, QuotaWindow{Kind: w.Kind, Fraction: *w.Fraction, ResetAt: w.ResetAt})
	}
	return out, nil
}

// A broken command cannot grow the loop's memory by streaming unlimited output.
type quotaBuffer struct{ bytes.Buffer }

func (b *quotaBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > quotaBodyLimit {
		return 0, fmt.Errorf("quota output exceeds %d bytes", quotaBodyLimit)
	}
	return b.Buffer.Write(p)
}

func ReadQuotaStatuses(r *store.Reader) ([]QuotaStatus, error) { return quota.ReadStatuses(r) }

func QuotaFresh(q QuotaStatus, command string, at time.Time) bool {
	if q.Command != command || q.Error != "" || at.Before(q.ObservedAt.Truncate(time.Second)) || at.Sub(q.ObservedAt) > QuotaProbeInterval {
		return false
	}
	for _, w := range q.Windows {
		if w.ResetAt != nil && !w.ResetAt.After(at) {
			return false
		}
	}
	return true
}

// retryAfterFromProbeError returns the Retry-After cooldown named in a probe failure
// message, given as integer seconds or an HTTP-date relative to now. It is zero when
// the message names none.
func retryAfterFromProbeError(msg string, now time.Time) time.Duration {
	m := retryAfterProbeText.FindStringSubmatch(msg)
	if m == nil {
		return 0
	}
	value := strings.TrimSpace(m[1])
	if secs, err := strconv.ParseInt(value, 10, 64); err == nil {
		if secs <= 0 {
			return 0
		}
		return time.Duration(secs) * time.Second
	}
	at, err := http.ParseTime(value)
	if err != nil {
		return 0
	}
	if remaining := at.Sub(now); remaining > 0 {
		return remaining
	}
	return 0
}

// quotaBackoff is how long a pool waits after streak consecutive failed probes before
// probing again: one doubling step per failure, capped at quotaBackoffCap, plus jitter
// inside that cap. A longer retryAfter from the server replaces the step.
func quotaBackoff(streak int, retryAfter time.Duration, jitter func(time.Duration) time.Duration) time.Duration {
	if streak < 1 {
		return 0
	}
	delay := quotaBackoffCap
	if streak-1 < 4 {
		delay = quotaBackoffBase << (streak - 1)
	}
	delay += jitter(delay / 4)
	if delay > quotaBackoffCap {
		delay = quotaBackoffCap
	}
	if retryAfter > delay {
		delay = retryAfter
	}
	return delay
}

// probeFailure is the run of failed readings at the newest end of one backend's history.
type probeFailure struct {
	streak     int
	observedAt time.Time
	retryAfter time.Duration
}

func readProbeFailure(r *store.Reader, backend, command string) (probeFailure, error) {
	rows, err := r.Query(`SELECT observed_at,error FROM backend_quota_readings WHERE backend=? AND command=? ORDER BY seq DESC LIMIT ?`, backend, command, quotaBackoffHistory)
	if err != nil && strings.Contains(err.Error(), "no such table: backend_quota_readings") {
		return probeFailure{}, nil
	}
	if err != nil {
		return probeFailure{}, err
	}
	defer rows.Close()
	var f probeFailure
	for rows.Next() {
		var at int64
		var msg string
		if err := rows.Scan(&at, &msg); err != nil {
			return probeFailure{}, err
		}
		if msg == "" {
			break
		}
		if f.streak == 0 {
			f.observedAt = time.UnixMilli(at).UTC()
			f.retryAfter = retryAfterFromProbeError(msg, f.observedAt)
		}
		f.streak++
	}
	return f, rows.Err()
}

// Quota tables are not event folds, but their writes must advance the start
// view's cursor so an older publication cannot certify a drained queue.
const QuotaUpdatedKind = "drain.quota-updated"

func init() {
	if err := event.Register(QuotaUpdatedKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

// RefreshQuotas performs I/O outside transactions, then records every success or
// error. Failed readings close only that pool's backends, never silently admit
// work. It retains and probes quota rows across every profile in policies,
// running each unique quota pool's command once and fanning the reading out to
// every backend in that pool with each backend's own reserve.
// The mutex serializes pass and examination/failover probes in this process.
func RefreshQuotas(ctx context.Context, root, storePath string, mu *sync.Mutex, policies []*Policy, activeIndex int, now func() time.Time, reportf func(string, ...any)) error {
	return refreshQuotaPools(ctx, root, storePath, mu, policies, activeIndex, now, reportf, "", false)
}

// RefreshQuotasForced is RefreshQuotas without the fresh-reading cache. Loop
// startup uses it: a reading cached before a later refusal is not evidence that
// the backend recovered, so startup always re-reads the pools (backoff still applies).
func RefreshQuotasForced(ctx context.Context, root, storePath string, mu *sync.Mutex, policies []*Policy, activeIndex int, now func() time.Time, reportf func(string, ...any)) error {
	return refreshQuotaPools(ctx, root, storePath, mu, policies, activeIndex, now, reportf, "", true)
}

// RefreshBackendQuota re-reads only the quota pool that backendName belongs to
// in p, leaving every other row and profile untouched. It is the probe-backend
// face's refresh: a fresh error-free reading reopens closed rows as RefreshQuotas does.
func RefreshBackendQuota(ctx context.Context, root, storePath string, mu *sync.Mutex, p *Policy, backendName string, now func() time.Time, reportf func(string, ...any)) error {
	return refreshQuotaPools(ctx, root, storePath, mu, []*Policy{p}, 0, now, reportf, backendName, false)
}

// orderedPolicies returns the active policy first, then the others in their order.
func orderedPolicies(policies []*Policy, activeIndex int) []*Policy {
	ordered := make([]*Policy, 0, len(policies))
	if activeIndex >= 0 && activeIndex < len(policies) && policies[activeIndex] != nil {
		ordered = append(ordered, policies[activeIndex])
	}
	for i, p := range policies {
		if i == activeIndex || p == nil {
			continue
		}
		ordered = append(ordered, p)
	}
	return ordered
}

// firstBackends keeps the first definition of each backend name across ordered.
func firstBackends(ordered []*Policy) map[string]Backend {
	backends := map[string]Backend{}
	for _, p := range ordered {
		for _, name := range BackendNames(p.Backends) {
			if _, exists := backends[name]; !exists {
				backends[name] = p.Backends[name]
			}
		}
	}
	return backends
}

// quotaPool is one quota command and the backends that share it.
type quotaPool struct {
	key     string
	command string
	quota   []string
	members []string
}

// quotaProbeState is the stored state that pool selection reads.
type quotaProbeState struct {
	previous []QuotaStatus
	failures map[string]probeFailure
}

func readQuotaProbeState(ctx context.Context, storePath string, backends map[string]Backend) (quotaProbeState, error) {
	reader, err := store.OpenRead(ctx, storePath)
	if err != nil {
		return quotaProbeState{}, err
	}
	defer reader.Close()
	st := quotaProbeState{failures: map[string]probeFailure{}}
	err = reader.ReadTx(ctx, func(r *store.Reader) error {
		var e error
		st.previous, e = ReadQuotaStatuses(r)
		if e != nil {
			return e
		}
		for name, b := range backends {
			if len(b.Quota) == 0 {
				continue
			}
			if st.failures[name], e = readProbeFailure(r, name, QuotaCommandKey(b.Quota)); e != nil {
				return e
			}
		}
		return nil
	})
	return st, err
}

// selectQuotaPools decides, at time at, which pools a refresh with the given scope
// and force flag would probe. It also returns the backend rows to remove and the
// reserve updates for pools that stay fresh.
func selectQuotaPools(backends map[string]Backend, st quotaProbeState, at time.Time, scope string, force bool) ([]*quotaPool, []string, map[string]float64) {
	byName := map[string]QuotaStatus{}
	remove := []string{}
	for _, q := range st.previous {
		byName[q.Backend] = q
		if b, ok := backends[q.Backend]; scope == "" && (!ok || len(b.Quota) == 0) {
			remove = append(remove, q.Backend)
		}
	}
	poolsByKey := map[string]*quotaPool{}
	poolKeys := []string{}
	for _, name := range BackendNames(backends) {
		b := backends[name]
		if len(b.Quota) == 0 {
			continue
		}
		key := QuotaPoolKey(name, b)
		pool, ok := poolsByKey[key]
		if !ok {
			pool = &quotaPool{
				key:     key,
				command: QuotaCommandKey(b.Quota),
				quota:   b.Quota,
			}
			poolsByKey[key] = pool
			poolKeys = append(poolKeys, key)
		}
		pool.members = append(pool.members, name)
	}
	sort.Strings(poolKeys)
	pending := []*quotaPool{}
	reserves := map[string]float64{}
	for _, key := range poolKeys {
		pool := poolsByKey[key]
		if scope != "" && !slices.Contains(pool.members, scope) {
			continue
		}
		allFresh := true
		for _, name := range pool.members {
			if old, ok := byName[name]; !ok || !QuotaFresh(old, pool.command, at) {
				allFresh = false
				break
			}
		}
		// A scoped refresh is an explicit operator re-read, so it skips the cache and backoff.
		if allFresh && scope == "" && !force {
			for _, name := range pool.members {
				if old := byName[name]; old.Reserve != backends[name].Reserve {
					reserves[name] = backends[name].Reserve
				}
			}
			continue
		}
		// Members share one command and are written together, so the first member's streak is the pool's.
		if f := st.failures[pool.members[0]]; scope == "" && f.streak > 0 && at.Before(f.observedAt.Add(quotaBackoff(f.streak, f.retryAfter, quotaBackoffJitter))) {
			continue
		}
		pending = append(pending, pool)
	}
	return pending, remove, reserves
}

// QuotaPoolDue reports whether an unscoped, unforced RefreshQuotas call would probe
// at least one pool now. It reads the store and writes nothing. It shares the
// backend ordering and pool selection with refreshQuotaPools, so both agree on
// which backend definitions count and which readings are due.
func QuotaPoolDue(ctx context.Context, storePath string, policies []*Policy, activeIndex int, now func() time.Time) (bool, error) {
	ordered := orderedPolicies(policies, activeIndex)
	if len(ordered) == 0 {
		return false, nil
	}
	backends := firstBackends(ordered)
	st, err := readQuotaProbeState(ctx, storePath, backends)
	if err != nil {
		return false, err
	}
	pending, _, _ := selectQuotaPools(backends, st, now().UTC(), "", false)
	return len(pending) > 0, nil
}

// refreshQuotaPools is RefreshQuotas. A non-empty scope limits it to the pool
// holding scope and skips pruning rows of backends outside the given policies.
// force skips the fresh-reading cache for an unscoped refresh.
func refreshQuotaPools(ctx context.Context, root, storePath string, mu *sync.Mutex, policies []*Policy, activeIndex int, now func() time.Time, reportf func(string, ...any), scope string, force bool) error {
	mu.Lock()
	defer mu.Unlock()
	ordered := orderedPolicies(policies, activeIndex)
	if len(ordered) == 0 {
		return nil
	}
	backends := firstBackends(ordered)
	st, err := readQuotaProbeState(ctx, storePath, backends)
	if err != nil {
		return err
	}
	pending, remove, reserves := selectQuotaPools(backends, st, now().UTC(), scope, force)

	// Cached and unconfigured backends never acquire the store's writer lock.
	if len(remove)+len(reserves)+len(pending) == 0 {
		return nil
	}
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		return err
	}
	defer s.Close()
	if len(remove)+len(reserves) > 0 {
		// Removing a live observation preserves its append-only history.
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			for _, name := range remove {
				if _, err := tx.Exec(`DELETE FROM backend_quota WHERE backend=?`, name); err != nil {
					return err
				}
				if err := runhistory.AppendEffectOn(tx, QuotaUpdatedKind, "backend", name, struct{}{}, now().UTC()); err != nil {
					return err
				}
			}
			for name, reserve := range reserves {
				if _, err := tx.Exec(`UPDATE backend_quota SET reserve=? WHERE backend=?`, reserve, name); err != nil {
					return err
				}
				if err := runhistory.AppendEffectOn(tx, QuotaUpdatedKind, "backend", name, struct{}{}, now().UTC()); err != nil {
					return err
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	for _, pool := range pending {
		probeCtx, cancel := context.WithTimeout(ctx, quotaCommandTimeout)
		cmd := exec.CommandContext(probeCtx, pool.quota[0], pool.quota[1:]...)
		cmd.Dir = root
		subprocenv.WorkerIsolated(nil).Apply(cmd)
		var output quotaBuffer
		var stderr limitedBuffer
		cmd.Stdout = &output
		cmd.Stderr = &stderr
		err := heavyrun.RunCheckGroupStarted(cmd, nil)
		cancel()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		observedAt := now().UTC()
		windows := []QuotaWindow{}
		errMsg := ""
		if err == nil {
			windows, err = DecodeQuota(output.Bytes(), observedAt)
		}
		if err != nil {
			errMsg = fmt.Sprintf("quota command failed: %v", err)
			if reason := ProbeSummary(stderr.buf.String()); reason != "" {
				errMsg += ": " + reason
			}
			windows = []QuotaWindow{}
			reportf("loop: backend %s: %s\n", strings.Join(pool.members, ","), errMsg)
		}
		raw, _ := json.Marshal(windows)
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			for _, name := range pool.members {
				reserve := backends[name].Reserve
				args := []any{name, pool.command, observedAt.UnixMilli(), reserve, string(raw), errMsg}
				if _, err := tx.Exec(`INSERT INTO backend_quota_readings(backend,command,observed_at,reserve,windows,error) VALUES(?,?,?,?,?,?)`, args...); err != nil {
					return err
				}
				if _, err := tx.Exec(`INSERT INTO backend_quota(backend,command,observed_at,reserve,windows,error) VALUES(?,?,?,?,?,?) ON CONFLICT(backend) DO UPDATE SET command=excluded.command,observed_at=excluded.observed_at,reserve=excluded.reserve,windows=excluded.windows,error=excluded.error WHERE excluded.observed_at>=backend_quota.observed_at`, args...); err != nil {
					return err
				}
				seq, err := tx.Append(event.Event{Kind: QuotaUpdatedKind, ObjectType: "backend", ObjectID: &name, Payload: []byte("{}"), At: observedAt})
				if err != nil {
					return err
				}
				// D-QPS4: a fresh, error-free reading with every window below the reserve line clears a closed row.
				if errMsg == "" && quotaWindowsOpen(windows, reserve) {
					if err := ReopenBackendWindow(tx, name, seq, observedAt); err != nil {
						return err
					}
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

// quotaWindowsOpen reports whether every window sits below the reserve line,
// the same line ReadQuotaOnlyShut enforces.
func quotaWindowsOpen(windows []QuotaWindow, reserve float64) bool {
	for _, w := range windows {
		if w.Fraction >= 1-reserve {
			return false
		}
	}
	return true
}

// No quota command means no reading-based hold. Refusal windows hold every backend.
func ReadQuotaOnlyShut(r *store.Reader, at time.Time, p *Policy) (map[string]bool, error) {
	legacy, err := ReadShutBackends(r, at)
	if err != nil {
		return nil, err
	}
	if p == nil {
		return legacy, nil
	}
	statuses, err := ReadQuotaStatuses(r)
	if err != nil {
		return nil, err
	}
	byName := map[string]QuotaStatus{}
	for _, q := range statuses {
		byName[q.Backend] = q
	}
	shut := legacy
	for name, b := range p.Backends {
		if len(b.Quota) == 0 {
			continue
		}
		q, ok := byName[name]
		command, _ := json.Marshal(b.Quota)
		if legacy[name] || !ok || !QuotaFresh(q, string(command), at) || q.Error != "" {
			shut[name] = true
			continue
		}
		for _, w := range q.Windows {
			if w.Fraction >= 1-b.Reserve {
				shut[name] = true
			}
		}
	}
	return shut, nil
}
