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
