package watch

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type noticeLog struct {
	mu   sync.Mutex
	list []string
}

func (n *noticeLog) add(msg string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.list = append(n.list, msg)
}

func (n *noticeLog) all() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.list...)
}

func appendFile(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(text); err != nil {
		t.Fatal(err)
	}
}

func readAll(t *testing.T, s *FileSource) ([]Observation, SourceCursor, SkippedLines) {
	t.Helper()
	obs, cur, skipped, err := s.ReadWindow(context.Background(), 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	return obs, cur, skipped
}

func TestJSONLSourceKindTimestampFieldsAndMalformedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.jsonl")
	appendFile(t, path, `{"record":"a","at":1700000000000,"n":1}`+"\n"+
		"not json\n"+
		`{"record":"b","at":"2026-11-29T12:00:00Z"}`+"\n"+
		`{"n":3}`+"\n"+
		`{"record":"c","at":"yesterday"}`+"\n"+
		`{"record":"d","at":5}`+"\n")
	src, err := NewJSONLSource("", map[string]any{"path": path, "kind_field": "record", "ts_field": "at"})
	if err != nil {
		t.Fatal(err)
	}
	var notices noticeLog
	src.SetNoticeSink(notices.add)
	obs, cur, skipped := readAll(t, src)
	if skipped != 3 {
		t.Fatalf("skipped = %d, want 3 (not json, no kind, bad timestamp)", skipped)
	}
	if len(obs) != 3 || obs[0].Kind != "a" || obs[1].Kind != "b" || obs[2].Kind != "d" {
		t.Fatalf("observations = %+v, want a, b, d after the malformed lines", obs)
	}
	if obs[0].TS != 1700000000000 || obs[1].TS != time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC).UnixMilli() {
		t.Fatalf("timestamps = %d, %d", obs[0].TS, obs[1].TS)
	}
	if obs[0].Lookup("n") != float64(1) {
		t.Fatalf("fields not kept: %+v", obs[0].Fields)
	}
	fi, _ := os.Stat(path)
	if cur.ByteOffset != fi.Size() || cur.Seq != fi.Size() || cur.Epoch != 1 || cur.Ino == 0 {
		t.Fatalf("cursor = %+v, want offset %d at epoch 1", cur, fi.Size())
	}
	got := notices.all()
	if len(got) != 3 || !strings.Contains(got[0], path+":2") || !strings.Contains(got[1], path+":4") {
		t.Fatalf("notices = %q, want file:line for each malformed line", got)
	}
	// A second read reports nothing new.
	if _, _, skipped := readAll(t, src); skipped != 0 || len(notices.all()) != 3 {
		t.Fatalf("second read skipped=%d notices=%q, want none", skipped, notices.all())
	}
}

func TestJSONLSourceDefaultsKindThenRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "e.jsonl")
	appendFile(t, path, `{"kind":"k"}`+"\n"+`{"record":"r"}`+"\n")
	src, err := NewJSONLSource("", map[string]any{"path": path})
	if err != nil {
		t.Fatal(err)
	}
	obs, _, skipped := readAll(t, src)
	if skipped != 0 || len(obs) != 2 || obs[0].Kind != "k" || obs[1].Kind != "r" {
		t.Fatalf("obs=%+v skipped=%d, want kind then record", obs, skipped)
	}
}

func TestPartialLineHoldsByteOffsetUntilCompleted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "e.jsonl")
	first := `{"kind":"a"}` + "\n"
	appendFile(t, path, first+`{"kind":"b"`)
	src, err := NewJSONLSource("", map[string]any{"path": path})
	if err != nil {
		t.Fatal(err)
	}
	obs, cur, skipped := readAll(t, src)
	if len(obs) != 1 || skipped != 0 || cur.ByteOffset != int64(len(first)) {
		t.Fatalf("obs=%d skipped=%d cursor=%+v, want 1 record and offset %d", len(obs), skipped, cur, len(first))
	}
	appendFile(t, path, "}\n")
	obs, cur, skipped = readAll(t, src)
	if len(obs) != 2 || skipped != 0 || obs[1].Kind != "b" || cur.ByteOffset != int64(len(first)+len(`{"kind":"b"}`)+1) {
		t.Fatalf("obs=%+v skipped=%d cursor=%+v, want the flushed line", obs, skipped, cur)
	}
}

func TestJSONLBacklogIsBoundedByMaxScanBytes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "e.jsonl")
	var b strings.Builder
	for i := 0; i < 400; i++ {
		b.WriteString(`{"kind":"a","pad":"xxxxxxxxxxxxxxxxxxxx"}` + "\n")
	}
	appendFile(t, path, b.String())
	src, err := NewJSONLSource("", map[string]any{"path": path, "max_scan_bytes": int64(1024)})
	if err != nil {
		t.Fatal(err)
	}
	obs, cur, skipped := readAll(t, src)
	line := int64(len(`{"kind":"a","pad":"xxxxxxxxxxxxxxxxxxxx"}`) + 1)
	if skipped != 0 || len(obs) == 0 || int64(len(obs))*line > 1024 || cur.ByteOffset != 400*line {
		t.Fatalf("records=%d skipped=%d cursor=%+v, want a tail of at most 1024 bytes of whole lines", len(obs), skipped, cur)
	}
	if def, _ := NewJSONLSource("", map[string]any{"path": path}); def.maxScan != 4<<20 {
		t.Fatalf("default max_scan_bytes = %d, want 4 MiB", def.maxScan)
	}
}

