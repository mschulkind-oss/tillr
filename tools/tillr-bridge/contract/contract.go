// Package contract defines the record_version: 1 CLI/JSON adapter wire contract
// (ticket.adapter.*) for external ticket bridges (D-ETB2).
package contract

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/record"
)

// RecordVersion is the wire contract record version.
const RecordVersion = record.SupportedVersion

// Adapter operation subcommands.
const (
	OpCapabilities = "capabilities"
	OpList         = "list"
	OpWatch        = "watch"
	OpGet          = "get"
	OpUpdate       = "update"
	OpFile         = "file"
)

// AllOperations lists the six adapter contract operations in protocol order.
var AllOperations = []string{
	OpCapabilities,
	OpList,
	OpWatch,
	OpGet,
	OpUpdate,
	OpFile,
}

// Record envelope kinds for ticket.adapter.* requests, results, and events.
const (
	KindCapabilitiesRequest = "ticket.adapter.capabilities-request"
	KindCapabilitiesResult  = "ticket.adapter.capabilities-result"
	KindListRequest         = "ticket.adapter.list-request"
	KindListResult          = "ticket.adapter.list-result"
	KindWatchRequest        = "ticket.adapter.watch-request"
	KindEvent               = "ticket.adapter.event"
	KindGetRequest          = "ticket.adapter.get-request"
	KindGetResult           = "ticket.adapter.get-result"
	KindUpdateRequest       = "ticket.adapter.update-request"
	KindUpdateResult        = "ticket.adapter.update-result"
	KindFileRequest         = "ticket.adapter.file-request"
	KindFileResult          = "ticket.adapter.file-result"
	KindError               = "ticket.adapter.error"
)

// Canonical bridge status constants (D-ETB2, §3.1).
const (
	StatusTriaged    = "triaged"
	StatusInProgress = "in_progress"
	StatusNeedsInfo  = "needs_info"
	StatusResolved   = "resolved"
	StatusWontfix    = "wontfix"
	// StatusDeclined is a compatibility source name for the canonical wontfix status.
	StatusDeclined = StatusWontfix
)

// AllStatuses lists every canonical bridge status.
var AllStatuses = []string{
	StatusTriaged,
	StatusInProgress,
	StatusNeedsInfo,
	StatusResolved,
	StatusWontfix,
}

// ValidStatus reports whether s is one of the canonical bridge statuses.
func ValidStatus(s string) bool {
	switch s {
	case StatusTriaged, StatusInProgress, StatusNeedsInfo, StatusResolved, StatusWontfix:
		return true
	default:
		return false
	}
}

// Watch event types emitted on ticket.adapter.event NDJSON streams (§3.2).
const (
	EventTicketOpened  = "ticket.opened"
	EventTicketUpdated = "ticket.updated"
	EventCommentAdded  = "comment.added"
	EventTicketClosed  = "ticket.closed"
	EventHeartbeat     = "heartbeat"
)

// ValidEventType reports whether t is a recognized ticket.adapter.event event_type.
func ValidEventType(t string) bool {
	switch t {
	case EventTicketOpened, EventTicketUpdated, EventCommentAdded, EventTicketClosed, EventHeartbeat:
		return true
	default:
		return false
	}
}

// Well-known structured adapter error codes on ExitNegative (exit 1).
const (
	ErrorCodeCursorExpired = "cursor_expired"
	ErrorCodeNotFound      = "not_found"
)

// Exit codes mapped directly from tools/tillr/record/exit.go (§3.3).
const (
	ExitOK           = record.ExitOK
	ExitNegative     = record.ExitNegative
	ExitUsage        = record.ExitUsage
	ExitIncompatible = record.ExitIncompatible
	ExitExternal     = record.ExitExternal
	ExitInternal     = record.ExitInternal
)

// ExitAction classifies how tillr-bridge responds to an adapter exit code (§3.3).
type ExitAction string

