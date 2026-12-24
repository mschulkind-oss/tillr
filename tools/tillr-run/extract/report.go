package extract

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-run/run"
)

const (
	ExitDone         = 0
	ExitFailed       = 1
	ExitUsage        = 2
	ExitBlocked      = 3
	ExitIncomplete   = 4
	ExitTrunkBroken  = 5
	ExitHarnessEnded = 6

	Unknown = "unknown"
)

var (
	footerPattern             = regexp.MustCompile(`^RESULT: (done|blocked|failed|trunk-broken)\s*$`)
	launcherStatusLinePattern = regexp.MustCompile(`^tillr-run: tree=.+ hash=\S+ (built|reused)$`)
	footerResultExit          = map[string]int{
		"done":         ExitDone,
		"failed":       ExitFailed,
		"blocked":      ExitBlocked,
		"trunk-broken": ExitTrunkBroken,
	}
	headerKeys = []string{
		"backend",
		"model",
		"route",
		"effort",
		"session",
		"exit code",
		"started",
		"finished",
		"stream lines",
		"events",
		"unparseable lines",
		"tokens",
		"cost usd",
		"rate limit kind",
		"fraction",
		"status",
		"reset",
		"complete",
		"result",
	}
)

type EndedInfo struct {
	Cause  string
	Detail string
}

type WindowInfo struct {
	RateLimitType string
	Utilization   *float64
	Status        string
	ResetsAt      any
}

type DialectResult struct {
	Text             string
	Session          string
	Model            string
	Started          string
	Finished         string
	Lines            *int
	Events           int
	Unparseable      int
	Tokens           *int64
	PartialTokens    bool
	Cost             *float64
	Window           *WindowInfo
	Ended            *EndedInfo
	IncompleteReason string
	UsageDetails     *run.UsageDetails
}

type DialectFunc func(streamText string, liveProbe bool) DialectResult

// SplitLines matches Python's str.splitlines() for LF, CRLF, and CR line endings.
func SplitLines(s string) []string {
	if s == "" {
		return nil
	}
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		if s[i] == '\r' {
			lines = append(lines, s[start:i])
			if i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
			start = i + 1
		} else if s[i] == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, s[start:])
	}
	return lines
}

// OutsideWorkEntry is one structured outside-work report extracted from a footer block.
type OutsideWorkEntry struct {
	Title       string   `json:"title"`
	Words       string   `json:"words"`
	CauseKey    string   `json:"cause_key,omitempty"`
	Paths       []string `json:"paths,omitempty"`
	Criteria    []string `json:"criteria,omitempty"`
	Seat        string   `json:"seat,omitempty"`
	Mode        string   `json:"mode,omitempty"`
	BlockReason string   `json:"block_reason,omitempty"`
}

// FooterOutsideWork is the result of extracting an OUTSIDE-WORK: block above RESULT: done.
type FooterOutsideWork struct {
	Found      bool
	Entries    []OutsideWorkEntry
	Malformed  string
	RawExcerpt string
}

// WorkingMethodEntry is one structured working method extracted from a footer block.
type WorkingMethodEntry = run.WorkingMethodEntry

// FooterWorkingMethods is the result of extracting a WORKING-METHODS: block above RESULT: done.
type FooterWorkingMethods struct {
	Found      bool
	Entries    []WorkingMethodEntry
	Warnings   []string
	Malformed  string
	RawExcerpt string
}

// FooterSurfaceBlock is the result of extracting a SURFACE-BLOCK: block above RESULT: blocked.
type FooterSurfaceBlock struct {
	Found      bool
	Entry      *OutsideWorkEntry
	Malformed  string
	RawExcerpt string
}

func cutFoldPrefix(s, prefix string) (string, bool) {
	if len(s) < len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
		return "", false
	}
	return s[len(prefix):], true
}

func isFooterHeaderLine(trimmed string) bool {
	upper := strings.ToUpper(trimmed)
	return strings.HasPrefix(upper, "RESULT:") ||
		strings.HasPrefix(upper, "OBSTACLE:") ||
		strings.HasPrefix(upper, "OUTSIDE-WORK:") ||
		strings.HasPrefix(upper, "SURFACE-BLOCK:") ||
		strings.HasPrefix(upper, "LEFT-UNDONE:") ||
		strings.HasPrefix(upper, "WORKING-METHODS:")
}

