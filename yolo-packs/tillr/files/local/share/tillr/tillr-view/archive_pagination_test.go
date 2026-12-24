package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
)

func TestArchiveQueryDefaultsValidatesAndClamps(t *testing.T) {
	for _, tc := range []struct {
		url        string
		wantLimit  int
		wantBefore int64
		wantError  bool
	}{
		{"http://view/api/v1/landings", archiveDefaultLimit, 0, false},
		{"http://view/api/v1/landings?limit=999&before_seq=42", archiveMaxLimit, 42, false},
		{"http://view/api/v1/landings?limit=0", 0, 0, true},
		{"http://view/api/v1/landings?before_seq=-1", 0, 0, true},
		{"http://view/api/v1/landings?limit=nope", 0, 0, true},
	} {
		req := httptest.NewRequest(http.MethodGet, tc.url, nil)
		got, fail := parseArchiveQuery(req)
		if tc.wantError {
			if fail == nil {
				t.Errorf("%s: accepted invalid query", tc.url)
			}
			continue
		}
		if fail != nil {
			t.Errorf("%s: %s", tc.url, fail.Error.Message)
			continue
		}
		if got.limit != tc.wantLimit {
			t.Errorf("%s limit = %d, want %d", tc.url, got.limit, tc.wantLimit)
		}
		if tc.wantBefore != 0 && (got.before == nil || *got.before != tc.wantBefore) {
			t.Errorf("%s before = %v, want %d", tc.url, got.before, tc.wantBefore)
		}
	}
}

func TestItemRunArchiveUsesBeforeSequenceCursor(t *testing.T) {
	h := newServeHarness(t)
	for i := 1; i <= 3; i++ {
		h.exec(`INSERT INTO runs(run_id, item_id, lane_id, backend, state, started_at, finished_at, event_seq) VALUES (?, 'item-seed-02', 'lane-a', 'pi', 'finished', ?, ?, ?)`,
			fmt.Sprintf("archive-run-%d", i), i*1000, i*1000+10, 200+i)
	}
	status, _, raw := h.get("/api/v1/items/item-seed-02?limit=2")
	if status != http.StatusOK {
		t.Fatalf("first page = %d: %s", status, raw)
	}
	var first struct {
		Data struct {
			Runs       []itemRunView `json:"runs"`
			NextCursor string        `json:"next_cursor"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &first); err != nil {
		t.Fatal(err)
	}
	if len(first.Data.Runs) != 2 || first.Data.NextCursor == "" {
		t.Fatalf("first item page is not bounded: %s", raw)
	}
	cursor, err := strconv.ParseInt(first.Data.NextCursor, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	status, _, raw = h.get("/api/v1/items/item-seed-02?limit=2&before_seq=" + first.Data.NextCursor)
	if status != http.StatusOK {
		t.Fatalf("second page = %d: %s", status, raw)
	}
	var second struct {
		Data struct {
			Runs []itemRunView `json:"runs"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &second); err != nil {
		t.Fatal(err)
	}
	if len(second.Data.Runs) == 0 {
		t.Fatalf("item cursor exhausted too soon: %s", raw)
	}
	if cursor <= 0 {
		t.Fatalf("invalid item cursor: %d", cursor)
	}
}

func TestLandingsArchiveUsesBeforeSequenceCursor(t *testing.T) {
	h := newServeHarness(t)
	landingFixture(t, h)

	firstStatus, _, firstRaw := h.get("/api/v1/landings?limit=2")
	if firstStatus != http.StatusOK {
		t.Fatalf("first page = %d: %s", firstStatus, firstRaw)
	}
	var first struct {
		Data landingHistoryPage `json:"data"`
	}
	if err := json.Unmarshal(firstRaw, &first); err != nil {
		t.Fatal(err)
	}
	if len(first.Data.Rows) < 2 || len(first.Data.Rows) > 3 || first.Data.NextCursor == "" {
		t.Fatalf("first page is not bounded with a continuation: %s", firstRaw)
	}

	secondStatus, _, secondRaw := h.get("/api/v1/landings?limit=2&before_seq=" + first.Data.NextCursor)
	if secondStatus != http.StatusOK {
		t.Fatalf("second page = %d: %s", secondStatus, secondRaw)
	}
	var second struct {
		Data landingHistoryPage `json:"data"`
	}
	if err := json.Unmarshal(secondRaw, &second); err != nil {
		t.Fatal(err)
	}
	if len(second.Data.Rows) == 0 {
		t.Fatalf("continuation skipped the archive: %s", secondRaw)
	}
	for _, row := range second.Data.Rows {
		if row.Kind != "gap" && row.EventSeq >= first.Data.Rows[len(first.Data.Rows)-1].EventSeq {
			t.Fatalf("continuation row %d is not before cursor %d", row.EventSeq, first.Data.Rows[len(first.Data.Rows)-1].EventSeq)
		}
	}

	pastStatus, _, pastRaw := h.get("/api/v1/landings?before_seq=0")
	if pastStatus != http.StatusOK {
		t.Fatalf("past oldest = %d: %s", pastStatus, pastRaw)
	}
	var past struct {
		Data landingHistoryPage `json:"data"`
	}
	if err := json.Unmarshal(pastRaw, &past); err != nil {
		t.Fatal(err)
	}
	if len(past.Data.Rows) != 0 || past.Data.NextCursor != "" {
		t.Fatalf("past oldest is not exhausted: %s", pastRaw)
	}
}
