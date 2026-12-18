package policy

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/storelog"
	"github.com/mschulkind-oss/tillr/store"
)

func zeroJitter(time.Duration) time.Duration { return 0 }

func TestRetryAfterFromProbeErrorParsesSecondsAndHTTPDate(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)
	later := now.Add(90 * time.Second)
	cases := map[string]string{
		"seconds": "claude quota: HTTP 429; Retry-After: 300; no reading recorded as open",
		"rfc1123": "claude quota: HTTP 429; Retry-After: " + later.Format(http.TimeFormat) + "; no reading",
		"rfc850":  "claude quota: HTTP 429; Retry-After: " + later.Format("Monday, 02-Jan-06 15:04:05 MST") + "; no reading",
		"ansic":   "claude quota: HTTP 429; Retry-After: " + later.Format(time.ANSIC) + "; no reading",
	}
	want := map[string]time.Duration{"seconds": 300 * time.Second, "rfc1123": 90 * time.Second, "rfc850": 90 * time.Second, "ansic": 90 * time.Second}
	for name, msg := range cases {
		if got := retryAfterFromProbeError(msg, now); got != want[name] {
			t.Errorf("%s: retryAfterFromProbeError = %v, want %v", name, got, want[name])
		}
	}
	if got := retryAfterFromProbeError("quota command failed: exit status 1: boom", now); got != 0 {
		t.Errorf("no Retry-After: got %v, want 0", got)
	}
	past := now.Add(-time.Minute).Format(http.TimeFormat)
	if got := retryAfterFromProbeError("HTTP 429; Retry-After: "+past+";", now); got != 0 {
		t.Errorf("past HTTP-date: got %v, want 0", got)
	}
	if got := retryAfterFromProbeError("HTTP 429; Retry-After: 0;", now); got != 0 {
		t.Errorf("zero seconds: got %v, want 0", got)
	}
}

func TestQuotaBackoffDoublesFromOneMinuteAndCapsAtFifteen(t *testing.T) {
	t.Parallel()
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute, 15 * time.Minute}
	for i, w := range want {
		if got := quotaBackoff(i+1, 0, zeroJitter); got != w {
			t.Errorf("streak %d: quotaBackoff = %v, want %v", i+1, got, w)
		}
	}
	if got := quotaBackoff(0, 0, zeroJitter); got != 0 {
		t.Errorf("streak 0: quotaBackoff = %v, want 0", got)
	}
}

func TestQuotaBackoffHonorsLongerRetryAfter(t *testing.T) {
	t.Parallel()
	if got := quotaBackoff(1, 10*time.Minute, zeroJitter); got != 10*time.Minute {
		t.Errorf("streak 1 with 10m Retry-After = %v, want 10m", got)
	}
	if got := quotaBackoff(5, 20*time.Minute, zeroJitter); got != 20*time.Minute {
		t.Errorf("streak 5 with 20m Retry-After = %v, want 20m (server cooldown beyond cap)", got)
	}
	if got := quotaBackoff(2, 30*time.Second, zeroJitter); got != 2*time.Minute {
		t.Errorf("streak 2 with shorter Retry-After = %v, want 2m", got)
	}
}

func TestQuotaBackoffJitterStaysInsideStepAndCap(t *testing.T) {
	t.Parallel()
	maxJitter := func(span time.Duration) time.Duration { return span - 1 }
	if got := quotaBackoff(1, 0, maxJitter); got < time.Minute || got >= time.Minute+time.Minute/4 {
		t.Errorf("streak 1 max jitter = %v, want within [1m, 1m15s)", got)
	}
	if got := quotaBackoff(4, 0, maxJitter); got != 10*time.Minute-1 {
		t.Errorf("streak 4 max jitter = %v, want 10m-1ns", got)
	}
	if got := quotaBackoff(5, 0, maxJitter); got != 15*time.Minute {
		t.Errorf("streak 5 max jitter = %v, want cap 15m", got)
	}
}

func TestQuotaFreshRejectsErrorReading(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	q := QuotaStatus{Backend: "sub-a", Command: "cmd", ObservedAt: at, Error: "HTTP 429"}
	if QuotaFresh(q, "cmd", at) {
		t.Fatal("errored reading is fresh; want not fresh so the probe backoff governs re-probing")
	}
	q.Error = ""
	if !QuotaFresh(q, "cmd", at) {
		t.Fatal("successful reading within the probe interval is not fresh")
	}
}

// backoffFixture is one backend whose probe fails until failFlag exists, counting each run.
type backoffFixture struct {
	dir, storePath, cmdPath, callsPath, failFlag string
	policy                                       *Policy
}

