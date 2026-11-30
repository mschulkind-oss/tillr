package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"github.com/mschulkind-oss/tillr/record"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestWatchEpisodeFaces(t *testing.T) {
	ctx := context.Background()
	s, dir := fixture(t, false)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, event_seq) VALUES ('item-1', 'open item', 'in-queue', 0, 0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Guard every domain table installed in the fixture. The tested faces may
	// write only episodes and events; even a no-op UPDATE must not be attempted.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		rows, err := tx.Query(`SELECT name FROM sqlite_schema WHERE type='table' AND name != 'alert_item_links' AND (name LIKE '%item%' OR name LIKE '%run%' OR name LIKE '%repair%')`)
		if err != nil {
			return err
		}
		var tables []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				rows.Close()
				return err
			}
			tables = append(tables, name)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for i, table := range tables {
			for _, op := range []string{"INSERT", "UPDATE", "DELETE"} {
				if _, err := tx.Exec(fmt.Sprintf(`CREATE TRIGGER guard_%d_%s BEFORE %s ON %q BEGIN SELECT RAISE(ABORT,'watch must not mutate domain state'); END`, i, op, op, table)); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	call := func(face string, args ...string) (int, string, string) {
		var out, diag bytes.Buffer
		code := run(ctx, append([]string{face, "--store", s.Path()}, args...), &out, &diag)
		return code, out.String(), diag.String()
	}
	refuse := func(msg, face string, args ...string) {
		t.Helper()
		code, out, diag := call(face, args...)
		if code != record.ExitUsage || out != "" || !strings.Contains(diag, msg) {
			t.Fatalf("%s: code=%d out=%q stderr=%q, want %q", face, code, out, diag, msg)
		}
	}
	success := func(want, face string, args ...string) {
		t.Helper()
		code, out, diag := call(face, args...)
		if code != 0 || out != want || diag != "" {
			t.Fatalf("%s: code=%d out=%q stderr=%q, want %q", face, code, out, diag, want)
		}
	}
	success("", "eval", "--once", "--rules", dir, "--no-shipped-rules")
	for range 2 {
		fact(t, s, `{"item_id":"one"}`)
	}
	success("", "eval", "--once", "--rules", dir, "--no-shipped-rules")
	var id string
	faceRead(t, s, `SELECT alert_id FROM alert_episodes`, &id)
	head := func() int64 {
		t.Helper()
		n, err := s.EventHeadSeq()
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	refuseDeadline := func(state, by string) {
		t.Helper()
		wantEpisode := "alert " + id + " is " + state
		if by != "" {
			wantEpisode += " by " + by
		}
		for _, tc := range []struct{ until, reason string }{
			{"1m30s", "requires a positive whole-number duration"},
			{"2000-01-01T00:00:00Z", "must be later than the current time"},
		} {
			before := head()
			code, out, diag := call("silence", id, "--by=alice", "--item=item-1", "--reason=waiting", "--cause=c", "--evidence=e", "--until="+tc.until)
			if code != record.ExitUsage || out != "" || !strings.Contains(diag, tc.reason) || !strings.Contains(diag, wantEpisode) {
				t.Errorf("silence --until=%s: code=%d out=%q stderr=%q, want %q and %q", tc.until, code, out, diag, wantEpisode, tc.reason)
			}
			var gotState, gotBy string
			var until *int64
			var fingerprint *string
			faceRead(t, s, `SELECT state,coalesce(acked_by,''),silence_until_ms,silence_on_fingerprint FROM alert_episodes`, &gotState, &gotBy, &until, &fingerprint)
			if gotState != state || gotBy != by || until != nil || fingerprint != nil || head() != before {
				t.Fatalf("silence --until=%s changed the episode or appended an event", tc.until)
			}
		}
	}
	refuseOptions := func(state, by string) {
		t.Helper()
		wantEpisode := "alert " + id + " is " + state
		if state == "acknowledged" && by != "" {
			wantEpisode += " by " + by
		} else if state == "silenced" && by != "" {
			wantEpisode += " (acknowledged by " + by + ")"
		}
		before := head()
		for _, tc := range []struct {
			face, reason string
			args         []string
		}{
			{"ack", "--by is required", []string{"--store", s.Path(), id, "--by="}},
			{"ack", "flag needs an argument: -by", []string{"--store", s.Path(), id, "--by"}},
			{"ack", "flag needs an argument: -note", []string{"--store", s.Path(), id, "--by=judge", "--note"}},
			{"investigate", "--cause is required", []string{"--store", s.Path(), id, "--by=judge", "--cause=", "--evidence=seq 1"}},
			{"investigate", "flag needs an argument: -cause", []string{"--store", s.Path(), id, "--by=judge", "--cause"}},
			{"silence", "flag needs an argument: -until", []string{"--store", s.Path(), id, "--until"}},
			{"silence", "invalid boolean value", []string{"--store", s.Path(), "--until-change=bad", id}},
			{"ack", "requires --store or --state and one alert ID", []string{"--store", s.Path(), id, "--by=judge", "extra"}},
			{"silence", "requires one alert ID or --rule", []string{"--store", s.Path(), id, "--until=1h", "extra"}},
			{"investigate", "requires --store or --state and one alert ID", []string{"--store", s.Path(), id, "--by=judge", "--cause=c", "--evidence=e", "extra"}},
			{"ack", "requires --store or --state and one alert ID", []string{id, "extra", "--store", s.Path(), "--by=judge"}},
			{"silence", "requires one alert ID or --rule", []string{"--store", s.Path(), "extra", id, "--until=1h"}},
			{"investigate", "requires --store or --state and one alert ID", []string{"--store", s.Path(), id, "--by=judge", "--cause=c", "--evidence=e", "--", "--extra"}},
			{"investigate", "not defined: -rules", []string{"--store", s.Path(), "--rules", dir, "--no-shipped-rules", id, "--by=judge", "--cause=c", "--evidence=e"}},
			{"settle", "not defined: -rules", []string{id, "--rules", dir, "--no-shipped-rules", "--store", s.Path(), "--by=judge", "--outcome=fix-fault", "--item=item-1"}},
			{"silence", "exactly one", []string{"--store", s.Path(), id}},
			{"silence", "exactly one", []string{"--store", s.Path(), id, "--until=1h", "--until-change"}},
			{"silence", "exactly one", []string{"--store", s.Path(), id, "--until-change=false"}},
		} {
			var out, diag bytes.Buffer
			code := run(ctx, append([]string{tc.face}, tc.args...), &out, &diag)
			if code != record.ExitUsage || out.String() != "" || !strings.Contains(diag.String(), tc.reason) || !strings.Contains(diag.String(), wantEpisode) {
				t.Errorf("%s %v: code=%d out=%q stderr=%q, want %q and %q", tc.face, tc.args, code, out.String(), diag.String(), wantEpisode, tc.reason)
			}
		}
		var gotState, gotBy string
		faceRead(t, s, `SELECT state,coalesce(acked_by,'') FROM alert_episodes`, &gotState, &gotBy)
		if gotState != state || gotBy != by || head() != before {
			t.Fatal("option refusals changed the episode or appended an event")
		}
	}
	start := head()
	refuse("no fingerprint", "silence", id, "--by=alice", "--item=item-1", "--reason=waiting", "--cause=c", "--evidence=e", "--until-change")
	refuseOptions("open", "")
	refuseDeadline("open", "")
	refuse("not found", "ack", "missing", "--by=alice")
	refuse("not defined: -rules", "investigate", id, "--by=alice", "--cause=c", "--evidence=e", "--rules", dir, "--no-shipped-rules")
	if head() != start {
		t.Fatal("refusals appended events")
	}
	// A failure inserting the event must also roll back the episode update.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER fail_ack BEFORE INSERT ON events WHEN NEW.kind='watch.alert.acknowledged' BEGIN SELECT RAISE(ABORT,'cannot record ack'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	refuse("cannot record ack", "ack", id, "--by=alice")
	var state string
	faceRead(t, s, `SELECT state FROM alert_episodes`, &state)
	if state != "open" || head() != start {
		t.Fatalf("failed event append changed state or head: %s %d", state, head())
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`DROP TRIGGER fail_ack`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		actor     string
		code      int
		out, diag string
	}
	var wg sync.WaitGroup
	outcomes := make(chan outcome, 2)
	for _, actor := range []string{"alice", "bob"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code, out, diag := call("ack", id, "--by", actor)
			outcomes <- outcome{actor, code, out, diag}
		}()
	}
	wg.Wait()
	close(outcomes)
	var winner string
	var lost []outcome
	for o := range outcomes {
		if o.code == 0 && strings.HasPrefix(o.out, "alert "+id+" acknowledged\n") && o.diag == "" {
			winner = o.actor
		} else {
			lost = append(lost, o)
		}
	}
	if winner == "" || len(lost) != 1 || lost[0].code != record.ExitUsage || lost[0].out != "" || !strings.Contains(lost[0].diag, "acknowledged") || !strings.Contains(lost[0].diag, winner) {
		t.Fatalf("competing acknowledgements: winner=%q lost=%+v", winner, lost)
	}
	refuse(winner, "ack", id, "--by", winner)
	refuseOptions("acknowledged", winner)
	refuseDeadline("acknowledged", winner)
	refuse("acknowledged by "+winner+" and has no fingerprint; use --until", "silence", id, "--by=alice", "--item=item-1", "--reason=waiting", "--cause=c", "--evidence=e", "--until-change")
	success("alert "+id+" investigated\n", "investigate", id, "--by=bob", "--cause=real fault", "--evidence=seq 1")
	code, silOut, silDiag := call("silence", id, "--by=alice", "--item=item-1", "--until=1h", "--reason=waiting")
	if code != 0 || silDiag != "" || !strings.HasPrefix(silOut, "alert "+id+" silenced (sil-") {
		t.Fatalf("silence failed: code=%d out=%q stderr=%q", code, silOut, silDiag)
	}
	refuseOptions("silenced", winner)
	refuse("silenced (acknowledged by "+winner+")", "ack", id, "--by=bob")
	var by, silID string
	var ackedAt, until int64
	var note, fp *string
	faceRead(t, s, `SELECT acked_by,acked_note,acked_at,silence_until_ms,silence_on_fingerprint,silence_id FROM alert_episodes`, &by, &note, &ackedAt, &until, &fp, &silID)
	if by != winner || note != nil || ackedAt == 0 || until == 0 || fp != nil || !strings.HasPrefix(silID, "sil-") {
		t.Fatalf("unexpected silenced state: %q %v %d %d %v %q", by, note, ackedAt, until, fp, silID)
	}
	for i, want := range []struct {
		kind   string
		fields map[string]any
	}{
		{"acknowledged", map[string]any{"by": winner, "note": nil}},
		{"investigated", map[string]any{"by": "bob", "cause": "real fault", "evidence": "seq 1"}},
		{"silenced", map[string]any{"reason": "waiting", "by": "alice", "item_id": "item-1"}},
	} {
		var kind, object, idInEvent string
		var raw []byte
		faceRead(t, s, fmt.Sprintf(`SELECT kind,object_type,object_id,payload FROM events WHERE seq=%d`, start+int64(i)+1), &kind, &object, &idInEvent, &raw)
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			t.Fatal(err)
		}
		if kind != "watch.alert."+want.kind || object != "alert" || idInEvent != id || p["alert_id"] != id || p["rule_id"] != "refusals" || p["subject_key"] != "one" || p["severity"] != "warning" {
			t.Fatalf("unexpected event %s %s %s %s", kind, object, idInEvent, raw)
		}
		if _, ok := p["receiver"]; ok {
			t.Fatalf("unexpected receiver in %s", raw)
		}
		for k, v := range want.fields {
			if got, ok := p[k]; !ok || got != v {
				t.Fatalf("want %s=%v in %s", k, v, raw)
			}
		}
	}
}

