package run

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// EndingRecordFile is the structured adapter ending record written in the run's
// durable scratch directory.
const EndingRecordFile = "ending.json"

// MechanicFinishSource identifies a finish_node summary carried through normalization.
const MechanicFinishSource = "finish_node:mechanic"

// StatedEnding is the structured ending record for a run, read from an adapter's
// structured output (never from raw log-tail regexes).
type StatedEnding struct {
	Cause     string `json:"cause"`
	NextActor string `json:"next_actor,omitempty"`
	Evidence  string `json:"evidence,omitempty"`
	Source    string `json:"source,omitempty"`
	ReopenAt  string `json:"reopen_at,omitempty"`
}

// StatedEndingInput provides the structured inputs available when a run finishes.
type StatedEndingInput struct {
	Backend       string
	Capability    string
	DurableDir    string
	State         string
	EndCause      string
	ExitCode      *int
	ProviderError string
	AdapterFault  string
	ReportBody    string
}

// IsExceptionEnd reports whether the run terminated due to a machinery exception
// (killed, stopped, stalled, or loop stop) rather than a participant ending.
func IsExceptionEnd(state, endCause string) bool {
	switch state {
	case StateTimedOut, StateInterrupted, StatePaused:
		return true
	}
	switch endCause {
	case EndSignal, EndInterrupted, EndLeaseReclaimed, EndRestart,
		EndTimeLimit, EndSettledIdle, EndRepeatingCall, EndStreamSilence, EndBudgetExhausted:
		return true
	}
	return false
}

// ResolveStatedEnding derives a StatedEnding from structured adapter records.
// Exceptions return nil (no ending is written).
func ResolveStatedEnding(in StatedEndingInput) *StatedEnding {
	if IsExceptionEnd(in.State, in.EndCause) {
		return nil
	}
	// A valid breaker mechanic disposition is a successful diagnosis, not a
	// judge's rejection. Trust the typed tool record, not its prose echo.
	var raw []byte
	var mechanic *StatedEnding
	if in.DurableDir != "" && in.Backend != "command" {
		raw, _ = os.ReadFile(filepath.Join(in.DurableDir, EndingRecordFile))
		mechanic = mechanicFinishEnding(raw)
		if mechanic != nil && in.State == StateExited && in.ExitCode != nil && *in.ExitCode == 0 {
			if _, err := DecodeMechanicVerdict(mechanic.Evidence); err == nil {
				return mechanic
			}
		}
	}
	if verdict, ok := nonPassingVerdict(in.ReportBody); ok {
		return &StatedEnding{
			Cause:    "fail",
			Evidence: "verdict " + verdict + " contradicts a successful run ending",
			Source:   "footer",
		}
	}
	if in.Backend == "command" {
		if in.State == StateExited && in.ExitCode != nil {
			if *in.ExitCode == 0 {
				return &StatedEnding{Cause: "pass", Source: "command"}
			}
			if *in.ExitCode == 1 {
				return &StatedEnding{Cause: "fail", Source: "command"}
			}
		}
		return nil
	}
	if len(raw) != 0 {
		var se StatedEnding
		if json.Unmarshal(raw, &se) == nil && strings.TrimSpace(se.Cause) != "" {
			return normalizeStatedEnding(se)
		}
		if mechanic != nil {
			return mechanic
		}
	}
	if se := statedEndingFromQuotaReport(in.ReportBody); se != nil {
		return se
	}
	if in.ProviderError != "" || in.EndCause == EndProviderError || in.EndCause == EndAdapterFault {
		ev := strings.TrimSpace(in.ProviderError)
		if ev == "" {
			ev = strings.TrimSpace(in.AdapterFault)
		}
		return &StatedEnding{Cause: "backend-closed", Evidence: ev, Source: "adapter:backend-closed"}
	}
	if in.DurableDir != "" {
		if se := statedEndingFromOffer(filepath.Join(in.DurableDir, "landing-offer.json")); se != nil {
			return se
		}
	}
	if in.ExitCode != nil && *in.ExitCode == 2 {
		return &StatedEnding{Cause: "refused-by-check", Source: "check"}
	}
	if in.ReportBody != "" && (in.Capability == EndingFooter || hasLandingCallCapability(in.Capability)) && reportHasResultFooter(in.ReportBody) {
		return statedEndingFromFooterReport(in.ReportBody)
	}
	if in.State == StateExited {
		return &StatedEnding{Cause: "missing-output", Source: "silent-exit"}
	}
	return nil
}

