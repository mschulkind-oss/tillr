package settings

import (
	"strings"
	"testing"
)

func TestMechanicSettingsDefaultsWhenAbsent(t *testing.T) {
	s, err := Read(writeReviewSettings(t, "[prose]\nrewrite = true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if s.Mechanic != DefaultMechanicSettings() {
		t.Fatalf("mechanic = %+v", s.Mechanic)
	}
	if want := "mechanic={refusals:5,causes:4,unproved_landings:10,mechanic_limit:3,max_concurrent:1}"; !strings.Contains(s.StartupLine(), want) {
		t.Fatalf("StartupLine missing %s: %s", want, s.StartupLine())
	}
}

func TestMechanicSettingsReadsTable(t *testing.T) {
	s, err := Read(writeReviewSettings(t, "[mechanic]\nnon_converging_refusals = 6\ndistinct_failing_causes = 2\nunproved_trunk_landings = 7\nmechanic_refusal_limit = 2\nmax_concurrent = 3\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := MechanicSettings{6, 2, 7, 2, 3}
	if s.Mechanic != want {
		t.Fatalf("mechanic = %+v", s.Mechanic)
	}
	if line := "mechanic={refusals:6,causes:2,unproved_landings:7,mechanic_limit:2,max_concurrent:3}"; !strings.Contains(s.StartupLine(), line) {
		t.Fatal(s.StartupLine())
	}
}

func TestMechanicSettingsRefusesInvalid(t *testing.T) {
	for _, body := range []string{
		"[mechanic]\nnon_converging_refusals = 0\n",
		"[mechanic]\nunproved_trunk_landings = -1\n",
		"[mechanic]\nmechanic_refusal_limit = 0\n",
		"[mechanic]\nmax_concurrent = 0\n",
		"[mechanic]\ndistinct_failing_causes = 1\n",
		"[mechanic]\nmax_concurrent = \"1\"\n",
		"[mechanic]\nbogus = 1\n",
	} {
		if _, err := Read(writeReviewSettings(t, body)); err == nil || !strings.Contains(err.Error(), "mechanic") {
			t.Errorf("%q: err = %v", body, err)
		}
	}
}

func TestMechanicSettingsNotReadFromChecksDirRead(t *testing.T) {
	dir := writeReviewSettings(t, "[mechanic]\nmax_concurrent = 0\n[gate]\nchecks_dir = \"x\"\n")
	got, err := ReadChecksDir(dir)
	if err != nil || got != "x" {
		t.Fatalf("ReadChecksDir = %q, %v", got, err)
	}
}
