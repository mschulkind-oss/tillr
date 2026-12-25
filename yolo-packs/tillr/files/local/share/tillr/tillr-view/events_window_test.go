package main_test

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

// eventsWindowPayload is the part of view.events a window test reads.
type eventsWindowPayload struct {
	Payload struct {
		NextSince int64 `json:"next_since"`
		Events    []struct {
			Seq int64 `json:"seq"`
		} `json:"events"`
	} `json:"payload"`
}

// seedEventWindow appends five records to a fresh store and returns its path.
func seedEventWindow(t *testing.T) string {
	t.Helper()
	path := fixture(t)
	var records []record.Envelope
	for i := 1; i <= 5; i++ {
		records = append(records, envelope(t, "view-test.cursor", fmt.Sprintf("r-%d", i), &record.Subject{Kind: "item", ID: fmt.Sprintf("item_%03d", i)}))
	}
	seed(t, path, records...)
	return path
}

// --limit N answers the first N events after --since, so a follower that advances to
// next_since reads the rest on the next call.
//
// Negative control: with no window the same store answers every event, so a face that
// ignored --limit fails the first half.
func TestEventsLimitAnswersTheFirstEventsAfterTheCursor(t *testing.T) {
	path := seedEventWindow(t)
	code, out := runView(t, "events", "--store", path, "--since", "0")
	if code != 0 {
		t.Fatalf("events exited %d: %s", code, out)
	}
	var all eventsWindowPayload
	if err := json.Unmarshal(out, &all); err != nil {
		t.Fatalf("decoding events: %v", err)
	}
	if len(all.Payload.Events) < 5 {
		t.Fatalf("the unwindowed read returned %d events, want at least 5", len(all.Payload.Events))
	}

	code, out = runView(t, "events", "--store", path, "--since", "0", "--limit", "2")
	if code != 0 {
		t.Fatalf("events --limit exited %d: %s", code, out)
	}
	var first eventsWindowPayload
	if err := json.Unmarshal(out, &first); err != nil {
		t.Fatalf("decoding events --limit: %v", err)
	}
	if len(first.Payload.Events) != 2 {
		t.Fatalf("events --limit 2 returned %d events, want 2: %s", len(first.Payload.Events), out)
	}
	if first.Payload.Events[0].Seq != all.Payload.Events[0].Seq || first.Payload.Events[1].Seq != all.Payload.Events[1].Seq {
		t.Fatalf("events --limit 2 did not answer the first two events: %s", out)
	}
	if first.Payload.NextSince != first.Payload.Events[1].Seq {
		t.Fatalf("next_since is %d, want the last returned seq %d", first.Payload.NextSince, first.Payload.Events[1].Seq)
	}
}

// --tail N answers the newest N events after --since, and next_since is the newest of
// them, so a follower never skips an event between the window and the head.
//
// Negative control: --tail 2 must not answer the first two events, which --limit 2 does.
func TestEventsTailAnswersTheNewestEventsAfterTheCursor(t *testing.T) {
	path := seedEventWindow(t)
	code, out := runView(t, "events", "--store", path, "--since", "0")
	if code != 0 {
		t.Fatalf("events exited %d: %s", code, out)
	}
	var all eventsWindowPayload
	if err := json.Unmarshal(out, &all); err != nil {
		t.Fatalf("decoding events: %v", err)
	}
	n := len(all.Payload.Events)

	code, out = runView(t, "events", "--store", path, "--since", "0", "--tail", "2")
	if code != 0 {
		t.Fatalf("events --tail exited %d: %s", code, out)
	}
	var tail eventsWindowPayload
	if err := json.Unmarshal(out, &tail); err != nil {
		t.Fatalf("decoding events --tail: %v", err)
	}
	if len(tail.Payload.Events) != 2 {
		t.Fatalf("events --tail 2 returned %d events, want 2: %s", len(tail.Payload.Events), out)
	}
	if tail.Payload.Events[0].Seq != all.Payload.Events[n-2].Seq || tail.Payload.Events[1].Seq != all.Payload.Events[n-1].Seq {
		t.Fatalf("events --tail 2 did not answer the newest two events: %s", out)
	}
	if tail.Payload.NextSince != all.Payload.Events[n-1].Seq {
		t.Fatalf("next_since is %d, want the newest seq %d", tail.Payload.NextSince, all.Payload.Events[n-1].Seq)
	}
}

// --tail and --limit name two windows; a caller that passes both gets a usage error
// (exit 2), not a guess at which one wins.
//
// Negative control: each flag alone exits 0, so the refusal is the pair's, not either flag's.
func TestEventsRefusesTailAndLimitTogether(t *testing.T) {
	path := seedEventWindow(t)
	if code, out := runView(t, "events", "--store", path, "--limit", "2"); code != 0 {
		t.Fatalf("events --limit alone exited %d: %s", code, out)
	}
	if code, out := runView(t, "events", "--store", path, "--tail", "2"); code != 0 {
		t.Fatalf("events --tail alone exited %d: %s", code, out)
	}
	if code, out := runView(t, "events", "--store", path, "--tail", "2", "--limit", "2"); code != record.ExitUsage {
		t.Fatalf("events --tail with --limit exited %d, want usage %d: %s", code, record.ExitUsage, out)
	}
}
