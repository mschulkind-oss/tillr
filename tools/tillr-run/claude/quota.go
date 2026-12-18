// Package claude implements the Claude Code adapter's Go helpers: subscription quota
// reading (`tillr-run claude-quota`) and the suspended delivery call server and hooks
// (`tillr-run claude-landing`).
package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	quotaURL       = "https://api.anthropic.com/api/oauth/usage"
	quotaBodyLimit = 64 * 1024
	// brokerEndpointEnv names the jail's Claude OAuth broker endpoint file; when it is set
	// and yolo is on PATH, quota reads go through `yolo internal claude-usage`.
	brokerEndpointEnv  = "YOLO_SERVICE_CLAUDE_OAUTH_BROKER_ENDPOINT"
	brokerUsageTimeout = 15 * time.Second
)

var (
	rateLimitedStderr = regexp.MustCompile(`\b429\b`)
	retryAfterStderr  = regexp.MustCompile(`(?i)retry-after:\s*([^\r\n;]+)`)
)

var errRedirectRefused = errors.New("quota endpoint redirect refused")

type mockURLError struct {
	err error
}

func (e *mockURLError) Error() string { return e.err.Error() }
func (e *mockURLError) Unwrap() error { return e.err }

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// ValidateQuotaMockURL checks TILLR_CLAUDE_QUOTA_URL: an http URL on a
// loopback host with no userinfo, so a mock endpoint can never carry
// credentials to, or send a bearer token to, a non-local host.
func ValidateQuotaMockURL(rawURL string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return "", &mockURLError{err: fmt.Errorf("invalid quota mock url: %w", err)}
	}
	if u.Scheme != "http" {
		return "", &mockURLError{err: fmt.Errorf("quota mock url requires http scheme, got %q", u.Scheme)}
	}
	if u.User != nil {
		return "", &mockURLError{err: errors.New("quota mock url must not carry userinfo")}
	}
	if host := u.Hostname(); !isLoopbackHost(host) {
		return "", &mockURLError{err: fmt.Errorf("quota mock url refuses non-loopback host %q", host)}
	}
	return u.String(), nil
}

// QuotaWindow is one normalized subscription usage window.
type QuotaWindow struct {
	Kind     string  `json:"kind"`
	Fraction float64 `json:"fraction"`
	ResetAt  *string `json:"reset_at"`
}

// QuotaResult is the JSON document printed by `tillr-run claude-quota`.
type QuotaResult struct {
	Windows []QuotaWindow `json:"windows"`
}

type httpStatusError struct {
	code          int
	retryAfterSec int64
	hasRetryAfter bool
}

func (e *httpStatusError) Error() string {
	if e.hasRetryAfter {
		return fmt.Sprintf("HTTP %d; Retry-After: %d; no reading recorded as open", e.code, e.retryAfterSec)
	}
	return fmt.Sprintf("HTTP %d; no reading recorded as open", e.code)
}

// retryAfterSeconds normalizes a Retry-After value, either integer seconds or an
// HTTP-date (RFC1123, RFC850 or ANSIC), to whole seconds from now; a past date is 0.
func retryAfterSeconds(value string, now time.Time) (int64, bool) {
	v := strings.TrimSpace(value)
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil {
		if secs < 0 {
			return 0, false
		}
		return secs, true
	}
	at, err := http.ParseTime(v)
	if err != nil {
		return 0, false
	}
	remaining := at.Sub(now)
	if remaining <= 0 {
		return 0, true
	}
	return int64(math.Ceil(remaining.Seconds())), true
}

func noRedirect(_ *http.Request, _ []*http.Request) error {
	return errRedirectRefused
}

// AccessToken reads the already-issued Claude subscription OAuth token from the
// environment or Claude Code's credentials file. It never refreshes credentials
// or starts a model session.
func AccessToken() (string, error) {
	if token := os.Getenv("CLAUDE_CODE_OAUTH_TOKEN"); token != "" {
		return token, nil
	}
	root := os.Getenv("CLAUDE_SECURESTORAGE_CONFIG_DIR")
	if root == "" {
		root = os.Getenv("CLAUDE_CONFIG_DIR")
	}
	var credPath string
	if root != "" {
		credPath = filepath.Join(root, ".credentials.json")
	} else {
		home := os.Getenv("HOME")
		if home == "" {
			if h, err := os.UserHomeDir(); err == nil {
				home = h
			}
		}
		credPath = filepath.Join(home, ".claude", ".credentials.json")
	}
	var token string
	if raw, err := os.ReadFile(credPath); err == nil {
		var creds map[string]any
		if json.Unmarshal(raw, &creds) == nil {
			if oauth, ok := creds["claudeAiOauth"].(map[string]any); ok {
				if tok, ok := oauth["accessToken"].(string); ok {
					token = tok
				}
			}
		}
	}
	if token == "" {
		return "", errors.New("no subscription access token: sign in to Claude Code; quota never starts a model session")
	}
	return token, nil
}

