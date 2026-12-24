package settings_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/settings"
)

func TestLaneWholeSuiteSettings(t *testing.T) {
	t.Run("absent leaves the whole-suite configuration unset", func(t *testing.T) {
		dir := root(t)
		got, err := settings.ReadLaneWholeSuite(dir)
		if err != nil || !reflect.DeepEqual(got, settings.LaneWholeSuite{}) {
			t.Fatalf("ReadLaneWholeSuite = %+v, %v; want zero, nil", got, err)
		}
	})

	t.Run("declared ceiling and modules are read and reach Settings", func(t *testing.T) {
		dir := root(t)
		toml := "[lanes]\nwhole_suite_test_ceiling = 40\nwhole_suite_modules = [\"tools/small\", \"tools/other\"]\n"
		if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(toml), 0644); err != nil {
			t.Fatal(err)
		}
		got, err := settings.ReadLaneWholeSuite(dir)
		want := settings.LaneWholeSuite{TestCeiling: 40, Modules: []string{"tools/small", "tools/other"}}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("ReadLaneWholeSuite = %+v, %v; want %+v", got, err, want)
		}
		s, err := settings.Read(dir)
		if err != nil {
			t.Fatal(err)
		}
		if s.Lanes.WholeSuiteTestCeiling != 40 || !reflect.DeepEqual(s.Lanes.WholeSuiteModules, want.Modules) {
			t.Fatalf("Settings.Lanes = %+v", s.Lanes)
		}
	})

	t.Run("module at the repository root is accepted", func(t *testing.T) {
		dir := root(t)
		if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte("[lanes]\nwhole_suite_modules = [\".\"]\n"), 0644); err != nil {
			t.Fatal(err)
		}
		got, err := settings.ReadLaneWholeSuite(dir)
		if err != nil || !reflect.DeepEqual(got.Modules, []string{"."}) {
			t.Fatalf("ReadLaneWholeSuite = %+v, %v; want modules [.]", got, err)
		}
		s, err := settings.Read(dir)
		if err != nil || !reflect.DeepEqual(s.Lanes.WholeSuiteModules, []string{"."}) {
			t.Fatalf("Settings.Lanes = %+v, %v; want modules [.]", s.Lanes, err)
		}
	})

	for _, tc := range []struct{ name, body, want string }{
		{"zero ceiling", "whole_suite_test_ceiling = 0", "lanes.whole_suite_test_ceiling: expected a positive integer"},
		{"string ceiling", "whole_suite_test_ceiling = \"25\"", "lanes.whole_suite_test_ceiling: expected a positive integer"},
		{"module wildcard", "whole_suite_modules = [\"tools/*\"]", "lanes.whole_suite_modules: expected"},
		{"module escapes repo", "whole_suite_modules = [\"../outside\"]", "lanes.whole_suite_modules: expected"},
		{"module with space", "whole_suite_modules = [\"tools/a b\"]", "lanes.whole_suite_modules: expected"},
		{"modules not array", "whole_suite_modules = \"tools/mod\"", "lanes.whole_suite_modules: expected"},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			dir := root(t)
			if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte("[lanes]\n"+tc.body+"\n"), 0644); err != nil {
				t.Fatal(err)
			}
			if _, err := settings.ReadLaneWholeSuite(dir); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("ReadLaneWholeSuite: got %v, want substring %q", err, tc.want)
			}
			if _, err := settings.Read(dir); err == nil {
				t.Fatal("Settings.Read accepted an invalid whole-suite value")
			}
		})
	}
}
