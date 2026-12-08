package settings

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestConditionsSettingsParseAndValidation(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tomlContent := `
[conditions."Models  Present"]
probe = ["tools/checks/check-models", "--dir", "/opt/models/qwen-7b"]

[conditions."gpu driver"]
label = "GPU Driver Loaded"
probe = ["/usr/bin/test", "-e", "/dev/nvidia0"]
interval = "15s"
timeout = "5s"
`
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(tomlContent), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Read(dir)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(cfg.Conditions) != 2 {
		t.Fatalf("len(Conditions) = %d, want 2", len(cfg.Conditions))
	}
	models, ok := cfg.Conditions["models present"]
	if !ok {
		t.Fatalf("missing normalized key %q in %v", "models present", cfg.Conditions)
	}
	if models.Label != "Models Present" {
		t.Errorf("models.Label = %q, want %q", models.Label, "Models Present")
	}
	if !slices.Equal(models.Probe, []string{"tools/checks/check-models", "--dir", "/opt/models/qwen-7b"}) {
		t.Errorf("models.Probe = %v", models.Probe)
	}
	if models.Interval != 60*time.Second {
		t.Errorf("models.Interval = %s, want 60s", models.Interval)
	}
	if models.Timeout != 10*time.Second {
		t.Errorf("models.Timeout = %s, want 10s", models.Timeout)
	}

	gpu, ok := cfg.Conditions["gpu driver"]
	if !ok {
		t.Fatalf("missing key %q", "gpu driver")
	}
	if gpu.Label != "GPU Driver Loaded" || gpu.Interval != 15*time.Second || gpu.Timeout != 5*time.Second {
		t.Errorf("unexpected gpu condition: %+v", gpu)
	}
}

func TestConditionsSettingsRejections(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		toml string
		want string
	}{
		{
			name: "sh -c rejected",
			toml: "[conditions.\"models\"]\nprobe = [\"sh\", \"-c\", \"test -f /tmp/x\"]\n",
			want: "shell-less",
		},
		{
			name: "bash -c rejected",
			toml: "[conditions.\"models\"]\nprobe = [\"/bin/bash\", \"-c\", \"echo ok\"]\n",
			want: "shell-less",
		},
		{
			name: "zsh -c rejected",
			toml: "[conditions.\"models\"]\nprobe = [\"zsh\", \"-lc\", \"echo ok\"]\n",
			want: "shell-less",
		},
		{
			name: "dash -c rejected",
			toml: "[conditions.\"models\"]\nprobe = [\"/bin/dash\", \"-c\", \"true\"]\n",
			want: "shell-less",
		},
		{
			name: "interval below 10s rejected",
			toml: "[conditions.\"models\"]\nprobe = [\"true\"]\ninterval = \"9s\"\n",
			want: "10s",
		},
		{
			name: "timeout zero rejected",
			toml: "[conditions.\"models\"]\nprobe = [\"true\"]\ntimeout = \"0s\"\n",
			want: "positive duration",
		},
		{
			name: "empty probe array rejected",
			toml: "[conditions.\"models\"]\nprobe = []\n",
			want: "nonempty",
		},
		{
			name: "reserved item prefix rejected",
			toml: "[conditions.\"item:123\"]\nprobe = [\"true\"]\n",
			want: "item:",
		},
		{
			name: "duplicate normalized key rejected",
			toml: "[conditions.\"models present\"]\nprobe = [\"true\"]\n[conditions.\"Models  Present\"]\nprobe = [\"true\"]\n",
			want: "duplicate",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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
