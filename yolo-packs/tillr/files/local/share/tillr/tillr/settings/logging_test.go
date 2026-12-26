package settings

import (
	"os"
	"path/filepath"
	"testing"
)

func TestReadLoggingConfig(t *testing.T) {
	root := t.TempDir()
	data := "[logging]\nlevels = \"all=off,store=debug\"\nmax_bytes = 4096\nsegment_bytes = 1024\n"
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Read(root)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Logging.Levels != "all=off,store=debug" || cfg.Logging.MaxBytes != 4096 || cfg.Logging.SegmentBytes != 1024 {
		t.Fatalf("unexpected logging config: %+v", cfg.Logging)
	}
}
