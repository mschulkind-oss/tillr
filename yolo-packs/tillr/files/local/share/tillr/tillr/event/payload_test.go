package event_test

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/event"
	_ "modernc.org/sqlite"
)

func TestCanonicalPayload(t *testing.T) {
	a, err := event.CanonicalizePayload([]byte(` {"z":[{"b":1,"a":2}],"n":9007199254740993,"a":true} `))
	if err != nil {
		t.Fatal(err)
	}
	b, err := event.CanonicalizePayload([]byte(`{"a":true,"n":9007199254740993,"z":[{"a":2,"b":1}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) || !strings.Contains(string(a), "9007199254740993") {
		t.Fatalf("canonical mismatch: %s / %s", a, b)
	}
	for _, invalid := range []string{`{} {}`, `{} garbage`, `{`, `{}]`} {
		if _, err := event.CanonicalizePayload([]byte(invalid)); err == nil {
			t.Fatalf("accepted %q", invalid)
		}
	}
}

func TestPayloadBlobAppend(t *testing.T) {
	const kind = "test.payload-append-eligible"
	const inlineKind = "test.payload-append-inline"
	for _, k := range []string{kind, inlineKind} {
		if err := event.Register(k, "payload-test"); err != nil {
			t.Fatal(err)
		}
	}
	if event.IsBlobEligible(inlineKind) {
		t.Fatal("registry must default to inline")
	}
	for i := 0; i < 2; i++ {
		if err := event.RegisterBlobEligible(kind); err != nil {
			t.Fatal(err)
		}
	}
	if err := event.RegisterBlobEligible(""); err == nil {
		t.Fatal("accepted empty kind")
	}
	if err := event.RegisterBlobEligible("test.payload-unknown"); err == nil {
		t.Fatal("accepted unknown kind")
	}
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err = db.Exec(event.EventsDDL); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(event.PayloadBlobsDDL); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(`ALTER TABLE events ADD COLUMN payload_sha256 TEXT`); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(event.PayloadBlobIndexDDL); err != nil {
		t.Fatal(err)
	}
	tx, err := db.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	raw := `{"b":"` + strings.Repeat("compressible", 200) + `","a":9007199254740993}`
	canonical, err := event.CanonicalizePayload([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		kind, raw string
		threshold int64
		offload   bool
	}{
		{kind, raw, 1, true}, {kind, string(canonical), 1, true}, {kind, raw, int64(len(canonical) + 1), false},
		{inlineKind, raw, 1, false}, {kind, raw, 0, false}, {kind, `1`, 1, true}, {kind, raw, int64(len(canonical)), true},
	} {
		seq, err := event.AppendWithThreshold(context.Background(), tx, event.Event{Kind: c.kind, Payload: json.RawMessage(c.raw)}, c.threshold)
		if err != nil {
			t.Fatal(err)
		}
		var inline string
		var sha, codec sql.NullString
		var rawBytes sql.NullInt64
		var body []byte
		if err := tx.QueryRow(`SELECT payload,payload_sha256,pb.codec,pb.raw_bytes,pb.body FROM events e LEFT JOIN payload_blobs pb ON pb.sha256=e.payload_sha256 WHERE seq=?`, seq).Scan(&inline, &sha, &codec, &rawBytes, &body); err != nil {
			t.Fatal(err)
		}
		if sha.Valid != c.offload {
			t.Fatalf("seq %d offloaded = %v, want %v", seq, sha.Valid, c.offload)
		}
		if c.offload {
			if inline != "{}" {
				t.Fatalf("inline = %q", inline)
			}
			want, _ := event.CanonicalizePayload([]byte(c.raw))
			sum := sha256.Sum256(want)
			if sha.String != hex.EncodeToString(sum[:]) {
				t.Fatal("wrong digest")
			}
			if c.raw == "1" && (codec.String != "raw" || string(body) != "1") {
				t.Fatal("small payload must use raw codec")
			}
			if c.raw != "1" && (codec.String != "zstd" || int64(len(body)) >= rawBytes.Int64) {
				t.Fatal("compressible payload must shrink")
			}
			resolved, err := event.ResolvePayload(seq, inline, sha, codec, rawBytes, body)
			if err != nil || string(resolved) != string(want) {
				t.Fatalf("resolve = %s, %v", resolved, err)
			}
		} else if inline != c.raw {
			t.Fatalf("inline changed: %s", inline)
		}
	}
	var count int
	if err := tx.QueryRow(`SELECT count(*) FROM payload_blobs`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 2 {
		t.Fatalf("deduplicated blobs=%d, want 2", count)
	}
}

func TestPayloadBlobCorruption(t *testing.T) {
	sha := sql.NullString{String: strings.Repeat("a", 64), Valid: true}
	for _, c := range []struct {
		name   string
		codec  sql.NullString
		length sql.NullInt64
		body   []byte
	}{
		{"missing", sql.NullString{}, sql.NullInt64{}, nil},
		{"unknown", sql.NullString{String: "unknown", Valid: true}, sql.NullInt64{Int64: 2, Valid: true}, []byte(`{}`)},
		{"zstd", sql.NullString{String: "zstd", Valid: true}, sql.NullInt64{Int64: 2, Valid: true}, []byte(`bad`)},
		{"length", sql.NullString{String: "raw", Valid: true}, sql.NullInt64{Int64: 3, Valid: true}, []byte(`{}`)},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := event.ResolvePayload(123, "{}", sha, c.codec, c.length, c.body)
			if err == nil || !strings.Contains(err.Error(), "123") || !strings.Contains(err.Error(), sha.String) {
				t.Fatalf("missing corruption context: %v", err)
			}
		})
	}
}
