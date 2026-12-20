package settings

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadTicketsBridgeDefaultsAndExplicit(t *testing.T) {
	dir := t.TempDir()
	tomlContent := `
[[tickets.bridge]]
name = "flapboard"
adapter = ["tillr-bridge-flapboard"]

[[tickets.bridge]]
name = "gh-issues"
adapter = ["./scripts/gh-adapter", "--repo", "org/repo"]
mode = "inbound"
actor = "bot/tillr"
env_refs = ["GH_TOKEN"]
poll_interval_seconds = 120
timeout_seconds = 15
watch_heartbeat_seconds = 30
watch_silence_timeout_seconds = 90
max_outbox_attempts = 5
default_door = "request"
sync_in_progress = true
allow_outbound_projects = ["vantage", "flapboard"]

[tickets.bridge.config]
project = "tillr"
inbound_statuses = ["open", "reopened"]
nested = { custom_key = 42 }
`
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(tomlContent), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatalf("Load valid tickets.bridge TOML: %v", err)
	}
	if !got.Tickets.Enabled() {
		t.Fatal("Tickets.Enabled() = false, want true")
	}
	if len(got.Tickets.Bridges) != 2 {
		t.Fatalf("len(Tickets.Bridges) = %d, want 2", len(got.Tickets.Bridges))
	}

	b0 := got.Tickets.Bridges[0]
	if b0.Name != "flapboard" || len(b0.Adapter) != 1 || b0.Adapter[0] != "tillr-bridge-flapboard" {
		t.Fatalf("b0 = %+v, unexpected name/adapter", b0)
	}
	if b0.Mode != DefaultTicketBridgeMode ||
		b0.PollIntervalSeconds != DefaultTicketBridgePollIntervalSeconds ||
		b0.TimeoutSeconds != DefaultTicketBridgeTimeoutSeconds ||
		b0.WatchHeartbeatSeconds != DefaultTicketBridgeWatchHeartbeatSeconds ||
		b0.WatchSilenceTimeoutSeconds != DefaultTicketBridgeWatchSilenceTimeoutSeconds ||
		b0.MaxOutboxAttempts != DefaultTicketBridgeMaxOutboxAttempts ||
		b0.DefaultDoor != DefaultTicketBridgeDefaultDoor ||
		b0.SyncInProgress ||
		len(b0.AllowOutboundProjects) != 0 {
		t.Fatalf("b0 defaults mismatch: %+v", b0)
	}

	b1 := got.Tickets.Bridges[1]
	if b1.Name != "gh-issues" ||
		len(b1.Adapter) != 3 || b1.Adapter[0] != "./scripts/gh-adapter" ||
		b1.Mode != "inbound" ||
		b1.Actor != "bot/tillr" ||
		len(b1.EnvRefs) != 1 || b1.EnvRefs[0] != "GH_TOKEN" ||
		b1.PollIntervalSeconds != 120 ||
		b1.TimeoutSeconds != 15 ||
		b1.WatchHeartbeatSeconds != 30 ||
		b1.WatchSilenceTimeoutSeconds != 90 ||
		b1.MaxOutboxAttempts != 5 ||
		b1.DefaultDoor != "request" ||
		!b1.SyncInProgress ||
		len(b1.AllowOutboundProjects) != 2 || b1.AllowOutboundProjects[0] != "vantage" {
		t.Fatalf("b1 explicit values mismatch: %+v", b1)
	}
	if b1.Config == nil || b1.Config["project"] != "tillr" {
		t.Fatalf("b1.Config = %#v, want opaque project=tillr", b1.Config)
	}

	if !strings.Contains(got.StartupLine(), `tickets.bridges=["flapboard","gh-issues"]`) {
		t.Fatalf("StartupLine missing tickets.bridges: %s", got.StartupLine())
	}
}

func TestLoadTicketsBridgeValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		toml string
		want string
	}{
		{
			name: "duplicate bridge name",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"a\"]\n[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"b\"]\n",
			want: "duplicate bridge name",
		},
		{
			name: "missing name",
			toml: "[[tickets.bridge]]\nadapter=[\"a\"]\n",
			want: "tickets.bridge[0].name",
		},
		{
			name: "invalid uppercase name",
			toml: "[[tickets.bridge]]\nname=\"Flapboard\"\nadapter=[\"a\"]\n",
			want: "tickets.bridge[0].name",
		},
		{
			name: "missing adapter",
			toml: "[[tickets.bridge]]\nname=\"fb\"\n",
			want: "tickets.bridge[0].adapter",
		},
		{
			name: "empty adapter",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[]\n",
			want: "tickets.bridge[0].adapter",
		},
		{
			name: "escaping relative adapter path",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"../outside\"]\n",
			want: "tickets.bridge[0].adapter",
		},
		{
			name: "nested escaping relative adapter path",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"bin/../../outside\"]\n",
			want: "tickets.bridge[0].adapter",
		},
		{
			name: "absolute adapter path",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"/usr/bin/adapter\"]\n",
			want: "tickets.bridge[0].adapter",
		},
		{
			name: "dot adapter path",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\".\"]\n",
			want: "tickets.bridge[0].adapter",
		},
		{
			name: "unknown field in bridge",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"a\"]\nbogus=1\n",
			want: "tickets.bridge[0].bogus",
		},
		{
			name: "unknown key in tickets",
			toml: "[tickets]\nbogus=1\n",
			want: "tickets.bogus",
		},
		{
			name: "single table instead of array",
			toml: "[tickets.bridge]\nname=\"fb\"\nadapter=[\"a\"]\n",
			want: "[[tickets.bridge]]",
		},
		{
			name: "invalid mode",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"a\"]\nmode=\"sync\"\n",
			want: "tickets.bridge[0].mode",
		},
		{
			name: "invalid default_door",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"a\"]\ndefault_door=\"direct\"\n",
			want: "tickets.bridge[0].default_door",
		},
		{
			name: "poll_interval_seconds below min",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"a\"]\npoll_interval_seconds=9\n",
			want: "tickets.bridge[0].poll_interval_seconds",
		},
		{
			name: "timeout_seconds below min",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"a\"]\ntimeout_seconds=4\n",
			want: "tickets.bridge[0].timeout_seconds",
		},
		{
			name: "watch_heartbeat_seconds non-positive",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"a\"]\nwatch_heartbeat_seconds=0\n",
			want: "tickets.bridge[0].watch_heartbeat_seconds",
		},
		{
			name: "watch_silence_timeout_seconds non-positive",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"a\"]\nwatch_silence_timeout_seconds=0\n",
			want: "tickets.bridge[0].watch_silence_timeout_seconds",
		},
		{
			name: "max_outbox_attempts non-positive",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"a\"]\nmax_outbox_attempts=0\n",
			want: "tickets.bridge[0].max_outbox_attempts",
		},
		{
			name: "non-table config",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"a\"]\nconfig=\"bad\"\n",
			want: "tickets.bridge[0].config",
		},
		{
			name: "empty env_ref",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"a\"]\nenv_refs=[\"\"]\n",
			want: "tickets.bridge[0].env_refs[0]",
		},
		{
			name: "empty allow_outbound_projects entry",
			toml: "[[tickets.bridge]]\nname=\"fb\"\nadapter=[\"a\"]\nallow_outbound_projects=[\"  \"]\n",
			want: "tickets.bridge[0].allow_outbound_projects[0]",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(tc.toml), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := Read(dir)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Load error = %v, want substring %q", err, tc.want)
			}
		})
	}
}

func TestLocalOverlayTicketsBridgeMergesAfterTracked(t *testing.T) {
	root := writeScopeFixture(t, `[[tickets.bridge]]
name = "tracked"
adapter = ["tillr-bridge-fake"]
`, `[[tickets.bridge]]
name = "local-only"
adapter = ["tillr-bridge-fake"]
`)
	s, err := ReadWithOverlay(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Tickets.Bridges) != 2 || s.Tickets.Bridges[0].Name != "tracked" || s.Tickets.Bridges[1].Name != "local-only" {
		t.Fatalf("merged bridges = %+v, want [tracked local-only]", s.Tickets.Bridges)
	}
	// Tracked-only Read stays unchanged: the overlay is not applied.
	plain, err := Read(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(plain.Tickets.Bridges) != 1 {
		t.Fatalf("Read bridges = %+v, want only the tracked entry", plain.Tickets.Bridges)
	}
}

func TestLocalOverlayTicketsBridgeRefusesDuplicateName(t *testing.T) {
	root := writeScopeFixture(t, `[[tickets.bridge]]
name = "fb"
adapter = ["tillr-bridge-fake"]
`, `[[tickets.bridge]]
name = "fb"
adapter = ["tillr-bridge-fake"]
`)
	_, err := ReadWithOverlay(root)
	if err == nil {
		t.Fatal("expected duplicate bridge name refusal")
	}
	msg := err.Error()
	if !strings.Contains(msg, `"fb"`) || !strings.Contains(msg, "local.toml") || !strings.Contains(msg, ".tillr.toml") {
		t.Fatalf("duplicate refusal should name bridge and both files: %v", err)
	}
}