func extractFooterJSONBlock(text, headerPrefix string) (rawJSON, rawExcerpt string, found bool) {
	lines := SplitLines(text)
	end := len(lines)
	for i := len(lines) - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			continue
		}
		if footerPattern.MatchString(trimmed) {
			end = i
		}
		break
	}

	var collected []string
	inBlock := false
	inFence := false
	for i := 0; i < end; i++ {
		trimmed := strings.TrimSpace(lines[i])
		if !inBlock {
			if rest, ok := cutFoldPrefix(trimmed, headerPrefix); ok {
				found = true
				inBlock = true
				inFence = false
				collected = nil
				rest = strings.TrimSpace(rest)
				if rest != "" {
					if strings.HasPrefix(rest, "```") {
						inFence = true
					} else {
						collected = append(collected, rest)
					}
				}
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			if inFence {
				inBlock = false
				inFence = false
				continue
			}
			inFence = true
			continue
		}
		if !inFence && isFooterHeaderLine(trimmed) {
			inBlock = false
			i--
			continue
		}
		if !inFence && trimmed == "" && len(collected) > 0 {
			inBlock = false
			continue
		}
		if trimmed != "" || len(collected) > 0 {
			collected = append(collected, lines[i])
		}
	}
	if !found {
		return "", "", false
	}
	joined := strings.TrimSpace(strings.Join(collected, "\n"))
	excerpt := joined
	if len(excerpt) > 512 {
		excerpt = excerpt[:512]
	}
	return joined, excerpt, true
}

// ExtractOutsideWork extracts an optional OUTSIDE-WORK: JSON array above RESULT: done.
// Malformed JSON is reported in Malformed without invalidating RESULT: done.
// Any OUTSIDE-WORK: block above OBSTACLE: + RESULT: blocked is ignored.
func ExtractOutsideWork(text string) FooterOutsideWork {
	if FooterResult(text) != "done" {
		return FooterOutsideWork{}
	}
	rawJSON, excerpt, found := extractFooterJSONBlock(text, "OUTSIDE-WORK:")
	if !found {
		return FooterOutsideWork{}
	}
	if rawJSON == "" {
		return FooterOutsideWork{
			Found:      true,
			Malformed:  "OUTSIDE-WORK block is empty",
			RawExcerpt: excerpt,
		}
	}
	var entries []OutsideWorkEntry
	if err := json.Unmarshal([]byte(rawJSON), &entries); err != nil {
		return FooterOutsideWork{
			Found:      true,
			Malformed:  fmt.Sprintf("OUTSIDE-WORK JSON is malformed: %v", err),
			RawExcerpt: excerpt,
		}
	}
	return FooterOutsideWork{
		Found:      true,
		Entries:    entries,
		RawExcerpt: excerpt,
	}
}

// ExtractWorkingMethods extracts an optional WORKING-METHODS: JSON array above RESULT: done.
// Malformed JSON or invalid entries are surfaced as non-fatal warnings without invalidating RESULT: done.
// Any WORKING-METHODS: block above OBSTACLE: + RESULT: blocked is ignored.
func ExtractWorkingMethods(text string) FooterWorkingMethods {
	if FooterResult(text) != "done" {
		return FooterWorkingMethods{}
	}
	rawJSON, excerpt, found := extractFooterJSONBlock(text, "WORKING-METHODS:")
	if !found {
		return FooterWorkingMethods{}
	}
	if rawJSON == "" {
		msg := "WORKING-METHODS block is empty"
		return FooterWorkingMethods{
			Found:      true,
			Warnings:   []string{msg},
			Malformed:  msg,
			RawExcerpt: excerpt,
		}
	}
	var rawArray []json.RawMessage
	if err := json.Unmarshal([]byte(rawJSON), &rawArray); err != nil || rawArray == nil {
		msg := fmt.Sprintf("WORKING-METHODS JSON is malformed: %v", err)
		if err == nil {
			msg = "WORKING-METHODS JSON must be a JSON array"
		}
		return FooterWorkingMethods{
			Found:      true,
			Warnings:   []string{msg},
			Malformed:  msg,
			RawExcerpt: excerpt,
		}
	}
	var entries []WorkingMethodEntry
	if err := json.Unmarshal([]byte(rawJSON), &entries); err != nil {
		msg := fmt.Sprintf("WORKING-METHODS JSON is malformed: %v", err)
		return FooterWorkingMethods{
			Found:      true,
			Warnings:   []string{msg},
			Malformed:  msg,
			RawExcerpt: excerpt,
		}
	}
	var valid []WorkingMethodEntry
	var warnings []string
	seen := make(map[string]bool, len(entries))
	for i, e := range entries {
		if i >= run.MaxWorkingMethodsPerRun {
			warnings = append(warnings, fmt.Sprintf("WORKING-METHODS[%d]: exceeds max %d entries per run", i, run.MaxWorkingMethodsPerRun))
			continue
		}
		if err := run.ValidateWorkingMethodEntry(e); err != nil {
			warnings = append(warnings, fmt.Sprintf("WORKING-METHODS[%d]: %v", i, err))
			continue
		}
		norm := run.NormalizeWorkingMethodEntry(e)
		if seen[norm.MethodKey] {
			warnings = append(warnings, fmt.Sprintf("WORKING-METHODS[%d]: duplicate method_key %q", i, norm.MethodKey))
			continue
		}
		seen[norm.MethodKey] = true
		valid = append(valid, norm)
	}
	return FooterWorkingMethods{
		Found:      true,
		Entries:    valid,
		Warnings:   warnings,
		Malformed:  strings.Join(warnings, "; "),
		RawExcerpt: excerpt,
	}
}