func faceRead(t *testing.T, s *store.Store, query string, dest ...any) {
	t.Helper()
	if err := s.ReadTx(context.Background(), func(rd *store.Reader) error { return rd.QueryRow(query).Scan(dest...) }); err != nil {
		t.Fatal(err)
	}
}

func TestWatchEpisodeFingerprintSilenceAndWait(t *testing.T) {
	ctx := context.Background()
	s, dir := fixture(t, false)
	rule := strings.Replace(testRule, `window="1h"`, "window=\"1h\"\nfingerprint=['step']", 1)
	if err := os.WriteFile(filepath.Join(dir, "nested", "refusals.toml"), []byte(rule), 0600); err != nil {
		t.Fatal(err)
	}
	command := func(out io.Writer, face string, args ...string) {
		t.Helper()
		var diag bytes.Buffer
		if code := run(ctx, append([]string{face, "--store", s.Path()}, args...), out, &diag); code != 0 || diag.Len() != 0 {
			t.Fatalf("%s %v: %d %s", face, args, code, &diag)
		}
	}
	add := func(item, step string) { fact(t, s, fmt.Sprintf(`{"item_id":%q,"step":%q}`, item, step)) }
	command(io.Discard, "eval", "--rules", dir, "--no-shipped-rules", "--once")
	add("a", "build")
	add("a", "build")
	wait := func() string {
		t.Helper()
		var out bytes.Buffer
		command(&out, "wait", "--rules", dir, "--no-shipped-rules", "--timeout=2s")
		return out.String()
	}
	first := wait()
	var id string
	var opened, shown int64
	faceRead(t, s, `SELECT alert_id,opened_seq FROM alert_episodes`, &id, &opened)
	faceRead(t, s, `SELECT shown_seq FROM foreground_delivery`, &shown)
	command(io.Discard, "seen", "--through", fmt.Sprint(shown))
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, event_seq) VALUES ('item-1', 'open item', 'in-queue', 0, 0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	command(io.Discard, "ack", id, "--by=alice", "--note=investigating")
	command(io.Discard, "silence", id, "--by=alice", "--item=item-1", "--until-change", "--reason=known signature", "--cause=known signature", "--evidence=seq 1")
	var payload string
	faceRead(t, s, `SELECT payload FROM events WHERE kind='watch.alert.silenced'`, &payload)
	var silenced map[string]any
	if err := json.Unmarshal([]byte(payload), &silenced); err != nil || silenced["until_change"] != true || silenced["reason"] != "known signature" {
		t.Fatalf("silence payload: %s (%v)", payload, err)
	}
	add("a", "build")
	command(io.Discard, "eval", "--rules", dir, "--no-shipped-rules", "--once")
	var state, ackedNote, fp string
	var count int
	faceRead(t, s, `SELECT state,acked_note,condition_fingerprint,observation_count FROM alert_episodes`, &state, &ackedNote, &fp, &count)
	if state != "silenced" || ackedNote != "investigating" || fp == "" || count != 2 {
		t.Fatalf("state=%s note=%s fingerprint=%s count=%d", state, ackedNote, fp, count)
	}
	add("b", "other")
	add("b", "other")
	command(io.Discard, "eval", "--rules", dir, "--no-shipped-rules", "--once")
	add("a", "smoke")
	second := wait()
	if !strings.Contains(first, "1 pending") || !strings.Contains(second, "2 pending") || !strings.Contains(second, "[alert "+id+" refusals a") || strings.Index(second, "refusals b, warning]") > strings.Index(second, "refusals a, warning]") || !strings.Contains(second, "a has 4 refusals") {
		t.Fatalf("unexpected delivery:\n%s\n%s", first, second)
	}
	var newFP, reopenedID string
	var gotOpened, reopen, gotShown, seen int64
	faceRead(t, s, `SELECT alert_id,opened_seq,condition_fingerprint FROM alert_episodes WHERE subject_key='a' AND episode_num=1 AND acked_by IS NULL AND acked_note IS NULL AND acked_at IS NULL AND silence_until_ms IS NULL AND silence_on_fingerprint IS NULL AND state='open'`, &reopenedID, &gotOpened, &newFP)
	if reopenedID != id {
		t.Fatalf("reopened ID = %s, want %s", reopenedID, id)
	}
	faceRead(t, s, `SELECT seq,json_extract(payload,'$.cause') FROM events WHERE kind='watch.alert.reopened'`, &reopen, &state)
	faceRead(t, s, `SELECT shown_seq,seen_seq FROM foreground_delivery`, &gotShown, &seen)
	if gotOpened != opened || fp == newFP || state != "fingerprint-changed" || gotShown != reopen || seen != shown {
		t.Fatalf("reopening: opened %d/%d fp %s/%s cause %s shown %d/%d seen %d/%d", gotOpened, opened, fp, newFP, state, gotShown, reopen, seen, shown)
	}
}
func TestWatchRefusedMutationsPreserveExistingStore(t *testing.T) {
	t.Setenv("TILLR_SQLITE_TRACE", "0")
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO alert_episodes(alert_id,rule_id,subject_key,episode_num,state,severity,condition_fingerprint,opened_seq,opened_at,last_observed_seq,last_observed_at,bundle_json)
			VALUES ('alrt-existing','refusals','one',1,'open','warning','',1,0,1,0,'{}')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	journal := func(query string) string {
		t.Helper()
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var mode string
		if err := db.QueryRowContext(context.Background(), query).Scan(&mode); err != nil {
			t.Fatal(err)
		}
		return mode
	}
	snapshot := func() []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	for _, tc := range []struct {
		name, want string
		args       []string
	}{
		{"ack", "alert missing not found", []string{"ack", "missing", "--by", "operator"}},
		{"ack-arity", "requires --store or --state and one alert ID", []string{"ack", "missing", "--by=operator", "extra"}},
		{"ack-existing-arity", "alert alrt-existing is open", []string{"ack", "alrt-existing", "--by=operator", "extra"}},
		{"ack-existing-empty", "alert alrt-existing is open", []string{"ack", "alrt-existing", "--by="}},
		{"silence", "alert missing not found", []string{"silence", "missing", "--by", "operator", "--item", "item-1", "--reason", "r", "--cause", "c", "--evidence", "e", "--until-change"}},
		{"silence-mode", "alert missing not found", []string{"silence", "missing"}},
		{"silence-existing-fp", "alert alrt-existing is open", []string{"silence", "alrt-existing", "--by", "operator", "--item", "item-1", "--reason", "r", "--cause", "c", "--evidence", "e", "--until-change"}},
		{"investigate", "alert missing not found", []string{"investigate", "missing", "--by", "op", "--cause", "c", "--evidence", "e"}},
		{"settle", "alert missing not found", []string{"settle", "missing", "--by", "op", "--outcome", "fix-fault", "--item", "item-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if mode := journal("PRAGMA journal_mode=DELETE"); mode != "delete" {
				t.Fatalf("journal mode setup: %q", mode)
			}
			before := snapshot()
			var stdout, stderr bytes.Buffer
			if code := run(ctx, append([]string{tc.args[0], "--store", path}, tc.args[1:]...), &stdout, &stderr); code != record.ExitUsage || stdout.Len() != 0 || !strings.Contains(stderr.String(), tc.want) {
				t.Fatalf("refusal: %d\nstdout: %s\nstderr: %s", code, &stdout, &stderr)
			}
			if mode := journal("PRAGMA journal_mode"); mode != "delete" {
				t.Errorf("refusal changed journal mode to %q", mode)
			}
			if !bytes.Equal(before, snapshot()) {
				t.Error("refusal changed database bytes")
			}
		})
	}
}

