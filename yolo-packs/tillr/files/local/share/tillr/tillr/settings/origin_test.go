package settings

import (
	"strings"
	"testing"
	"time"
)

func TestOriginWatchTrackedGhPollDefaults(t *testing.T) {
	root := writeScopeFixture(t, `[[origin.watch]]
name = "gh-main"
mode = "gh-poll"
owner = "mschulkind-oss"
repo = "tillr"
`, "")
	s, err := ReadWithOverlay(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Origin.Watchers) != 1 {
		t.Fatalf("watchers = %+v, want one", s.Origin.Watchers)
	}
	w := s.Origin.Watchers[0]
	if w.Name != "gh-main" || w.Mode != "gh-poll" || w.Owner != "mschulkind-oss" || w.Repo != "tillr" || w.Branch != "" || w.Interval != DefaultOriginWatchInterval || len(w.Adapter) != 0 {
		t.Fatalf("gh-poll watcher = %+v, want defaults interval 5m and empty branch", w)
	}
}

func TestOriginWatchTrackedGhPollExplicit(t *testing.T) {
	root := writeScopeFixture(t, `[[origin.watch]]
name = "gh-main"
mode = "gh-poll"
owner = "o"
repo = "r"
branch = "trunk"
interval = "45s"
`, "")
	s, err := ReadWithOverlay(root)
	if err != nil {
		t.Fatal(err)
	}
	w := s.Origin.Watchers[0]
	if w.Branch != "trunk" || w.Interval != 45*time.Second {
		t.Fatalf("explicit gh-poll watcher = %+v", w)
	}
}

func TestOriginWatchTrackedAdapter(t *testing.T) {
	root := writeScopeFixture(t, `[[origin.watch]]
name = "fb-stream"
mode = "adapter"
adapter = ["bin/tillr-origin-watch-flapboard", "--stream"]
`, "")
	s, err := ReadWithOverlay(root)
	if err != nil {
		t.Fatal(err)
	}
	w := s.Origin.Watchers[0]
	if w.Mode != "adapter" || len(w.Adapter) != 2 || w.Adapter[0] != "bin/tillr-origin-watch-flapboard" || w.Adapter[1] != "--stream" || w.Interval != 0 {
		t.Fatalf("adapter watcher = %+v", w)
	}
	bare := writeScopeFixture(t, `[[origin.watch]]
name = "bare"
mode = "adapter"
adapter = ["tillr-origin-watch-flapboard"]
`, "")
	if _, err := ReadWithOverlay(bare); err != nil {
		t.Fatalf("bare command name should be accepted: %v", err)
	}
}

