package ciwatch

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const maxFailureKeys = 16

var (
	reANSI           = regexp.MustCompile(`\x1b\[[0-9;]*[A-Za-z]`)
	reISO8601        = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?\b`)
	reTimeOfDay      = regexp.MustCompile(`\b\d{2}:\d{2}:\d{2}(?:\.\d+)?\b`)
	reRunnerWorkPath = regexp.MustCompile(`(?:/home/runner/work/[^/\s]+/[^/\s]+/|/github/workspace/|/workspace/\.tillr/[^/\s]+/[^/\s]+/worktree/|/tmp/[^\s/]+/|/var/folders/[^\s]+/)`)
	reHexAddr        = regexp.MustCompile(`\b0x[0-9a-fA-F]+\b`)
	reFullSHA        = regexp.MustCompile(`\b[0-9a-f]{40}\b`)
	reDuration       = regexp.MustCompile(`\(\d+(?:\.\d+)?(?:ns|us|µs|ms|s|m|h)\)|\b\d+(?:\.\d+)?(?:ms|s)\b`)

	reGoTestFail    = regexp.MustCompile(`--- FAIL:\s+(\S+)`)
	reGoPkgFail     = regexp.MustCompile(`(?m)^FAIL\t(\S+)`)
	rePytestFail    = regexp.MustCompile(`(?m)^FAILED\s+(\S+)`)
	reCargoTestFail = regexp.MustCompile(`(?m)^test\s+(\S+)\s+\.\.\.\s+FAILED`)
	reNodeFail      = regexp.MustCompile(`(?m)^(?:✖|FAIL)\s+(\S+)`)
	reDiagLine      = regexp.MustCompile(`(?m)^(?:\./)?([A-Za-z0-9_.-]+(?:/[A-Za-z0-9_.-]+)+\.[A-Za-z0-9]+):\d+(?::\d+)?:\s*(.+)$`)
	reJustRecipe    = regexp.MustCompile(`error:\s+Recipe\s+` + "`" + `([^` + "`" + `]+)` + "`" + `\s+failed`)
	reMakeRecipe    = regexp.MustCompile(`make(?:\[\d+\])?:\s+\*\*\*\s+\[([^\]]+)\]`)
	reCanonicalErr  = regexp.MustCompile(`(?m)^(?:Error|FATAL|fatal|FAIL):\s*(.+)$`)
)

// NormalizeLogForSignature strips volatile ANSI escapes, timestamps, runner
// workspace/temp paths, hex addresses, commit SHAs, and durations.
func NormalizeLogForSignature(scrubbedLog string) string {
	s := reANSI.ReplaceAllString(scrubbedLog, "")
	s = reISO8601.ReplaceAllString(s, "<TS>")
	s = reTimeOfDay.ReplaceAllString(s, "<TIME>")
	s = reRunnerWorkPath.ReplaceAllString(s, "<WORKDIR>/")
	s = reHexAddr.ReplaceAllString(s, "<HEX>")
	s = reFullSHA.ReplaceAllString(s, "<SHA>")
	s = reDuration.ReplaceAllString(s, "<DUR>")
	return s
}

// ExtractFailureSignature computes a deterministic failure_signature and sorted
// failure_keys from normalized log output, falling back to workflow/job/step/conclusion
// when no structured failure keys are found.
func ExtractFailureSignature(workflow, failingJob, failingStep, conclusion string, failingJobs []FailingJob, scrubbedLog string) (string, []string) {
	norm := NormalizeLogForSignature(scrubbedLog)
	seen := make(map[string]bool)
	addKey := func(k string) {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			return
		}
		seen[k] = true
	}

	for _, m := range reGoTestFail.FindAllStringSubmatch(norm, -1) {
		addKey("go-test:" + m[1])
	}
	for _, m := range reGoPkgFail.FindAllStringSubmatch(norm, -1) {
		addKey("go-pkg:" + m[1])
	}
	for _, m := range rePytestFail.FindAllStringSubmatch(norm, -1) {
		addKey("pytest:" + m[1])
	}
	for _, m := range reCargoTestFail.FindAllStringSubmatch(norm, -1) {
		addKey("cargo-test:" + m[1])
	}
	for _, m := range reNodeFail.FindAllStringSubmatch(norm, -1) {
		addKey("test:" + m[1])
	}
	for _, m := range reDiagLine.FindAllStringSubmatch(norm, -1) {
		msg := strings.TrimSpace(m[2])
		if len(msg) > 80 {
			msg = msg[:80]
		}
		addKey("diag:" + m[1] + ":" + msg)
	}
	if len(seen) == 0 {
		for _, m := range reJustRecipe.FindAllStringSubmatch(norm, -1) {
			addKey("recipe:" + m[1])
		}
		for _, m := range reMakeRecipe.FindAllStringSubmatch(norm, -1) {
			addKey("recipe:" + m[1])
		}
		if m := reCanonicalErr.FindStringSubmatch(norm); len(m) == 2 {
			msg := strings.TrimSpace(m[1])
			if len(msg) > 80 {
				msg = msg[:80]
			}
			addKey("error:" + msg)
		}
	}
	if len(seen) == 0 {
		if len(failingJobs) > 0 {
			for _, fj := range failingJobs {
				addKey(fmt.Sprintf("job:%s/%s/%s:%s", workflow, fj.Job, fj.Step, fj.Conclusion))
			}
		} else {
			addKey(fmt.Sprintf("step:%s/%s/%s:%s", workflow, failingJob, failingStep, conclusion))
		}
	}

	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) > maxFailureKeys {
		keys = keys[:maxFailureKeys]
	}

	h := sha256.New()
	for _, k := range keys {
		h.Write([]byte(k))
		h.Write([]byte{0})
	}
	sum := hex.EncodeToString(h.Sum(nil))[:16]
	return "sig-" + sum, keys
}
