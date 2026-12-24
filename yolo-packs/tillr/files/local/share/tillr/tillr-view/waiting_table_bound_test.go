package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// A 100KB detail cell must not pad the human table; the JSON encoding of the
// same rows must keep the full detail. The payload is placed in Why and in
// Mover (obstacle holds fill Mover with the hold's action text) in separate rows.
func TestWaitingTableBoundsLongDetailCellAndJSONKeepsIt(t *testing.T) {
	long := strings.Repeat("obstacle-detail ", 100*1024/16)
	longMover := strings.Repeat("hold-action ", 100*1024/12)
	rows := []waitingRow{
		{ItemID: "item-long-why", Class: "needs you", Where: "queue", Why: long, Mover: "owner", Since: "1m"},
		{ItemID: "item-long-mover", Class: "needs you", Where: "queue", Why: "short", Mover: longMover, Since: "1m"},
		{ItemID: "item-short", Class: "moving", Where: "queue", Why: "running", Mover: "loop", Since: "2m"},
	}

	var table bytes.Buffer
	if err := printWaitingWithQuiet(&table, rows, waitingQuietState{}); err != nil {
		t.Fatalf("printWaitingWithQuiet: %v", err)
	}
	for _, line := range strings.Split(strings.TrimRight(table.String(), "\n"), "\n") {
		if len(line) >= 1024 {
			t.Fatalf("table line is %d bytes, want < 1024: %.80q...", len(line), line)
		}
	}
	if !strings.Contains(table.String(), "…") {
		t.Fatalf("expected truncation marker in table output")
	}

	var js bytes.Buffer
	if err := encodeWaitingJSON(&js, nil, "", rows); err != nil {
		t.Fatalf("encodeWaitingJSON: %v", err)
	}
	var decoded []waitingRow
	if err := json.Unmarshal(js.Bytes(), &decoded); err != nil {
		t.Fatalf("decode json: %v", err)
	}
	if len(decoded) != 3 || decoded[0].Why != long {
		t.Fatalf("json did not preserve full why: got %d rows", len(decoded))
	}
	if decoded[1].Mover != longMover {
		t.Fatalf("json did not preserve full mover: got %d bytes, want %d", len(decoded[1].Mover), len(longMover))
	}
}

func TestWaitingTableBoundsEveryVariableColumn(t *testing.T) {
	long := strings.Repeat("x", maxTableCellRunes*2)
	rows := []waitingRow{{
		Place:  42,
		ItemID: long,
		Class:  long,
		Where:  long,
		Why:    long,
		Mover:  strings.Repeat("m", maxTableMoverRunes*2),
		Since:  long,
	}}
	var out bytes.Buffer
	if err := printWaiting(&out, rows); err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimRight(out.String(), "\n"), "\n") {
		if strings.HasPrefix(line, "summary:") {
			continue
		}
		if strings.Contains(line, strings.Repeat("x", maxTableCellRunes+1)) || strings.Contains(line, strings.Repeat("m", maxTableMoverRunes+1)) {
			t.Fatalf("unbounded table cell in line: %q", line)
		}
	}
}

func TestBoundTableCellQuotesControlsAndTruncatesByRune(t *testing.T) {
	if got := boundTableCell("a\tb\nc", maxTableCellRunes); got != `a\tb\nc` {
		t.Fatalf("boundTableCell control quoting = %q", got)
	}
	in := strings.Repeat("é", maxTableCellRunes+5)
	got := boundTableCell(in, maxTableCellRunes)
	if n := len([]rune(got)); n != maxTableCellRunes {
		t.Fatalf("truncated rune length = %d, want %d", n, maxTableCellRunes)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("truncated cell lacks ellipsis: %q", got)
	}
	if got := boundTableCell(strings.Repeat("m", maxTableMoverRunes+1), maxTableMoverRunes); len([]rune(got)) != maxTableMoverRunes {
		t.Fatalf("mover cell rune length = %d, want %d", len([]rune(got)), maxTableMoverRunes)
	}
}
