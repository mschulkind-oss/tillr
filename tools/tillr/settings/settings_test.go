package settings_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/settings"
)

func root(t *testing.T) string {
	t.Helper()
	base := os.Getenv("YOLO_DURABLE_DIR")
	if base == "" {
		base = filepath.Join("..", "..", "..", ".yolo", "durable")
	}
	if err := os.MkdirAll(base, 0755); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(base, "settings-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

func TestDefaultsAndTOML(t *testing.T) {
	dir := root(t)
	got, err := settings.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := settings.Settings{
		BreakerTillrBugRoute: settings.BreakerTillrBugEscalateWhale,
		Trunk:                settings.Trunk{Branch: settings.DefaultTrunkBranch},
		Roll:                 settings.Roll{PauseTimeoutSeconds: 120}, Push: settings.Push{What: "none"},
		CandidateSize:  settings.CandidateSizeLimits{FileLimit: 27, AddedLineLimit: 1200},
		Preservation:   settings.DefaultPreservation(),
		Mechanic:       settings.DefaultMechanicSettings(),
		OutsideWork:    settings.DefaultOutsideWorkSettings(),
		WorkingMethods: settings.DefaultWorkingMethods(),
		Hooks:          settings.DefaultHooks(),
		Pool:           settings.DefaultPool(),
		Storage:        settings.DefaultStorage(),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("defaults = %+v, want %+v", got, want)
	}
	specimen := `breaker_tillr_bug_route = "file-item"
context_dag = true
[roll]
paths = ["tools/tillr*/", "config/tillr/"]
command = "just tillr-roll --no-request"
pause_timeout_seconds = 45
[push]
what = "after-post-gate"
remote = "origin"
ref = "refs/heads/main"
[candidate_size]
file_limit = 42
added_line_limit = 900
`
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(specimen), 0644); err != nil {
		t.Fatal(err)
	}
	got, err = settings.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	want = settings.Settings{
		ContextDAG:           true,
		BreakerTillrBugRoute: settings.BreakerTillrBugFileItem,
		Trunk:                settings.Trunk{Branch: settings.DefaultTrunkBranch},
		Roll:                 settings.Roll{Paths: []string{"tools/tillr*/", "config/tillr/"}, Command: "just tillr-roll --no-request", PauseTimeoutSeconds: 45},
		Push:                 settings.Push{What: "after-post-gate", Remote: "origin", Ref: "refs/heads/main"},
		CandidateSize:        settings.CandidateSizeLimits{FileLimit: 42, AddedLineLimit: 900},
		Preservation:         settings.DefaultPreservation(),
		Mechanic:             settings.DefaultMechanicSettings(),
		OutsideWork:          settings.DefaultOutsideWorkSettings(),
		WorkingMethods:       settings.DefaultWorkingMethods(),
		Hooks:                settings.DefaultHooks(),
		Pool:                 settings.DefaultPool(),
		Storage:              settings.DefaultStorage(),
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("settings = %+v, want %+v", got, want)
	}
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte("[candidate_size]\nfile_limit = 0\n"), 0644); err != nil {
		t.Fatal(err)
	}
	got, err = settings.Read(dir)
	if want := (settings.CandidateSizeLimits{FileLimit: 0, AddedLineLimit: 1200}); err != nil || got.CandidateSize != want {
		t.Fatalf("partial override = %+v, %v; want %+v", got.CandidateSize, err, want)
	}
}

func TestBreakerTillrBugRouteRefusesUnknownValues(t *testing.T) {
	dir := root(t)
	for _, value := range []string{`"typo"`, `""`, `true`} {
		if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte("breaker_tillr_bug_route = "+value+"\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := settings.Read(dir); err == nil || !strings.Contains(err.Error(), "breaker_tillr_bug_route") {
			t.Fatalf("route %s: got %v, want a setting refusal", value, err)
		}
	}
}