func TestOriginWatchLocalOnlyMergesAfterTracked(t *testing.T) {
	root := writeScopeFixture(t, `[[origin.watch]]
name = "gh-main"
mode = "gh-poll"
owner = "o"
repo = "r"
`, `[[origin.watch]]
name = "fb-local"
mode = "adapter"
adapter = ["tillr-origin-watch-fake"]
`)
	s, err := ReadWithOverlay(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Origin.Watchers) != 2 || s.Origin.Watchers[0].Name != "gh-main" || s.Origin.Watchers[1].Name != "fb-local" {
		t.Fatalf("merged watchers = %+v, want [gh-main fb-local]", s.Origin.Watchers)
	}
	plain, err := Read(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(plain.Origin.Watchers) != 1 {
		t.Fatalf("Read watchers = %+v, want only the tracked entry", plain.Origin.Watchers)
	}
}

func TestOriginWatchLocalOnlyWithoutTrackedFile(t *testing.T) {
	root := writeScopeFixture(t, "", `[[origin.watch]]
name = "local-only"
mode = "adapter"
adapter = ["tillr-origin-watch-fake"]
`)
	s, err := ReadWithOverlay(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Origin.Watchers) != 1 || s.Origin.Watchers[0].Name != "local-only" {
		t.Fatalf("local-only watchers = %+v", s.Origin.Watchers)
	}
}

func TestOriginWatchInertWithoutEntries(t *testing.T) {
	root := writeScopeFixture(t, "[roll]\ncommand = \"true\"\n", "")
	s, err := ReadWithOverlay(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Origin.Watchers) != 0 {
		t.Fatalf("watchers = %+v, want none", s.Origin.Watchers)
	}
	if strings.Contains(s.StartupLine(), "origin.watchers") {
		t.Fatalf("StartupLine() = %q, must not mention origin watchers when none are configured", s.StartupLine())
	}
}

func TestOriginWatchCrossFileDuplicateRefused(t *testing.T) {
	root := writeScopeFixture(t, `[[origin.watch]]
name = "gh-main"
mode = "gh-poll"
owner = "o"
repo = "r"
`, `[[origin.watch]]
name = "gh-main"
mode = "adapter"
adapter = ["tillr-origin-watch-fake"]
`)
	_, err := ReadWithOverlay(root)
	if err == nil {
		t.Fatal("expected cross-file duplicate refusal")
	}
	msg := err.Error()
	if !strings.Contains(msg, `"gh-main"`) || !strings.Contains(msg, "local.toml") || !strings.Contains(msg, ".tillr.toml") {
		t.Fatalf("cross-file duplicate should name watcher and both files: %v", err)
	}
}

func TestOriginWatchStartupLineNamesWatchers(t *testing.T) {
	root := writeScopeFixture(t, `[[origin.watch]]
name = "gh-main"
mode = "gh-poll"
owner = "o"
repo = "r"

[[origin.watch]]
name = "fb-stream"
mode = "adapter"
adapter = ["tillr-origin-watch-fake"]
`, `[[origin.watch]]
name = "local-only"
mode = "adapter"
adapter = ["tillr-origin-watch-fake"]
`)
	s, err := ReadWithOverlay(root)
	if err != nil {
		t.Fatal(err)
	}
	line := s.StartupLine()
	if strings.ContainsAny(line, "\n\r") {
		t.Fatalf("startup is not one line: %q", line)
	}
	want := `origin.watchers=["gh-main","fb-stream","local-only"]`
	if !strings.Contains(line, want) {
		t.Fatalf("StartupLine() = %q, want %s", line, want)
	}
}

func TestOriginWatchValidationRefusals(t *testing.T) {
	const ghOK = "name = \"w\"\nmode = \"gh-poll\"\nowner = \"o\"\nrepo = \"r\"\n"
	const adOK = "name = \"w\"\nmode = \"adapter\"\nadapter = [\"tillr-origin-watch-fake\"]\n"
	cases := []struct {
		name string
		body string
		want string
	}{
		{"missing name", "mode = \"adapter\"\nadapter = [\"x\"]\n", "origin.watch[0].name"},
		{"invalid name", "name = \"Bad_Name\"\nmode = \"adapter\"\nadapter = [\"x\"]\n", "origin.watch \"Bad_Name\".name"},
		{"missing mode", "name = \"w\"\nadapter = [\"x\"]\n", "origin.watch \"w\".mode"},
		{"unknown mode", "name = \"w\"\nmode = \"webhook\"\n", "origin.watch \"w\".mode"},
		{"gh-poll missing owner", "name = \"w\"\nmode = \"gh-poll\"\nrepo = \"r\"\n", "origin.watch \"w\".owner"},
		{"gh-poll empty owner", "name = \"w\"\nmode = \"gh-poll\"\nowner = \"\"\nrepo = \"r\"\n", "origin.watch \"w\".owner"},
		{"gh-poll missing repo", "name = \"w\"\nmode = \"gh-poll\"\nowner = \"o\"\n", "origin.watch \"w\".repo"},
		{"gh-poll empty repo", "name = \"w\"\nmode = \"gh-poll\"\nowner = \"o\"\nrepo = \"\"\n", "origin.watch \"w\".repo"},
		{"gh-poll with adapter", ghOK + "adapter = [\"x\"]\n", "origin.watch \"w\".adapter"},
		{"gh-poll empty adapter", ghOK + "adapter = []\n", "origin.watch \"w\".adapter"},
		{"gh-poll interval too short", ghOK + "interval = \"10s\"\n", "origin.watch \"w\".interval"},
		{"gh-poll interval unparseable", ghOK + "interval = \"soon\"\n", "origin.watch \"w\".interval"},
		{"gh-poll interval not a string", ghOK + "interval = 300\n", "origin.watch \"w\".interval"},
		{"adapter missing argv", "name = \"w\"\nmode = \"adapter\"\n", "origin.watch \"w\".adapter"},
		{"adapter empty argv", "name = \"w\"\nmode = \"adapter\"\nadapter = []\n", "origin.watch \"w\".adapter"},
		{"adapter escaping path", "name = \"w\"\nmode = \"adapter\"\nadapter = [\"../outside\"]\n", "origin.watch \"w\".adapter"},
		{"adapter absolute path", "name = \"w\"\nmode = \"adapter\"\nadapter = [\"/usr/bin/evil\"]\n", "origin.watch \"w\".adapter"},
		{"adapter with owner", adOK + "owner = \"o\"\n", "origin.watch \"w\".owner"},
		{"adapter with empty owner", adOK + "owner = \"\"\n", "origin.watch \"w\".owner"},
		{"adapter with repo", adOK + "repo = \"r\"\n", "origin.watch \"w\".repo"},
		{"adapter with empty repo", adOK + "repo = \"\"\n", "origin.watch \"w\".repo"},
		{"adapter with interval", adOK + "interval = \"5m\"\n", "origin.watch \"w\".interval"},
		{"adapter with empty interval", adOK + "interval = \"\"\n", "origin.watch \"w\".interval"},
		{"unknown key", adOK + "color = \"red\"\n", "origin.watch \"w\".color"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := writeScopeFixture(t, "[[origin.watch]]\n"+tc.body, "")
			_, err := ReadWithOverlay(root)
			if err == nil {
				t.Fatalf("expected refusal containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("refusal = %v, want it to name %q", err, tc.want)
			}
		})
	}
}

func TestOriginWatchDuplicateWithinFileRefused(t *testing.T) {
	root := writeScopeFixture(t, `[[origin.watch]]
name = "dup"
mode = "adapter"
adapter = ["tillr-origin-watch-fake"]

[[origin.watch]]
name = "dup"
mode = "adapter"
adapter = ["tillr-origin-watch-fake"]
`, "")
	_, err := ReadWithOverlay(root)
	if err == nil || !strings.Contains(err.Error(), `"dup"`) {
		t.Fatalf("duplicate within file refusal = %v, want it to name \"dup\"", err)
	}
}

func TestOriginWatchUnknownOriginKeyRefused(t *testing.T) {
	root := writeScopeFixture(t, "[origin]\nprovider = \"x\"\n", "")
	if _, err := ReadWithOverlay(root); err == nil || !strings.Contains(err.Error(), "origin.provider") {
		t.Fatalf("unknown origin key refusal = %v", err)
	}
}

func TestOriginWatchLocalRejectsDuplicateWithinLocal(t *testing.T) {
	root := writeScopeFixture(t, "", `[[origin.watch]]
name = "x"
mode = "adapter"
adapter = ["tillr-origin-watch-fake"]

[[origin.watch]]
name = "x"
mode = "adapter"
adapter = ["tillr-origin-watch-fake"]
`)
	if _, err := ReadWithOverlay(root); err == nil || !strings.Contains(err.Error(), `"x"`) {
		t.Fatalf("local duplicate refusal = %v", err)
	}
}
