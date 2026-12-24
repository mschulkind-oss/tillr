package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeStorageSettings(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestStorageSettingsDefaultsWhenAbsent(t *testing.T) {
	t.Parallel()
	cfg, err := Read(t.TempDir())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	want := Storage{TerminalGraceDays: 7, ArchiveRetentionDays: 0, RawRetentionHours: 24, Rollup5mDays: 14, Rollup1hDays: 90, PayloadCompressThresholdBytes: 1024, CompactionSizeThresholdMB: 50}
	if cfg.Storage != want {
		t.Fatalf("Storage = %+v, want %+v", cfg.Storage, want)
	}
}

func TestStorageSettingsParseExplicitValues(t *testing.T) {
	t.Parallel()
	dir := writeStorageSettings(t, `
[storage]
terminal_grace_days = 0
archive_retention_days = 365
raw_retention_hours = 48
rollup_5m_days = 7
rollup_1h_days = 180
payload_compress_threshold_bytes = 4096
compaction_size_threshold_mb = 200
`)
	cfg, err := Read(dir)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	want := Storage{TerminalGraceDays: 0, ArchiveRetentionDays: 365, RawRetentionHours: 48, Rollup5mDays: 7, Rollup1hDays: 180, PayloadCompressThresholdBytes: 4096, CompactionSizeThresholdMB: 200}
	if cfg.Storage != want {
		t.Fatalf("Storage = %+v, want %+v", cfg.Storage, want)
	}
}

func TestStorageSettingsPlacementAndTargetedReaders(t *testing.T) {
	t.Parallel()
	dir := writeStorageSettings(t, `
[storage]
scratch_dir = " local-scratch "
ephemeral_dir = "/tmp/tillr-ram"
raw_retention_hours = 48
`)
	want := DefaultStorage()
	want.ScratchDir = "local-scratch"
	want.EphemeralDir = "/tmp/tillr-ram"
	want.RawRetentionHours = 48

	parsed, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Storage != want {
		t.Fatalf("Read Storage = %+v, want %+v", parsed.Storage, want)
	}
	got, err := ReadStorage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("ReadStorage = %+v, want %+v", got, want)
	}
	raw, err := os.ReadFile(filepath.Join(dir, ".tillr.toml"))
	if err != nil {
		t.Fatal(err)
	}
	got, err = ParseStorage(filepath.Join(dir, ".tillr.toml"), raw)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("ParseStorage = %+v, want %+v", got, want)
	}
}

func TestStorageSettingsTargetedDefaultsWhenAbsent(t *testing.T) {
	t.Parallel()
	if got, err := ReadStorage(t.TempDir()); err != nil || got != DefaultStorage() {
		t.Fatalf("ReadStorage missing file = (%+v, %v)", got, err)
	}
	if got, err := ParseStorage("settings.toml", []byte("title = 1\n")); err != nil || got != DefaultStorage() {
		t.Fatalf("ParseStorage missing table = (%+v, %v)", got, err)
	}
}

func TestStorageSettingsPlacementErrors(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		body string
		want string
	}{
		"not table":       {"storage = 1\n", "storage: expected a table"},
		"scratch type":    {"[storage]\nscratch_dir = 4\n", "storage.scratch_dir: expected a path string without NUL bytes"},
		"ephemeral nul":   {"[storage]\nephemeral_dir = \"bad\\u0000path\"\n", "storage.ephemeral_dir: expected a path string without NUL bytes"},
		"unknown remains": {"[storage]\ntier3_dir = \"x\"\n", "storage.tier3_dir: expected a known storage key"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := ParseStorage("settings.toml", []byte(tc.body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ParseStorage error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestStorageResolvePathsPrecedenceAndScope(t *testing.T) {
	dir := writeStorageSettings(t, "[storage]\nscratch_dir = \"scratch\"\nephemeral_dir = \"ram\"\n")
	getenv := func(key string) string {
		if key == "TILLR_SCRATCH_DIR" {
			return filepath.Join(dir, "env-scratch")
		}
		return ""
	}
	scratch, err := ResolveScratchDir(dir, getenv)
	if err != nil {
		t.Fatal(err)
	}
	if scratch != filepath.Join(dir, "env-scratch") {
		t.Fatalf("scratch = %q", scratch)
	}
	eph, err := ResolveEphemeralDir(dir, getenv)
	if err != nil {
		t.Fatal(err)
	}
	if eph != filepath.Join(dir, "ram") {
		t.Fatalf("ephemeral = %q", eph)
	}
	path, err := Tier2Path(dir, "telemetry.db", func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(dir, "scratch", RepoStorageScope(dir), "telemetry.db")
	if path != want {
		t.Fatalf("Tier2Path = %q, want %q", path, want)
	}
}

func TestStorageSettingsRejectInvalidValues(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		body string
		want string
	}{
		"negative grace":         {"[storage]\nterminal_grace_days = -1\n", "storage.terminal_grace_days: expected a non-negative integer"},
		"negative archive":       {"[storage]\narchive_retention_days = -5\n", "storage.archive_retention_days: expected a non-negative integer"},
		"zero raw hours":         {"[storage]\nraw_retention_hours = 0\n", "storage.raw_retention_hours: expected a positive integer"},
		"string rollup":          {"[storage]\nrollup_5m_days = \"14\"\n", "storage.rollup_5m_days: expected a positive integer"},
		"zero payload threshold": {"[storage]\npayload_compress_threshold_bytes = 0\n", "storage.payload_compress_threshold_bytes: expected a positive integer"},
		"negative compaction":    {"[storage]\ncompaction_size_threshold_mb = -50\n", "storage.compaction_size_threshold_mb: expected a positive integer"},
		"unknown key":            {"[storage]\nbogus = 1\n", "storage.bogus: expected a known storage key"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Read(writeStorageSettings(t, tc.body))
			if err == nil {
				t.Fatalf("Read succeeded, want error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want containing %q", err, tc.want)
			}
		})
	}
}