func TestCharterSettingsParsing(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		body                              string
		wantName, wantPath, wantWorkflows string
	}{
		{name: "top-level name", body: `charter = "git-lean"`, wantName: "git-lean"},
		{name: "top-level path", body: `charter = "config/tillr/charters/git-lean"`, wantPath: "config/tillr/charters/git-lean"},
		{name: "table name", body: "[charter]\nname = \"git-lean\"\n", wantName: "git-lean"},
		{name: "table path and workflows", body: "[charter]\npath = \"config/tillr/charters/git-lean\"\nworkflows = \"workflows/custom\"\n", wantPath: "config/tillr/charters/git-lean", wantWorkflows: "workflows/custom"},
		{name: "table definition and workflows dir", body: "[charter]\ndefinition = \"charters/git-lean/definition.json\"\nworkflows_dir = \"custom-workflows\"\n", wantPath: "charters/git-lean/definition.json", wantWorkflows: "custom-workflows"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := root(t)
			if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(tc.body), 0644); err != nil {
				t.Fatal(err)
			}
			got, err := settings.Read(dir)
			if err != nil {
				t.Fatal(err)
			}
			if got.CharterName != tc.wantName || got.CharterPath != tc.wantPath || got.CharterWorkflowsDir != tc.wantWorkflows {
				t.Fatalf("charter settings = name %q, path %q, workflows %q; want %q, %q, %q", got.CharterName, got.CharterPath, got.CharterWorkflowsDir, tc.wantName, tc.wantPath, tc.wantWorkflows)
			}
		})
	}
}

func TestPreservationBoundsParseWithDefaults(t *testing.T) {
	dir := t.TempDir()
	got, err := settings.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if want := (settings.Preservation{MaxUntrackedFiles: 256, MaxUntrackedFileBytes: 2097152, MaxUntrackedTotalBytes: 16777216}); got.Preservation != want {
		t.Fatalf("default preservation = %+v, want %+v", got.Preservation, want)
	}
	body := "[preservation]\nmax_untracked_files = 10\nmax_untracked_total_bytes = 4096\n"
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	got, err = settings.Read(dir)
	if want := (settings.Preservation{MaxUntrackedFiles: 10, MaxUntrackedFileBytes: 2097152, MaxUntrackedTotalBytes: 4096}); err != nil || got.Preservation != want {
		t.Fatalf("partial preservation = %+v, %v; want %+v", got.Preservation, err, want)
	}
	for _, bad := range []string{"[preservation]\nmax_untracked_files = 0", "[preservation]\nmax_untracked_file_bytes = '2'", "[preservation]\nmax_files = 1"} {
		if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(bad), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := settings.Read(dir); err == nil || !strings.Contains(err.Error(), "preservation.") {
			t.Fatalf("Read(%q) = %v, want a preservation refusal", bad, err)
		}
	}
}