// WriteStatedEnding writes ending.json into durableDir when se is non-nil.
func WriteStatedEnding(durableDir string, se *StatedEnding) error {
	if durableDir == "" || se == nil {
		return nil
	}
	raw, err := json.MarshalIndent(se, "", "  ")
	if err != nil {
		return err
	}
	dst := filepath.Join(durableDir, EndingRecordFile)
	if err := os.WriteFile(dst+".pending", raw, 0o644); err != nil {
		return err
	}
	return os.Rename(dst+".pending", dst)
}

func normalizeStatedEnding(se StatedEnding) *StatedEnding {
	se.Cause = strings.TrimSpace(se.Cause)
	se.NextActor = strings.TrimSpace(se.NextActor)
	se.Evidence = strings.TrimSpace(se.Evidence)
	if se.Cause == "objection" && (se.NextActor == "" || se.Evidence == "") {
		return &StatedEnding{
			Cause:    "missing-output",
			Evidence: "objection missing next_actor or evidence",
			Source:   se.Source,
		}
	}
	return &se
}

// statedEndingFromQuotaReport turns the pinned extractor header into a structured
// provider-window ending. Without this, a plain-text Claude refusal has no RESULT
// footer and is recorded as a silent exit even though its quota reset is known.
func statedEndingFromQuotaReport(report string) *StatedEnding {
	header, _, delimited := strings.Cut(report, "\n---\n")
	if !delimited || !strings.HasPrefix(header, "# run report\n") {
		return nil
	}
	values := map[string]string{}
	for _, line := range strings.Split(header, "\n") {
		key, value, ok := strings.Cut(line, ": ")
		if ok {
			values[key] = strings.TrimSpace(value)
		}
	}
	kind := values["rate limit kind"]
	fraction := values["fraction"]
	reset := values["reset"]
	if kind == "" || kind == "unknown" || fraction == "" || fraction == "unknown" || values["status"] != "rejected" || reset == "" || reset == "unknown" {
		return nil
	}
	seconds, err := strconv.ParseInt(reset, 10, 64)
	if err != nil || seconds <= 0 {
		return nil
	}
	return &StatedEnding{
		Cause:    "backend-closed",
		Evidence: kind + " quota exhausted",
		Source:   "quota:report",
		ReopenAt: time.Unix(seconds, 0).UTC().Format(time.RFC3339),
	}
}

