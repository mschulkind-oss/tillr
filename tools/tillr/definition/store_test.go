package definition_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
)

func TestStoreDefinitionRoundTripAndRollback(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	initial, err := definition.ForStore(ctx, s)
	if err != nil || !initial.Default {
		t.Fatalf("default = %+v, %v", initial, err)
	}
	d, err := definition.GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	d.Name = "custom"
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	written, err := definition.Set(ctx, s, raw)
	if err != nil {
		t.Fatal(err)
	}
	read, err := definition.ForStore(ctx, s)
	if err != nil || !reflect.DeepEqual(written, read) || read.Default || !reflect.DeepEqual(read.Parsed, d) {
		t.Fatalf("round trip = %+v, %v", read, err)
	}
	if _, err := definition.Set(ctx, s, []byte(`{}`)); err == nil {
		t.Fatal("invalid definition accepted")
	}
	// A failing event insertion rolls back the declaration too.
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TRIGGER reject_definition BEFORE INSERT ON events WHEN NEW.kind = 'store.definition.set' BEGIN SELECT RAISE(ABORT, 'reject test event'); END`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	d.Name = "replacement"
	raw, err = json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definition.Set(ctx, s, raw); err == nil {
		t.Fatal("event failure accepted")
	}
	after, err := definition.ForStore(ctx, s)
	if err != nil || !reflect.DeepEqual(after, written) {
		t.Fatalf("rollback = %+v, %v", after, err)
	}
	events, err := s.Events(ctx, 0)
	if err != nil || len(events) != 1 {
		t.Fatalf("events = %+v, %v", events, err)
	}
}

func TestStoreDefinitionInvalidUTF8DoesNotWrite(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	before, err := definition.ForStore(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	d := before.Parsed
	d.Name = "checks"
	raw, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	raw = bytes.Replace(raw, []byte("checks"), []byte{'c', 'h', 'e', 'c', 'k', 's', 0xff}, 1)
	if _, err := definition.Read(bytes.NewReader(raw)); err == nil {
		t.Error("shared validation accepted invalid UTF-8")
	}
	if _, err := definition.Set(ctx, s, raw); err == nil {
		t.Error("Set accepted invalid UTF-8")
	}
	after, err := definition.ForStore(ctx, s)
	if err != nil || !reflect.DeepEqual(before, after) {
		t.Errorf("invalid UTF-8 changed declaration: %+v, %v", after, err)
	}
	events, err := s.Events(ctx, 0)
	if err != nil || len(events) != 0 {
		t.Errorf("invalid UTF-8 events: %+v, %v", events, err)
	}
}

func TestStoreDefinitionCorruptionDoesNotDefault(t *testing.T) {
	for _, value := range []string{
		`not-json`,
		`{"definition":"bad","version":1,"content":"{}","sha256":"wrong","default":false}`,
	} {
		t.Run(value, func(t *testing.T) {
			ctx := context.Background()
			s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO meta (key,value) VALUES ('store.definition',?)`, value)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if got, err := definition.ForStore(ctx, s); err == nil || got.Default {
				t.Fatalf("corrupt declaration = %+v, %v", got, err)
			}
		})
	}
}

func TestStoreDefinitionMetadataMustMatch(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	embedded, err := definition.ForStore(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"name", "version", "hash", "default"} {
		t.Run(field, func(t *testing.T) {
			bad := embedded
			bad.Default = false
			switch field {
			case "name":
				bad.Name = "wrong"
			case "version":
				bad.Version++
			case "hash":
				bad.SHA256 = "wrong"
			case "default":
				bad.Default = true
			}
			raw, err := json.Marshal(bad)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO meta (key,value) VALUES ('store.definition',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(raw))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := definition.ForStore(ctx, s); err == nil {
				t.Fatal("mismatched metadata accepted")
			}
		})
	}
}