func parseQuotaReset(raw string) (string, error) {
	// Accept RFC3339 / RFC3339Nano (including Z or numeric offset).
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		utc := t.UTC()
		if utc.Nanosecond() == 0 {
			return utc.Format(time.RFC3339), nil
		}
		return utc.Format(time.RFC3339Nano), nil
	}
	// Accept space separator as Python's datetime.fromisoformat does.
	if strings.Contains(raw, " ") {
		if t, err := time.Parse(time.RFC3339Nano, strings.Replace(raw, " ", "T", 1)); err == nil {
			utc := t.UTC()
			if utc.Nanosecond() == 0 {
				return utc.Format(time.RFC3339), nil
			}
			return utc.Format(time.RFC3339Nano), nil
		}
	}
	// Detect valid naive ISO timestamps (missing time zone) for the specific error message.
	for _, layout := range []string{"2006-01-02T15:04:05.999999999", "2006-01-02 15:04:05.999999999", "2006-01-02"} {
		if _, err := time.Parse(layout, raw); err == nil {
			return "", errors.New("quota reset time needs a time zone")
		}
	}
	return "", errors.New("invalid quota reset time")
}

// NormalizeQuota validates and normalizes the raw quota response object.
func NormalizeQuota(payload any) (QuotaResult, error) {
	obj, ok := payload.(map[string]any)
	if !ok {
		return QuotaResult{}, errors.New("quota response must name both known windows (null only when absent)")
	}
	for _, kind := range []string{"five_hour", "seven_day"} {
		if _, exists := obj[kind]; !exists {
			return QuotaResult{}, errors.New("quota response must name both known windows (null only when absent)")
		}
	}
	var windows []QuotaWindow
	for _, kind := range []string{"five_hour", "seven_day"} {
		rawWindow := obj[kind]
		if rawWindow == nil {
			return QuotaResult{}, fmt.Errorf("quota window %s is null", kind)
		}
		window, ok := rawWindow.(map[string]any)
		if !ok {
			return QuotaResult{}, errors.New("invalid quota window")
		}
		usedVal, exists := window["utilization"]
		if !exists {
			return QuotaResult{}, errors.New("invalid quota utilization")
		}
		var used float64
		switch v := usedVal.(type) {
		case float64:
			used = v
		case int:
			used = float64(v)
		case int64:
			used = float64(v)
		default:
			return QuotaResult{}, errors.New("invalid quota utilization")
		}
		if math.IsNaN(used) || math.IsInf(used, 0) || used < 0 {
			return QuotaResult{}, errors.New("invalid quota utilization")
		}
		resetVal := window["resets_at"]
		if resetVal == nil && used == 0 {
			windows = append(windows, QuotaWindow{Kind: kind, Fraction: 0, ResetAt: nil})
			continue
		}
		resetStr, ok := resetVal.(string)
		if !ok {
			return QuotaResult{}, errors.New("quota window has no reset time")
		}
		resetUTC, err := parseQuotaReset(resetStr)
		if err != nil {
			return QuotaResult{}, err
		}
		windows = append(windows, QuotaWindow{Kind: kind, Fraction: used / 100.0, ResetAt: &resetUTC})
	}
	if len(windows) == 0 {
		return QuotaResult{}, errors.New("quota response has no known windows")
	}
	return QuotaResult{Windows: windows}, nil
}