func statedEndingFromOffer(offerPath string) *StatedEnding {
	raw, err := os.ReadFile(offerPath)
	if err != nil {
		return nil
	}
	var offer map[string]any
	if json.Unmarshal(raw, &offer) != nil || offer == nil {
		return nil
	}
	// An offer the harness already answered (a refusal written to landing-answer.json for the
	// same call) was not a submitted ending: the worker either corrects it in-session or exits
	// without an ending, and the exit must not read as submitted.
	if answeredOfferCall(filepath.Dir(offerPath), offer) {
		return nil
	}
	tool, _ := offer["tool"].(string)
	if tool == "" && strings.TrimSpace(strField(offer, "commit")) != "" {
		tool = "land"
	}
	switch tool {
	case "land":
		return &StatedEnding{Cause: "submitted", Source: "tool:land"}
	case "no_change":
		ev, _ := offer["cause"].(string)
		if ev == "" {
			ev, _ = offer["why_no_change"].(string)
		}
		if ev == "" {
			if finding, ok := offer["finding"].(map[string]any); ok {
				ev, _ = finding["cause"].(string)
				if ev == "" {
					ev, _ = finding["why_no_change"].(string)
				}
			}
		}
		return &StatedEnding{Cause: "submitted", Evidence: strings.TrimSpace(ev), Source: "tool:no_change"}
	case "obstacle":
		obs, _ := offer["obstacle"].(map[string]any)
		kind, _ := obs["kind"].(string)
		fields, _ := obs["fields"].(map[string]any)
		nextActor, evidence := obstacleNextActorAndEvidence(kind, fields)
		return normalizeStatedEnding(StatedEnding{
			Cause:     "objection",
			NextActor: nextActor,
			Evidence:  evidence,
			Source:    "tool:obstacle",
		})
	}
	return nil
}

// answeredOfferCall reports whether landing-answer.json in durableDir answers the same
// non-empty call_id as offer.
func answeredOfferCall(durableDir string, offer map[string]any) bool {
	callID := strField(offer, "call_id")
	if callID == "" {
		return false
	}
	raw, err := os.ReadFile(filepath.Join(durableDir, "landing-answer.json"))
	if err != nil {
		return false
	}
	var answer map[string]any
	if json.Unmarshal(raw, &answer) != nil {
		return false
	}
	return strField(answer, "call_id") == callID
}

func strField(m map[string]any, k string) string {
	v, _ := m[k].(string)
	return strings.TrimSpace(v)
}

func obstacleNextActorAndEvidence(kind string, fields map[string]any) (string, string) {
	str := func(k string) string {
		if fields == nil {
			return ""
		}
		v, _ := fields[k].(string)
		return strings.TrimSpace(v)
	}
	switch kind {
	case "definition":
		ev := joinNonEmpty(str("CRITERIA"), str("EVIDENCE"), str("DECISIONS"))
		return "design", ev
	case "owner":
		return "owner", str("QUESTION")
	case "tooling":
		ev := joinNonEmpty(str("PATHS"), str("COMMAND"), str("EVIDENCE"))
		return "tooling", ev
	case "seat":
		ev := joinNonEmpty(str("TRIED"), str("MISSING"))
		return "seat", ev
	case "trunk":
		ev := joinNonEmpty(str("CHECKS"), str("BASE"))
		return "trunk", ev
	case "access":
		ev := joinNonEmpty(str("MISSING"), str("EVIDENCE"))
		return "owner", ev
	case "delivery":
		return "owner", str("FORK")
	default:
		return "", ""
	}
}

func joinNonEmpty(parts ...string) string {
	var out []string
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "; ")
}

