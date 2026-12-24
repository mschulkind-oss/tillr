package settings_test

import (
	"github.com/mschulkind-oss/tillr/settings"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestExpressLaneSettings(t *testing.T) {
	for _, value := range []string{"0", "2", "-1", "true", "1.5", `"2"`} {
		t.Run(value, func(t *testing.T) {
			dir := root(t)
			if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte("[lanes]\nexpress = "+value+"\n"), 0644); err != nil {
				t.Fatal(err)
			}
			s, err := settings.Read(dir)
			valid := value == "0" || value == "2"
			if valid && err != nil {
				t.Fatal(err)
			}
			if !valid && err == nil {
				t.Fatal("invalid lane count accepted")
			}
			if valid && !strings.Contains(s.StartupLine(), "lanes.express="+value) {
				t.Fatal(s.StartupLine())
			}
			if valid && !s.Lanes.ExpressSet {
				t.Fatal("Lanes.ExpressSet = false for an explicit express count")
			}
		})
	}
}

func TestLaneProtectedPathsSettings(t *testing.T) {
	t.Run("absent leaves ProtectedPaths empty and omits StartupLine token", func(t *testing.T) {
		dir := root(t)
		s, err := settings.Read(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(s.Lanes.ProtectedPaths) != 0 {
			t.Fatalf("ProtectedPaths = %v, want empty", s.Lanes.ProtectedPaths)
		}
		if strings.Contains(s.StartupLine(), "lanes.protected_paths=") {
			t.Fatalf("unset protected_paths rendered in StartupLine: %s", s.StartupLine())
		}
		got, err := settings.ReadLaneProtectedPaths(dir)
		if err != nil || len(got) != 0 {
			t.Fatalf("ReadLaneProtectedPaths = %v, %v; want nil, nil", got, err)
		}
	})

	t.Run("accepts empty array and mixed absolute tilde and relative paths", func(t *testing.T) {
		dir := root(t)
		if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte("[lanes]\nprotected_paths = []\n"), 0644); err != nil {
			t.Fatal(err)
		}
		s, err := settings.Read(dir)
		if err != nil || len(s.Lanes.ProtectedPaths) != 0 {
			t.Fatalf("empty protected_paths: %v, %v", s.Lanes.ProtectedPaths, err)
		}

		body := "[lanes]\nexpress = 2\nprotected_paths = [\"~/.local/bin\", \"/usr/local/bin\", \"../shared/bin\", \"~\"]\n"
		if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(body), 0644); err != nil {
			t.Fatal(err)
		}
		s, err = settings.Read(dir)
		if err != nil {
			t.Fatal(err)
		}
		want := `lanes.protected_paths=["~/.local/bin","/usr/local/bin","../shared/bin","~"]`
		if !strings.Contains(s.StartupLine(), want) {
			t.Fatalf("StartupLine = %s, missing %s", s.StartupLine(), want)
		}
		got, err := settings.ReadLaneProtectedPaths(dir)
		if err != nil || len(got) != 4 || got[0] != "~/.local/bin" || got[2] != "../shared/bin" {
			t.Fatalf("ReadLaneProtectedPaths = %v, %v", got, err)
		}
	})

	t.Run("ReadLaneProtectedPaths ignores unrelated unknown tables", func(t *testing.T) {
		got, err := settings.ParseLaneProtectedPaths(".tillr.toml", []byte("[future_table]\nflag = true\n[lanes]\nprotected_paths = [\"/opt/shared/bin\"]\n"))
		if err != nil || len(got) != 1 || got[0] != "/opt/shared/bin" {
			t.Fatalf("ParseLaneProtectedPaths = %v, %v", got, err)
		}
	})

	for _, tc := range []struct {
		name string
		toml string
		want string
	}{
		{"scalar string", "[lanes]\nprotected_paths = \"/usr/local/bin\"\n", "lanes.protected_paths"},
		{"integer element", "[lanes]\nprotected_paths = [1]\n", "lanes.protected_paths"},
		{"empty element", "[lanes]\nprotected_paths = [\"\"]\n", "lanes.protected_paths"},
		{"whitespace element", "[lanes]\nprotected_paths = [\"   \"]\n", "lanes.protected_paths"},
		{"newline in element", "[lanes]\nprotected_paths = [\"/opt/a\\n/opt/b\"]\n", "lanes.protected_paths"},
		{"wildcard glob", "[lanes]\nprotected_paths = [\"~/.local/bin/*\"]\n", "lanes.protected_paths"},
		{"other user tilde", "[lanes]\nprotected_paths = [\"~other/bin\"]\n", "lanes.protected_paths"},
		{"lanes not a table", "lanes = \"bad\"\n", "lanes: expected a table"},
		{"unknown lanes key", "[lanes]\nextra = true\n", "a known lanes key (express, protected_paths, env, whole_suite_test_ceiling or whole_suite_modules)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := root(t)
			if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(tc.toml), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := settings.Read(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Read(%s): got %v, want substring %q", tc.name, err, tc.want)
			}
			if tc.name != "unknown lanes key" {
				if _, err := settings.ReadLaneProtectedPaths(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("ReadLaneProtectedPaths(%s): got %v, want substring %q", tc.name, err, tc.want)
				}
			}
		})
	}
}