func TestRefusalsNameFileKeyAndExpectation(t *testing.T) {
	cases := []struct{ body, key, want string }{
		{"[rol]\n", "rol", "table"},
		{"[order]\nrecord = 'docs/order.txt'", "order", "known table"},
		{"[roll]\ncommmand = 'x'", "roll.commmand", "command"},
		{"[push]\nafter_landng = true", "push.after_landng", "a known push key"},
		{"after_landing = true", "after_landing", "table"},
		{"roll = 'x'", "roll", "table"},
		{"[roll]\ncommand = true", "roll.command", "string"},
		{"[roll]\npaths = 'x'", "roll.paths", "array of strings"},
		{"[roll]\npaths = ['x', 1]", "roll.paths", "array of strings"},
		{"[roll]\npause_timeout_seconds = 1.5", "roll.pause_timeout_seconds", "positive integer"},
		{"[roll]\npause_timeout_seconds = 0", "roll.pause_timeout_seconds", "positive integer"},
		{"[roll]\npause_timeout_seconds = -1", "roll.pause_timeout_seconds", "positive integer"},
		{"[push]\nafter_landing = true", "push.after_landing", "a known push key"},
		{"[drain]\nlanes = 6", "drain.lanes", "a known drain key"},
		{"[outside_work]\nmax_per_run = 3", "outside_work.max_per_run", "a known outside_work key"},
		{"[outside_work]\nmax_open = 3", "outside_work.max_open", "a known outside_work key"},
		{"[push]\nwhat = 'main'", "push.what", "after-post-gate"},
		{"[push]\nwhat = 'green'", "push.what", "after-post-gate"},
		{"[push]\nwhat = true", "push.what", "after-post-gate"},
		{"[push]\nremote = false", "push.remote", "string"},
		{"[push]\nref = 1", "push.ref", "string"},
		{"[roll.extra]\nx = 1", "roll.extra", "command"},
		{"[candidate_size]\nfile_limit = -1", "candidate_size.file_limit", "nonnegative integer"},
		{"[candidate_size]\nadded_line_limit = '1200'", "candidate_size.added_line_limit", "nonnegative integer"},
		{"[trunk]\nother = 'dev'", "trunk.other", "branch"},
		{"[trunk]\nbranch = 1", "trunk.branch", "valid short branch name"},
		{"[trunk]\nbranch = ''", "trunk.branch", "valid short branch name"},
		{"[trunk]\nbranch = 'refs/heads/dev'", "trunk.branch", "valid short branch name"},
		{"[trunk]\nbranch = 'dev..other'", "trunk.branch", "valid short branch name"},
		{"[trunk]\nbranch = 'dev@{0}'", "trunk.branch", "valid short branch name"},
		{"[trunk]\nbranch = '-dev'", "trunk.branch", "valid short branch name"},
		{"[trunk]\nbranch = '/dev'", "trunk.branch", "valid short branch name"},
		{"[trunk]\nbranch = 'dev/'", "trunk.branch", "valid short branch name"},
		{"[trunk]\nbranch = 'dev//v2'", "trunk.branch", "valid short branch name"},
		{"[trunk]\nbranch = 'dev.lock'", "trunk.branch", "valid short branch name"},
		{"[trunk]\nbranch = '@'", "trunk.branch", "valid short branch name"},
		{"[charter]\nnaem = 'git-lean'", "charter.naem", "a known charter key"},
		{"[trunk]\nbranch = 'dev branch'", "trunk.branch", "valid short branch name"},
		{"[trunk]\nbranch = 'dev~1'", "trunk.branch", "valid short branch name"},
		{"[drain]\nother = 'x'", "drain.other", "profile"},
		{"[drain]\nprofile = 1", "drain.profile", "valid profile name"},
		{"[drain]\nprofile = ''", "drain.profile", "valid profile name"},
		{"[drain]\nprofile = '-bad'", "drain.profile", "valid profile name"},
		{"[drain]\nprofile = '_bad'", "drain.profile", "valid profile name"},
		{"[drain]\nprofile = 'Bad'", "drain.profile", "valid profile name"},
		{"[drain]\nprofile = 'bad.name'", "drain.profile", "valid profile name"},
		{"[drain]\nprofile = '../bad'", "drain.profile", "valid profile name"},
	}
	for _, tc := range cases {
		t.Run(tc.key+tc.body, func(t *testing.T) {
			dir := root(t)
			path := filepath.Join(dir, ".tillr.toml")
			if err := os.WriteFile(path, []byte(tc.body), 0644); err != nil {
				t.Fatal(err)
			}
			_, err := settings.Read(dir)
			if err == nil {
				t.Fatal("invalid settings accepted")
			}
			for _, word := range []string{path, tc.key, tc.want, "expected"} {
				if !strings.Contains(err.Error(), word) {
					t.Errorf("%q does not contain %q", err, word)
				}
			}
		})
	}
}