const (
	ActionSuccess           ExitAction = "success"
	ActionDomainRejection   ExitAction = "domain_rejection"
	ActionConfigFault       ExitAction = "config_fault"
	ActionIncompatibleFault ExitAction = "incompatible_fault"
	ActionTransientRetry    ExitAction = "transient_retry"
	ActionInternalFault     ExitAction = "internal_fault"
)

// ExitClassification describes the mapped exit code and bridge action.
type ExitClassification struct {
	Code        int
	Name        string
	Action      ExitAction
	Retryable   bool
	DeadLetter  bool
	AlertSignal string
}

// ClassifyExit maps an adapter process exit code (0–5) to its bridge disposition.
func ClassifyExit(code int) ExitClassification {
	switch code {
	case ExitOK:
		return ExitClassification{
			Code:   ExitOK,
			Name:   "ExitOK",
			Action: ActionSuccess,
		}
	case ExitNegative:
		return ExitClassification{
			Code:       ExitNegative,
			Name:       "ExitNegative",
			Action:     ActionDomainRejection,
			DeadLetter: true,
		}
	case ExitUsage:
		return ExitClassification{
			Code:        ExitUsage,
			Name:        "ExitUsage",
			Action:      ActionConfigFault,
			AlertSignal: "bridge-config-fault",
		}
	case ExitIncompatible:
		return ExitClassification{
			Code:        ExitIncompatible,
			Name:        "ExitIncompatible",
			Action:      ActionIncompatibleFault,
			AlertSignal: "bridge-incompatible-fault",
		}
	case ExitExternal:
		return ExitClassification{
			Code:      ExitExternal,
			Name:      "ExitExternal",
			Action:    ActionTransientRetry,
			Retryable: true,
		}
	case ExitInternal:
		return ExitClassification{
			Code:        ExitInternal,
			Name:        "ExitInternal",
			Action:      ActionInternalFault,
			Retryable:   true,
			AlertSignal: "bridge-adapter-fault",
		}
	default:
		return ExitClassification{
			Code:        code,
			Name:        fmt.Sprintf("ExitUnknown(%d)", code),
			Action:      ActionInternalFault,
			Retryable:   true,
			AlertSignal: "bridge-adapter-fault",
		}
	}
}