func newBackoffFixture(t *testing.T, failureStderr string) *backoffFixture {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	f := &backoffFixture{
		dir:       dir,
		storePath: filepath.Join(dir, "state.db"),
		cmdPath:   filepath.Join(dir, "probe.sh"),
		callsPath: filepath.Join(dir, "probe.calls"),
		failFlag:  filepath.Join(dir, "fail"),
	}
	s, err := store.Open(ctx, f.storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(BackendQuotaDDL); err != nil {
			return err
		}
		_, err := tx.Exec(storelog.BackendWindowDDL)
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()
	reset := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)
	body := fmt.Sprintf(`{"windows":[{"kind":"five_hour","fraction":0.1,"reset_at":%q}]}`, reset)
	script := fmt.Sprintf("#!/bin/sh\nprintf x >> %q\nif [ -f %q ]; then echo %q >&2; exit 1; fi\nprintf '%%s' '%s'\n", f.callsPath, f.failFlag, failureStderr, body)
	if err := os.WriteFile(f.cmdPath, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	f.policy = &Policy{
		DefaultBackend: "sub-a",
		Backends: map[string]Backend{
			"sub-a": {Adapter: "/bin/true", Model: "m1", Quota: []string{f.cmdPath}, Reserve: 0.2},
		},
	}
	return f
}

func (f *backoffFixture) refresh(t *testing.T, at time.Time) {
	t.Helper()
	var mu sync.Mutex
	now := func() time.Time { return at }
	if err := RefreshQuotas(context.Background(), f.dir, f.storePath, &mu, []*Policy{f.policy}, 0, now, func(string, ...any) {}); err != nil {
		t.Fatalf("RefreshQuotas at %v: %v", at, err)
	}
}

func (f *backoffFixture) probes(t *testing.T) int {
	t.Helper()
	b, err := os.ReadFile(f.callsPath)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return len(b)
}

func (f *backoffFixture) latest(t *testing.T) QuotaStatus {
	t.Helper()
	ctx := context.Background()
	r, err := store.OpenRead(ctx, f.storePath)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	var statuses []QuotaStatus
	if err := r.ReadTx(ctx, func(rd *store.Reader) error {
		var e error
		statuses, e = ReadQuotaStatuses(rd)
		return e
	}); err != nil {
		t.Fatal(err)
	}
	for _, q := range statuses {
		if q.Backend == "sub-a" {
			return q
		}
	}
	t.Fatal("no backend_quota row for sub-a")
	return QuotaStatus{}
}

func TestRefreshQuotasBacksOffConsecutiveFailuresAndResetsOnSuccess(t *testing.T) {
	saved := quotaBackoffJitter
	quotaBackoffJitter = zeroJitter
	t.Cleanup(func() { quotaBackoffJitter = saved })

	f := newBackoffFixture(t, "boom")
	if err := os.WriteFile(f.failFlag, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	f.refresh(t, t0)
	if got := f.probes(t); got != 1 {
		t.Fatalf("first failing probe count = %d, want 1", got)
	}
	if q := f.latest(t); q.Error == "" {
		t.Fatal("first failure recorded no error")
	}

	// Streak 1 waits 1m: a probe 1m-1s after the failure is skipped.
	f.refresh(t, t0.Add(time.Minute-time.Second))
	if got := f.probes(t); got != 1 {
		t.Fatalf("probe inside 1m backoff ran: count = %d, want 1", got)
	}
	t1 := t0.Add(time.Minute + time.Second)
	f.refresh(t, t1)
	if got := f.probes(t); got != 2 {
		t.Fatalf("probe after 1m backoff count = %d, want 2", got)
	}
	// Streak 2 waits 2m from the second failure.
	f.refresh(t, t1.Add(2*time.Minute-time.Second))
	if got := f.probes(t); got != 2 {
		t.Fatalf("probe inside 2m backoff ran: count = %d, want 2", got)
	}
	t2 := t1.Add(2*time.Minute + time.Second)
	f.refresh(t, t2)
	if got := f.probes(t); got != 3 {
		t.Fatalf("probe after 2m backoff count = %d, want 3", got)
	}

	// Recover: the next probe after the 4m step succeeds and clears the streak.
	if err := os.Remove(f.failFlag); err != nil {
		t.Fatal(err)
	}
	t3 := t2.Add(4*time.Minute + time.Second)
	f.refresh(t, t3)
	if got := f.probes(t); got != 4 {
		t.Fatalf("recovery probe count = %d, want 4", got)
	}
	if q := f.latest(t); q.Error != "" || len(q.Windows) != 1 {
		t.Fatalf("recovered reading = %+v, want successful window", q)
	}
	// After success a fresh failure starts a new 1m streak, not the old 4m step.
	if err := os.WriteFile(f.failFlag, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t4 := t3.Add(QuotaProbeInterval + time.Second)
	f.refresh(t, t4)
	if got := f.probes(t); got != 5 {
		t.Fatalf("post-recovery failing probe count = %d, want 5", got)
	}
	f.refresh(t, t4.Add(time.Minute+time.Second))
	if got := f.probes(t); got != 6 {
		t.Fatalf("post-recovery 1m backoff count = %d, want 6 (streak reset to 1)", got)
	}
}

func TestRefreshQuotasHonorsRetryAfterFromProbeFailure(t *testing.T) {
	saved := quotaBackoffJitter
	quotaBackoffJitter = zeroJitter
	t.Cleanup(func() { quotaBackoffJitter = saved })

	f := newBackoffFixture(t, "claude quota: HTTP 429; Retry-After: 600; no reading recorded as open")
	if err := os.WriteFile(f.failFlag, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	f.refresh(t, t0)
	// Backoff for streak 1 is 1m, but Retry-After: 600 is longer, so probing waits 10m.
	f.refresh(t, t0.Add(10*time.Minute-time.Second))
	if got := f.probes(t); got != 1 {
		t.Fatalf("probe inside Retry-After cooldown ran: count = %d, want 1", got)
	}
	f.refresh(t, t0.Add(10*time.Minute+time.Second))
	if got := f.probes(t); got != 2 {
		t.Fatalf("probe after Retry-After cooldown count = %d, want 2", got)
	}
}