func TestLogSourceExtractsNamedCapturesAndLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	appendFile(t, path, "ERROR db timeout after 30s\nplain chatter\nERROR cache miss storm\n")
	src, err := NewLogSource("", map[string]any{"path": path, "match": `^ERROR (?P<component>\w+) (?P<what>.*)$`, "line_kind": "log.error"})
	if err != nil {
		t.Fatal(err)
	}
	obs, _, skipped := readAll(t, src)
	if skipped != 0 || len(obs) != 2 || obs[0].Kind != "log.error" {
		t.Fatalf("obs=%+v skipped=%d", obs, skipped)
	}
	if obs[0].Lookup("component") != "db" || obs[1].Lookup("what") != "storm" && obs[1].Lookup("what") != "miss storm" || obs[0].Lookup("line") != "ERROR db timeout after 30s" {
		t.Fatalf("fields = %+v", obs)
	}
	if _, err := NewLogSource("", map[string]any{"path": path, "match": "("}); err == nil {
		t.Fatal("an invalid RE2 pattern was accepted")
	}
	all, _ := NewLogSource("", map[string]any{"path": path})
	if obs, _, _ := readAll(t, all); len(obs) != 3 || obs[0].Kind != "line" {
		t.Fatalf("no match pattern: %+v, want every line as kind line", obs)
	}
}

func TestLogSourceFeedsPatternsAndClearWhenWithoutAStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	appendFile(t, path, "boot ok\n")
	src, err := NewLogSource("", map[string]any{"path": path, "match": `^(?P<level>FAIL|OK) (?P<svc>\w+)`, "line_kind": "svc"})
	if err != nil {
		t.Fatal(err)
	}
	rule := Rule{
		ID: "svc-fail", Scope: "*", Severity: "warning", Enabled: true,
		Reads: Reads{Events: []string{"svc"}},
		When: When{
			GroupBy: "svc", Pattern: PredicateMatch, Threshold: 1, Window: time.Hour,
			Match:     mustExpr(t, `event.level == "FAIL"`),
			ClearWhen: mustExpr(t, `event.level == "OK"`),
		},
		Guidance: Guidance{Summary: "{{subject}} {{event.line}}", Check: []string{"c"}, Do: []string{"d"}},
		Delivery: Delivery{Receiver: "foreground"},
	}
	e := Evaluator{Source: src, Rules: []Rule{rule}}
	ctx := context.Background()
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	appendFile(t, path, "FAIL api down\n")
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	notices, err := e.Pending(ctx, "foreground")
	if err != nil || len(notices) != 1 || notices[0].Bundle.Subject != "api" || notices[0].Bundle.Guidance.Summary != "api FAIL api down" {
		t.Fatalf("notices = %+v (err=%v), want one api alert carrying the line", notices, err)
	}
	appendFile(t, path, "OK api\n")
	if _, err := e.EvaluateRules(ctx); err != nil {
		t.Fatal(err)
	}
	status, err := e.ReadStatus(ctx, func(string) (bool, error) { return false, nil })
	if err != nil || len(status.Alerts) != 0 {
		t.Fatalf("clear_when did not resolve over the log: %+v (err=%v)", status, err)
	}
}

