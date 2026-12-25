package waveshaper

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWaveShaperConfig(t *testing.T) {
	t.Run("a missing file means off with no error", func(t *testing.T) {
		cfg, on, err := LoadConfig(t.TempDir())
		if err != nil || on {
			t.Fatalf("LoadConfig = (%+v, %v, %v), want off with no error", cfg, on, err)
		}
	})
	t.Run("an empty object gives every default", func(t *testing.T) {
		cfg, err := ParseConfig([]byte(`{}`))
		if err != nil {
			t.Fatal(err)
		}
		want := Config{Interval: 30 * time.Minute, MinItems: 5, MaxItems: 30, CommitWindow: 50, HintTTL: 2 * time.Hour, WallBudget: 45 * time.Minute}
		if cfg != want {
			t.Fatalf("config = %+v, want %+v", cfg, want)
		}
	})
	t.Run("a file in the repository is read", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ConfigPath), []byte(`{"interval":"1h","max_items":12}`), 0o644); err != nil {
			t.Fatal(err)
		}
		cfg, on, err := LoadConfig(root)
		if err != nil || !on || cfg.Interval != time.Hour || cfg.MaxItems != 12 || cfg.MinItems != 5 {
			t.Fatalf("LoadConfig = (%+v, %v, %v)", cfg, on, err)
		}
	})
	for _, tc := range []struct{ name, raw string }{
		{"an unknown key", `{"interval":"30m","speed":"fast"}`},
		{"a second document", `{}{}`},
		{"a negative duration", `{"interval":"-30m"}`},
		{"a zero duration", `{"hint_ttl":"0s"}`},
		{"min_items above max_items", `{"min_items":9,"max_items":8}`},
		{"a wall budget under 45 minutes", `{"wall_budget":"30m"}`},
		{"a duration that is not a duration", `{"interval":"soon"}`},
	} {
		t.Run(tc.name+" is an error", func(t *testing.T) {
			if _, err := ParseConfig([]byte(tc.raw)); err == nil {
				t.Fatalf("ParseConfig(%s) accepted it", tc.raw)
			}
		})
	}
	t.Run("an invalid file turns the feature off", func(t *testing.T) {
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "config", "tillr"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, ConfigPath), []byte(`{"speed":1}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if cfg, on, err := LoadConfig(root); err == nil || on || cfg != (Config{}) {
			t.Fatalf("LoadConfig = (%+v, %v, %v), want off with an error", cfg, on, err)
		}
	})
}