func TestMalformedOrUnreadableFileIsNotDefaults(t *testing.T) {
	dir := root(t)
	path := filepath.Join(dir, ".tillr.toml")
	for _, body := range []string{"[roll", "[push]\nwhat = 'tip'\nwhat = 'none'"} {
		if err := os.WriteFile(path, []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := settings.Read(dir); err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("malformed file: %v", err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0755); err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Read(dir); err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("unreadable file: %v", err)
	}
}

func TestPushWhatSpellings(t *testing.T) {
	for body, want := range map[string]string{
		"":                                 "none",
		"[push]\nremote = 'o'":             "none",
		"[push]\nwhat = 'tip'":             "tip",
		"[push]\nwhat = 'after-land'":      "after-land",
		"[push]\nwhat = 'after-post-gate'": "after-post-gate",
		"[push]\nwhat = 'none'":            "none",
	} {
		dir := root(t)
		if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		got, err := settings.Read(dir)
		if err != nil || got.Push.What != want || !strings.Contains(got.StartupLine(), "push.what="+want+" ") {
			t.Fatalf("%q: what = %q, %v; line %s", body, got.Push.What, err, got.StartupLine())
		}
	}
}

func TestTrunkBranchSetting(t *testing.T) {
	dir := root(t)
	got, err := settings.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got.Trunk.Set || got.TrunkBranch() != "main" || got.TrunkRef() != "refs/heads/main" {
		t.Fatalf("unset trunk = %+v", got.Trunk)
	}
	if !strings.Contains(got.StartupLine(), `trunk.branch="main" `) {
		t.Fatalf("startup line missing default trunk.branch: %s", got.StartupLine())
	}

	for _, branch := range []string{"dev", "release/v2"} {
		if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte("[trunk]\nbranch = '"+branch+"'\n"), 0644); err != nil {
			t.Fatal(err)
		}
		got, err = settings.Read(dir)
		if err != nil {
			t.Fatalf("%q: %v", branch, err)
		}
		if !got.Trunk.Set || got.TrunkBranch() != branch || got.TrunkRef() != "refs/heads/"+branch {
			t.Fatalf("%q: got %+v", branch, got.Trunk)
		}
		if !strings.Contains(got.StartupLine(), `trunk.branch="`+branch+`" `) {
			t.Fatalf("%q: startup line = %s", branch, got.StartupLine())
		}
		if _, err := settings.ReadWithoutLanding(dir, "findings"); err == nil || !strings.Contains(err.Error(), "trunk.branch") {
			t.Fatalf("%q: ReadWithoutLanding = %v, want trunk.branch refusal", branch, err)
		}
	}
}

func TestRollCommandAllowedWithNoPaths(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
	}{
		{name: "paths omitted", body: "[roll]\ncommand = 'run'\n"},
		{name: "paths empty", body: "[roll]\ncommand = 'run'\npaths = []\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := root(t)
			if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(tc.body), 0644); err != nil {
				t.Fatal(err)
			}
			got, err := settings.Read(dir)
			if err != nil {
				t.Fatalf("settings.Read(%q): %v", tc.body, err)
			}
			if got.Roll.Command != "run" || len(got.Roll.Paths) != 0 {
				t.Fatalf("roll = %+v, want command=\"run\" and empty paths", got.Roll)
			}
			line := got.StartupLine()
			for _, want := range []string{`roll.command="run"`, `roll.paths=[]`} {
				if !strings.Contains(line, want) {
					t.Fatalf("StartupLine missing %q: %s", want, line)
				}
			}
		})
	}
}