func statedEndingFromFooterReport(reportBody string) *StatedEnding {
	var resultWord string
	var obstacleKind string
	var nextActor string
	fields := map[string]any{}
	lines := strings.Split(strings.ReplaceAll(reportBody, "\r\n", "\n"), "\n")
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		upper := strings.ToUpper(trimmed)
		switch {
		case strings.HasPrefix(upper, "RESULT:"):
			w := strings.TrimSpace(trimmed[len("RESULT:"):])
			w = strings.ToLower(strings.Trim(w, "*_`. \t"))
			resultWord = w
		case strings.HasPrefix(upper, "OBSTACLE:"):
			obstacleKind = strings.ToLower(strings.TrimSpace(trimmed[len("OBSTACLE:"):]))
		case strings.HasPrefix(upper, "NEXT-ACTOR:"):
			nextActor = strings.TrimSpace(trimmed[len("NEXT-ACTOR:"):])
		case strings.HasPrefix(upper, "QUESTION:"):
			fields["QUESTION"] = strings.TrimSpace(trimmed[len("QUESTION:"):])
		case strings.HasPrefix(upper, "CRITERIA:"):
			fields["CRITERIA"] = strings.TrimSpace(trimmed[len("CRITERIA:"):])
		case strings.HasPrefix(upper, "EVIDENCE:"):
			fields["EVIDENCE"] = strings.TrimSpace(trimmed[len("EVIDENCE:"):])
		case strings.HasPrefix(upper, "DECISIONS:"):
			fields["DECISIONS"] = strings.TrimSpace(trimmed[len("DECISIONS:"):])
		case strings.HasPrefix(upper, "PATHS:"):
			fields["PATHS"] = strings.TrimSpace(trimmed[len("PATHS:"):])
		case strings.HasPrefix(upper, "COMMAND:"):
			fields["COMMAND"] = strings.TrimSpace(trimmed[len("COMMAND:"):])
		case strings.HasPrefix(upper, "TRIED:"):
			fields["TRIED"] = strings.TrimSpace(trimmed[len("TRIED:"):])
		case strings.HasPrefix(upper, "MISSING:"):
			fields["MISSING"] = strings.TrimSpace(trimmed[len("MISSING:"):])
		case strings.HasPrefix(upper, "CHECKS:"):
			fields["CHECKS"] = strings.TrimSpace(trimmed[len("CHECKS:"):])
		case strings.HasPrefix(upper, "BASE:"):
			fields["BASE"] = strings.TrimSpace(trimmed[len("BASE:"):])
		case strings.HasPrefix(upper, "FORK:"):
			fields["FORK"] = strings.TrimSpace(trimmed[len("FORK:"):])
		}
	}
	switch resultWord {
	case "done", "no_change":
		return &StatedEnding{Cause: "submitted", Source: "footer"}
	case "failed":
		return &StatedEnding{Cause: "fail", Source: "footer"}
	case "blocked":
		if obstacleKind != "" {
			na, ev := obstacleNextActorAndEvidence(obstacleKind, fields)
			return normalizeStatedEnding(StatedEnding{
				Cause:     "objection",
				NextActor: na,
				Evidence:  ev,
				Source:    "footer",
			})
		}
		if nextActor != "" {
			ev := joinNonEmpty(strMap(fields, "QUESTION"), strMap(fields, "EVIDENCE"))
			return normalizeStatedEnding(StatedEnding{
				Cause:     "objection",
				NextActor: nextActor,
				Evidence:  ev,
				Source:    "footer",
			})
		}
		return &StatedEnding{Cause: "missing-output", Evidence: "blocked without obstacle or next_actor", Source: "footer"}
	default:
		return &StatedEnding{Cause: "missing-output", Source: "silent-exit"}
	}
}

func mechanicFinishEnding(raw []byte) *StatedEnding {
	// Pi omits Tool; its mechanic ending guard writes this shape only for finish_node.
	var node struct{ Tool, Kind, Summary string }
	if json.Unmarshal(raw, &node) == nil && node.Kind == "mechanic" && len(node.Summary) <= mechanicVerdictLimit &&
		(node.Tool == "finish_node" || node.Tool == "") && strings.TrimSpace(node.Summary) != "" {
		return &StatedEnding{Cause: "pass", Evidence: node.Summary, Source: MechanicFinishSource}
	}
	return nil
}

// hasLandingCallCapability reports whether the harness ends a run through a landing
// call. Non-landing nodes under these capabilities still end with a RESULT footer.
func hasLandingCallCapability(capability string) bool {
	return capability == EndingCallSuspends || capability == EndingCallBlocks
}

// reportHasResultFooter reports whether reportBody carries a RESULT: line.
func reportHasResultFooter(reportBody string) bool {
	for _, line := range strings.Split(strings.ReplaceAll(reportBody, "\r\n", "\n"), "\n") {
		if strings.HasPrefix(strings.ToUpper(strings.TrimSpace(line)), "RESULT:") {
			return true
		}
	}
	return false
}