// readBrokerUsage asks the yolo host broker for the raw usage document. ok is false
// when the broker is not configured or unavailable, so the caller falls back to direct
// HTTP. A broker that propagated HTTP 429 returns that error and must not be bypassed.
func readBrokerUsage(ctx context.Context, now time.Time) (raw []byte, ok bool, err error) {
	if strings.TrimSpace(os.Getenv(brokerEndpointEnv)) == "" {
		return nil, false, nil
	}
	if _, lookErr := exec.LookPath("yolo"); lookErr != nil {
		return nil, false, nil
	}
	runCtx, cancel := context.WithTimeout(ctx, brokerUsageTimeout)
	defer cancel()
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(runCtx, "yolo", "internal", "claude-usage")
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if runErr := cmd.Run(); runErr != nil {
		if ctx.Err() != nil {
			return nil, false, ctx.Err()
		}
		if rateLimitedStderr.Match(stderr.Bytes()) {
			statusErr := &httpStatusError{code: http.StatusTooManyRequests}
			if m := retryAfterStderr.FindSubmatch(stderr.Bytes()); m != nil {
				statusErr.retryAfterSec, statusErr.hasRetryAfter = retryAfterSeconds(string(m[1]), now)
			}
			return nil, true, statusErr
		}
		return nil, false, nil
	}
	return stdout.Bytes(), true, nil
}

// decodeUsage normalizes one raw /api/oauth/usage JSON document.
func decodeUsage(raw []byte) (QuotaResult, error) {
	if len(raw) > quotaBodyLimit {
		return QuotaResult{}, errors.New("quota response exceeds 64 KiB")
	}
	var payload any
	if err := json.Unmarshal(raw, &payload); err != nil {
		return QuotaResult{}, err
	}
	return NormalizeQuota(payload)
}

// ReadQuota fetches and normalizes the subscription usage windows with one
// authenticated GET, or through the yolo broker when TILLR_CLAUDE_QUOTA_URL is unset
// and the broker is available. Never follows redirects or prints response bodies.
func ReadQuota(ctx context.Context, client *http.Client, endpoint string) (QuotaResult, error) {
	if endpoint == "" {
		if mock := strings.TrimSpace(os.Getenv("TILLR_CLAUDE_QUOTA_URL")); mock != "" {
			validated, err := ValidateQuotaMockURL(mock)
			if err != nil {
				return QuotaResult{}, err
			}
			endpoint = validated
		} else {
			raw, viaBroker, err := readBrokerUsage(ctx, time.Now())
			if err != nil {
				return QuotaResult{}, err
			}
			if viaBroker {
				return decodeUsage(raw)
			}
			endpoint = quotaURL
		}
	}
	token, err := AccessToken()
	if err != nil {
		return QuotaResult{}, err
	}
	if client == nil {
		client = &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: noRedirect,
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return QuotaResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("anthropic-beta", "oauth-2025-04-20")
	req.Header.Set("User-Agent", "claude-cli/2.1.319 (external, cli)")
	req.Header.Set("Content-Type", "application/json")

	resp, err := client.Do(req)
	if err != nil {
		return QuotaResult{}, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusTooManyRequests {
		statusErr := &httpStatusError{code: resp.StatusCode}
		statusErr.retryAfterSec, statusErr.hasRetryAfter = retryAfterSeconds(resp.Header.Get("Retry-After"), time.Now())
		return QuotaResult{}, statusErr
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return QuotaResult{}, &httpStatusError{code: resp.StatusCode}
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, quotaBodyLimit+1))
	if err != nil {
		return QuotaResult{}, err
	}
	return decodeUsage(raw)
}

// RunQuota is the CLI entry point for `tillr-run claude-quota`.
func RunQuota(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, "usage: tillr-run claude-quota (reads Claude subscription usage; no model tokens)")
		return 0
	}
	if len(args) != 0 {
		fmt.Fprintln(stderr, "usage: quota (reads Claude subscription usage; no model tokens)")
		return 2
	}
	result, err := ReadQuota(context.Background(), nil, "")
	if err != nil {
		var mockErr *mockURLError
		if errors.As(err, &mockErr) || errors.Is(err, errRedirectRefused) {
			fmt.Fprintf(stderr, "claude quota: refused: %v\n", err)
			return 2
		}
		var statusErr *httpStatusError
		if errors.As(err, &statusErr) {
			fmt.Fprintf(stderr, "claude quota: %v\n", statusErr)
			return 1
		}
		fmt.Fprintf(stderr, "claude quota: %v\n", err)
		return 1
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		fmt.Fprintf(stderr, "claude quota: %v\n", err)
		return 1
	}
	fmt.Fprintln(stdout, string(encoded))
	return 0
}
