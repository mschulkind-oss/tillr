package drainstate

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestProjectActiveMode(t *testing.T) {
	cases := []struct {
		name       string
		sources    []string
		sourcesSet bool
		roadmaps   []string
		want       Mode
	}{
		{"all", nil, false, nil, ModeAll},
		{"scoped", nil, false, []string{"docs/roadmap.md"}, ModeScoped},
		{"only", []string{"request"}, true, nil, ModeOnly},
		{"none", []string{}, true, nil, ModeNone},
		{"explicit only wins over roadmap", []string{"request"}, true, []string{"docs/roadmap.md"}, ModeOnly},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ProjectActiveMode(tc.sources, tc.sourcesSet, tc.roadmaps); got != tc.want {
				t.Fatalf("ProjectActiveMode() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestActiveModeReadsDispatchRows(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	if got, err := ActiveMode(ctx, path); err != nil || got != ModeAll {
		t.Fatalf("missing store = %q, %v", got, err)
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := tx.Exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (
 key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL,
 updated_at TEXT NOT NULL, updated_by TEXT NOT NULL)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := ActiveMode(ctx, path); err != nil || got != ModeAll {
		t.Fatalf("missing rows = %q, %v", got, err)
	}
	rows := []struct {
		name  string
		key   string
		value string
		want  Mode
	}{
		{"scoped", "dispatch_roadmap_focus", `["docs/roadmap.md"]`, ModeScoped},
		{"only", "dispatch_intake_sources", `["request"]`, ModeOnly},
		{"none", "dispatch_intake_sources", `[]`, ModeNone},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			if err := s.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`DELETE FROM drain_runtime_config`)
				if err == nil {
					_, err = tx.Exec(`INSERT INTO drain_runtime_config VALUES (?, ?, 'operator', '', '')`, tc.key, tc.value)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if got, err := ActiveMode(ctx, path); err != nil || got != tc.want {
				t.Fatalf("ActiveMode = %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestActiveModeRejectsMalformedDispatchJSON(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := store.Open(ctx, path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		if _, err := tx.Exec(`CREATE TABLE IF NOT EXISTS drain_runtime_config (key TEXT PRIMARY KEY, value_json TEXT NOT NULL, source TEXT NOT NULL, updated_at TEXT NOT NULL, updated_by TEXT NOT NULL)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO drain_runtime_config VALUES ('dispatch_intake_sources', 'not-json', 'operator', '', '')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := ActiveMode(ctx, path); err == nil {
		t.Fatal("ActiveMode accepted malformed dispatch JSON")
	}
}
