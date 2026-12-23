package definition_test

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/event"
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
	d, err := definition.GitLean()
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
		_, err := tx.Exec(`CREATE TRIGGER reject_charter BEFORE INSERT ON events WHEN NEW.kind = 'store.charter.set' BEGIN SELECT RAISE(ABORT, 'reject test event'); END`)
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

func TestStoreCharterCanonicalAndDefinitionCompatibility(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	d, err := definition.GitLean()
	if err != nil {
		t.Fatal(err)
	}
	d.Name = "canonical-charter"
	content, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := definition.Set(ctx, s, content)
	if err != nil {
		t.Fatal(err)
	}
	wire, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(wire, []byte(`"charter":"canonical-charter"`)) || bytes.Contains(wire, []byte(`"definition":"canonical-charter"`)) {
		t.Fatalf("canonical record used a legacy field: %s", wire)
	}
	var decoded definition.Record
	legacyWire := bytes.Replace(wire, []byte(`"charter":`), []byte(`"definition":`), 1)
	if err := json.Unmarshal(legacyWire, &decoded); err != nil || decoded.Name != rec.Name {
		t.Fatalf("legacy record decode = %+v, %v", decoded, err)
	}

	legacyOnly := filepath.Join(t.TempDir(), "legacy.db")
	legacy, err := store.Open(ctx, legacyOnly, true)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	if err := legacy.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO meta (key,value) VALUES (?,?)`, definition.LegacyDefinitionStoreKey, string(legacyWire))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := definition.ForStore(ctx, legacy); err != nil || got.Name != rec.Name {
		t.Fatalf("legacy key/record read = %+v, %v", got, err)
	}

	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var count int
		if err := r.QueryRow(`SELECT count(*) FROM meta WHERE key = ?`, definition.StoreKey).Scan(&count); err != nil {
			return err
		}
		if count != 1 {
			t.Fatalf("canonical key count = %d", count)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	events, err := s.Events(ctx, 0)
	if err != nil || len(events) != 1 || events[0].Kind != definition.SetEvent {
		t.Fatalf("canonical event = %+v, %v", events, err)
	}
}

func TestStoreDefinitionAndCharterEventsAreAccepted(t *testing.T) {
	for _, kind := range []string{definition.SetEvent, definition.LegacySetEvent} {
		found, err := event.Lookup(kind)
		if err != nil || found.Owner != "store" {
			t.Fatalf("event %q = %+v, %v", kind, found, err)
		}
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
				_, err := tx.Exec(`INSERT INTO meta (key,value) VALUES ('store.charter',?)`, value)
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
				_, err := tx.Exec(`INSERT INTO meta (key,value) VALUES ('store.charter',?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, string(raw))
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

// A store that declares the retired legacy charter migrates transparently to git-lean
// when it is read, and a store with no declaration reads git-lean as its default.
func TestStoreLegacyGitLandingDeclarationReadsAsGitLean(t *testing.T) {
	ctx := context.Background()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "store.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	legacy, err := json.Marshal(definition.Record{Name: "git" + "-landing", Version: 1, Content: "{}", SHA256: "unused"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT OR REPLACE INTO meta (key, value) VALUES ('store.definition', ?)`, string(legacy))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	got, err := definition.ForStore(ctx, s)
	if err != nil {
		t.Fatalf("legacy declaration: %v", err)
	}
	if got.Name != definition.GitLeanName || got.Default || !reflect.DeepEqual(got.Parsed.Name, definition.GitLeanName) {
		t.Fatalf("legacy declaration read as %+v, want git-lean", got)
	}
	fresh, err := definition.ForReader(nil)
	if err != nil || fresh.Name != definition.GitLeanName || !fresh.Default {
		t.Fatalf("no declaration read as %+v, %v; want default git-lean", fresh, err)
	}
}
