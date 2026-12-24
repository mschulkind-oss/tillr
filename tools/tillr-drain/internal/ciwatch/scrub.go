package ciwatch

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/mschulkind-oss/tillr/settings"
)

var (
	reAuthHeaderWithScheme = regexp.MustCompile(`(?i)(authorization\s*:\s*)(?:bearer|basic|token)\s+\S+`)
	reAuthHeaderAny        = regexp.MustCompile(`(?i)(authorization\s*:\s*|x-access-token\s*:\s*)\S+`)
	reBearerToken          = regexp.MustCompile(`(?i)\b(bearer)\s+[A-Za-z0-9._~+/=-]{8,}`)
	reGitHubToken          = regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9_]{10,}|\bgithub_pat_[A-Za-z0-9_]{10,}`)
	reOAuthQueryParam      = regexp.MustCompile(`(?i)\b(access_token|refresh_token|oauth_token|client_secret|id_token)=([^&\s"']+)`)
	reOAuthJSONField       = regexp.MustCompile(`(?i)("(?:access_token|refresh_token|oauth_token|client_secret|id_token|token)"\s*:\s*")([^"]+)(")`)
	reURLUserPass          = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^\s/@:]+:[^\s/@]+@)`)
	reURLUserOnly          = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^\s/@]+@)`)
)

// ScrubSecrets redacts bearer tokens, GitHub tokens, OAuth tokens, authorization
// headers, and URL userinfo credentials before logs or excerpts reach disk or the store.
func ScrubSecrets(s string) string {
	if s == "" {
		return ""
	}
	s = reAuthHeaderWithScheme.ReplaceAllString(s, "${1}[REDACTED]")
	s = reAuthHeaderAny.ReplaceAllString(s, "${1}[REDACTED]")
	s = reBearerToken.ReplaceAllString(s, "${1} [REDACTED]")
	s = reGitHubToken.ReplaceAllString(s, "[REDACTED]")
	s = reOAuthQueryParam.ReplaceAllString(s, "${1}=[REDACTED]")
	s = reOAuthJSONField.ReplaceAllString(s, "${1}[REDACTED]${3}")
	s = reURLUserPass.ReplaceAllString(s, "${1}[REDACTED]@")
	s = reURLUserOnly.ReplaceAllString(s, "${1}[REDACTED]@")
	return s
}

// BoundLog bounds s to at most maxBytes, preserving head and tail around failing
// markers when truncation is required.
func BoundLog(s string, maxBytes int64) string {
	if maxBytes <= 0 || int64(len(s)) <= maxBytes {
		return s
	}
	omitted := int64(len(s)) - maxBytes
	marker := fmt.Sprintf("\n... [truncated %d bytes] ...\n", omitted)
	if int64(len(marker)) >= maxBytes {
		return s[:maxBytes]
	}
	budget := int(maxBytes) - len(marker)
	headLen := budget / 3
	tailLen := budget - headLen

	// Prefer starting the tail near an earlier failure marker if one falls inside
	// the tail window, otherwise keep the final tailLen bytes.
	tailStart := len(s) - tailLen
	if idx := strings.Index(s[headLen:], "--- FAIL:"); idx >= 0 {
		cand := headLen + idx
		if len(s)-cand <= tailLen {
			tailStart = cand
		}
	}
	return s[:headLen] + marker + s[tailStart:]
}

// WriteScrubbedLog scrubs raw log output, bounds it to maxBytes, and writes it to
// <root>/.tillr/loop/ci-logs/<target>/<commit_sha>-<run_id>.log, returning the
// absolute path.
func WriteScrubbedLog(root, target, commitSHA, runID, raw string, maxBytes int64) (string, error) {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolving root for ci log: %w", err)
	}
	safeTarget := sanitizeFilenamePart(target)
	safeRunID := sanitizeFilenamePart(runID)
	if safeRunID == "" {
		safeRunID = "unknown"
	}
	dir := filepath.Join(settings.EffectiveLoopDir(absRoot), "ci-logs", safeTarget)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("creating ci-logs dir %q: %w", dir, err)
	}
	logPath := filepath.Join(dir, fmt.Sprintf("%s-%s.log", commitSHA, safeRunID))
	scrubbed := BoundLog(ScrubSecrets(raw), maxBytes)
	if err := os.WriteFile(logPath, []byte(scrubbed), 0o644); err != nil {
		return "", fmt.Errorf("writing ci log %q: %w", logPath, err)
	}
	return logPath, nil
}

func sanitizeFilenamePart(s string) string {
	s = strings.TrimSpace(s)
	replacer := strings.NewReplacer("/", "_", "\\", "_", "..", "_", "\x00", "_")
	return replacer.Replace(s)
}
