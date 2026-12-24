package settings

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func writeRegeneratorSettings(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

func readRegenerators(t *testing.T, body string) Settings {
	t.Helper()
	cfg, err := Read(writeRegeneratorSettings(t, body))
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return cfg
}

const twoRegenerators = `
[[land.regenerators]]
id = "pack-sync"
command = ["just", "pack-sync"]
derived_paths = ["yolo-packs/tillr/**"]
timeout = "10m"

[[land.regenerators]]
id = "statemap"
command = ["statemap", "gen", "tools/tillr-land/schema/landing.sm"]
derived_paths = ["tools/tillr-land/schema/zz_generated_*.go", "docs/generated/tillr-land/*.md"]
timeout = "2m"
`

func TestRegeneratorsDefaultToEmpty(t *testing.T) {
	t.Parallel()
	missing, err := Read(t.TempDir())
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	for name, cfg := range map[string]Settings{
		"no file":     missing,
		"no table":    readRegenerators(t, "[trunk]\nbranch = \"main\"\n"),
		"empty table": readRegenerators(t, "[land]\n"),
		"empty array": readRegenerators(t, "[land]\nregenerators = []\n"),
	} {
		if len(cfg.Land.Regenerators) != 0 || len(cfg.Land.DerivedPaths()) != 0 {
			t.Errorf("%s: Land = %+v, want no regenerators", name, cfg.Land)
		}
		if got, want := cfg.Land.Revision(), (Land{}).Revision(); got != want {
			t.Errorf("%s: Revision = %q, want the empty revision %q", name, got, want)
		}
		if strings.Contains(cfg.StartupLine(), "land.regenerators") {
			t.Errorf("%s: StartupLine names an empty regenerator list", name)
		}
	}
}

func TestRegeneratorsParseInDeclaredOrder(t *testing.T) {
	t.Parallel()
	cfg := readRegenerators(t, twoRegenerators)
	want := []Regenerator{
		{
			ID:           "pack-sync",
			Command:      []string{"just", "pack-sync"},
			DerivedPaths: []string{"yolo-packs/tillr/**"},
			Timeout:      10 * time.Minute,
		},
		{
			ID:           "statemap",
			Command:      []string{"statemap", "gen", "tools/tillr-land/schema/landing.sm"},
			DerivedPaths: []string{"docs/generated/tillr-land/*.md", "tools/tillr-land/schema/zz_generated_*.go"},
			Timeout:      2 * time.Minute,
		},
	}
	if !reflect.DeepEqual(cfg.Land.Regenerators, want) {
		t.Fatalf("Regenerators = %+v, want %+v", cfg.Land.Regenerators, want)
	}
	wantPaths := []string{"docs/generated/tillr-land/*.md", "tools/tillr-land/schema/zz_generated_*.go", "yolo-packs/tillr/**"}
	if got := cfg.Land.DerivedPaths(); !reflect.DeepEqual(got, wantPaths) {
		t.Fatalf("DerivedPaths = %v, want %v", got, wantPaths)
	}
	if line := cfg.StartupLine(); !strings.Contains(line, ` land.regenerators=["pack-sync","statemap"]`) {
		t.Fatalf("StartupLine = %q, want the ordered regenerator ids", line)
	}
}

func TestRegeneratorsRejectInvalidValues(t *testing.T) {
	t.Parallel()
	entry := func(id, command, derived, timeout string) string {
		return "[[land.regenerators]]\nid = " + id + "\ncommand = " + command + "\nderived_paths = " + derived + "\ntimeout = " + timeout + "\n"
	}
	derived := func(value string) string { return entry(`"a"`, `["gen"]`, value, `"1m"`) }
	command := func(value string) string { return entry(`"a"`, value, `["out/**"]`, `"1m"`) }
	timeout := func(value string) string { return entry(`"a"`, `["gen"]`, `["out/**"]`, value) }
	cases := map[string]struct{ body, want string }{
		"unknown land key":         {"[land]\nbogus = 1\n", "land.bogus: expected a known land key"},
		"land not a table":         {"land = 1\n", "land: expected a table"},
		"regenerators not a list":  {"[land.regenerators]\nid = \"a\"\n", "land.regenerators: expected an array of tables"},
		"entry not a table":        {"[land]\nregenerators = [\"just pack-sync\"]\n", "land.regenerators[0]: expected a table"},
		"unknown entry key":        {derived(`["out/**"]`) + "shell = true\n", "land.regenerators[0].shell: expected a known regenerator key"},
		"duplicate id":             {derived(`["out/**"]`) + entry(`"a"`, `["gen"]`, `["other/**"]`, `"1m"`), `land.regenerators[1].id="a": duplicate`},
		"missing id":               {"[[land.regenerators]]\ncommand = [\"gen\"]\nderived_paths = [\"out/**\"]\ntimeout = \"1m\"\n", "land.regenerators[0].id: expected"},
		"empty id":                 {entry(`""`, `["gen"]`, `["out/**"]`, `"1m"`), "land.regenerators[0].id"},
		"id with spaces":           {entry(`"pack sync"`, `["gen"]`, `["out/**"]`, `"1m"`), "land.regenerators[0].id"},
		"missing command":          {"[[land.regenerators]]\nid = \"a\"\nderived_paths = [\"out/**\"]\ntimeout = \"1m\"\n", "land.regenerators[0].command: expected"},
		"empty argv":               {command(`[]`), "land.regenerators[0].command: expected a nonempty argv array"},
		"blank program":            {command(`[" "]`), "land.regenerators[0].command"},
		"non-string argument":      {command(`["gen", 1]`), "land.regenerators[0].command"},
		"shell string":             {command(`"just pack-sync"`), "land.regenerators[0].command: expected an array of strings"},
		"shell string in argv":     {command(`["just pack-sync"]`), "land.regenerators[0].command"},
		"shell with -c":            {command(`["bash", "-c", "just pack-sync"]`), "land.regenerators[0].command"},
		"missing derived paths":    {"[[land.regenerators]]\nid = \"a\"\ncommand = [\"gen\"]\ntimeout = \"1m\"\n", "land.regenerators[0].derived_paths: expected"},
		"derived paths not a list": {derived(`"out/**"`), "land.regenerators[0].derived_paths: expected"},
		"no derived paths":         {derived(`[]`), "land.regenerators[0].derived_paths: expected"},
		"non-string derived path":  {derived(`[1]`), "land.regenerators[0].derived_paths[0]"},
		"empty derived path":       {derived(`["out/**", ""]`), "land.regenerators[0].derived_paths[1]"},
		"absolute derived path":    {derived(`["/etc/**"]`), "land.regenerators[0].derived_paths[0]"},
		"escaping derived path":    {derived(`["../out/**"]`), "land.regenerators[0].derived_paths[0]"},
		"inner escape":             {derived(`["out/../../x"]`), "land.regenerators[0].derived_paths[0]"},
		"root as dot":              {derived(`["."]`), "land.regenerators[0].derived_paths[0]"},
		"root as globstar":         {derived(`["**"]`), "land.regenerators[0].derived_paths[0]"},
		"root as star globstar":    {derived(`["./*/**"]`), "land.regenerators[0].derived_paths[0]"},
		"git directory":            {derived(`[".git/hooks/**"]`), "land.regenerators[0].derived_paths[0]"},
		"malformed glob":           {derived(`["out/[a"]`), "land.regenerators[0].derived_paths[0]"},
		"overlapping entries":      {derived(`["out/**"]`) + entry(`"b"`, `["gen"]`, `["out/b/*.go"]`, `"1m"`), `land.regenerators[1].derived_paths: "out/b/*.go" overlaps "out/**" of regenerator "a"`},
		"missing timeout":          {"[[land.regenerators]]\nid = \"a\"\ncommand = [\"gen\"]\nderived_paths = [\"out/**\"]\n", "land.regenerators[0].timeout: expected"},
		"zero timeout":             {timeout(`"0s"`), "land.regenerators[0].timeout"},
		"negative timeout":         {timeout(`"-1m"`), "land.regenerators[0].timeout"},
		"malformed timeout":        {timeout(`"soon"`), "land.regenerators[0].timeout"},
		"integer timeout":          {timeout(`60`), "land.regenerators[0].timeout"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := Read(writeRegeneratorSettings(t, tc.body))
			if err == nil {
				t.Fatalf("Read succeeded, want error containing %q", tc.want)
			}
			if !strings.Contains(err.Error(), ".tillr.toml: "+tc.want) {
				t.Fatalf("error = %v, want containing %q", err, ".tillr.toml: "+tc.want)
			}
		})
	}
}

