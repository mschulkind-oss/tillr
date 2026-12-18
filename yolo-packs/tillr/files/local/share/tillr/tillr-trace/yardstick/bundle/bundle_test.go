package bundle_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-trace/yardstick/bundle"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	must(t, err)
	return data
}

func source(t *testing.T) (string, map[string]string) {
	t.Helper()
	dir := t.TempDir()
	must(t, os.Mkdir(filepath.Join(dir, "examples"), 0755))
	paths := []string{"README.md", "case.schema.json", "result.schema.json", "metrics.json"}
	for _, name := range []string{"savings", "regression", "incomplete", "retry", "fault", "identical", "recovery", "partial"} {
		for _, suffix := range []string{".case.json", ".result.json"} {
			paths = append(paths, "examples/"+name+suffix)
		}
	}
	files := map[string]string{}
	for _, path := range paths {
		data := []byte("fake data: " + path + "\n")
		must(t, os.WriteFile(filepath.Join(dir, path), data, 0600))
		files[path] = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	return dir, files
}

func build(t *testing.T, src string) (string, string) {
	t.Helper()
	dest := filepath.Join(t.TempDir(), "bundle")
	digest, err := bundle.Build(src, dest)
	must(t, err)
	return dest, digest
}

func TestBuild(t *testing.T) {
	src, want := source(t)
	first, digest := build(t, src)
	for _, path := range []string{"private.txt", "manifest.json", "examples/private.case.json", "examples/savings.log"} {
		must(t, os.WriteFile(filepath.Join(src, path), []byte("private"), 0600))
	}
	dest, again := build(t, src)
	raw := read(t, filepath.Join(dest, "manifest.json"))
	if digest != fmt.Sprintf("%x", sha256.Sum256(raw)) || digest != again || !bytes.Equal(raw, read(t, filepath.Join(first, "manifest.json"))) {
		t.Fatal("manifest or digest differs across builds")
	}
	var manifest struct {
		Version string            `json:"version"`
		Files   map[string]string `json:"files"`
	}
	must(t, json.Unmarshal(raw, &manifest))
	if manifest.Version != "1" || !maps.Equal(manifest.Files, want) {
		t.Fatalf("unexpected manifest: %s", raw)
	}
	count := 0
	must(t, filepath.Walk(dest, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		count++
		rel, err := filepath.Rel(dest, path)
		if err != nil {
			return err
		}
		if rel == "." || rel == "examples" || rel == "manifest.json" {
			return nil
		}
		if _, ok := want[filepath.ToSlash(rel)]; !ok || !bytes.Equal(read(t, path), read(t, filepath.Join(src, rel))) {
			t.Errorf("unexpected export: %s", rel)
		}
		return nil
	}))
	if count != len(want)+3 {
		t.Fatalf("got %d entries", count)
	}
	must(t, bundle.Verify(dest, digest))
	if err := bundle.Verify(dest, fmt.Sprintf("%x", sha256.Sum256(nil))); err == nil {
		t.Fatal("accepted wrong digest")
	}
	must(t, os.WriteFile(filepath.Join(src, "README.md"), []byte("changed"), 0600))
	if _, err := bundle.Build(src, dest); err == nil {
		t.Fatal("overwrote existing bundle")
	}
	must(t, bundle.Verify(dest, digest))
}

func replaceWithLink(t *testing.T, path string) {
	t.Helper()
	target := filepath.Join(t.TempDir(), "original")
	must(t, os.Rename(path, target))
	must(t, os.Symlink(target, path))
}

func TestBuildRejectsInvalidSource(t *testing.T) {
	for _, path := range []string{".", "examples", "examples/retry.case.json", "README.md", "missing", "directory"} {
		t.Run(path, func(t *testing.T) {
			src, _ := source(t)
			switch path {
			case "missing":
				must(t, os.Remove(filepath.Join(src, "metrics.json")))
			case "directory":
				p := filepath.Join(src, "README.md")
				must(t, os.Remove(p))
				must(t, os.Mkdir(p, 0755))
			default:
				replaceWithLink(t, filepath.Join(src, path))
			}
			dest := filepath.Join(t.TempDir(), "dest")
			if _, err := bundle.Build(src, dest); err == nil {
				t.Fatal("accepted invalid source")
			}
			if _, err := os.Lstat(dest); !os.IsNotExist(err) {
				t.Fatal("left partial bundle")
			}
		})
	}
}

func TestVerifyRejectsChangedBundle(t *testing.T) {
	src, _ := source(t)
	for _, change := range []string{"extra", "extra directory", "missing", "changed", "manifest", ".", "examples", "examples/fault.result.json", "manifest.json"} {
		t.Run(change, func(t *testing.T) {
			dest, digest := build(t, src)
			switch change {
			case "extra":
				must(t, os.WriteFile(filepath.Join(dest, "examples/private.json"), nil, 0600))
			case "extra directory":
				must(t, os.Mkdir(filepath.Join(dest, "private"), 0755))
			case "missing":
				must(t, os.Remove(filepath.Join(dest, "metrics.json")))
			case "changed":
				must(t, os.WriteFile(filepath.Join(dest, "README.md"), []byte("changed"), 0600))
			case "manifest":
				raw := []byte(`{"version":"1","files":{}}`)
				must(t, os.WriteFile(filepath.Join(dest, "manifest.json"), raw, 0600))
				digest = fmt.Sprintf("%x", sha256.Sum256(raw))
			default:
				replaceWithLink(t, filepath.Join(dest, change))
			}
			if err := bundle.Verify(dest, digest); err == nil {
				t.Fatal("accepted invalid bundle")
			}
		})
	}
}

func TestBuildRequiresFreshDestination(t *testing.T) {
	src, _ := source(t)
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	must(t, os.Symlink(dir, link))
	for _, dest := range []string{dir, dir + string(os.PathSeparator), link, filepath.Join(link, "bundle")} {
		if _, err := bundle.Build(src, dest); err == nil {
			t.Errorf("accepted destination %q", dest)
		}
	}
	entries, err := os.ReadDir(dir)
	must(t, err)
	if len(entries) != 0 {
		t.Fatal("modified existing directory")
	}
}
