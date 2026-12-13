package fakeadapter

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-bridge/contract"
)

func TestWatchHooksEventsAndExitCode(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	encodeWatchReq := func(cursor string) *bytes.Reader {
		raw, err := contract.EncodeEnvelope(contract.KindWatchRequest, contract.WatchRequest{
			SinceCursor: cursor,
		}, contract.EnvelopeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return bytes.NewReader(raw)
	}

	t.Run("watch_events_and_exit_ok", func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "state.json")
		st := newDefaultState()
		st.WatchEvents = []contract.WatchEvent{
			{
				EventType:  contract.EventTicketOpened,
				Cursor:     "1:2",
				ExternalID: "FAKE-1",
				Actor:      "user/alice",
				Timestamp:  now,
			},
			{
				EventType: contract.EventHeartbeat,
				Cursor:    "1:3",
				Timestamp: now.Add(time.Second),
			},
		}
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(statePath, raw, 0o600); err != nil {
			t.Fatal(err)
		}

		a, err := NewFileBacked(statePath)
		if err != nil {
			t.Fatal(err)
		}
		var out, errBuf bytes.Buffer
		code := a.RunCLI([]string{contract.OpWatch}, encodeWatchReq("1:1"), &out, &errBuf)
		if code != contract.ExitOK {
			t.Fatalf("RunCLI(watch) exit = %d, want %d (stderr=%s)", code, contract.ExitOK, errBuf.String())
		}

		var got []contract.WatchEvent
		sc := bufio.NewScanner(&out)
		for sc.Scan() {
			var evt contract.WatchEvent
			if _, err := contract.DecodeEnvelope(sc.Bytes(), contract.KindEvent, &evt); err != nil {
				t.Fatalf("DecodeEnvelope: %v", err)
			}
			got = append(got, evt)
		}
		if err := sc.Err(); err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].EventType != contract.EventTicketOpened || got[1].Cursor != "1:3" {
			t.Fatalf("events = %+v, want 2 scripted events", got)
		}
	})

	t.Run("watch_events_with_nonzero_exit_code", func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "state.json")
		st := newDefaultState()
		st.WatchEvents = []contract.WatchEvent{
			{
				EventType: contract.EventHeartbeat,
				Cursor:    "1:2",
				Timestamp: now,
			},
		}
		st.WatchExitCode = contract.ExitExternal
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(statePath, raw, 0o600); err != nil {
			t.Fatal(err)
		}

		a, err := NewFileBacked(statePath)
		if err != nil {
			t.Fatal(err)
		}
		var out, errBuf bytes.Buffer
		code := a.RunCLI([]string{contract.OpWatch}, encodeWatchReq("1:1"), &out, &errBuf)
		if code != contract.ExitExternal {
			t.Fatalf("RunCLI(watch) exit = %d, want %d", code, contract.ExitExternal)
		}
		var evt contract.WatchEvent
		if _, err := contract.DecodeEnvelope(bytes.TrimSpace(out.Bytes()), contract.KindEvent, &evt); err != nil {
			t.Fatalf("expected emitted event before exit: %v", err)
		}
	})

	t.Run("watch_exit_code_without_events", func(t *testing.T) {
		statePath := filepath.Join(t.TempDir(), "state.json")
		st := newDefaultState()
		st.WatchExitCode = contract.ExitExternal
		raw, err := json.Marshal(st)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(statePath, raw, 0o600); err != nil {
			t.Fatal(err)
		}

		a, err := NewFileBacked(statePath)
		if err != nil {
			t.Fatal(err)
		}
		var out, errBuf bytes.Buffer
		code := a.RunCLI([]string{contract.OpWatch}, encodeWatchReq("1:1"), &out, &errBuf)
		if code != contract.ExitExternal {
			t.Fatalf("RunCLI(watch) exit = %d, want %d", code, contract.ExitExternal)
		}
		if out.Len() != 0 {
			t.Fatalf("expected no stdout events, got %q", out.String())
		}
	})

	t.Run("default_heartbeat_when_no_watch_hooks", func(t *testing.T) {
		a := New()
		a.Now = func() time.Time { return now }
		var out, errBuf bytes.Buffer
		code := a.RunCLI([]string{contract.OpWatch}, encodeWatchReq("1:1"), &out, &errBuf)
		if code != contract.ExitOK {
			t.Fatalf("RunCLI(watch) exit = %d, want %d", code, contract.ExitOK)
		}
		var evt contract.WatchEvent
		if _, err := contract.DecodeEnvelope(bytes.TrimSpace(out.Bytes()), contract.KindEvent, &evt); err != nil {
			t.Fatalf("DecodeEnvelope: %v", err)
		}
		if evt.EventType != contract.EventHeartbeat || evt.Cursor != "1:1" {
			t.Fatalf("evt = %+v, want heartbeat at 1:1", evt)
		}
	})
}
