// Package conformance implements the reusable adapter contract conformance
// suite (`tillr-bridge test-adapter`) pinning D-ETB2 and D-ETB9.
package conformance

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
	"github.com/mschulkind-oss/tillr-bridge/supervisor"
)

// Options configures a conformance run against one adapter executable.
type Options struct {
	Argv          []string
	WorkDir       string
	EnvRefs       []string
	Config        map[string]any
	Actor         string
	TargetProject string
	ExpiredCursor string
	UnaryTimeout  time.Duration
	WatchTimeout  time.Duration
	LookupEnv     func(string) (string, bool)
}

// CheckResult records the outcome of one conformance check.
type CheckResult struct {
	Name    string `json:"name"`
	Passed  bool   `json:"passed"`
	Skipped bool   `json:"skipped,omitempty"`
	Detail  string `json:"detail,omitempty"`
}

// Report summarizes all conformance checks run against an adapter.
type Report struct {
	AdapterName    string        `json:"adapter_name,omitempty"`
	AdapterVersion string        `json:"adapter_version,omitempty"`
	Passed         bool          `json:"passed"`
	Checks         []CheckResult `json:"checks"`
}

// Run executes the contract conformance suite against the adapter described by opts.
func Run(ctx context.Context, opts Options) (Report, error) {
	if opts.Actor == "" {
		opts.Actor = "project:tillr/agent"
	}
	if opts.Config == nil {
		opts.Config = map[string]any{}
	}
	if opts.WatchTimeout <= 0 {
		opts.WatchTimeout = 500 * time.Millisecond
	}
	sup, err := supervisor.New(supervisor.Config{
		Argv:         opts.Argv,
		WorkDir:      opts.WorkDir,
		EnvRefs:      opts.EnvRefs,
		UnaryTimeout: opts.UnaryTimeout,
		LookupEnv:    opts.LookupEnv,
	})
	if err != nil {
		return Report{}, err
	}

	var report Report
	add := func(name string, passed, skipped bool, detail string) {
		report.Checks = append(report.Checks, CheckResult{
			Name:    name,
			Passed:  passed,
			Skipped: skipped,
			Detail:  detail,
		})
	}

	// 1. capabilities
	var caps contract.CapabilitiesResult
	err = sup.RunUnary(ctx, contract.OpCapabilities, contract.KindCapabilitiesRequest, contract.CapabilitiesRequest{
		Config: opts.Config,
		Actor:  opts.Actor,
	}, contract.KindCapabilitiesResult, &caps)
	if err != nil {
		add("capabilities", false, false, err.Error())
		return finalizeReport(report), nil
	}
	if caps.AdapterName == "" || caps.AdapterVersion == "" {
		add("capabilities", false, false, "adapter_name and adapter_version must be non-empty")
		return finalizeReport(report), nil
	}
	report.AdapterName = caps.AdapterName
	report.AdapterVersion = caps.AdapterVersion
	add("capabilities", true, false, fmt.Sprintf("%s@%s (watch=%v list=%v get=%v update=%v file=%v threads=%v)",
		caps.AdapterName, caps.AdapterVersion, caps.Watch, caps.List, caps.Get, caps.Update, caps.File, caps.Threads))

	// 2. list
	var ticketID string
	if caps.List {
		var listRes contract.ListResult
		err = sup.RunUnary(ctx, contract.OpList, contract.KindListRequest, contract.ListRequest{
			Config: opts.Config,
			Limit:  10,
		}, contract.KindListResult, &listRes)
		if err != nil {
			add("list", false, false, err.Error())
		} else {
			if len(listRes.Tickets) > 0 {
				ticketID = listRes.Tickets[0].ExternalID
			}
			add("list", true, false, fmt.Sprintf("returned %d ticket(s)", len(listRes.Tickets)))
		}
	} else {
		add("list", true, true, "capabilities.list=false")
	}

	// 3. file + idempotency replay
	var filedID string
	if caps.File {
		idemKey := fmt.Sprintf("tillr:conformance:file:%d", time.Now().UnixNano())
		fileReq := contract.FileRequest{
			Config:         opts.Config,
			Actor:          opts.Actor,
			TargetProject:  opts.TargetProject,
			Title:          "tillr-bridge conformance test ticket",
			Body:           "Automated contract conformance check.",
			Kind:           "task",
			Priority:       "low",
			IdempotencyKey: idemKey,
		}
		var first, replay contract.FileResult
		if err := sup.RunUnary(ctx, contract.OpFile, contract.KindFileRequest, fileReq, contract.KindFileResult, &first); err != nil {
			add("file", false, false, err.Error())
		} else if first.ExternalID == "" {
			add("file", false, false, "file returned empty external_id")
		} else if first.Deduplicated {
			add("file", false, false, "first file call unexpectedly returned deduplicated=true")
		} else {
			filedID = first.ExternalID
			if ticketID == "" {
				ticketID = filedID
			}
			add("file", true, false, fmt.Sprintf("created %s", filedID))

			if err := sup.RunUnary(ctx, contract.OpFile, contract.KindFileRequest, fileReq, contract.KindFileResult, &replay); err != nil {
				add("file_idempotency_replay", false, false, err.Error())
			} else if !replay.Deduplicated || replay.ExternalID != first.ExternalID {
				add("file_idempotency_replay", false, false, fmt.Sprintf("want deduplicated=true external_id=%s, got deduplicated=%v external_id=%s", first.ExternalID, replay.Deduplicated, replay.ExternalID))
			} else {
				add("file_idempotency_replay", true, false, fmt.Sprintf("replayed %s with deduplicated=true", replay.ExternalID))
			}
		}
	} else {
		add("file", true, true, "capabilities.file=false")
		add("file_idempotency_replay", true, true, "capabilities.file=false")
	}

	// 4. get (existing + not_found exit 1)
	if caps.Get {
		if ticketID != "" {
			var getRes contract.GetResult
			err = sup.RunUnary(ctx, contract.OpGet, contract.KindGetRequest, contract.GetRequest{
				Config:          opts.Config,
				ExternalID:      ticketID,
				IncludeComments: true,
			}, contract.KindGetResult, &getRes)
			if err != nil {
				add("get", false, false, err.Error())
			} else if getRes.Ticket.ExternalID != ticketID {
				add("get", false, false, fmt.Sprintf("got external_id=%q, want %q", getRes.Ticket.ExternalID, ticketID))
			} else {
				add("get", true, false, fmt.Sprintf("fetched %s (%d comments)", ticketID, len(getRes.Comments)))
			}
		} else {
			add("get", true, true, "no ticket available from list or file")
		}

		var missingRes contract.GetResult
		err = sup.RunUnary(ctx, contract.OpGet, contract.KindGetRequest, contract.GetRequest{
			Config:     opts.Config,
			ExternalID: "__tillr_nonexistent_ticket__",
		}, contract.KindGetResult, &missingRes)
		var exitErr *supervisor.AdapterExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode != contract.ExitNegative || !exitErr.HasErr {
			add("get_not_found_exit_1", false, false, fmt.Sprintf("want ExitNegative (1) with structured error, got %v", err))
		} else {
			add("get_not_found_exit_1", true, false, fmt.Sprintf("exit 1 code=%s", exitErr.Err.Code))
		}
	} else {
		add("get", true, true, "capabilities.get=false")
		add("get_not_found_exit_1", true, true, "capabilities.get=false")
	}

	// 5. update + idempotency replay
	if caps.Update && ticketID != "" {
		idemKey := fmt.Sprintf("tillr:conformance:update:%d", time.Now().UnixNano())
		updReq := contract.UpdateRequest{
			Config:         opts.Config,
			Actor:          opts.Actor,
			ExternalID:     ticketID,
			Status:         contract.StatusTriaged,
			Route:          "canonical_bug",
			Comment:        "Conformance triage check.",
			TillrItemID:    "item-conformance",
			IdempotencyKey: idemKey,
		}
		var first, replay contract.UpdateResult
		if err := sup.RunUnary(ctx, contract.OpUpdate, contract.KindUpdateRequest, updReq, contract.KindUpdateResult, &first); err != nil {
			add("update", false, false, err.Error())
		} else if first.Deduplicated {
			add("update", false, false, "first update call unexpectedly returned deduplicated=true")
		} else {
			add("update", true, false, fmt.Sprintf("updated %s", first.ExternalID))
			if err := sup.RunUnary(ctx, contract.OpUpdate, contract.KindUpdateRequest, updReq, contract.KindUpdateResult, &replay); err != nil {
				add("update_idempotency_replay", false, false, err.Error())
			} else if !replay.Deduplicated {
				add("update_idempotency_replay", false, false, "replay did not return deduplicated=true")
			} else {
				add("update_idempotency_replay", true, false, "replayed update with deduplicated=true")
			}
		}
	} else if !caps.Update {
		add("update", true, true, "capabilities.update=false")
		add("update_idempotency_replay", true, true, "capabilities.update=false")
	} else {
		add("update", false, false, "no ticket available to update")
	}

	// 6. watch + cursor_expired recovery
	if caps.Watch {
		wCtx, cancel := context.WithTimeout(ctx, opts.WatchTimeout)
		var count int
		werr := sup.RunWatch(wCtx, contract.WatchRequest{Config: opts.Config}, func(evt contract.WatchEvent) error {
			if !contract.ValidEventType(evt.EventType) {
				return fmt.Errorf("invalid event_type %q", evt.EventType)
			}
			count++
			return nil
		})
		cancel()
		if werr != nil && !errors.Is(werr, context.DeadlineExceeded) {
			add("watch", false, false, werr.Error())
		} else {
			add("watch", true, false, fmt.Sprintf("received %d valid event(s)", count))
		}

		if opts.ExpiredCursor != "" {
			ceCtx, ceCancel := context.WithTimeout(ctx, opts.WatchTimeout)
			cerr := sup.RunWatch(ceCtx, contract.WatchRequest{
				Config:      opts.Config,
				SinceCursor: opts.ExpiredCursor,
			}, nil)
			ceCancel()
			var exitErr *supervisor.AdapterExitError
			if !errors.As(cerr, &exitErr) || exitErr.ExitCode != contract.ExitNegative || !exitErr.HasErr || exitErr.Err.Code != contract.ErrorCodeCursorExpired {
				add("cursor_expired_recovery", false, false, fmt.Sprintf("want ExitNegative code=cursor_expired, got %v", cerr))
			} else if !caps.List {
				add("cursor_expired_recovery", false, false, "cursor_expired requires capabilities.list=true for reconciliation")
			} else {
				var listRes contract.ListResult
				if lerr := sup.RunUnary(ctx, contract.OpList, contract.KindListRequest, contract.ListRequest{
					Config: opts.Config,
					Limit:  10,
				}, contract.KindListResult, &listRes); lerr != nil {
					add("cursor_expired_recovery", false, false, fmt.Sprintf("list reconciliation failed: %v", lerr))
				} else {
					add("cursor_expired_recovery", true, false, fmt.Sprintf("watch returned cursor_expired; list reconciled %d ticket(s) (next_cursor=%q)", len(listRes.Tickets), listRes.NextCursor))
				}
			}
		}
	} else {
		add("watch", true, true, "capabilities.watch=false")
	}

	return finalizeReport(report), nil
}

func finalizeReport(r Report) Report {
	r.Passed = len(r.Checks) > 0
	for _, c := range r.Checks {
		if !c.Passed {
			r.Passed = false
			break
		}
	}
	return r
}
