package main

import (
	"bytes"
	"context"
	"database/sql"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestWaitingShowsOnlyUnexpiredBackendWindows(t *testing.T) {
	h := newServeHarness(t)
	db, err := sql.Open("sqlite", "file:"+h.store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	reset := time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	for _, statement := range []string{
		`INSERT INTO backend_windows(backend,kind,fraction,status,reset_at,run_id) VALUES ('claude','five_hour',1.0,'closed',` + strconv.FormatInt(reset.UnixMilli(), 10) + `,'run-c'),('pi','seven_day',1.0,'closed',1,'run-p')`,
	} {
		if _, err := db.Exec(statement); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := readWaiting(context.Background(), h.store, nil)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	if err := printWaiting(&output, rows); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(output.String(), "backend:claude") || !strings.Contains(output.String(), "five_hour") || !strings.Contains(output.String(), reset.Format(time.RFC3339)) {
		t.Fatalf("missing window: %s", &output)
	}
	if strings.Contains(output.String(), "backend:pi") {
		t.Fatalf("expired window: %s", &output)
	}
	if _, err := db.Exec(`UPDATE backend_windows SET reset_at = 1`); err != nil {
		t.Fatal(err)
	}
	rows, err = readWaiting(context.Background(), h.store, nil)
	if err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := printWaiting(&output, rows); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(output.String(), "backend:claude") {
		t.Fatalf("window remained: %s", &output)
	}
}
