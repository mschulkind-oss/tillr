package workflow

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// noListFS hides directory listing, so a parent directory cannot be checked.
type noListFS struct{ fsys fs.FS }

type noListFile struct{ fs.File }

func (n noListFS) Open(name string) (fs.File, error) {
	f, err := n.fsys.Open(name)
	if err != nil {
		return nil, err
	}
	return noListFile{f}, nil
}

// writeLayerTestFile creates dir/rel with content, creating parent directories.
func writeLayerTestFile(t *testing.T, dir, rel, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func symlinkLayerTest(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

// layerVariants returns the same directory as a Root layer and as an os.DirFS layer.
func layerVariants(dir string) map[string]Layer {
	return map[string]Layer{
		"root": {Name: "pack", Root: dir},
		"fs":   {Name: "pack", FS: os.DirFS(dir)},
	}
}

func checkLayerErr(t *testing.T, err error, wantErr error) {
	t.Helper()
	switch {
	case wantErr == nil && err != nil:
		t.Fatalf("unexpected error: %v", err)
	case wantErr != nil && err == nil:
		t.Fatalf("want error matching %v, got nil", wantErr)
	case wantErr != nil && !errors.Is(err, wantErr):
		t.Fatalf("want error matching %v, got %v", wantErr, err)
	}
}

func TestReadLayerFileRootAndFS(t *testing.T) {
	tests := []struct {
		name    string
		setup   func(t *testing.T, dir, outside string)
		rel     string
		want    string
		wantErr error
	}{
		{
			name:  "regular nested file",
			setup: func(t *testing.T, dir, _ string) { writeLayerTestFile(t, dir, "assets/prompts/a.md", "hello") },
			rel:   "assets/prompts/a.md",
			want:  "hello",
		},
		{
			name:    "missing file",
			setup:   func(t *testing.T, dir, _ string) { writeLayerTestFile(t, dir, "assets/other.md", "x") },
			rel:     "assets/none.md",
			wantErr: fs.ErrNotExist,
		},
		{
			name:    "missing parent directory",
			setup:   func(t *testing.T, dir, _ string) {},
			rel:     "assets/none/a.md",
			wantErr: fs.ErrNotExist,
		},
		{
			name: "final symlink pointing outside",
			setup: func(t *testing.T, dir, outside string) {
				writeLayerTestFile(t, outside, "secret.md", "secret")
				symlinkLayerTest(t, filepath.Join(outside, "secret.md"), filepath.Join(dir, "assets/x.md"))
			},
			rel:     "assets/x.md",
			wantErr: errLayerEscape,
		},
		{
			name: "symlinked parent outside with the file present there",
			setup: func(t *testing.T, dir, outside string) {
				writeLayerTestFile(t, outside, "x.md", "secret")
				symlinkLayerTest(t, outside, filepath.Join(dir, "assets"))
			},
			rel:     "assets/x.md",
			wantErr: errLayerEscape,
		},
		{
			name: "symlinked parent outside with the file absent there",
			setup: func(t *testing.T, dir, outside string) {
				symlinkLayerTest(t, outside, filepath.Join(dir, "assets"))
			},
			rel:     "assets/x.md",
			wantErr: errLayerEscape,
		},
		{
			name: "dangling symlink",
			setup: func(t *testing.T, dir, outside string) {
				symlinkLayerTest(t, filepath.Join(outside, "missing.md"), filepath.Join(dir, "assets/x.md"))
			},
			rel:     "assets/x.md",
			wantErr: errLayerEscape,
		},
		{
			name: "directory in place of the file",
			setup: func(t *testing.T, dir, _ string) {
				if err := os.MkdirAll(filepath.Join(dir, "assets/x.md"), 0o755); err != nil {
					t.Fatal(err)
				}
			},
			rel:     "assets/x.md",
			wantErr: errLayerEscape,
		},
		{
			name:    "parent climbs out",
			setup:   func(t *testing.T, dir, _ string) {},
			rel:     "../secret.md",
			wantErr: errLayerEscape,
		},
		{
			name:    "absolute path",
			setup:   func(t *testing.T, dir, _ string) {},
			rel:     "/etc/passwd",
			wantErr: errLayerEscape,
		},
		{
			name:    "dot path",
			setup:   func(t *testing.T, dir, _ string) {},
			rel:     ".",
			wantErr: errLayerEscape,
		},
	}
	for _, tt := range tests {
		for variant := range layerVariants("") {
			t.Run(tt.name+"/"+variant, func(t *testing.T) {
				dir := t.TempDir()
				outside := t.TempDir()
				tt.setup(t, dir, outside)
				layer := layerVariants(dir)[variant]
				raw, resolved, err := readLayerFile(layer, tt.rel)
				checkLayerErr(t, err, tt.wantErr)
				if tt.wantErr == nil {
					if string(raw) != tt.want {
						t.Fatalf("content = %q, want %q", raw, tt.want)
					}
					if resolved == "" {
						t.Fatal("resolved path is empty")
					}
				}
			})
		}
	}
}

// An inside symlink is followed for a Root layer and refused for an fs.FS layer.
func TestReadLayerFileInsideSymlink(t *testing.T) {
	dir := t.TempDir()
	writeLayerTestFile(t, dir, "assets/real/x.md", "inside")
	symlinkLayerTest(t, filepath.Join(dir, "assets/real"), filepath.Join(dir, "assets/alias"))
	symlinkLayerTest(t, filepath.Join(dir, "assets/real/x.md"), filepath.Join(dir, "assets/y.md"))

	for _, rel := range []string{"assets/alias/x.md", "assets/y.md"} {
		raw, resolved, err := readLayerFile(Layer{Name: "pack", Root: dir}, rel)
		if err != nil {
			t.Fatalf("Root %s: unexpected error: %v", rel, err)
		}
		if string(raw) != "inside" || !strings.HasSuffix(resolved, filepath.Join("assets", "real", "x.md")) {
			t.Fatalf("Root %s: content=%q resolved=%q", rel, raw, resolved)
		}
		_, _, err = readLayerFile(Layer{Name: "pack", FS: os.DirFS(dir)}, rel)
		checkLayerErr(t, err, errLayerEscape)
	}
}

func TestReadLayerFileFSCannotListIsRefused(t *testing.T) {
	dir := t.TempDir()
	writeLayerTestFile(t, dir, "assets/x.md", "x")
	_, _, err := readLayerFile(Layer{Name: "pack", FS: noListFS{os.DirFS(dir)}}, "assets/x.md")
	checkLayerErr(t, err, errLayerEscape)
}

func TestReadLayerFileMapFSAndResolvedName(t *testing.T) {
	mapFS := fstest.MapFS{"assets/x.md": {Data: []byte("map")}}
	raw, resolved, err := readLayerFile(Layer{Name: "pack", FS: mapFS}, "assets/x.md")
	if err != nil || string(raw) != "map" || resolved != "pack:assets/x.md" {
		t.Fatalf("MapFS read: raw=%q resolved=%q err=%v", raw, resolved, err)
	}
	raw, resolved, err = readLayerFile(Layer{FS: mapFS}, "assets/x.md")
	if err != nil || string(raw) != "map" || resolved != "assets/x.md" {
		t.Fatalf("unnamed MapFS read: raw=%q resolved=%q err=%v", raw, resolved, err)
	}
}

func TestReadLayerFileWithoutFSOrRootIsConfigurationError(t *testing.T) {
	_, _, err := readLayerFile(Layer{Name: "empty"}, "assets/x.md")
	if err == nil {
		t.Fatal("expected a configuration error")
	}
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errLayerEscape) {
		t.Fatalf("configuration error must not look like missing or escape: %v", err)
	}
}