// ExternalTicket is the canonical ticket representation across all adapters (§3.1).
type ExternalTicket struct {
	ExternalID string    `json:"external_id"`
	Project    string    `json:"project"`
	Title      string    `json:"title"`
	Body       string    `json:"body"`
	Kind       string    `json:"kind"`
	Trust      string    `json:"trust,omitempty"`
	Origin     string    `json:"origin,omitempty"`
	Status     string    `json:"status"`
	Priority   string    `json:"priority"`
	Labels     []string  `json:"labels,omitempty"`
	Reporter   string    `json:"reporter"`
	Assignee   string    `json:"assignee"`
	URL        string    `json:"url"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	Cursor     string    `json:"cursor"`
}

// ExternalComment is the canonical comment representation across all adapters (§3.1).
type ExternalComment struct {
	CommentID       string    `json:"comment_id"`
	ParentCommentID string    `json:"parent_comment_id,omitempty"`
	ThreadRootID    string    `json:"thread_root_id,omitempty"`
	Actor           string    `json:"actor"`
	Body            string    `json:"body"`
	CreatedAt       time.Time `json:"created_at"`
}

// CapabilitiesRequest is the payload for ticket.adapter.capabilities-request.
type CapabilitiesRequest struct {
	Config map[string]any `json:"config"`
	Actor  string         `json:"actor"`
}

// CapabilitiesResult is the payload for ticket.adapter.capabilities-result.
type CapabilitiesResult struct {
	AdapterName    string `json:"adapter_name"`
	AdapterVersion string `json:"adapter_version"`
	Watch          bool   `json:"watch"`
	List           bool   `json:"list"`
	Get            bool   `json:"get"`
	Update         bool   `json:"update"`
	File           bool   `json:"file"`
	Threads        bool   `json:"threads"`
}

// ListRequest is the payload for ticket.adapter.list-request.
type ListRequest struct {
	Config       map[string]any `json:"config"`
	SinceCursor  string         `json:"since_cursor,omitempty"`
	UpdatedSince *time.Time     `json:"updated_since,omitempty"`
	Limit        int            `json:"limit"`
}

// ListResult is the payload for ticket.adapter.list-result.
type ListResult struct {
	Tickets    []ExternalTicket `json:"tickets"`
	NextCursor string           `json:"next_cursor,omitempty"`
}

// WatchRequest is the payload for ticket.adapter.watch-request.
type WatchRequest struct {
	Config      map[string]any `json:"config"`
	SinceCursor string         `json:"since_cursor,omitempty"`
}

// WatchEvent is the payload for ticket.adapter.event NDJSON lines.
type WatchEvent struct {
	EventType       string    `json:"event_type"`
	Cursor          string    `json:"cursor"`
	ExternalID      string    `json:"external_id,omitempty"`
	CommentID       string    `json:"comment_id,omitempty"`
	ParentCommentID string    `json:"parent_comment_id,omitempty"`
	ThreadRootID    string    `json:"thread_root_id,omitempty"`
	Actor           string    `json:"actor,omitempty"`
	Timestamp       time.Time `json:"timestamp"`
}

// GetRequest is the payload for ticket.adapter.get-request.
type GetRequest struct {
	Config          map[string]any `json:"config"`
	ExternalID      string         `json:"external_id"`
	IncludeComments bool           `json:"include_comments"`
	ThreadID        string         `json:"thread_id,omitempty"`
}

// GetResult is the payload for ticket.adapter.get-result.
type GetResult struct {
	Ticket   ExternalTicket    `json:"ticket"`
	Comments []ExternalComment `json:"comments"`
}

// UpdateRequest is the payload for ticket.adapter.update-request.
type UpdateRequest struct {
	Config           map[string]any `json:"config"`
	Actor            string         `json:"actor"`
	ExternalID       string         `json:"external_id"`
	Status           string         `json:"status,omitempty"`
	Comment          string         `json:"comment,omitempty"`
	ReplyToCommentID string         `json:"reply_to_comment_id,omitempty"`
	AddLabels        []string       `json:"add_labels,omitempty"`
	RemoveLabels     []string       `json:"remove_labels,omitempty"`
	TillrItemID      string         `json:"tillr_item_id,omitempty"`
	CommitSHA        string         `json:"commit_sha,omitempty"`
	Route            string         `json:"route,omitempty"`
	IdempotencyKey   string         `json:"idempotency_key"`
}

// Validate refuses closed-loop payloads that lack their required durable evidence.
func (r UpdateRequest) Validate() error {
	if r.Status != "" && !ValidStatus(r.Status) {
		return fmt.Errorf("contract: unsupported status %q", r.Status)
	}
	if r.Status == StatusTriaged && strings.TrimSpace(r.Route) == "" {
		return errors.New("contract: missing-route: triaged status requires route")
	}
	if r.Status == StatusResolved && strings.TrimSpace(r.CommitSHA) == "" {
		return errors.New("contract: missing-commit-sha: resolved status requires commit_sha")
	}
	return nil
}

// ValidateUpdateRequest applies the closed-loop update contract at serialization and delivery boundaries.
func ValidateUpdateRequest(req UpdateRequest) error { return req.Validate() }

// UpdateResult is the payload for ticket.adapter.update-result.
type UpdateResult struct {
	ExternalID   string    `json:"external_id"`
	URL          string    `json:"url,omitempty"`
	CommentID    string    `json:"comment_id,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
	Deduplicated bool      `json:"deduplicated"`
}

// FileRequest is the payload for ticket.adapter.file-request.
type FileRequest struct {
	Config         map[string]any    `json:"config"`
	Actor          string            `json:"actor"`
	TargetProject  string            `json:"target_project,omitempty"`
	Title          string            `json:"title"`
	Body           string            `json:"body"`
	Kind           string            `json:"kind,omitempty"`
	Priority       string            `json:"priority,omitempty"`
	Labels         []string          `json:"labels,omitempty"`
	Context        map[string]string `json:"context,omitempty"`
	IdempotencyKey string            `json:"idempotency_key"`
}