func TestDrainProfileSettingsAndStartupLine(t *testing.T) {
	dir := root(t)
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte("[drain]\nprofile = 'copilot-gemini_1'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	got, err := settings.Read(dir)
	if err != nil {
		t.Fatalf("settings.Read: %v", err)
	}
	if got.Drain.Profile != "copilot-gemini_1" {
		t.Fatalf("Drain.Profile = %q, want %q", got.Drain.Profile, "copilot-gemini_1")
	}
	line := got.StartupLine()
	if !strings.Contains(line, `drain.profile="copilot-gemini_1"`) {
		t.Fatalf("StartupLine missing drain.profile: %s", line)
	}

	dirUnset := root(t)
	unset, err := settings.Read(dirUnset)
	if err != nil {
		t.Fatalf("settings.Read(unset): %v", err)
	}
	if strings.Contains(unset.StartupLine(), "drain.profile") {
		t.Fatalf("StartupLine unexpectedly included drain.profile when unset: %s", unset.StartupLine())
	}
}

func TestDrainAllStartDefaultSettingsAndConflicts(t *testing.T) {
	dir := root(t)
	body := `[drain]
exit_when_drained = true
store = ".tillr/custom.db"
worktree_count = 12
worktree_disk_budget = 8589934592
max_concurrent_triage = 4
lane_root = ".tillr/custom-lanes/"
backoff_base = "2s"
fallback_poll = "15s"
no_notify = true
policy = "config/tillr/backend-policy.json"
run_bin = "custom-run"
item_bin = "custom-item"
brief_template = "config/tillr/brief.md"
gate = "my-gate"
land = "my-land"
verdict = "my-verdict"
replay = ""
heavy_gate = "my-heavy-gate"
rolling = ""
fixer_gate = "my-fixer-gate"
questions_cmd = "uvx custom"
questions_index = ".tillr/q.json"
`
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
	got, err := settings.Read(dir)
	if err != nil {
		t.Fatalf("settings.Read: %v", err)
	}
	if !got.Drain.ExitWhenDrainedSet || !got.Drain.ExitWhenDrained ||
		got.Drain.Store != ".tillr/custom.db" ||
		got.Drain.LaneRoot != ".tillr/custom-lanes" ||
		got.Drain.BackoffBase != "2s" ||
		got.Drain.FallbackPoll != "15s" ||
		!got.Drain.NoNotify ||
		got.Drain.Policy != "config/tillr/backend-policy.json" ||
		!got.Drain.ReplaySet || got.Drain.Replay != "" ||
		!got.Drain.RollingSet || got.Drain.Rolling != "" {
		t.Fatalf("unexpected Drain settings: %+v", got.Drain)
	}
	line := got.StartupLine()
	for _, want := range []string{
		`drain.exit_when_drained=true`,
		`drain.policy="config/tillr/backend-policy.json"`,
		`drain.lane_root=".tillr/custom-lanes"`,
		`drain.replay=""`,
		`drain.rolling=""`,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("StartupLine missing %q: %s", want, line)
		}
	}

	for _, tc := range []struct {
		name string
		toml string
		want string
	}{
		{"absolute policy", "[drain]\npolicy = '/etc/policy.json'\n", "drain.policy"},
		{"traversal policy", "[drain]\npolicy = '../policy.json'\n", "drain.policy"},
		{"git store", "[drain]\nstore = '.git/state.db'\n", "drain.store"},
		{"retired lanes", "[drain]\nlanes = 6\n", "drain.lanes"},
		{"bad backoff", "[drain]\nbackoff_base = 'soon'\n", "drain.backoff_base"},
		{"negative backoff", "[drain]\nbackoff_base = '-1s'\n", "drain.backoff_base"},
		{"empty run_bin", "[drain]\nrun_bin = ' '\n", "drain.run_bin"},
		{"worktrees vs drain", "[worktrees]\nmax_count = 4\n[drain]\nworktree_count = 5\n", "worktrees.max_count"},
		{"disk budget vs drain", "[worktrees]\ndisk_budget_bytes = 100\n[drain]\nworktree_disk_budget = 200\n", "worktrees.disk_budget_bytes"},
		{"brief vs drain", "[brief]\ntemplate = 'a.md'\n[drain]\nbrief_template = 'b.md'\n", "brief.template"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := root(t)
			if err := os.WriteFile(filepath.Join(d, ".tillr.toml"), []byte(tc.toml), 0644); err != nil {
				t.Fatal(err)
			}
			_, err := settings.Read(d)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("settings.Read = %v, want error naming %q", err, tc.want)
			}
		})
	}
}

func TestDrainProfiles(t *testing.T) {
	t.Run("ordered list and startup line", func(t *testing.T) {
		d := root(t)
		body := "[drain]\nprofiles = [\"claude-sub\", \"copilot-gemini\"]\n"
		if err := os.WriteFile(filepath.Join(d, ".tillr.toml"), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		got, err := settings.Read(d)
		if err != nil {
			t.Fatalf("settings.Read: %v", err)
		}
		if !got.Drain.ProfilesSet || len(got.Drain.Profiles) != 2 || got.Drain.Profiles[0] != "claude-sub" || got.Drain.Profiles[1] != "copilot-gemini" {
			t.Fatalf("unexpected Drain.Profiles: set=%v profiles=%v", got.Drain.ProfilesSet, got.Drain.Profiles)
		}
		line := got.StartupLine()
		if !strings.Contains(line, `drain.profiles=["claude-sub","copilot-gemini"]`) {
			t.Errorf("StartupLine missing drain.profiles: %s", line)
		}
		if strings.Contains(line, `drain.profile=`) {
			t.Errorf("StartupLine should not print singular drain.profile when profiles is set: %s", line)
		}
	})

	t.Run("singular profile preserved in startup line", func(t *testing.T) {
		d := root(t)
		body := "[drain]\nprofile = \"claude-sub\"\n"
		if err := os.WriteFile(filepath.Join(d, ".tillr.toml"), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		got, err := settings.Read(d)
		if err != nil {
			t.Fatalf("settings.Read: %v", err)
		}
		line := got.StartupLine()
		if !strings.Contains(line, `drain.profile="claude-sub"`) {
			t.Errorf("StartupLine missing drain.profile: %s", line)
		}
		if strings.Contains(line, `drain.profiles=`) {
			t.Errorf("StartupLine should not print drain.profiles when only profile is set: %s", line)
		}
	})

	for _, tc := range []struct {
		name string
		toml string
		want string
	}{
		{"both profile and profiles", "[drain]\nprofile = 'a'\nprofiles = ['a', 'b']\n", "drain.profile"},
		{"empty profiles", "[drain]\nprofiles = []\n", "drain.profiles"},
		{"non-array profiles", "[drain]\nprofiles = 'a'\n", "drain.profiles"},
		{"invalid name in profiles", "[drain]\nprofiles = ['a', 'BadName']\n", "drain.profiles"},
		{"duplicate name in profiles", "[drain]\nprofiles = ['a', 'b', 'a']\n", "duplicate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := root(t)
			if err := os.WriteFile(filepath.Join(d, ".tillr.toml"), []byte(tc.toml), 0644); err != nil {
				t.Fatal(err)
			}
			_, err := settings.Read(d)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("settings.Read = %v, want error naming %q", err, tc.want)
			}
		})
	}
}