// HasNonPassingVerdict reports whether the last Verdict declaration is not an
// explicit pass. A successful footer must never override a judge's rejection.
func HasNonPassingVerdict(reportBody string) bool {
	_, ok := nonPassingVerdict(reportBody)
	return ok
}

// HasChangesRequestedVerdict reports whether reportBody declares a
// Verdict: CHANGES REQUESTED line (ignoring Markdown emphasis/heading wrappers).
func HasChangesRequestedVerdict(reportBody string) bool {
	verdict, _ := lastVerdictDeclaration(reportBody)
	return strings.HasPrefix(verdict, "changes requested") ||
		strings.HasPrefix(verdict, "changes-requested") ||
		strings.HasPrefix(verdict, "changesrequested")
}

func nonPassingVerdict(reportBody string) (string, bool) {
	verdict, ok := lastVerdictDeclaration(reportBody)
	if !ok {
		return "", false
	}
	leadingToken := verdict
	if fields := strings.Fields(verdict); len(fields) > 0 {
		leadingToken = strings.TrimRight(fields[0], ".,:;!?)]}")
	}
	for _, pass := range []string{"pass", "passed", "approve", "approved", "accept", "accepted", "done", "clean", "success", "successful"} {
		if leadingToken == pass || verdict == pass || strings.HasPrefix(verdict, pass+" ") || strings.HasPrefix(verdict, pass+"-") || strings.HasPrefix(verdict, pass+"—") {
			return "", false
		}
	}
	return verdict, true
}

func lastVerdictDeclaration(reportBody string) (string, bool) {
	var lastVerdict string
	for _, line := range strings.Split(strings.ReplaceAll(reportBody, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		trimmed = strings.TrimLeft(trimmed, "#>-* \t")
		trimmed = strings.ReplaceAll(trimmed, "*", "")
		trimmed = strings.ReplaceAll(trimmed, "_", "")
		trimmed = strings.ReplaceAll(trimmed, "`", "")
		trimmed = strings.TrimSpace(trimmed)
		if len(trimmed) < len("verdict:") || !strings.EqualFold(trimmed[:len("verdict:")], "verdict:") {
			continue
		}
		lastVerdict = strings.ToLower(strings.TrimSpace(trimmed[len("verdict:"):]))
	}
	return lastVerdict, lastVerdict != ""
}

func strMap(m map[string]any, k string) string {
	v, _ := m[k].(string)
	return strings.TrimSpace(v)
}

// EndingValidationFile is staged per run, outside the worktree. It is an
// early validation aid, not authority to settle or retry an item.
const EndingValidationFile = "ending-validation.json"

type EndingValidation struct {
	LeftUndoneCriterionIDs []string `json:"left_undone_criterion_ids"`
	JSONOutputs            []string `json:"json_outputs,omitempty"`
	OptionalDurableJSON    []string `json:"optional_durable_json,omitempty"`
}

// ValidateEndingJSON checks that no JSON object at any depth has duplicate keys.
func ValidateEndingJSON(raw []byte) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value func() error
	value = func() error {
		token, err := decoder.Token()
		if err != nil {
			return err
		}
		delim, ok := token.(json.Delim)
		if !ok {
			return nil
		}
		switch delim {
		case '{':
			keys := map[string]bool{}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return err
				}
				name, ok := key.(string)
				if !ok {
					return fmt.Errorf("expected object key")
				}
				if keys[name] {
					return fmt.Errorf("duplicate key %q", name)
				}
				keys[name] = true
				if err := value(); err != nil {
					return err
				}
			}
		case '[':
			for decoder.More() {
				if err := value(); err != nil {
					return err
				}
			}
		default:
			return fmt.Errorf("unexpected delimiter %s", delim)
		}
		_, err = decoder.Token()
		return err
	}
	if err := value(); err != nil {
		return err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return fmt.Errorf("trailing JSON content")
	}
	return nil
}
