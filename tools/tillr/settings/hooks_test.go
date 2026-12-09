package settings

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHooksSettingsDefaultsWhenAbsent(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cfg, err := Read(dir)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if cfg.Hooks.Enabled() {
		t.Fatalf("Hooks.Enabled() = true, want false")
	}
	if len(cfg.Hooks.OnLand) != 0 || len(cfg.Hooks.OnClose) != 0 || len(cfg.Hooks.OnBlocked) != 0 {
		t.Fatalf("expected empty hooks by default, got %+v", cfg.Hooks)
	}
	if cfg.Hooks.TimeoutSeconds != DefaultHookTimeoutSeconds {
		t.Fatalf("TimeoutSeconds = %d, want %d", cfg.Hooks.TimeoutSeconds, DefaultHookTimeoutSeconds)
	}
	if cfg.Hooks.Timeout() != 30*time.Second {
		t.Fatalf("Timeout() = %s, want 30s", cfg.Hooks.Timeout())
	}
}

func TestHooksSettingsParseStringAndSlice(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	body := `
[hooks]
on_land = "echo landed $TILLR_ITEM_ID"
on_close = ["echo closed-1", "echo closed-2"]
on_blocked = ["notify-blocked"]
timeout_seconds = 12
`
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Read(dir)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if !cfg.Hooks.Enabled() {
		t.Fatalf("Hooks.Enabled() = false, want true")
	}
	if !slices.Equal(cfg.Hooks.OnLand, []string{"echo landed $TILLR_ITEM_ID"}) {
		t.Errorf("OnLand = %v", cfg.Hooks.OnLand)
	}
	if !slices.Equal(cfg.Hooks.OnClose, []string{"echo closed-1", "echo closed-2"}) {
		t.Errorf("OnClose = %v", cfg.Hooks.OnClose)
	}
	if !slices.Equal(cfg.Hooks.OnBlocked, []string{"notify-blocked"}) {
		t.Errorf("OnBlocked = %v", cfg.Hooks.OnBlocked)
	}
	if cfg.Hooks.TimeoutSeconds != 12 || cfg.Hooks.Timeout() != 12*time.Second {
		t.Errorf("TimeoutSeconds = %d (Timeout=%s), want 12 (12s)", cfg.Hooks.TimeoutSeconds, cfg.Hooks.Timeout())
	}
	line := cfg.StartupLine()
	for _, want := range []string{"hooks.on_land=1", "hooks.on_close=2", "hooks.on_blocked=1", "hooks.timeout_seconds=12"} {
		if !strings.Contains(line, want) {
			t.Errorf("StartupLine %q missing %q", line, want)
		}
	}
}

func TestHooksSettingsEmptyValuesDisable(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	body := `
[hooks]
on_land = ""
on_close = []
`
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Read(dir)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if cfg.Hooks.Enabled() {
		t.Fatalf("expected empty hooks to be disabled, got %+v", cfg.Hooks)
	}
	if cfg.Hooks.TimeoutSeconds != DefaultHookTimeoutSeconds {
		t.Fatalf("TimeoutSeconds = %d, want default %d", cfg.Hooks.TimeoutSeconds, DefaultHookTimeoutSeconds)
	}
}

func TestHooksSettingsRejections(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		toml string
		want string
	}{
		{
			name: "unknown key",
			toml: "[hooks]\non_fail = \"echo hi\"\n",
			want: "hooks.on_fail",
		},
		{
			name: "non-positive timeout",
			toml: "[hooks]\ntimeout_seconds = 0\n",
			want: "hooks.timeout_seconds",
		},
		{
			name: "negative timeout",
			toml: "[hooks]\ntimeout_seconds = -5\n",
			want: "hooks.timeout_seconds",
		},
		{
			name: "string timeout",
			toml: "[hooks]\ntimeout_seconds = \"10s\"\n",
			want: "hooks.timeout_seconds",
		},
		{
			name: "int on_land",
			toml: "[hooks]\non_land = 42\n",
			want: "hooks.on_land",
		},
		{
			name: "empty entry in slice",
			toml: "[hooks]\non_close = [\"echo ok\", \"   \"]\n",
			want: "hooks.on_close[1]",
		},
		{
			name: "non-string entry in slice",
			toml: "[hooks]\non_blocked = [123]\n",
			want: "hooks.on_blocked[0]",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(tc.toml), 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := Read(dir)
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %q, want substring %q", err.Error(), tc.want)
			}
		})
	}
}
