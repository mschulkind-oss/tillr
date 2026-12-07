// Package fakeadapter implements an in-memory (and optional file-backed)
// tracker adapter satisfying the record_version=1 ticket.adapter.* contract
// for conformance testing (D-ETB9).
package fakeadapter

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
)

// State holds the mutable ticket store for the fake adapter.
type State struct {
	Seq           int                                   `json:"seq"`
	Tickets       map[string]contract.ExternalTicket    `json:"tickets"`
	Comments      map[string][]contract.ExternalComment `json:"comments"`
	FileIdem      map[string]contract.FileResult        `json:"file_idem"`
	UpdateIdem    map[string]contract.UpdateResult      `json:"update_idem"`
	ExpiredCurs   map[string]bool                       `json:"expired_curs,omitempty"`
	WatchEvents   []contract.WatchEvent                 `json:"watch_events,omitempty"`
	WatchExitCode int                                   `json:"watch_exit_code,omitempty"`
}

func newDefaultState() State {
	now := time.Date(2026, 12, 7, 6, 0, 0, 0, time.UTC)
	return State{
		Seq: 1,
		Tickets: map[string]contract.ExternalTicket{
			"FAKE-1": {
				ExternalID: "FAKE-1",
				Project:    "tillr",
				Title:      "Seed ticket for contract verification",
				Body:       "Seed ticket body.",
				Kind:       "bug",
				Status:     "open",
				Priority:   "normal",
				Labels:     []string{"tillr:request"},
				Reporter:   "user/alice",
				URL:        "https://tracker.example/tickets/FAKE-1",
				CreatedAt:  now,
				UpdatedAt:  now,
				Cursor:     "1:1",
			},
		},
		Comments:    map[string][]contract.ExternalComment{},
		FileIdem:    map[string]contract.FileResult{},
		UpdateIdem:  map[string]contract.UpdateResult{},
		ExpiredCurs: map[string]bool{"expired": true},
	}
}

// Adapter is a configurable fake tracker adapter.
type Adapter struct {
	mu           sync.Mutex
	stateFile    string
	state        State
	Capabilities contract.CapabilitiesResult
	Now          func() time.Time
}

// New creates an in-memory Adapter seeded with one ticket ("FAKE-1").
func New() *Adapter {
	return &Adapter{
		state: newDefaultState(),
		Capabilities: contract.CapabilitiesResult{
			AdapterName:    "fake",
			AdapterVersion: "0.1.0",
			Watch:          true,
			List:           true,
			Get:            true,
			Update:         true,
			File:           true,
			Threads:        true,
		},
		Now: func() time.Time { return time.Now().UTC() },
	}
}

// NewFileBacked creates an Adapter that persists its state to path across
// subprocess invocations.
func NewFileBacked(path string) (*Adapter, error) {
	a := New()
	a.stateFile = path
	if err := a.load(); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *Adapter) load() error {
	if a.stateFile == "" {
		return nil
	}
	raw, err := os.ReadFile(a.stateFile)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	var st State
	if err := json.Unmarshal(raw, &st); err != nil {
		return err
	}
	if st.Tickets == nil {
		st.Tickets = map[string]contract.ExternalTicket{}
	}
	if st.Comments == nil {
		st.Comments = map[string][]contract.ExternalComment{}
	}
	if st.FileIdem == nil {
		st.FileIdem = map[string]contract.FileResult{}
	}
	if st.UpdateIdem == nil {
		st.UpdateIdem = map[string]contract.UpdateResult{}
	}
	if st.ExpiredCurs == nil {
		st.ExpiredCurs = map[string]bool{"expired": true}
	}
	a.state = st
	return nil
}

func (a *Adapter) save() error {
	if a.stateFile == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(a.stateFile), 0o755); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(a.state, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(a.stateFile, raw, 0o600)
}

