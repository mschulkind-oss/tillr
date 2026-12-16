package procgroup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScanRawKillSourceFlagsForbiddenCalls(t *testing.T) {
	cases := []struct {
		name string
		rel  string
		src  string
		want []string // rendered calls expected to be flagged, in order
	}{
		{
			name: "negative pid via syscall in production",
			rel:  "x/prod.go",
			src:  "package x\nimport \"syscall\"\nfunc f(pgid int) { _ = syscall.Kill(-pgid, syscall.SIGKILL) }\n",
			want: []string{"syscall.Kill(-pgid, syscall.SIGKILL)"},
		},
		{
			name: "zero pid with signal zero in production",
			rel:  "x/prod.go",
			src:  "package x\nimport \"syscall\"\nfunc f() { _ = syscall.Kill(0, 0) }\n",
			want: []string{"syscall.Kill(0, 0)"},
		},
		{
			name: "unix alias, parenthesized and multiline negative pid",
			rel:  "x/prod.go",
			src: "package x\nimport sys \"golang.org/x/sys/unix\"\nfunc f(pgid int) {\n" +
				"\t_ = sys.Kill(\n\t\t(-pgid),\n\t\tsys.SIGTERM,\n\t)\n}\n",
			want: []string{"sys.Kill((-pgid), sys.SIGTERM)"},
		},
		{
			name: "negative pid in test, even with os.Getpid elsewhere",
			rel:  "x/y_test.go",
			src: "package x\nimport (\n\t\"os\"\n\t\"syscall\"\n)\n" +
				"func f(p int) { _ = syscall.Kill(-p, 0); _ = syscall.Kill(os.Getpid(), syscall.SIGKILL) }\n",
			want: []string{"syscall.Kill(-p, 0)"},
		},
		{
			name: "unguarded positive pid with signal in test",
			rel:  "x/y_test.go",
			src:  "package x\nimport \"syscall\"\nfunc f(pid int) { _ = syscall.Kill(pid, syscall.SIGKILL) }\n",
			want: []string{"syscall.Kill(pid, syscall.SIGKILL)"},
		},
		{
			name: "unix.Kill unguarded positive pid in test",
			rel:  "x/y_test.go",
			src:  "package x\nimport \"golang.org/x/sys/unix\"\nfunc f(pid int) { _ = unix.Kill(pid, unix.SIGTERM) }\n",
			want: []string{"unix.Kill(pid, unix.SIGTERM)"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := scanRawKillSource(tc.rel, []byte(tc.src))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("findings = %v, want %d", got, len(tc.want))
			}
			for i, f := range got {
				if f.Call != tc.want[i] {
					t.Errorf("finding %d call = %q, want %q", i, f.Call, tc.want[i])
				}
				if f.Replacement == "" || f.Line == 0 || f.Path != tc.rel {
					t.Errorf("finding %d lacks location or replacement: %+v", i, f)
				}
			}
		})
	}
}

func TestScanRawKillSourceAllowsPermittedCalls(t *testing.T) {
	cases := []struct {
		name string
		rel  string
		src  string
	}{
		{
			name: "positive pid in production",
			rel:  "x/prod.go",
			src:  "package x\nimport \"syscall\"\nfunc f(pid int) { _ = syscall.Kill(pid, syscall.SIGTERM) }\n",
		},
		{
			name: "zero signal probe on positive pid in test",
			rel:  "x/y_test.go",
			src:  "package x\nimport \"syscall\"\nfunc f(pid int) error { return syscall.Kill(pid, 0) }\n",
		},
		{
			name: "syscall.Signal(0) probe in test",
			rel:  "x/y_test.go",
			src:  "package x\nimport \"syscall\"\nfunc f(pid int) error { return syscall.Kill(pid, syscall.Signal(0)) }\n",
		},
		{
			name: "self crash injection in test",
			rel:  "x/y_test.go",
			src:  "package x\nimport (\n\t\"os\"\n\t\"syscall\"\n)\nfunc f() { _ = syscall.Kill(os.Getpid(), syscall.SIGKILL) }\n",
		},
		{
			name: "file without a kill import",
			rel:  "x/none.go",
			src:  "package x\nfunc Kill(a, b int) int { return a + b }\nfunc f() { _ = Kill(-1, 0) }\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := scanRawKillSource(tc.rel, []byte(tc.src))
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != 0 {
				t.Fatalf("permitted call flagged: %v", got)
			}
		})
	}
}

func TestScanRawKillSourceFailsOnParseError(t *testing.T) {
	if _, err := scanRawKillSource("x/broken.go", []byte("package x\nfunc (")); err == nil {
		t.Fatal("want a parse error, not a silent skip")
	}
}

func TestScanRawKillsWalksTreeAndSkipsExemptPackages(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) {
		t.Helper()
		path := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	bad := "package x\nimport \"syscall\"\nfunc f(pgid int) { _ = syscall.Kill(-pgid, syscall.SIGKILL) }\n"
	write("tillr-run/run/bad.go", bad)
	write("tillr-run/run/bad_test.go", strings.Replace(bad, "package x", "package run", 1))
	write("tillr/procgroup/inside.go", bad)
	write("tillr/proctest/inside.go", bad)
	write("tillr-run/testdata/skipped.go", bad)

	got, err := ScanRawKills(root)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range got {
		paths = append(paths, f.Path)
	}
	want := []string{"tillr-run/run/bad.go", "tillr-run/run/bad_test.go"}
	if strings.Join(paths, ",") != strings.Join(want, ",") {
		t.Fatalf("paths = %v, want %v", paths, want)
	}
}
