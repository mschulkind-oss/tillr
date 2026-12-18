package claude

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const brokerUsageJSON = `{"five_hour":{"utilization":40,"resets_at":"2026-11-18T01:00:00Z"},"seven_day":{"utilization":10,"resets_at":"2026-11-24T01:00:00Z"}}`

// fakeYolo puts a `yolo` script on PATH that requires `internal claude-usage`, then runs body.
func fakeYolo(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\n[ \"$1\" = internal ] && [ \"$2\" = claude-usage ] || exit 3\n" + body + "\n"
	if err := os.WriteFile(filepath.Join(dir, "yolo"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func setBrokerEnv(t *testing.T) {
	t.Helper()
	t.Setenv(brokerEndpointEnv, "/run/yolo-services/claude-oauth-broker.endpoint")
	t.Setenv("TILLR_CLAUDE_QUOTA_URL", "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "fixture-secret")
	t.Setenv("CLAUDE_SECURESTORAGE_CONFIG_DIR", "")
	t.Setenv("CLAUDE_CONFIG_DIR", "")
}

func countingClient(t *testing.T, hits *int, respond func(*http.Request) *http.Response) *http.Client {
	t.Helper()
	return &http.Client{
		CheckRedirect: noRedirect,
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			*hits++
			return respond(r), nil
		}),
	}
}

func usageResponse(status int, header http.Header, body string) *http.Response {
	return &http.Response{
		StatusCode: status,
		Header:     header,
		Body:       io.NopCloser(strings.NewReader(body)),
	}
}

func TestBrokerUsagePreferredOverDirectHTTP(t *testing.T) {
	setBrokerEnv(t)
	fakeYolo(t, "printf '%s' '"+brokerUsageJSON+"'")
	hits := 0
	client := countingClient(t, &hits, func(*http.Request) *http.Response {
		t.Fatal("direct HTTP must not run when the broker answers")
		return nil
	})
	result, err := ReadQuota(context.Background(), client, "")
	if err != nil {
		t.Fatalf("ReadQuota via broker: %v", err)
	}
	if hits != 0 {
		t.Fatalf("direct HTTP hits = %d, want 0", hits)
	}
	if len(result.Windows) != 2 || result.Windows[0].Kind != "five_hour" || result.Windows[0].Fraction != 0.4 {
		t.Fatalf("broker windows = %+v, want five_hour fraction 0.4 first", result.Windows)
	}
}

func TestBrokerUnavailableFallsBackToDirectHTTP(t *testing.T) {
	setBrokerEnv(t)
	fakeYolo(t, "echo 'broker unreachable' >&2; exit 1")
	raw := []byte(brokerUsageJSON)
	hits := 0
	client := countingClient(t, &hits, func(*http.Request) *http.Response {
		return usageResponse(http.StatusOK, http.Header{}, string(raw))
	})
	result, err := ReadQuota(context.Background(), client, "")
	if err != nil {
		t.Fatalf("ReadQuota after broker failure: %v", err)
	}
	if hits != 1 {
		t.Fatalf("direct HTTP hits = %d, want 1", hits)
	}
	if len(result.Windows) != 2 {
		t.Fatalf("direct windows = %+v, want 2", result.Windows)
	}
}

func TestMissingYoloFallsBackToDirectHTTP(t *testing.T) {
	setBrokerEnv(t)
	t.Setenv("PATH", t.TempDir())
	hits := 0
	client := countingClient(t, &hits, func(*http.Request) *http.Response {
		return usageResponse(http.StatusOK, http.Header{}, brokerUsageJSON)
	})
	if _, err := ReadQuota(context.Background(), client, ""); err != nil {
		t.Fatalf("ReadQuota without yolo: %v", err)
	}
	if hits != 1 {
		t.Fatalf("direct HTTP hits = %d, want 1", hits)
	}
}

func TestBrokerEndpointUnsetSkipsBroker(t *testing.T) {
	setBrokerEnv(t)
	t.Setenv(brokerEndpointEnv, "")
	fakeYolo(t, "echo should-not-run >&2; exit 1")
	hits := 0
	client := countingClient(t, &hits, func(*http.Request) *http.Response {
		return usageResponse(http.StatusOK, http.Header{}, brokerUsageJSON)
	})
	if _, err := ReadQuota(context.Background(), client, ""); err != nil {
		t.Fatalf("ReadQuota without broker endpoint: %v", err)
	}
	if hits != 1 {
		t.Fatalf("direct HTTP hits = %d, want 1", hits)
	}
}

func TestBrokerPropagated429SuppressesDirectHTTP(t *testing.T) {
	setBrokerEnv(t)
	fakeYolo(t, "echo 'upstream HTTP 429; Retry-After: 120' >&2; exit 1")
	hits := 0
	client := countingClient(t, &hits, func(*http.Request) *http.Response {
		t.Fatal("direct HTTP must not re-hit Anthropic after a broker 429")
		return nil
	})
	_, err := ReadQuota(context.Background(), client, "")
	var statusErr *httpStatusError
	if !errors.As(err, &statusErr) || statusErr.code != http.StatusTooManyRequests {
		t.Fatalf("ReadQuota err = %v, want HTTP 429 status error", err)
	}
	if !statusErr.hasRetryAfter || statusErr.retryAfterSec != 120 {
		t.Fatalf("retry-after = (%d, %v), want (120, true)", statusErr.retryAfterSec, statusErr.hasRetryAfter)
	}
	if hits != 0 {
		t.Fatalf("direct HTTP hits = %d, want 0", hits)
	}
}

func TestRunQuotaPrintsBrokerRetryAfter(t *testing.T) {
	setBrokerEnv(t)
	fakeYolo(t, "echo 'HTTP 429 Retry-After: 300' >&2; exit 1")
	var stdout, stderr bytes.Buffer
	if code := RunQuota(nil, &stdout, &stderr); code != 1 {
		t.Fatalf("RunQuota exit = %d, want 1", code)
	}
	if got, want := stderr.String(), "claude quota: HTTP 429; Retry-After: 300; no reading recorded as open\n"; got != want {
		t.Fatalf("RunQuota stderr = %q, want %q", got, want)
	}
}

func TestDirect429ParsesRetryAfterSeconds(t *testing.T) {
	t.Setenv("TILLR_CLAUDE_QUOTA_URL", "")
	t.Setenv(brokerEndpointEnv, "")
	t.Setenv("CLAUDE_CODE_OAUTH_TOKEN", "fixture-secret")
	hits := 0
	header := http.Header{}
	header.Set("Retry-After", " 45 ")
	client := countingClient(t, &hits, func(*http.Request) *http.Response {
		return usageResponse(http.StatusTooManyRequests, header, "")
	})
	_, err := ReadQuota(context.Background(), client, "")
	var statusErr *httpStatusError
	if !errors.As(err, &statusErr) || statusErr.code != 429 {
		t.Fatalf("ReadQuota err = %v, want HTTP 429", err)
	}
	if !statusErr.hasRetryAfter || statusErr.retryAfterSec != 45 {
		t.Fatalf("retry-after = (%d, %v), want (45, true)", statusErr.retryAfterSec, statusErr.hasRetryAfter)
	}
}

func TestDirect429ParsesRetryAfterHTTPDate(t *testing.T) {
	now := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)
	later := now.Add(90 * time.Second)
	cases := map[string]string{
		"rfc1123": later.Format(http.TimeFormat),
		"rfc850":  later.Format("Monday, 02-Jan-06 15:04:05 MST"),
		"ansic":   later.Format(time.ANSIC),
	}
	for name, value := range cases {
		t.Run(name, func(t *testing.T) {
			got, ok := retryAfterSeconds(value, now)
			if !ok || got != 90 {
				t.Fatalf("retryAfterSeconds(%q) = (%d, %v), want (90, true)", value, got, ok)
			}
		})
	}
}

func TestRetryAfterSecondsRejectsAndClamps(t *testing.T) {
	now := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute).Format(http.TimeFormat)
	cases := []struct {
		value string
		want  int64
		ok    bool
	}{
		{"0", 0, true},
		{"-5", 0, false},
		{"", 0, false},
		{"soon", 0, false},
		{past, 0, true},
	}
	for _, tc := range cases {
		got, ok := retryAfterSeconds(tc.value, now)
		if got != tc.want || ok != tc.ok {
			t.Errorf("retryAfterSeconds(%q) = (%d, %v), want (%d, %v)", tc.value, got, ok, tc.want, tc.ok)
		}
	}
}