// RunCLI executes one adapter subcommand (capabilities, list, watch, get,
// update, file) reading from stdin and writing to stdout/stderr, returning exit
// code 0–5.
func (a *Adapter) RunCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "fakeadapter: operation subcommand required")
		return contract.ExitUsage
	}
	op := args[0]
	rawIn, err := io.ReadAll(stdin)
	if err != nil {
		fmt.Fprintf(stderr, "fakeadapter: read stdin: %v\n", err)
		return contract.ExitInternal
	}
	trimmed := strings.TrimSpace(string(rawIn))
	if trimmed == "" {
		fmt.Fprintln(stderr, "fakeadapter: empty request")
		return contract.ExitUsage
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.load(); err != nil {
		fmt.Fprintf(stderr, "fakeadapter: load state: %v\n", err)
		return contract.ExitInternal
	}

	switch op {
	case contract.OpCapabilities:
		var req contract.CapabilitiesRequest
		if code, ok := decodeReq([]byte(trimmed), contract.KindCapabilitiesRequest, &req, stdout, stderr); !ok {
			return code
		}
		if code := forcedExit(req.Config, stdout, stderr); code != 0 {
			return code
		}
		return writeEnv(stdout, stderr, contract.KindCapabilitiesResult, a.Capabilities, "")

	case contract.OpList:
		var req contract.ListRequest
		if code, ok := decodeReq([]byte(trimmed), contract.KindListRequest, &req, stdout, stderr); !ok {
			return code
		}
		if code := forcedExit(req.Config, stdout, stderr); code != 0 {
			return code
		}
		if a.state.ExpiredCurs[req.SinceCursor] {
			return writeErr(stdout, contract.ErrorCodeCursorExpired, fmt.Sprintf("cursor %q has expired", req.SinceCursor))
		}
		tickets := make([]contract.ExternalTicket, 0, len(a.state.Tickets))
		for _, t := range a.state.Tickets {
			if req.UpdatedSince != nil && t.UpdatedAt.Before(*req.UpdatedSince) {
				continue
			}
			tickets = append(tickets, t)
		}
		sort.Slice(tickets, func(i, j int) bool {
			return tickets[i].ExternalID < tickets[j].ExternalID
		})
		if req.Limit > 0 && len(tickets) > req.Limit {
			tickets = tickets[:req.Limit]
		}
		res := contract.ListResult{
			Tickets:    tickets,
			NextCursor: fmt.Sprintf("1:%d", a.state.Seq),
		}
		return writeEnv(stdout, stderr, contract.KindListResult, res, "")

	case contract.OpWatch:
		var req contract.WatchRequest
		if code, ok := decodeReq([]byte(trimmed), contract.KindWatchRequest, &req, stdout, stderr); !ok {
			return code
		}
		if code := forcedExit(req.Config, stdout, stderr); code != 0 {
			return code
		}
		if a.state.ExpiredCurs[req.SinceCursor] {
			return writeErr(stdout, contract.ErrorCodeCursorExpired, fmt.Sprintf("cursor %q has expired", req.SinceCursor))
		}
		if len(a.state.WatchEvents) > 0 {
			for _, evt := range a.state.WatchEvents {
				if code := writeEnv(stdout, stderr, contract.KindEvent, evt, ""); code != 0 {
					return code
				}
			}
			if a.state.WatchExitCode != 0 {
				return a.state.WatchExitCode
			}
			return contract.ExitOK
		}
		if a.state.WatchExitCode != 0 {
			return a.state.WatchExitCode
		}
		now := a.Now().UTC()
		evt := contract.WatchEvent{
			EventType: contract.EventHeartbeat,
			Cursor:    fmt.Sprintf("1:%d", a.state.Seq),
			Timestamp: now,
		}
		return writeEnv(stdout, stderr, contract.KindEvent, evt, "")

	case contract.OpGet:
		var req contract.GetRequest
		if code, ok := decodeReq([]byte(trimmed), contract.KindGetRequest, &req, stdout, stderr); !ok {
			return code
		}
		if code := forcedExit(req.Config, stdout, stderr); code != 0 {
			return code
		}
		t, ok := a.state.Tickets[req.ExternalID]
		if !ok {
			return writeErr(stdout, contract.ErrorCodeNotFound, fmt.Sprintf("ticket %q not found", req.ExternalID))
		}
		var comments []contract.ExternalComment
		if req.IncludeComments {
			for _, c := range a.state.Comments[req.ExternalID] {
				if req.ThreadID != "" && c.ThreadRootID != req.ThreadID && c.CommentID != req.ThreadID {
					continue
				}
				comments = append(comments, c)
			}
		}
		if comments == nil {
			comments = []contract.ExternalComment{}
		}
		return writeEnv(stdout, stderr, contract.KindGetResult, contract.GetResult{
			Ticket:   t,
			Comments: comments,
		}, "")

	case contract.OpUpdate:
		var req contract.UpdateRequest
		if code, ok := decodeReq([]byte(trimmed), contract.KindUpdateRequest, &req, stdout, stderr); !ok {
			return code
		}
		if code := forcedExit(req.Config, stdout, stderr); code != 0 {
			return code
		}
		if req.IdempotencyKey != "" {
			if prev, exists := a.state.UpdateIdem[req.IdempotencyKey]; exists {
				prev.Deduplicated = true
				return writeEnv(stdout, stderr, contract.KindUpdateResult, prev, req.IdempotencyKey)
			}
		}
		t, ok := a.state.Tickets[req.ExternalID]
		if !ok {
			return writeErr(stdout, contract.ErrorCodeNotFound, fmt.Sprintf("ticket %q not found", req.ExternalID))
		}
		now := a.Now().UTC()
		a.state.Seq++
		if req.Status != "" {
			if !contract.ValidStatus(req.Status) {
				return writeErr(stdout, "invalid_status", fmt.Sprintf("unsupported status %q", req.Status))
			}
			t.Status = req.Status
		}
		if len(req.AddLabels) > 0 {
			t.Labels = append(t.Labels, req.AddLabels...)
		}
		if len(req.RemoveLabels) > 0 {
			rm := make(map[string]bool, len(req.RemoveLabels))
			for _, l := range req.RemoveLabels {
				rm[l] = true
			}
			filtered := t.Labels[:0]
			for _, l := range t.Labels {
				if !rm[l] {
					filtered = append(filtered, l)
				}
			}
			t.Labels = filtered
		}
		t.UpdatedAt = now
		t.Cursor = fmt.Sprintf("1:%d", a.state.Seq)
		a.state.Tickets[req.ExternalID] = t

		var commentID string
		if req.Comment != "" {
			commentID = fmt.Sprintf("c%d", a.state.Seq)
			threadRoot := commentID
			if req.ReplyToCommentID != "" {
				threadRoot = req.ReplyToCommentID
			}
			a.state.Comments[req.ExternalID] = append(a.state.Comments[req.ExternalID], contract.ExternalComment{
				CommentID:       commentID,
				ParentCommentID: req.ReplyToCommentID,
				ThreadRootID:    threadRoot,
				Actor:           req.Actor,
				Body:            req.Comment,
				CreatedAt:       now,
			})
		}

		res := contract.UpdateResult{
			ExternalID:   req.ExternalID,
			URL:          t.URL,
			CommentID:    commentID,
			UpdatedAt:    now,
			Deduplicated: false,
		}
		if req.IdempotencyKey != "" {
			a.state.UpdateIdem[req.IdempotencyKey] = res
		}
		if err := a.save(); err != nil {
			fmt.Fprintf(stderr, "fakeadapter: save state: %v\n", err)
			return contract.ExitInternal
		}
		return writeEnv(stdout, stderr, contract.KindUpdateResult, res, req.IdempotencyKey)

	case contract.OpFile:
		var req contract.FileRequest
		if code, ok := decodeReq([]byte(trimmed), contract.KindFileRequest, &req, stdout, stderr); !ok {
			return code
		}
		if code := forcedExit(req.Config, stdout, stderr); code != 0 {
			return code
		}
		if req.IdempotencyKey != "" {
			if prev, exists := a.state.FileIdem[req.IdempotencyKey]; exists {
				prev.Deduplicated = true
				return writeEnv(stdout, stderr, contract.KindFileResult, prev, req.IdempotencyKey)
			}
		}
		if strings.TrimSpace(req.Title) == "" {
			return writeErr(stdout, "invalid_request", "title is required")
		}
		now := a.Now().UTC()
		a.state.Seq++
		extID := fmt.Sprintf("FAKE-%d", a.state.Seq)
		proj := req.TargetProject
		if proj == "" {
			proj = "tillr"
		}
		url := fmt.Sprintf("https://tracker.example/tickets/%s", extID)
		a.state.Tickets[extID] = contract.ExternalTicket{
			ExternalID: extID,
			Project:    proj,
			Title:      req.Title,
			Body:       req.Body,
			Kind:       req.Kind,
			Status:     "open",
			Priority:   req.Priority,
			Labels:     append([]string{}, req.Labels...),
			Reporter:   req.Actor,
			URL:        url,
			CreatedAt:  now,
			UpdatedAt:  now,
			Cursor:     fmt.Sprintf("1:%d", a.state.Seq),
		}
		res := contract.FileResult{
			ExternalID:   extID,
			Project:      proj,
			URL:          url,
			CreatedAt:    now,
			Deduplicated: false,
		}
		if req.IdempotencyKey != "" {
			a.state.FileIdem[req.IdempotencyKey] = res
		}
		if err := a.save(); err != nil {
			fmt.Fprintf(stderr, "fakeadapter: save state: %v\n", err)
			return contract.ExitInternal
		}
		return writeEnv(stdout, stderr, contract.KindFileResult, res, req.IdempotencyKey)

	default:
		fmt.Fprintf(stderr, "fakeadapter: unknown operation %q\n", op)
		return contract.ExitUsage
	}
}