// ExtractSurfaceBlock extracts an optional SURFACE-BLOCK: JSON object above RESULT: blocked
// when no OBSTACLE: header is present.
func ExtractSurfaceBlock(text string) FooterSurfaceBlock {
	if FooterResult(text) != "blocked" {
		return FooterSurfaceBlock{}
	}
	for _, line := range SplitLines(text) {
		if _, ok := cutFoldPrefix(strings.TrimSpace(line), "OBSTACLE:"); ok {
			return FooterSurfaceBlock{}
		}
	}
	rawJSON, excerpt, found := extractFooterJSONBlock(text, "SURFACE-BLOCK:")
	if !found {
		return FooterSurfaceBlock{}
	}
	if rawJSON == "" {
		return FooterSurfaceBlock{
			Found:      true,
			Malformed:  "SURFACE-BLOCK block is empty",
			RawExcerpt: excerpt,
		}
	}
	var entry OutsideWorkEntry
	if err := json.Unmarshal([]byte(rawJSON), &entry); err != nil {
		return FooterSurfaceBlock{
			Found:      true,
			Malformed:  fmt.Sprintf("SURFACE-BLOCK JSON is malformed: %v", err),
			RawExcerpt: excerpt,
		}
	}
	return FooterSurfaceBlock{
		Found:      true,
		Entry:      &entry,
		RawExcerpt: excerpt,
	}
}

func FooterResult(text string) string {
	lines := SplitLines(text)
	for i := len(lines) - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			continue
		}
		m := footerPattern.FindStringSubmatch(trimmed)
		if m != nil {
			return m[1]
		}
		return ""
	}
	return ""
}

func TokensText(tokens *int64) string {
	if tokens == nil {
		return Unknown
	}
	return strconv.FormatInt(*tokens, 10)
}

func CostText(cost *float64) string {
	if cost == nil {
		return Unknown
	}
	return fmt.Sprintf("%.6f", *cost)
}

type RenderInput struct {
	Backend       string
	Model         string
	Route         string
	Effort        string
	Session       string
	ExitCode      string
	Started       string
	Finished      string
	StreamLines   int
	Events        int
	Unparseable   int
	Tokens        *int64
	PartialTokens bool
	Cost          *float64
	Text          string
	Window        *WindowInfo
	Ended         string
}

func orUnknown(s string) string {
	if s == "" {
		return Unknown
	}
	return s
}

func formatReset(v any) string {
	if v == nil {
		return Unknown
	}
	switch val := v.(type) {
	case string:
		if val == "" {
			return Unknown
		}
		return val
	case float64:
		if val == 0 {
			return Unknown
		}
		if val == math.Trunc(val) && val >= -1e15 && val <= 1e15 {
			return strconv.FormatInt(int64(val), 10)
		}
		return strconv.FormatFloat(val, 'g', -1, 64)
	case int64:
		if val == 0 {
			return Unknown
		}
		return strconv.FormatInt(val, 10)
	case int:
		if val == 0 {
			return Unknown
		}
		return strconv.Itoa(val)
	case bool:
		if !val {
			return Unknown
		}
		return "true"
	default:
		return fmt.Sprint(v)
	}
}