func TestPushHoldWhileDisabled(t *testing.T) {
	for body, want := range map[string]bool{
		"":                                    false,
		"[push]\nwhat = 'after-post-gate'":    false,
		"[push]\nhold_while_disabled = false": false,
		"[push]\nhold_while_disabled = true":  true,
		"[push]\nwhat = 'after-post-gate'\nhold_while_disabled = true": true,
	} {
		dir := root(t)
		if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		got, err := settings.Read(dir)
		if err != nil || got.Push.HoldWhileDisabled != want {
			t.Fatalf("%q: hold = %v, %v; want %v", body, got.Push.HoldWhileDisabled, err, want)
		}
		if has := strings.Contains(got.StartupLine(), "push.hold_while_disabled=true"); has != want {
			t.Fatalf("%q: startup line %s names the hold = %v, want %v", body, got.StartupLine(), has, want)
		}
	}
	dir := root(t)
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte("[push]\nhold_while_disabled = 'yes'"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := settings.Read(dir); err == nil || !strings.Contains(err.Error(), "push.hold_while_disabled") || !strings.Contains(err.Error(), "boolean") {
		t.Fatalf("a string value: %v", err)
	}
}

func TestCITargetSettings(t *testing.T) {
	dir := root(t)
	got, err := settings.Read(dir)
	if err != nil {
		t.Fatalf("empty dir: %v", err)
	}
	if got.CI.Enabled() || len(got.CI.Targets) != 0 {
		t.Fatalf("expected CI off by default, got %+v", got.CI)
	}

	validTOML := `
[[ci.target]]
name = "trunk"
published_ref = "refs/tillr/published/origin/main"
command = ["bin/ci-watch-github", "--mode", "status"]
log_command = ["bin/ci-watch-github", "--mode", "log"]

[[ci.target]]
name = "pi-fork"
published_ref = "refs/published/patch/pi"
git_dir = ".forks/pi"
delivery_ref = "refs/heads/patch/pi"
command = ["bin/ci-watch-github", "--repo", "fork/pi"]
poll_interval_seconds = 15
probe_timeout_seconds = 10
registration_grace_seconds = 0
run_timeout_seconds = 1800
max_in_flight = 4
max_log_bytes = 65536
alert_on_no_run = true
alert_on_tip_cancelled = true
repair_priority = "express"
`
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(validTOML), 0644); err != nil {
		t.Fatal(err)
	}
	got, err = settings.Read(dir)
	if err != nil {
		t.Fatalf("valid ci.target TOML: %v", err)
	}
	want := settings.CI{
		Targets: []settings.CITarget{
			{
				Name:                     "trunk",
				PublishedRef:             "refs/tillr/published/origin/main",
				Command:                  []string{"bin/ci-watch-github", "--mode", "status"},
				LogCommand:               []string{"bin/ci-watch-github", "--mode", "log"},
				PollIntervalSeconds:      settings.DefaultCIPollIntervalSeconds,
				ProbeTimeoutSeconds:      settings.DefaultCIProbeTimeoutSeconds,
				RegistrationGraceSeconds: settings.DefaultCIRegistrationGraceSeconds,
				RunTimeoutSeconds:        settings.DefaultCIRunTimeoutSeconds,
				MaxInFlight:              settings.DefaultCIMaxInFlight,
				MaxLogBytes:              settings.DefaultCIMaxLogBytes,
			},
			{
				Name:                     "pi-fork",
				PublishedRef:             "refs/published/patch/pi",
				GitDir:                   ".forks/pi",
				DeliveryRef:              "refs/heads/patch/pi",
				Command:                  []string{"bin/ci-watch-github", "--repo", "fork/pi"},
				PollIntervalSeconds:      15,
				ProbeTimeoutSeconds:      10,
				RegistrationGraceSeconds: 0,
				RunTimeoutSeconds:        1800,
				MaxInFlight:              4,
				MaxLogBytes:              65536,
				AlertOnNoRun:             true,
				AlertOnTipCancelled:      true,
				RepairPriority:           "express",
			},
		},
	}
	if !reflect.DeepEqual(got.CI, want) {
		t.Fatalf("CI = %+v, want %+v", got.CI, want)
	}
	if got.CI.Targets[0].EffectiveRepairPriority() != "express" {
		t.Fatalf("trunk default EffectiveRepairPriority = %q, want express", got.CI.Targets[0].EffectiveRepairPriority())
	}
	if got.CI.Targets[1].EffectiveRepairPriority() != "express" {
		t.Fatalf("pi-fork explicit EffectiveRepairPriority = %q, want express", got.CI.Targets[1].EffectiveRepairPriority())
	}
	if (settings.CITarget{Name: "pi-fork"}).EffectiveRepairPriority() != "ordinary" {
		t.Fatalf("non-trunk default EffectiveRepairPriority = %q, want ordinary", (settings.CITarget{Name: "pi-fork"}).EffectiveRepairPriority())
	}
	if (settings.CITarget{Name: "trunk", RepairPriority: "ordinary"}).EffectiveRepairPriority() != "ordinary" {
		t.Fatalf("trunk explicit ordinary EffectiveRepairPriority = %q, want ordinary", (settings.CITarget{Name: "trunk", RepairPriority: "ordinary"}).EffectiveRepairPriority())
	}
	if !got.CI.Enabled() {
		t.Fatal("expected CI.Enabled() == true")
	}
	if !strings.Contains(got.StartupLine(), `ci.targets=["trunk","pi-fork"]`) {
		t.Fatalf("StartupLine missing ci.targets: %s", got.StartupLine())
	}

	invalidCases := []struct {
		name string
		toml string
		want string
	}{
		{
			name: "duplicate target name",
			toml: "[[ci.target]]\nname=\"trunk\"\npublished_ref=\"refs/a\"\ncommand=[\"x\"]\n[[ci.target]]\nname=\"trunk\"\npublished_ref=\"refs/b\"\ncommand=[\"y\"]\n",
			want: "duplicate target name",
		},
		{
			name: "empty name",
			toml: "[[ci.target]]\nname=\"\"\npublished_ref=\"refs/a\"\ncommand=[\"x\"]\n",
			want: "name",
		},
		{
			name: "missing name",
			toml: "[[ci.target]]\npublished_ref=\"refs/a\"\ncommand=[\"x\"]\n",
			want: "name",
		},
		{
			name: "empty published_ref",
			toml: "[[ci.target]]\nname=\"trunk\"\npublished_ref=\"  \"\ncommand=[\"x\"]\n",
			want: "published_ref",
		},
		{
			name: "empty command",
			toml: "[[ci.target]]\nname=\"trunk\"\npublished_ref=\"refs/a\"\ncommand=[]\n",
			want: "command",
		},
		{
			name: "missing command",
			toml: "[[ci.target]]\nname=\"trunk\"\npublished_ref=\"refs/a\"\n",
			want: "command",
		},
		{
			name: "unknown key in ci",
			toml: "[ci]\nunknown_key = true\n",
			want: "ci.unknown_key",
		},
		{
			name: "unknown key in ci.target",
			toml: "[[ci.target]]\nname=\"trunk\"\npublished_ref=\"refs/a\"\ncommand=[\"x\"]\nbogus=1\n",
			want: "bogus",
		},
		{
			name: "single table ci.target instead of array",
			toml: "[ci.target]\nname=\"trunk\"\npublished_ref=\"refs/a\"\ncommand=[\"x\"]\n",
			want: "[[ci.target]]",
		},
		{
			name: "invalid repair_priority",
			toml: "[[ci.target]]\nname=\"trunk\"\npublished_ref=\"refs/a\"\ncommand=[\"x\"]\nrepair_priority=\"urgent\"\n",
			want: "repair_priority",
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			d := root(t)
			if err := os.WriteFile(filepath.Join(d, ".tillr.toml"), []byte(tc.toml), 0644); err != nil {
				t.Fatal(err)
			}
			_, err := settings.Read(d)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("settings.Read = %v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestOutsideWorkSettings(t *testing.T) {
	t.Run("defaults when unset", func(t *testing.T) {
		d := root(t)
		got, err := settings.Read(d)
		if err != nil {
			t.Fatal(err)
		}
		want := settings.OutsideWorkSettings{
			MaxBlockChainDepth:    3,
			MaxBlockChainDepthSet: false,
		}
		if got.OutsideWork != want {
			t.Fatalf("OutsideWork defaults = %+v, want %+v", got.OutsideWork, want)
		}
	})

	t.Run("explicit max_block_chain_depth and set boolean", func(t *testing.T) {
		d := root(t)
		tomlBody := "[outside_work]\nmax_block_chain_depth = 5\n"
		if err := os.WriteFile(filepath.Join(d, ".tillr.toml"), []byte(tomlBody), 0644); err != nil {
			t.Fatal(err)
		}
		got, err := settings.Read(d)
		if err != nil {
			t.Fatal(err)
		}
		want := settings.OutsideWorkSettings{
			MaxBlockChainDepth:    5,
			MaxBlockChainDepthSet: true,
		}
		if got.OutsideWork != want {
			t.Fatalf("OutsideWork = %+v, want %+v", got.OutsideWork, want)
		}
	})

	invalid := []struct {
		name string
		toml string
		want string
	}{
		{"zero max_block_chain_depth", "[outside_work]\nmax_block_chain_depth = 0\n", "outside_work.max_block_chain_depth"},
		{"negative max_block_chain_depth", "[outside_work]\nmax_block_chain_depth = -2\n", "outside_work.max_block_chain_depth"},
		{"retired max_per_run", "[outside_work]\nmax_per_run = 3\n", "outside_work.max_per_run"},
		{"retired max_open", "[outside_work]\nmax_open = 3\n", "outside_work.max_open"},
		{"non-int max_block_chain_depth", "[outside_work]\nmax_block_chain_depth = 1.5\n", "outside_work.max_block_chain_depth"},
		{"unknown key", "[outside_work]\nunknown = 1\n", "outside_work.unknown"},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			d := root(t)
			if err := os.WriteFile(filepath.Join(d, ".tillr.toml"), []byte(tc.toml), 0644); err != nil {
				t.Fatal(err)
			}
			_, err := settings.Read(d)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("settings.Read = %v, want error containing %q", err, tc.want)
			}
		})
	}
}