func TestStoreDefinitionSetChecksPerKindOccupiedStates(t *testing.T) {
	twoKindCharter := func(defaultKind string) []byte {
		dk := ""
		if defaultKind != "" {
			dk = fmt.Sprintf(`"default_kind": %q,`, defaultKind)
		}
		return []byte(fmt.Sprintf(`{
			"definition": "product-qa",
			"version": 1,
			%s
			"kinds": {
				"finding": {
					"states": ["in-queue", "blocked", "confirmed", "closed"],
					"ready": "in-queue",
					"blocked": "blocked",
					"closed": "closed",
					"finished": ["confirmed", "closed"],
					"transitions": [
						{"from": "in-queue", "to": "blocked"},
						{"from": "in-queue", "to": "confirmed"},
						{"from": "in-queue", "to": "closed"},
						{"from": "blocked", "to": "in-queue"},
						{"from": "blocked", "to": "closed"},
						{"from": "closed", "to": "in-queue"}
					]
				},
				"bug": {
					"states": ["in-queue", "blocked", "reported", "closed"],
					"ready": "in-queue",
					"blocked": "blocked",
					"closed": "closed",
					"finished": ["reported", "closed"],
					"transitions": [
						{"from": "in-queue", "to": "blocked"},
						{"from": "in-queue", "to": "reported"},
						{"from": "in-queue", "to": "closed"},
						{"from": "blocked", "to": "in-queue"},
						{"from": "blocked", "to": "closed"},
						{"from": "closed", "to": "in-queue"}
					]
				}
			},
			"prerequisites": [],
			"completes": "hook",
			"retention": "keep",
			"brief_template": "brief.md",
			"hooks": {"argv": ["true"], "names": ["complete-item"]}
		}`, dk))
	}

	t.Run("without-kind-column", func(t *testing.T) {
		ctx := context.Background()
		s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`CREATE TABLE items (item_id TEXT PRIMARY KEY, state TEXT NOT NULL)`); err != nil {
				return err
			}
			_, err := tx.Exec(`INSERT INTO items(item_id, state) VALUES ('f-1', 'confirmed')`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		// Without default_kind, untyped row cannot resolve kind.
		_, err = definition.Set(ctx, s, twoKindCharter(""))
		var occ *definition.OccupiedStatesError
		if !errors.As(err, &occ) || len(occ.Items) != 1 {
			t.Fatalf("Set without default_kind = %v, want OccupiedStatesError", err)
		}
		// With default_kind=bug, 'confirmed' is not a bug state.
		_, err = definition.Set(ctx, s, twoKindCharter("bug"))
		if !errors.As(err, &occ) || len(occ.Items) != 1 {
			t.Fatalf("Set with default_kind=bug = %v, want OccupiedStatesError", err)
		}
		// With default_kind=finding, 'confirmed' is valid.
		if _, err := definition.Set(ctx, s, twoKindCharter("finding")); err != nil {
			t.Fatalf("Set with default_kind=finding failed: %v", err)
		}
	})

	t.Run("with-kind-column", func(t *testing.T) {
		ctx := context.Background()
		s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			if _, err := tx.Exec(`CREATE TABLE items (item_id TEXT PRIMARY KEY, kind TEXT NOT NULL DEFAULT '', state TEXT NOT NULL)`); err != nil {
				return err
			}
			if _, err := tx.Exec(`INSERT INTO items(item_id, kind, state) VALUES ('f-1', 'finding', 'confirmed'), ('b-1', 'bug', 'reported')`); err != nil {
				return err
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := definition.Set(ctx, s, twoKindCharter("")); err != nil {
			t.Fatalf("Set with valid per-kind states failed: %v", err)
		}
		// Now put a finding in a bug-only state and verify OccupiedStatesError.
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO items(item_id, kind, state) VALUES ('f-bad', 'finding', 'reported')`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		_, err = definition.Set(ctx, s, twoKindCharter(""))
		var occ *definition.OccupiedStatesError
		if !errors.As(err, &occ) || len(occ.Items) != 1 || !strings.Contains(occ.Items[0], "f-bad") {
			t.Fatalf("Set with finding in bug-only state = %v, want OccupiedStatesError naming f-bad", err)
		}
	})
}