func Render(in RenderInput) (string, string) {
	result := FooterResult(in.Text)
	rateLimitKind := Unknown
	fraction := Unknown
	status := Unknown
	reset := Unknown
	if in.Window != nil {
		if in.Window.RateLimitType != "" {
			rateLimitKind = in.Window.RateLimitType
		}
		if in.Window.Utilization != nil {
			fraction = strconv.FormatFloat(*in.Window.Utilization, 'g', -1, 64)
		}
		if in.Window.Status != "" {
			status = in.Window.Status
		}
		reset = formatReset(in.Window.ResetsAt)
	}

	complete := "no"
	if result != "" {
		complete = "yes"
	}
	resultVal := result
	if resultVal == "" {
		if in.Ended != "" {
			resultVal = "ended by the harness: " + in.Ended
		} else {
			resultVal = "missing"
		}
	}

	tokensText := TokensText(in.Tokens)
	if in.PartialTokens && in.Tokens != nil {
		tokensText += " (partial)"
	}
	header := map[string]string{
		"backend":           orUnknown(in.Backend),
		"model":             orUnknown(in.Model),
		"route":             orUnknown(in.Route),
		"effort":            orUnknown(in.Effort),
		"session":           orUnknown(in.Session),
		"exit code":         orUnknown(in.ExitCode),
		"started":           orUnknown(in.Started),
		"finished":          orUnknown(in.Finished),
		"stream lines":      strconv.Itoa(in.StreamLines),
		"events":            strconv.Itoa(in.Events),
		"unparseable lines": strconv.Itoa(in.Unparseable),
		"tokens":            tokensText,
		"cost usd":          CostText(in.Cost),
		"rate limit kind":   rateLimitKind,
		"fraction":          fraction,
		"status":            status,
		"reset":             reset,
		"complete":          complete,
		"result":            resultVal,
	}

	var b strings.Builder
	b.WriteString("# run report\n\n")
	for _, key := range headerKeys {
		b.WriteString(key)
		b.WriteString(": ")
		b.WriteString(header[key])
		b.WriteByte('\n')
	}
	b.WriteString("\n---\n")
	b.WriteString(in.Text)
	if in.Text != "" && !strings.HasSuffix(in.Text, "\n") {
		b.WriteByte('\n')
	}
	return b.String(), result
}

func Records(streamText string) ([]map[string]any, int) {
	var parsed []map[string]any
	unparseable := 0
	for _, line := range SplitLines(streamText) {
		value, blank := parseRecordLine(line)
		if blank {
			continue
		}
		if value == nil {
			unparseable++
			continue
		}
		parsed = append(parsed, value)
	}
	return parsed, unparseable
}

// parseRecordLine reads one stream line. blank says the line carries nothing to count; a
// nil record on any other line means it is not a JSON object.
func parseRecordLine(line string) (value map[string]any, blank bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" || launcherStatusLinePattern.MatchString(trimmed) {
		return nil, true
	}
	if err := json.Unmarshal([]byte(line), &value); err != nil {
		return nil, false
	}
	return value, false
}

func MicrosToRFC3339(micros float64) string {
	sec := int64(micros / 1_000_000)
	nsec := int64((micros - float64(sec)*1_000_000) * 1000)
	if nsec < 0 {
		sec--
		nsec += 1_000_000_000
	}
	t := time.Unix(sec, nsec).UTC()
	return t.Format("2006-01-02T15:04:05Z")
}

func RunCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	const prog = "extract-report"
	fs := flag.NewFlagSet(prog, flag.ContinueOnError)
	fs.SetOutput(stderr)
	dialectName := fs.String("dialect", "", "the backend dialect (pi, claude, agy, muse, native)")
	backend := fs.String("backend", "", "the adapter name, from staging")
	model := fs.String("model", "", "the model id staging supplied")
	route := fs.String("route", "", "the route staging asked for")
	effort := fs.String("effort", "", "the effort staging supplied")
	sessionID := fs.String("session-id", "", "overrides the session id the stream carries")
	exitCode := fs.String("exit-code", Unknown, "the harness's exit code, as staging saw it")
	outPath := fs.String("out", "", "report path; default stdout")
	landingOffer := fs.String("landing-offer", "", "commit offer artifact from the finished run")
	verdictFile := fs.String("verdict-file", "", "judge verdict artifact (artifacts/verdict.json) from the finished run")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return ExitDone
		}
		return ExitUsage
	}
	if fs.NArg() > 1 {
		fmt.Fprintf(stderr, "%s: unexpected argument %q\n", prog, fs.Arg(1))
		return ExitUsage
	}
	streamPath := "-"
	if fs.NArg() == 1 {
		streamPath = fs.Arg(0)
	}

	// The stream's last write is the closest record of when an untimestamped line was
	// printed; a report extracted again later must not read the clock of that later moment.
	streamAt := claudeNow()
	if streamPath != "-" {
		if info, statErr := os.Stat(streamPath); statErr == nil && info.Mode().IsRegular() {
			streamAt = info.ModTime()
		}
	}

	var dialectFn DialectFunc
	switch *dialectName {
	case "pi":
		dialectFn = PiDialect
	case "claude":
		dialectFn = func(s string, _ bool) DialectResult { return claudeDialectAt(s, streamAt) }
	case "agy":
		dialectFn = func(s string, _ bool) DialectResult { return AgyDialect(s, stderr) }
	case "muse":
		dialectFn = func(s string, _ bool) DialectResult { return MuseDialect(s) }
	case "native":
		dialectFn = NativeDialect
	default:
		fmt.Fprintf(stderr, "%s: unknown dialect %q (want pi, claude, agy, muse, native)\n", prog, *dialectName)
		return ExitUsage
	}

	var streamBytes []byte
	var err error
	if streamPath == "-" {
		streamBytes, err = io.ReadAll(stdin)
	} else {
		streamBytes, err = os.ReadFile(streamPath)
	}
	if err != nil {
		fmt.Fprintf(stderr, "%s: reading the stream: %v\n", prog, err)
		return ExitUsage
	}
	streamText := strings.ToValidUTF8(string(streamBytes), "\ufffd")

	liveProbe := false
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--exit-code" && args[i+1] == Unknown {
			liveProbe = true
		}
	}

	found := dialectFn(streamText, liveProbe)
	// The parent's own read and non-check shell calls ride on the usage details beside the
	// token kinds, so they are measured only where the dialect measured usage at all.
	if (*dialectName == "pi" || *dialectName == "claude") && found.UsageDetails != nil {
		records, _ := Records(streamText)
		reads, search := ParentCalls(records)
		found.UsageDetails.ParentReadCalls, found.UsageDetails.ParentSearchBashCalls = &reads, &search
	}
	if hasScoutFallback(streamPath, streamText) {
		if found.UsageDetails == nil {
			found.UsageDetails = &run.UsageDetails{}
		}
		found.UsageDetails.ScoutFallback = true
	}
	text := found.Text

	if *landingOffer != "" {
		offerBytes, err := os.ReadFile(*landingOffer)
		if err != nil {
			fmt.Fprintf(stderr, "%s: reading the landing offer %s: %v\n", prog, *landingOffer, err)
			text = ""
		} else {
			var offer map[string]any
			if err := json.Unmarshal(offerBytes, &offer); err != nil || offer == nil {
				fmt.Fprintf(stderr, "%s: reading the landing offer %s: %v\n", prog, *landingOffer, err)
				text = ""
			} else {
				tool, hasTool := offer["tool"]
				toolOK := !hasTool || tool == nil || tool == "land"
				keysOK := true
				for _, k := range []string{"call_id", "base", "commit"} {
					v, ok := offer[k].(string)
					if !ok || strings.TrimSpace(v) == "" {
						keysOK = false
						break
					}
				}
				if toolOK && keysOK {
					text = "RESULT: done\n"
				}
			}
		}
	}

	if *verdictFile != "" && *dialectName == "agy" && *exitCode == "0" && FooterResult(text) == "" && found.IncompleteReason == "" && found.Ended == nil && found.Window == nil && found.Unparseable == 0 && found.Events > 0 && agyEnvelopeHealthy(streamText, found) && judgeVerdictAccepted(*verdictFile) {
		text = strings.TrimRight(text, "\n") + "\n\nRESULT: done\n"
	}

	chosenModel := *model
	if chosenModel == "" {
		chosenModel = found.Model
	}
	chosenSession := *sessionID
	if chosenSession == "" {
		chosenSession = found.Session
	}
	streamLines := len(SplitLines(streamText))
	if found.Lines != nil {
		streamLines = *found.Lines
	}
	endedCause := ""
	if found.Ended != nil {
		endedCause = found.Ended.Cause
	}

	reportText, result := Render(RenderInput{
		Backend:       *backend,
		Model:         chosenModel,
		Route:         *route,
		Effort:        *effort,
		Session:       chosenSession,
		ExitCode:      *exitCode,
		Started:       found.Started,
		Finished:      found.Finished,
		StreamLines:   streamLines,
		Events:        found.Events,
		Unparseable:   found.Unparseable,
		Tokens:        found.Tokens,
		PartialTokens: found.PartialTokens,
		Cost:          found.Cost,
		Text:          text,
		Window:        found.Window,
		Ended:         endedCause,
	})

	if *outPath != "" {
		if err := os.WriteFile(*outPath, []byte(reportText), 0o644); err != nil {
			fmt.Fprintf(stderr, "%s: writing the report: %v\n", prog, err)
			return ExitUsage
		}
		var usageJSON []byte
		if found.UsageDetails == nil {
			usageJSON = []byte("null")
		} else {
			usageJSON, err = json.Marshal(found.UsageDetails)
			if err != nil {
				fmt.Fprintf(stderr, "%s: writing the report: %v\n", prog, err)
				return ExitUsage
			}
		}
		if err := os.WriteFile(*outPath+".usage.json", usageJSON, 0o644); err != nil {
			fmt.Fprintf(stderr, "%s: writing the report: %v\n", prog, err)
			return ExitUsage
		}
	} else {
		if _, err := io.WriteString(stdout, reportText); err != nil {
			fmt.Fprintf(stderr, "%s: writing the report: %v\n", prog, err)
			return ExitUsage
		}
	}

	if result == "" && found.Ended != nil {
		fmt.Fprintf(stderr, "%s: ENDED BY THE HARNESS: %s\n", prog, found.Ended.Detail)
		return ExitHarnessEnded
	}
	if found.IncompleteReason != "" {
		fmt.Fprintf(stderr, "%s: INCOMPLETE: %s\n", prog, found.IncompleteReason)
		return ExitIncomplete
	}
	if result == "" {
		where := *outPath
		if where == "" {
			where = "stdout"
		}
		fmt.Fprintf(stderr, "%s: INCOMPLETE: the stream carries no 'RESULT: done|blocked|failed' footer, so the report at %s is not a verdict. An empty or truncated stream is the usual cause; the remedy is a smaller brief, not more effort.\n", prog, where)
		return ExitIncomplete
	}
	return footerResultExit[result]
}