func TestWorkingMethodsSettledDefaults(t *testing.T) {
	want := settings.WorkingMethods{
		File:             settings.DefaultWorkingMethodsFile,
		BriefScope:       settings.BriefScopeAll,
		WorkerActivation: settings.WorkingMethodActive,
		FailureDemotion:  settings.WorkingMethodSuspect,
	}
	if got := settings.DefaultWorkingMethods(); got != want {
		t.Fatalf("DefaultWorkingMethods() = %+v, want %+v", got, want)
	}
	d := root(t)
	got, err := settings.Read(d)
	if err != nil {
		t.Fatal(err)
	}
	if got.WorkingMethods != want {
		t.Fatalf("settings.Read(empty).WorkingMethods = %+v, want %+v", got.WorkingMethods, want)
	}
}

func TestContextDAGSettingRequiresBoolean(t *testing.T) {
	for _, value := range []string{"false", `"true"`} {
		t.Run(value, func(t *testing.T) {
			root := t.TempDir()
			if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("context_dag = "+value+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			cfg, err := settings.Read(root)
			if value == "false" {
				if err != nil || cfg.ContextDAG {
					t.Fatalf("context_dag = false: enabled=%t err=%v", cfg.ContextDAG, err)
				}
			} else if err == nil || !strings.Contains(err.Error(), "context_dag: expected a boolean") {
				t.Fatalf("context_dag = %s: expected a boolean error, got %v", value, err)
			}
		})
	}
}
