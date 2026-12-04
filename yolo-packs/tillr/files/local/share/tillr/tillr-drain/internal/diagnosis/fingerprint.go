package diagnosis

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
)

var (
	// ISO-8601 / RFC3339 timestamps (e.g. 2026-12-03T04:57:55Z, 2026-12-03 04:57:55.123456+00:00)
	// and Go stdlib log timestamps (e.g. 2026/12/03 04:57:55).
	reFullTimestamp = regexp.MustCompile(`\b\d{4}[-/]\d{2}[-/]\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?\b`)
	// Standalone time-of-day timestamps (e.g. 04:57:55 or 04:57:55.123).
	reTimeOnly = regexp.MustCompile(`\b\d{2}:\d{2}:\d{2}(?:\.\d+)?\b`)
	// Tillr run ids (e.g. run-item-foo-a1-n2 or run_1234abcd).
	reRunID = regexp.MustCompile(`\brun[-_][A-Za-z0-9._-]+\b`)
	// UUIDs (8-4-4-4-12 hex).
	reUUID = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	// Paths containing a UUID (e.g. /tmp/work/550e8400-e29b-41d4-a716-446655440000/out.log).
	reUUIDPath = regexp.MustCompile(`(?:[A-Za-z]:)?(?:/[^\s:'"]*` + `[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}` + `[^\s:'"]*)`)
	// Network host/IP ports (e.g. 127.0.0.1:8080, localhost:3000, [::1]:8080, ://host:9090).
	reHostPort = regexp.MustCompile(`(\[::1?\]|127\.0\.0\.1|0\.0\.0\.0|localhost|://[^\s/:]+):(\d{2,5})\b`)
	// Explicit port labels (e.g. "port 8080", "port=8080", "port: 8080").
	reNamedPort = regexp.MustCompile(`(?i)\b(port\s*[:= ]\s*)\d{2,5}\b`)
)

// NormalizeLine strips timestamps, run ids, ports, and UUID-containing paths
// from a single error line while preserving the diagnostic error content.
func NormalizeLine(line string) string {
	s := strings.TrimSpace(line)
	if s == "" {
		return ""
	}
	s = reFullTimestamp.ReplaceAllString(s, "<timestamp>")
	s = reTimeOnly.ReplaceAllString(s, "<timestamp>")
	s = reUUIDPath.ReplaceAllString(s, "<uuid-path>")
	s = reUUID.ReplaceAllString(s, "<uuid>")
	s = reRunID.ReplaceAllString(s, "<run-id>")
	s = reHostPort.ReplaceAllString(s, "$1:<port>")
	s = reNamedPort.ReplaceAllString(s, "${1}<port>")
	return strings.Join(strings.Fields(s), " ")
}

// NormalizeErrorLines normalizes each error line and drops empty lines.
func NormalizeErrorLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		if norm := NormalizeLine(line); norm != "" {
			out = append(out, norm)
		}
	}
	return out
}

// Fingerprint computes a deterministic SHA-256 hex digest over the failing
// stage and normalized error lines.
func Fingerprint(stage string, errorLines []string) string {
	normStage := strings.TrimSpace(strings.ToLower(stage))
	normLines := NormalizeErrorLines(errorLines)

	h := sha256.New()
	h.Write([]byte("stage\x00"))
	h.Write([]byte(normStage))
	h.Write([]byte("\x00lines\x00"))
	for _, line := range normLines {
		h.Write([]byte(line))
		h.Write([]byte("\n"))
	}
	return hex.EncodeToString(h.Sum(nil))
}