// judgeVerdictAccepted reports whether a finished agy run left a judge verdict that the
// footer would have certified: a JSON object whose `outcome` (post-gate readers) or `verdict`
// (workflow judges and checks) key, when present, is a string from that judge schema's value
// set. At least one of the keys must be present, and every present key must be valid.
func judgeVerdictAccepted(path string) bool {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return false
	}
	outcome, hasOutcome := obj["outcome"]
	verdict, hasVerdict := obj["verdict"]
	if !hasOutcome && !hasVerdict {
		return false
	}
	if hasOutcome && !judgeValueIn(outcome, judgeOutcomeValues) {
		return false
	}
	if hasVerdict && !judgeValueIn(verdict, judgeVerdictValues) {
		return false
	}
	return true
}

var (
	judgeOutcomeValues = map[string]bool{"pass": true, "objection": true, "cannot-judge": true}
	judgeVerdictValues = map[string]bool{"pass": true, "contradiction": true, "objection": true, "cannot-judge": true}
)

// judgeValueIn reports whether raw is a JSON string whose trimmed value is in allowed. A
// null, number, array, or object is not a verdict value.
func judgeValueIn(raw json.RawMessage, allowed map[string]bool) bool {
	var value string
	if err := json.Unmarshal(raw, &value); err != nil {
		return false
	}
	return allowed[strings.TrimSpace(value)]
}

func hasScoutFallback(streamPath, streamText string) bool {
	if streamPath != "" {
		if _, err := os.Stat(filepath.Join(filepath.Dir(streamPath), "scout-fallback")); err == nil {
			return true
		}
	}
	if strings.Contains(streamText, `"scout_fallback":true`) || strings.Contains(streamText, `"scout_fallback": true`) {
		records, _ := Records(streamText)
		for _, rec := range records {
			if v, ok := rec["scout_fallback"].(bool); ok && v {
				return true
			}
			if details := asMap(rec["details"]); details != nil {
				if v, ok := details["scout_fallback"].(bool); ok && v {
					return true
				}
			}
		}
	}
	return false
}