func decodeReq(raw []byte, wantKind string, dst any, stdout, stderr io.Writer) (int, bool) {
	if _, err := contract.DecodeEnvelope(raw, wantKind, dst); err != nil {
		if strings.Contains(err.Error(), "unsupported record version") {
			fmt.Fprintf(stderr, "fakeadapter: %v\n", err)
			return contract.ExitIncompatible, false
		}
		fmt.Fprintf(stderr, "fakeadapter: %v\n", err)
		return contract.ExitUsage, false
	}
	return contract.ExitOK, true
}

func forcedExit(cfg map[string]any, stdout, stderr io.Writer) int {
	if cfg == nil {
		return 0
	}
	raw, ok := cfg["force_exit_code"]
	if !ok {
		return 0
	}
	var code int
	switch v := raw.(type) {
	case float64:
		code = int(v)
	case int:
		code = v
	case string:
		code, _ = strconv.Atoi(v)
	}
	if code <= 0 {
		return 0
	}
	if code == contract.ExitNegative {
		_ = writeErr(stdout, "forced_negative", "forced negative exit")
		return contract.ExitNegative
	}
	fmt.Fprintf(stderr, "fakeadapter: forced exit %d\n", code)
	return code
}

func writeEnv(stdout, stderr io.Writer, kind string, payload any, idem string) int {
	raw, err := contract.EncodeEnvelope(kind, payload, contract.EnvelopeOptions{
		Utility:        "tillr-bridge-fake",
		Version:        "0.1.0",
		IdempotencyKey: idem,
	})
	if err != nil {
		fmt.Fprintf(stderr, "fakeadapter: encode %s: %v\n", kind, err)
		return contract.ExitInternal
	}
	_, _ = stdout.Write(append(raw, '\n'))
	return contract.ExitOK
}

func writeErr(stdout io.Writer, code, msg string) int {
	raw, _ := json.Marshal(contract.AdapterError{Code: code, Message: msg})
	_, _ = stdout.Write(append(raw, '\n'))
	return contract.ExitNegative
}