func TestRotationAndTruncationBumpEpochAndReportOnce(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.log")
	appendFile(t, path, "one\ntwo\nthree\n")
	src, err := NewLogSource("", map[string]any{"path": path})
	if err != nil {
		t.Fatal(err)
	}
	var notices noticeLog
	src.SetNoticeSink(notices.add)
	_, cur, _ := readAll(t, src)
	if cur.Epoch != 1 || cur.ByteOffset != 14 {
		t.Fatalf("cursor = %+v", cur)
	}
	// Truncation: the file is now shorter than the offset.
	if err := os.WriteFile(path, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src.BeginPass(SourceCursor{}, false, time.Now())
	obs, cur, _ := readAll(t, src)
	if cur.Epoch != 2 || cur.ByteOffset != 2 || len(obs) != 1 || obs[0].Lookup("line") != "x" {
		t.Fatalf("after truncation obs=%+v cursor=%+v, want epoch 2 from byte 0", obs, cur)
	}
	for i := 0; i < 3; i++ { // repeated reads must not report again
		src.BeginPass(cur, true, time.Now())
		readAll(t, src)
	}
	// Rotation: rename away and create a new, longer file with a new inode.
	if err := os.Rename(path, path+".1"); err != nil {
		t.Fatal(err)
	}
	appendFile(t, path, "new1\nnew2\nnew3\nnew4\n")
	src.BeginPass(cur, true, time.Now())
	obs, cur, _ = readAll(t, src)
	if cur.Epoch != 3 || len(obs) != 4 || obs[0].Lookup("line") != "new1" {
		t.Fatalf("after rotation obs=%d cursor=%+v, want epoch 3 and the whole new file", len(obs), cur)
	}
	if got := notices.all(); len(got) != 2 || !strings.Contains(got[0], "epoch 2") || !strings.Contains(got[1], "epoch 3") {
		t.Fatalf("notices = %q, want exactly one report per rotation", got)
	}
}

func TestMissingSourceIsNotReadyThenReadsFromByteZero(t *testing.T) {
	path := filepath.Join(t.TempDir(), "later.log")
	src, err := NewLogSource("", map[string]any{"path": path})
	if err != nil {
		t.Fatal(err)
	}
	if got := src.NotReady(); got != "source not ready: missing "+path {
		t.Fatalf("NotReady = %q", got)
	}
	obs, cur, _ := readAll(t, src)
	if len(obs) != 0 || cur.Epoch != 1 || cur.Seq != 0 {
		t.Fatalf("missing file: obs=%d cursor=%+v, want an empty epoch-1 cursor", len(obs), cur)
	}
	if paths, _ := src.WatchTargets(); len(paths) != 1 || paths[0] != path {
		t.Fatalf("WatchTargets = %v", paths)
	}
	appendFile(t, path, "first\n")
	src.BeginPass(cur, true, time.Now())
	obs, cur, _ = readAll(t, src)
	if src.NotReady() != "" || len(obs) != 1 || obs[0].Seq != 6 || cur.Epoch != 1 {
		t.Fatalf("after creation obs=%+v cursor=%+v, want the first line from byte 0 and no rotation", obs, cur)
	}
}

func TestFileSourceResumesFromPersistedCursor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	appendFile(t, path, "a\nb\n")
	first, _ := NewLogSource("", map[string]any{"path": path})
	first.BeginPass(SourceCursor{}, false, time.Now())
	_, cur, _ := readAll(t, first)
	appendFile(t, path, "c\n")
	second, _ := NewLogSource("", map[string]any{"path": path})
	second.BeginPass(cur, true, time.Now())
	obs, cur2, _ := readAll(t, second)
	if cur2.Epoch != cur.Epoch || cur2.ByteOffset != 6 || len(obs) != 3 || obs[2].Seq != 6 {
		t.Fatalf("obs=%+v cursor=%+v, want same epoch and the tail including the new line", obs, cur2)
	}
}

func TestRestoredRecordsKeepTheirReadTimeNotThePassClock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	appendFile(t, path, "a\nb\n")
	seen := time.Now().Add(-time.Hour).UnixMilli()
	src, _ := NewLogSource("", map[string]any{"path": path})
	src.BeginPass(SourceCursor{Epoch: 1, ByteOffset: 4, Checkpoints: []ReadCheckpoint{{Offset: 2, At: seen}, {Offset: 4, At: seen + 10}}}, true, time.Now())
	appendFile(t, path, "c\n")
	src.BeginPass(src.PassCursor(), true, time.Now())
	obs, _, _ := readAll(t, src)
	if len(obs) != 3 || obs[0].TS != seen || obs[1].TS != seen+10 || obs[2].TS == seen {
		t.Fatalf("obs = %+v, want re-read lines stamped %d and the new line stamped now", obs, seen)
	}
}

func TestCheckpointsKeepEveryRereadRecordsOwnReadTime(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	base := time.Now().Add(-48 * time.Hour)
	src, _ := NewLogSource("", map[string]any{"path": path})
	src.BeginPass(SourceCursor{}, false, base)
	pass := func(i int, line string) {
		appendFile(t, path, line)
		next, _ := NewLogSource("", map[string]any{"path": path})
		next.BeginPass(src.PassCursor(), true, base.Add(time.Duration(i)*10*time.Second))
		src = next
	}
	pass(1, "FAIL a\nFAIL a\n")
	for i := 2; i <= 400; i++ {
		pass(i, "ok\n")
	}
	pass(401, "FAIL a\n")
	obs, cur, _ := readAll(t, src)
	if len(cur.Checkpoints) < 400 {
		t.Fatalf("checkpoints = %d, want one per pass that read bytes", len(cur.Checkpoints))
	}
	want := base.Add(10 * time.Second).UnixMilli()
	if obs[0].TS != want || obs[1].TS != want || obs[len(obs)-1].TS != base.Add(4010*time.Second).UnixMilli() {
		t.Fatalf("stamps %d, %d, last %d; want %d twice and the last pass's own time", obs[0].TS, obs[1].TS, obs[len(obs)-1].TS, want)
	}
}

func TestCheckpointsForgetStretchesBeyondTheRewoundTail(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.log")
	src, _ := NewLogSource("", map[string]any{"path": path, "max_scan_bytes": int64(64)})
	now := time.Now()
	src.BeginPass(SourceCursor{}, false, now)
	for i := 0; i < 100; i++ {
		appendFile(t, path, "0123456789\n")
		src.BeginPass(src.PassCursor(), true, now.Add(time.Duration(i)*time.Second))
	}
	if n := len(src.PassCursor().Checkpoints); n > 8 {
		t.Fatalf("checkpoints = %d, want only those within the 64-byte tail", n)
	}
}
