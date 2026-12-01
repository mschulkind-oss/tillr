package item_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/store"
)

// RequestFiler reads the request's own filer first and falls back to the earliest
// placed_by on item.update; ReadStored surfaces the words and the filer for requests only.
func TestRequestFilerAndStoredRequestFields(t *testing.T) {
	cases := []struct {
		name         string
		dropColumn   bool
		seed         []string
		wantFiler    string
		wantWords    bool
		wantShownBy  string
		wantShownKey bool
	}{
		{name: "current filing", seed: []string{
			`INSERT INTO request_words(item_id, words_hash, words, input_hash, filed_by) VALUES ('it','h','Do it','i','  operator ')`},
			wantFiler: "operator", wantWords: true},
		{name: "pre-column placed_by only", dropColumn: true, seed: []string{
			`INSERT INTO request_words(item_id, words_hash, words, input_hash) VALUES ('it','h','Do it','i')`,
			`INSERT INTO events(kind,object_type,object_id,payload,ts) VALUES ('item.update','item','it','{"placed_by":""}',1)`,
			`INSERT INTO events(kind,object_type,object_id,payload,ts) VALUES ('item.update','item','it','{"placed_by":"owner"}',2)`,
			`INSERT INTO events(kind,object_type,object_id,payload,ts) VALUES ('item.update','item','it','{"placed_by":"operator"}',3)`},
			wantFiler: "owner", wantWords: true},
		{name: "empty column falls back to placed_by", seed: []string{
			`INSERT INTO request_words(item_id, words_hash, words, input_hash) VALUES ('it','h','Do it','i')`,
			`INSERT INTO events(kind,object_type,object_id,payload,ts) VALUES ('item.update','item','it','{"placed_by":"operator"}',3)`},
			wantFiler: "operator", wantWords: true},
		{name: "unrecorded", seed: []string{
			`INSERT INTO request_words(item_id, words_hash, words, input_hash) VALUES ('it','h','Do it','i')`},
			wantFiler: "", wantWords: true},
		{name: "non-request item", seed: []string{
			`INSERT INTO events(kind,object_type,object_id,payload,ts) VALUES ('item.update','item','it','{"placed_by":"operator"}',3)`},
			wantFiler: "operator", wantWords: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := syncStore(t)
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES ('it','T','in-queue',0)`); err != nil {
					return err
				}
				if tc.dropColumn {
					if _, err := tx.Exec(`ALTER TABLE request_words DROP COLUMN filed_by`); err != nil {
						return err
					}
				}
				for _, q := range tc.seed {
					if _, err := tx.Exec(q); err != nil {
						return err
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if err := s.ReadTx(ctx, func(r *store.Reader) error {
				got, err := item.RequestFiler(r, "it")
				if err != nil || got != tc.wantFiler {
					t.Fatalf("RequestFiler = %q, %v; want %q", got, err, tc.wantFiler)
				}
				env, err := item.ReadStored(r, "it", scratch(t))
				if err != nil {
					return err
				}
				var fields map[string]any
				if err := json.Unmarshal(env.Payload, &fields); err != nil {
					return err
				}
				words, hasWords := fields["request_words"]
				if hasWords != tc.wantWords || (hasWords && words != "Do it") {
					t.Fatalf("request_words = %v (present %v), want present %v: %s", words, hasWords, tc.wantWords, env.Payload)
				}
				by, hasBy := fields["filed_by"]
				wantBy := tc.wantWords && tc.wantFiler != ""
				if hasBy != wantBy || (wantBy && by != tc.wantFiler) {
					t.Fatalf("filed_by = %v (present %v), want %q present %v: %s", by, hasBy, tc.wantFiler, wantBy, env.Payload)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRequestFilersForItems(t *testing.T) {
	ctx := context.Background()
	s := syncStore(t)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, id := range []string{"req-col", "req-placed", "req-none", "non-req"} {
			if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES (?, ?, 'in-queue', 0)`, id, "Title "+id); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(`INSERT INTO request_words(item_id, words_hash, words, input_hash, filed_by) VALUES ('req-col','h1','Do 1','i1','  operator ')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO request_words(item_id, words_hash, words, input_hash) VALUES ('req-placed','h2','Do 2','i2'), ('req-none','h3','Do 3','i3')`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO events(kind,object_type,object_id,payload,ts) VALUES
			('item.update','item','req-placed','{"placed_by":"owner"}',1),
			('item.update','item','req-placed','{"placed_by":"operator"}',2),
			('item.update','item','non-req','{"placed_by":"operator"}',3)`); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		got, err := item.RequestFilersForItems(r, []string{"req-col", "req-placed", "req-none", "non-req", "missing"})
		if err != nil {
			return err
		}
		if got["req-col"] != "operator" {
			t.Errorf("req-col = %q, want operator", got["req-col"])
		}
		if got["req-placed"] != "owner" {
			t.Errorf("req-placed = %q, want owner", got["req-placed"])
		}
		if _, ok := got["req-none"]; ok {
			t.Errorf("req-none unexpectedly present: %q", got["req-none"])
		}
		if _, ok := got["non-req"]; ok {
			t.Errorf("non-req unexpectedly present: %q", got["non-req"])
		}
		if _, ok := got["missing"]; ok {
			t.Errorf("missing unexpectedly present: %q", got["missing"])
		}
		empty, err := item.RequestFilersForItems(r, nil)
		if err != nil || len(empty) != 0 {
			t.Errorf("empty = %v, %v; want empty", empty, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestApplyAcceptsReadStoredRequestWordsRoundTrip(t *testing.T) {
	ctx := context.Background()
	s := syncStore(t)
	root := scratch(t)
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES ('req-rt','Round trip','in-queue',0)`); err != nil {
			return err
		}
		if _, err := tx.Exec(`INSERT INTO request_words(item_id, words_hash, words, input_hash, filed_by) VALUES ('req-rt','h-rt','Keep these words','i-rt','operator')`); err != nil {
			return err
		}
		env, err := item.ReadStored(tx.Reader(), "req-rt", root)
		if err != nil {
			return err
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			return err
		}
		if _, ok := payload["request_words"]; !ok {
			t.Fatalf("ReadStored omitted request_words: %s", env.Payload)
		}
		payload["title"] = json.RawMessage(`"Round trip updated"`)
		env.Payload, err = json.Marshal(payload)
		if err != nil {
			return err
		}
		applied, err := item.Apply(ctx, tx, env)
		if err != nil {
			return err
		}
		var out map[string]json.RawMessage
		if err := json.Unmarshal(applied.Payload, &out); err != nil {
			return err
		}
		if _, ok := out["request_words"]; ok {
			t.Fatalf("Apply echoed read-through request_words: %s", applied.Payload)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