func TestRegeneratorsRejectDerivedPathThroughExternalSymlink(t *testing.T) {
	t.Parallel()
	body := func(pattern string) string {
		return "[[land.regenerators]]\nid = \"a\"\ncommand = [\"gen\"]\nderived_paths = [\"" + pattern + "\"]\ntimeout = \"1m\"\n"
	}
	for name, tc := range map[string]struct {
		target  string // relative to the repository root unless absolute
		pattern string
		refused bool
	}{
		"external directory": {t.TempDir(), "link/**", true},
		"external exact":     {t.TempDir(), "link", true},
		"dangling":           {"missing", "link/**", true},
		"inside repository":  {"real", "link/**", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := writeRegeneratorSettings(t, body(tc.pattern))
			if err := os.Mkdir(filepath.Join(dir, "real"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(tc.target, filepath.Join(dir, "link")); err != nil {
				t.Fatal(err)
			}
			_, err := Read(dir)
			if !tc.refused {
				if err != nil {
					t.Fatalf("Read: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "land.regenerators[0].derived_paths[0]") {
				t.Fatalf("error = %v, want the derived path refused", err)
			}
		})
	}
}

func TestRegeneratorRevisionIsStableAcrossEquivalentSpellings(t *testing.T) {
	t.Parallel()
	base := readRegenerators(t, twoRegenerators)
	equivalent := readRegenerators(t, `
[trunk]
branch = "main"

[land]
regenerators = [
  { timeout = "600s", derived_paths = ["./yolo-packs/tillr/", "yolo-packs//tillr/**"], command = ["just", "pack-sync"], id = "pack-sync" },
  { timeout = "120s", derived_paths = ["docs/generated/tillr-land/*.md", "tools/tillr-land/schema/zz_generated_*.go"], command = ["statemap", "gen", "tools/tillr-land/schema/landing.sm"], id = "statemap" },
]
`)
	if !reflect.DeepEqual(base.Land, equivalent.Land) {
		t.Fatalf("Land differs:\n%+v\n%+v", base.Land, equivalent.Land)
	}
	if base.Land.Revision() != equivalent.Land.Revision() {
		t.Fatalf("Revision differs for equivalent settings: %q, %q", base.Land.Revision(), equivalent.Land.Revision())
	}

	seen := map[string]string{base.Land.Revision(): "base", (Land{}).Revision(): "empty"}
	for name, edit := range map[string]func(*Land){
		"id":            func(l *Land) { l.Regenerators[0].ID = "other" },
		"argv split":    func(l *Land) { l.Regenerators[0].Command = []string{"just pack-sync"} },
		"derived paths": func(l *Land) { l.Regenerators[0].DerivedPaths = []string{"yolo-packs/**"} },
		"timeout":       func(l *Land) { l.Regenerators[0].Timeout++ },
		"order":         func(l *Land) { r := l.Regenerators; r[0], r[1] = r[1], r[0] },
	} {
		land := readRegenerators(t, twoRegenerators).Land
		edit(&land)
		rev := land.Revision()
		if other, dup := seen[rev]; dup {
			t.Errorf("changing %s kept the revision of %s", name, other)
		}
		seen[rev] = name
	}
}