// FileResult is the payload for ticket.adapter.file-result.
type FileResult struct {
	ExternalID   string    `json:"external_id"`
	Project      string    `json:"project,omitempty"`
	URL          string    `json:"url,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	Deduplicated bool      `json:"deduplicated"`
}

// AdapterError is the structured error written to stdout on ExitNegative (exit 1).
type AdapterError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ErrUnexpectedKind is returned when a decoded envelope has a different Kind than expected.
var ErrUnexpectedKind = errors.New("contract: unexpected envelope kind")

// EnvelopeOptions configures optional fields on an encoded record.Envelope.
type EnvelopeOptions struct {
	ID             string
	Utility        string
	Version        string
	CreatedAt      time.Time
	Subject        *record.Subject
	CorrelationID  string
	IdempotencyKey string
}

// EncodeEnvelope wraps payload in a record_version=1 record.Envelope.
func EncodeEnvelope(kind string, payload any, opts EnvelopeOptions) ([]byte, error) {
	if kind == KindUpdateRequest {
		var req *UpdateRequest
		switch typed := payload.(type) {
		case UpdateRequest:
			req = &typed
		case *UpdateRequest:
			req = typed
		}
		if req != nil {
			if err := req.Validate(); err != nil {
				return nil, err
			}
		}
	}
	rawPayload, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("contract: marshal %s payload: %w", kind, err)
	}
	utility := opts.Utility
	if utility == "" {
		utility = "tillr-bridge"
	}
	version := opts.Version
	if version == "" {
		version = "0.1.0"
	}
	createdAt := opts.CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	id := opts.ID
	if id == "" {
		id = fmt.Sprintf("rec-%d", createdAt.UnixNano())
	}
	env := record.Envelope{
		RecordVersion: RecordVersion,
		Kind:          kind,
		ID:            id,
		Producer: record.Producer{
			System:  record.System,
			Utility: utility,
			Version: version,
		},
		CreatedAt:      createdAt.UTC(),
		Subject:        opts.Subject,
		CorrelationID:  opts.CorrelationID,
		IdempotencyKey: opts.IdempotencyKey,
		Payload:        rawPayload,
	}
	return record.Encode(env)
}

// DecodeEnvelope decodes raw as a record_version=1 record.Envelope, verifies expectedKind
// (when non-empty), and unmarshals its payload into dst (when non-nil).
func DecodeEnvelope(raw []byte, expectedKind string, dst any) (record.Envelope, error) {
	env, err := record.Decode(raw)
	if err != nil {
		return record.Envelope{}, err
	}
	if expectedKind != "" && env.Kind != expectedKind {
		return record.Envelope{}, fmt.Errorf("%w: got %q, want %q", ErrUnexpectedKind, env.Kind, expectedKind)
	}
	if dst != nil {
		if err := json.Unmarshal(env.Payload, dst); err != nil {
			return record.Envelope{}, fmt.Errorf("contract: decode %s payload: %w", env.Kind, err)
		}
		if env.Kind == KindUpdateRequest {
			if req, ok := dst.(*UpdateRequest); ok {
				if err := req.Validate(); err != nil {
					return record.Envelope{}, err
				}
			}
		}
	}
	return env, nil
}

// DecodeError parses a structured AdapterError from stdout on ExitNegative (exit 1).
// It accepts either a bare {"code":...,"message":...} JSON object or a record.Envelope
// with KindError.
func DecodeError(raw []byte) (AdapterError, error) {
	var ae AdapterError
	if err := json.Unmarshal(raw, &ae); err == nil && ae.Code != "" {
		return ae, nil
	}
	var envErr AdapterError
	if _, err := DecodeEnvelope(raw, KindError, &envErr); err == nil && envErr.Code != "" {
		return envErr, nil
	}
	return AdapterError{}, errors.New("contract: stdout does not contain a valid adapter error object")
}
