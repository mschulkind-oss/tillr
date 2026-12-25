package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr/record"
)

// A stopped loop must never read as healthy: when no live loop owns the store, the statusline
// leads with an explicit LOOP STOPPED alarm, even while orphaned worker runs still count.
func TestFormatStatuslineTextLoopStoppedAlwaysLeadsWithAlarm(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name    string
		payload statuslinePayload
		stop    string
		want    string
	}{
		{
			name:    "stopped with active workers",
			payload: statuslinePayload{RunningLanes: 2, TargetLanes: 4},
			want:    "⚠ LOOP STOPPED · tillr 2/4 lanes",
		},
		{
			name:    "stopped with nothing running",
			payload: statuslinePayload{RunningLanes: 0, TargetLanes: 4},
			want:    "⚠ LOOP STOPPED · tillr stopped",
		},
		{
			name:    "stopped with workers and a dead keeper",
			payload: statuslinePayload{RunningLanes: 1, TargetLanes: 2},
			stop:    "keeper dead (pid 1234)",
			want:    "⚠ LOOP STOPPED · tillr 1/2 lanes · keeper dead (pid 1234)",
		},
		{
			name:    "stopped with an alarm keeps the alarm first",
			payload: statuslinePayload{RunningLanes: 1, TargetLanes: 2, Alarms: 1},
			want:    "⚠ 1 alarm · ⚠ LOOP STOPPED · tillr 1/2 lanes",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := formatStatuslineText(tc.payload, false, tc.stop, false, now)
			if got != tc.want {
				t.Fatalf("formatStatuslineText = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestFormatStatuslineTextLiveLoopHasNoLoopStoppedAlarm(t *testing.T) {
	got := formatStatuslineText(statuslinePayload{RunningLanes: 2, TargetLanes: 4}, true, "", false, time.Now())
	if strings.Contains(got, "LOOP STOPPED") {
		t.Fatalf("live loop text = %q, must not carry LOOP STOPPED", got)
	}
	if got != "tillr 2/4 lanes" {
		t.Fatalf("live loop text = %q, want %q", got, "tillr 2/4 lanes")
	}
}

func TestStyleStatuslineTextPaintsLoopStoppedRed(t *testing.T) {
	styled := styleStatuslineText("⚠ LOOP STOPPED · tillr 2/4 lanes")
	want := ansiPaint(ansiRed, "⚠ LOOP STOPPED")
	if !strings.HasPrefix(styled, want) {
		t.Fatalf("styled = %q, want prefix %q", styled, want)
	}
	if got := stripANSI(styled); got != "⚠ LOOP STOPPED · tillr 2/4 lanes" {
		t.Fatalf("stripped styled text = %q", got)
	}
}

// The JSON face carries loop_active so footers can decide without parsing text.
func TestStatuslineJSONCarriesLoopActiveFalseWhenNoSessionOwnsStore(t *testing.T) {
	storePath := newEmptyStatuslineStore(t)
	now := time.Date(2026, 4, 20, 12, 0, 0, 0, time.UTC)

	var buf bytes.Buffer
	code := statuslineFace([]string{"--store", storePath, "--now", now.Format(time.RFC3339), "--json"}, &buf)
	if code != record.ExitOK {
		t.Fatalf("statusline --json exited %d, want 0", code)
	}
	var raw map[string]any
	if err := json.Unmarshal(buf.Bytes(), &raw); err != nil {
		t.Fatalf("unmarshal: %v (raw=%q)", err, buf.String())
	}
	if active, ok := raw["loop_active"].(bool); !ok || active {
		t.Fatalf("loop_active = %v (present %v), want false", raw["loop_active"], ok)
	}
	text, _ := raw["text"].(string)
	if !strings.HasPrefix(text, "⚠ LOOP STOPPED") {
		t.Fatalf("text = %q, want leading LOOP STOPPED", text)
	}
}
