// Command tillr-bridge-flapboard translates the generic ticket adapter contract to flapboard CLI calls.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func main() {
	code := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr)
	store.FlushSQLiteTraceAtExit()
	os.Exit(code)
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help") {
		fmt.Fprintln(stdout, "usage: tillr-bridge-flapboard <capabilities|list|watch|get|update|file>")
		fmt.Fprintln(stdout, "reads one ticket.adapter request envelope on stdin and writes the result envelope on stdout")
		return contract.ExitOK
	}
	if len(args) != 1 {
		fmt.Fprintln(stderr, "expected one adapter operation")
		return contract.ExitUsage
	}
	op := args[0]
	var kind string
	switch op {
	case "capabilities":
		kind = contract.KindCapabilitiesRequest
	case "list":
		kind = contract.KindListRequest
	case "watch":
		kind = contract.KindWatchRequest
	case "get":
		kind = contract.KindGetRequest
	case "update":
		kind = contract.KindUpdateRequest
	case "file":
		kind = contract.KindFileRequest
	default:
		fmt.Fprintf(stderr, "unsupported operation %q\n", op)
		return contract.ExitIncompatible
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, 4<<20+1))
	if err != nil || len(raw) > 4<<20 {
		fmt.Fprintln(stderr, "invalid or oversized request")
		return contract.ExitUsage
	}
	var payload map[string]json.RawMessage
	if _, err = contract.DecodeEnvelope(raw, kind, &payload); err != nil {
		fmt.Fprintln(stderr, err)
		if errors.Is(err, record.ErrUnsupportedVersion) {
			return contract.ExitIncompatible
		}
		return contract.ExitUsage
	}
	var cfg map[string]any
	_ = json.Unmarshal(payload["config"], &cfg)
	if cfg == nil {
		cfg = map[string]any{}
	}
	var out []byte
	if op == "watch" {
		return watch(payload, cfg, stdout, stderr)
	}
	var callErr error
	switch op {
	case "capabilities":
		var r contract.CapabilitiesRequest
		_ = json.Unmarshal(mustJSON(payload), &r)
		versionOutput, callErr := invoke("version", nil, false)
		if callErr != nil {
			return fail(stdout, stderr, callErr)
		}
		version := strings.TrimSpace(string(versionOutput))
		if parsed, parseErr := readString(versionOutput, "version"); parseErr == nil && parsed != "" {
			version = parsed
		}
		if version == "" {
			version = "unknown"
		}
		out, _ = contract.EncodeEnvelope(contract.KindCapabilitiesResult, contract.CapabilitiesResult{AdapterName: "flapboard", AdapterVersion: version, Watch: true, List: true, Get: true, Update: true, File: true, Threads: true}, contract.EnvelopeOptions{Utility: "tillr-bridge-flapboard"})
	case "list":
		var r contract.ListRequest
		_ = json.Unmarshal(mustJSON(payload), &r)
		args := []string{"list", "--project", project(cfg)}
		for _, s := range stringSlice(cfg["inbound_statuses"]) {
			args = append(args, "--status", s)
		}
		if r.UpdatedSince != nil {
			args = append(args, "--updated-since", r.UpdatedSince.UTC().Format(time.RFC3339))
		}
		if r.Limit > 0 {
			args = append(args, "--limit", fmt.Sprint(r.Limit))
		}
		args = append(args, "--json")
		b, e := invoke(args[0], args[1:], false)
		if e != nil {
			return fail(stdout, stderr, e)
		}
		var tickets []contract.ExternalTicket
		if e = decodeTickets(b, &tickets); e != nil {
			return fail(stdout, stderr, e)
		}
		cursor := nextCursor(tickets)
		out, _ = contract.EncodeEnvelope(contract.KindListResult, contract.ListResult{Tickets: tickets, NextCursor: cursor}, contract.EnvelopeOptions{Utility: "tillr-bridge-flapboard"})
	case "get":
		var r contract.GetRequest
		_ = json.Unmarshal(mustJSON(payload), &r)
		args := []string{"show", r.ExternalID}
		if r.IncludeComments {
			args = append(args, "--comments")
		}
		if r.ThreadID != "" {
			args = append(args, "--thread", r.ThreadID)
		}
		args = append(args, "--json")
		b, e := invoke(args[0], args[1:], false)
		if e != nil {
			return fail(stdout, stderr, e)
		}
		var native struct {
			Ticket   json.RawMessage  `json:"ticket"`
			Comments []map[string]any `json:"comments"`
		}
		if e = json.Unmarshal(b, &native); e != nil {
			return fail(stdout, stderr, e)
		}
		ticketRaw := native.Ticket
		if len(ticketRaw) == 0 {
			ticketRaw = b
		}
		var ticket contract.ExternalTicket
		if e = decodeTicket(ticketRaw, &ticket); e != nil {
			return fail(stdout, stderr, e)
		}
		comments := mapComments(native.Comments)
		out, _ = contract.EncodeEnvelope(contract.KindGetResult, contract.GetResult{Ticket: ticket, Comments: comments}, contract.EnvelopeOptions{Utility: "tillr-bridge-flapboard"})
	case "update":
		var r contract.UpdateRequest
		_ = json.Unmarshal(mustJSON(payload), &r)
		if err = r.Validate(); err != nil {
			fmt.Fprintln(stderr, err)
			return contract.ExitUsage
		}
		if m := internalIDViolation(r.Comment, r.IdempotencyKey); m != "" {
			return rejectInternalID(stdout, m)
		}
		var url string
		if r.Status != "" || len(r.AddLabels) > 0 || len(r.RemoveLabels) > 0 {
			updateArgs := []string{r.ExternalID}
			if r.Status != "" {
				status := r.Status
				if m, ok := cfg["status_map"].(map[string]any); ok {
					if v, ok := m[r.Status].(string); ok {
						status = v
					}
				}
				updateArgs = append(updateArgs, "--status", status)
			}
			for _, label := range r.AddLabels {
				updateArgs = append(updateArgs, "--add-label", label)
			}
			for _, label := range r.RemoveLabels {
				updateArgs = append(updateArgs, "--remove-label", label)
			}
			updateArgs = append(updateArgs, "--as", r.Actor, "--json")
			b, e := invoke("update", updateArgs, false)
			if e != nil {
				return fail(stdout, stderr, e)
			}
			url, e = readString(b, "url")
			if e != nil {
				return fail(stdout, stderr, e)
			}
		}
		cid := ""
		deduplicated := false
		if r.Comment != "" {
			args := []string{"comment", r.ExternalID, "--as", r.Actor, "--idempotency-key", r.IdempotencyKey}
			if r.ReplyToCommentID != "" {
				args = append(args, "--reply-to", r.ReplyToCommentID)
			}
			args = append(args, "--body-file", "-", "--json")
			b, e := invoke("comment", args[1:], true, []byte(r.Comment))
			if e != nil {
				return fail(stdout, stderr, e)
			}
			cid, e = readString(b, "comment_id")
			if e != nil {
				return fail(stdout, stderr, e)
			}
			if cid == "" {
				cid, e = readString(b, "id")
				if e != nil {
					return fail(stdout, stderr, e)
				}
			}
			var commentURL string
			commentURL, e = readString(b, "url")
			if e != nil {
				return fail(stdout, stderr, e)
			}
			if commentURL != "" {
				url = commentURL
			}
			deduplicated, e = readBool(b, "deduplicated")
			if e != nil {
				return fail(stdout, stderr, e)
			}
		}
		out, _ = contract.EncodeEnvelope(contract.KindUpdateResult, contract.UpdateResult{ExternalID: r.ExternalID, URL: url, CommentID: cid, UpdatedAt: time.Now().UTC(), Deduplicated: deduplicated}, contract.EnvelopeOptions{Utility: "tillr-bridge-flapboard", IdempotencyKey: r.IdempotencyKey})
	case "file":
		var r contract.FileRequest
		_ = json.Unmarshal(mustJSON(payload), &r)
		if m := internalIDViolation(r.Title, r.Body, r.IdempotencyKey); m != "" {
			return rejectInternalID(stdout, m)
		}
		args := []string{"file", "--project", choose(r.TargetProject, project(cfg)), "--title", r.Title}
		if r.Kind != "" {
			args = append(args, "--kind", r.Kind)
		}
		if r.Priority != "" {
			args = append(args, "--priority", r.Priority)
		}
		for _, l := range r.Labels {
			args = append(args, "--label", l)
		}
		contextKeys := make([]string, 0, len(r.Context))
		for k := range r.Context {
			contextKeys = append(contextKeys, k)
		}
		sort.Strings(contextKeys)
		for _, k := range contextKeys {
			args = append(args, "--context", k+"="+r.Context[k])
		}
		args = append(args, "--as", r.Actor, "--idempotency-key", r.IdempotencyKey, "--body-file", "-", "--json")
		b, e := invoke("file", args[1:], true, []byte(r.Body))
		if e != nil {
			return fail(stdout, stderr, e)
		}
		id, e := readString(b, "external_id")
		if e != nil {
			return fail(stdout, stderr, e)
		}
		if id == "" {
			id, e = readString(b, "id")
			if e != nil {
				return fail(stdout, stderr, e)
			}
		}
		p, e := readString(b, "project")
		if e != nil {
			return fail(stdout, stderr, e)
		}
		u, e := readString(b, "url")
		if e != nil {
			return fail(stdout, stderr, e)
		}
		created, e := readTime(b, "created_at")
		if e != nil {
			return fail(stdout, stderr, e)
		}
		if id == "" {
			return fail(stdout, stderr, errors.New("flapboard file returned no id"))
		}
		deduplicated, e := readBool(b, "deduplicated")
		if e != nil {
			return fail(stdout, stderr, e)
		}
		out, _ = contract.EncodeEnvelope(contract.KindFileResult, contract.FileResult{ExternalID: id, Project: p, URL: u, CreatedAt: created, Deduplicated: deduplicated}, contract.EnvelopeOptions{Utility: "tillr-bridge-flapboard", IdempotencyKey: r.IdempotencyKey})
	}
	if callErr != nil {
		return fail(stdout, stderr, callErr)
	}
	_, _ = stdout.Write(append(out, '\n'))
	return contract.ExitOK
}