func TestWatchAckNextCommandReply(t *testing.T) {
	ctx := context.Background()
	s, dir := fixture(t, false)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO items(item_id, title, state, updated_at, event_seq) VALUES ('item-1', 'open item', 'in-queue', 0, 0)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	invoke := func(args ...string) (int, string, string) {
		var out, errOut bytes.Buffer
		full := append([]string{args[0], "--store", s.Path()}, args[1:]...)
		code := run(ctx, full, &out, &errOut)
		return code, out.String(), errOut.String()
	}

	if code, _, errOut := invoke("eval", "--once", "--rules", dir, "--no-shipped-rules"); code != 0 || errOut != "" {
		t.Fatalf("baseline eval: code=%d err=%q", code, errOut)
	}
	for _, item := range []string{"one", "one", "two", "two", "three", "three"} {
		fact(t, s, fmt.Sprintf(`{"item_id":%q}`, item))
	}
	if code, _, errOut := invoke("eval", "--once", "--rules", dir, "--no-shipped-rules"); code != 0 || errOut != "" {
		t.Fatalf("eval: code=%d err=%q", code, errOut)
	}

	var idUninv, idInv, idSettled string
	faceRead(t, s, `SELECT alert_id FROM alert_episodes WHERE subject_key='one'`, &idUninv)
	faceRead(t, s, `SELECT alert_id FROM alert_episodes WHERE subject_key='two'`, &idInv)
	faceRead(t, s, `SELECT alert_id FROM alert_episodes WHERE subject_key='three'`, &idSettled)

	// 1. Uninvestigated alert -> prints investigate command for that alert and store.
	code, out, errOut := invoke("ack", idUninv, "--by", "operator")
	wantUninv := fmt.Sprintf("alert %s acknowledged\nalert %s stays unsettled; next: tillr watch investigate %s --by 'operator' --cause <cause> --evidence <evidence> --store %s\n",
		idUninv, idUninv, idUninv, shellWord(s.Path()))
	if code != 0 || errOut != "" || out != wantUninv {
		t.Fatalf("ack uninvestigated: code=%d err=%q\ngot:  %q\nwant: %q", code, errOut, out, wantUninv)
	}

	// 2. Investigated (still open) alert -> prints settle command for that alert and store.
	if code, _, errOut := invoke("investigate", idInv, "--by", "operator", "--cause", "bad retry", "--evidence", "seq 1"); code != 0 || errOut != "" {
		t.Fatalf("investigate: code=%d err=%q", code, errOut)
	}
	code, out, errOut = invoke("ack", idInv, "--by", "operator")
	wantInv := fmt.Sprintf("alert %s acknowledged\nalert %s stays unsettled; next: tillr watch settle %s --by 'operator' --outcome <fix-rule|fix-fault> --item <item-id> --store %s\n",
		idInv, idInv, idInv, shellWord(s.Path()))
	if code != 0 || errOut != "" || out != wantInv {
		t.Fatalf("ack investigated: code=%d err=%q\ngot:  %q\nwant: %q", code, errOut, out, wantInv)
	}

	// 3. Already settled (still open) alert -> prints no further instruction.
	if code, _, errOut := invoke("settle", idSettled, "--by", "operator", "--outcome", "fix-fault", "--item", "item-1", "--cause", "bad retry", "--evidence", "seq 2"); code != 0 || errOut != "" {
		t.Fatalf("settle: code=%d err=%q", code, errOut)
	}
	code, out, errOut = invoke("ack", idSettled, "--by", "operator")
	wantSettled := fmt.Sprintf("alert %s acknowledged\n", idSettled)
	if code != 0 || errOut != "" || out != wantSettled {
		t.Fatalf("ack settled: code=%d err=%q\ngot:  %q\nwant: %q", code, errOut, out, wantSettled)
	}
}