func watch(payload map[string]json.RawMessage, cfg map[string]any, stdout, stderr io.Writer) int {
	var r contract.WatchRequest
	_ = json.Unmarshal(mustJSON(payload), &r)
	args := []string{"watch", "--project", project(cfg)}
	if r.SinceCursor != "" {
		args = append(args, "--since", r.SinceCursor)
	}
	args = append(args, "--json")
	cmd := exec.Command("flapboard", args...)
	cmd.Stdin = strings.NewReader("")
	var errbuf bytes.Buffer
	cmd.Stderr = &errbuf
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return fail(stdout, stderr, err)
	}
	if err = cmd.Start(); err != nil {
		return fail(stdout, stderr, err)
	}
	scanner := bufio.NewScanner(pipe)
	scanner.Buffer(make([]byte, 4096), 1<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "data:") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "data:"))
		}
		evt, err := normalizeEvent([]byte(line))
		if err != nil {
			if adapterErr, decodeErr := contract.DecodeError([]byte(line)); decodeErr == nil {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				b, _ := json.Marshal(adapterErr)
				_, _ = stdout.Write(append(b, '\n'))
				return contract.ExitNegative
			}
			fmt.Fprintf(stderr, "invalid flapboard watch event: %v\n", err)
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return contract.ExitInternal
		}
		b, _ := contract.EncodeEnvelope(contract.KindEvent, evt, contract.EnvelopeOptions{Utility: "tillr-bridge-flapboard"})
		if _, err := stdout.Write(append(b, '\n')); err != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			return fail(stdout, stderr, err)
		}
	}
	if err := scanner.Err(); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return fail(stdout, stderr, err)
	}
	err = cmd.Wait()
	if err != nil {
		code := contract.ExitExternal
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			code = exitErr.ExitCode()
		}
		return fail(stdout, stderr, &flapboardError{code: code, message: errbufOr(errbuf.String(), err).Error()})
	}
	return contract.ExitOK
}
func invoke(command string, args []string, body bool, bodyData ...[]byte) ([]byte, error) {
	argv := append([]string{command}, args...)
	cmd := exec.Command("flapboard", argv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if body {
		var b []byte
		if len(bodyData) > 0 {
			b = bodyData[0]
		}
		cmd.Stdin = bytes.NewReader(b)
	}
	if err := cmd.Run(); err != nil {
		code := contract.ExitExternal
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return stdout.Bytes(), &flapboardError{code: code, output: stdout.Bytes(), message: errbufOr(stderr.String(), err).Error()}
	}
	return stdout.Bytes(), nil
}

type flapboardError struct {
	code    int
	output  []byte
	message string
}

func (e *flapboardError) Error() string { return e.message }

func fail(stdout, stderr io.Writer, err error) int {
	code := contract.ExitExternal
	var child *flapboardError
	if errors.As(err, &child) {
		code = child.code
	}
	if code < 1 || code > 5 {
		code = contract.ExitExternal
	}
	if code == contract.ExitNegative {
		if child != nil {
			if ae, decodeErr := contract.DecodeError(child.output); decodeErr == nil {
				b, _ := json.Marshal(ae)
				_, _ = stdout.Write(append(b, '\n'))
				return code
			}
		}
		msg := err.Error()
		codeValue := "rejected"
		if strings.Contains(msg, "cursor_expired") {
			codeValue = "cursor_expired"
		}
		b, _ := json.Marshal(contract.AdapterError{Code: codeValue, Message: msg})
		_, _ = stdout.Write(append(b, '\n'))
		return code
	}
	fmt.Fprintln(stderr, err)
	return code
}
func errbufOr(s string, e error) error {
	if strings.TrimSpace(s) != "" {
		return errors.New(strings.TrimSpace(s))
	}
	return e
}
func project(c map[string]any) string {
	if p, ok := c["project"].(string); ok && p != "" {
		return p
	}
	return ""
}
func choose(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
func mustJSON(m map[string]json.RawMessage) []byte { b, _ := json.Marshal(m); return b }
func stringSlice(v any) []string {
	var out []string
	if a, ok := v.([]any); ok {
		for _, x := range a {
			if s, ok := x.(string); ok {
				out = append(out, s)
			}
		}
	}
	return out
}
func nextCursor(tickets []contract.ExternalTicket) string {
	cursor := ""
	var latest time.Time
	for _, ticket := range tickets {
		if ticket.Cursor == "" {
			continue
		}
		if cursor == "" || cursorLess(cursor, ticket.Cursor) {
			cursor = ticket.Cursor
		}
	}
	if cursor != "" {
		return cursor
	}
	for _, ticket := range tickets {
		if ticket.UpdatedAt.After(latest) {
			latest = ticket.UpdatedAt
		}
	}
	if latest.IsZero() {
		return ""
	}
	return latest.UTC().Format(time.RFC3339)
}

func cursorLess(a, b string) bool {
	aEpoch, aSeq, aOK := parseCursor(a)
	bEpoch, bSeq, bOK := parseCursor(b)
	if aOK && bOK {
		return aEpoch < bEpoch || aEpoch == bEpoch && aSeq < bSeq
	}
	return a < b
}

func parseCursor(cursor string) (int64, int64, bool) {
	parts := strings.Split(cursor, ":")
	if len(parts) != 2 {
		return 0, 0, false
	}
	epoch, err := strconv.ParseInt(parts[0], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	seq, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		return 0, 0, false
	}
	return epoch, seq, true
}

func decodeTickets(b []byte, out *[]contract.ExternalTicket) error {
	var raw json.RawMessage
	if len(bytes.TrimSpace(b)) == 0 {
		return errors.New("flapboard list response is empty")
	}
	if err := json.Unmarshal(b, &raw); err != nil {
		return fmt.Errorf("invalid JSON: %w", err)
	}
	if len(raw) > 0 && raw[0] == '{' {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(raw, &obj); err != nil {
			return err
		}
		raw = obj["tickets"]
	}
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return errors.New("flapboard list response missing tickets")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return fmt.Errorf("tickets must be an array: %w", err)
	}
	for _, item := range items {
		var t contract.ExternalTicket
		if err := decodeTicket(item, &t); err != nil {
			return err
		}
		*out = append(*out, t)
	}
	return nil
}
func decodeTicket(raw []byte, t *contract.ExternalTicket) error {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return fmt.Errorf("invalid ticket JSON: %w", err)
	}
	if m == nil {
		return errors.New("flapboard ticket must be an object")
	}
	t.ExternalID = strVal(m, "external_id", "id")
	t.Project = strVal(m, "project", "project_slug")
	t.Title = strVal(m, "title")
	t.Body = strVal(m, "body", "description")
	t.Kind = strVal(m, "kind", "type")
	t.Trust = strVal(m, "trust")
	t.Origin = strVal(m, "origin")
	t.Status = strVal(m, "status")
	t.Priority = strVal(m, "priority")
	t.Reporter = strVal(m, "reporter")
	t.Assignee = strVal(m, "assignee")
	t.URL = strVal(m, "url")
	t.Cursor = strVal(m, "cursor")
	t.CreatedAt = timeVal(m, "created_at")
	t.UpdatedAt = timeVal(m, "updated_at")
	t.Labels = stringSlice(m["labels"])
	if t.ExternalID == "" {
		return errors.New("flapboard ticket missing id")
	}
	return nil
}
func mapComments(in []map[string]any) []contract.ExternalComment {
	out := make([]contract.ExternalComment, 0, len(in))
	roots := map[string]string{}
	for _, m := range in {
		id := strVal(m, "comment_id", "id")
		parent := strVal(m, "parent_comment_id", "reply_to")
		root := strVal(m, "thread_root_id")
		if root == "" && parent != "" {
			root = roots[parent]
			if root == "" {
				root = parent
			}
		}
		if root == "" {
			root = id
		}
		roots[id] = root
		out = append(out, contract.ExternalComment{CommentID: id, ParentCommentID: parent, ThreadRootID: root, Actor: strVal(m, "actor"), Body: strVal(m, "body"), CreatedAt: timeVal(m, "created_at")})
	}
	return out
}
func normalizeEvent(raw []byte) (contract.WatchEvent, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return contract.WatchEvent{}, err
	}
	e := contract.WatchEvent{EventType: strVal(m, "event_type", "type"), Cursor: strVal(m, "cursor"), ExternalID: strVal(m, "external_id", "ticket_id"), CommentID: strVal(m, "comment_id"), ParentCommentID: strVal(m, "parent_comment_id"), ThreadRootID: strVal(m, "thread_root_id"), Actor: strVal(m, "actor"), Timestamp: timeVal(m, "timestamp", "created_at")}
	if !contract.ValidEventType(e.EventType) || e.Cursor == "" {
		return e, errors.New("event_type or cursor is missing or invalid")
	}
	if e.EventType != contract.EventHeartbeat && e.ExternalID == "" {
		return e, errors.New("external_id is missing")
	}
	if e.EventType == contract.EventCommentAdded && e.CommentID == "" {
		return e, errors.New("comment_id is missing")
	}
	if e.Timestamp.IsZero() {
		e.Timestamp = time.Now().UTC()
	}
	return e, nil
}
func strVal(m map[string]any, keys ...string) string {
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			return s
		}
	}
	return ""
}
func timeVal(m map[string]any, keys ...string) time.Time {
	for _, k := range keys {
		if s, ok := m[k].(string); ok {
			t, _ := time.Parse(time.RFC3339Nano, s)
			return t
		}
	}
	return time.Time{}
}
func readObject(b []byte) (map[string]any, error) {
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("invalid flapboard JSON response: %w", err)
	}
	if m == nil {
		return nil, errors.New("invalid flapboard JSON response: expected an object")
	}
	return m, nil
}
func readString(b []byte, k string) (string, error) {
	m, err := readObject(b)
	if err != nil {
		return "", err
	}
	return strVal(m, k), nil
}
func readTime(b []byte, k string) (time.Time, error) {
	m, err := readObject(b)
	if err != nil {
		return time.Time{}, err
	}
	return timeVal(m, k), nil
}
func readBool(b []byte, k string) (bool, error) {
	m, err := readObject(b)
	if err != nil {
		return false, err
	}
	v, _ := m[k].(bool)
	return v, nil
}
