package competition

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, dir, rel, body string) {
	t.Helper()
	p := filepath.Join(dir, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

const goodManifest = `{"title":"t","summary":"s","entrypoint":"index.html"}`

func goodBundle(t *testing.T) string {
	dir := filepath.Join(t.TempDir(), "entry")
	write(t, dir, "entry.json", goodManifest)
	write(t, dir, "index.html", "<p>hi</p>")
	write(t, dir, "css/a.css", "p{}")
	return dir
}

func TestBundleDigestIsSortedRecords(t *testing.T) {
	t.Parallel()
	dir := goodBundle(t)
	b, err := CheckBundle(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Files) != 3 || b.Files[0].Rel != "css/a.css" {
		t.Fatalf("files = %+v", b.Files)
	}
	if got := Digest(append([]BundleFile{b.Files[2], b.Files[0], b.Files[1]}, nil...)); got != b.SHA256 {
		t.Fatalf("digest depends on order: %s vs %s", got, b.SHA256)
	}
	write(t, dir, "index.html", "<p>changed</p>")
	b2, err := CheckBundle(dir)
	if err != nil || b2.SHA256 == b.SHA256 {
		t.Fatalf("a changed file keeps the digest: %v", err)
	}
}

func TestBundleRefusals(t *testing.T) {
	t.Parallel()
	cases := map[string]func(t *testing.T, dir string){
		"no manifest": func(t *testing.T, dir string) { os.Remove(filepath.Join(dir, "entry.json")) },
		"empty title": func(t *testing.T, dir string) {
			write(t, dir, "entry.json", `{"title":" ","summary":"s","entrypoint":"index.html"}`)
		},
		"empty summary": func(t *testing.T, dir string) {
			write(t, dir, "entry.json", `{"title":"t","summary":"","entrypoint":"index.html"}`)
		},
		"traversal": func(t *testing.T, dir string) {
			write(t, dir, "entry.json", `{"title":"t","summary":"s","entrypoint":"../x"}`)
		},
		"unclean": func(t *testing.T, dir string) {
			write(t, dir, "entry.json", `{"title":"t","summary":"s","entrypoint":"./index.html"}`)
		},
		"absolute": func(t *testing.T, dir string) {
			write(t, dir, "entry.json", `{"title":"t","summary":"s","entrypoint":"/index.html"}`)
		},
		"entry missing": func(t *testing.T, dir string) {
			write(t, dir, "entry.json", `{"title":"t","summary":"s","entrypoint":"nope.html"}`)
		},
		"entry is dir": func(t *testing.T, dir string) {
			write(t, dir, "entry.json", `{"title":"t","summary":"s","entrypoint":"css"}`)
		},
		"symlink": func(t *testing.T, dir string) { os.Symlink("index.html", filepath.Join(dir, "link")) },
		"symlink entry": func(t *testing.T, dir string) {
			os.Remove(filepath.Join(dir, "index.html"))
			os.Symlink("css/a.css", filepath.Join(dir, "index.html"))
		},
		"big file": func(t *testing.T, dir string) { write(t, dir, "big", strings.Repeat("x", MaxFileBytes+1)) },
		"too many files": func(t *testing.T, dir string) {
			for i := 0; i < MaxFiles; i++ {
				write(t, dir, filepath.Join("many", strings.Repeat("a", 1)+string(rune('a'+i%26)), string(rune('a'+i/26))+".txt"), "x")
			}
		},
		"total": func(t *testing.T, dir string) {
			for i := 0; i < 9; i++ {
				write(t, dir, filepath.Join("blob", string(rune('a'+i))), strings.Repeat("x", MaxFileBytes))
			}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			dir := goodBundle(t)
			mutate(t, dir)
			if _, err := CheckBundle(dir); err == nil {
				t.Fatal("bundle accepted")
			}
		})
	}
	if _, err := CheckBundle(filepath.Join(t.TempDir(), "absent")); err == nil {
		t.Fatal("missing directory accepted")
	}
}

func TestBundleSpecialFileRefused(t *testing.T) {
	t.Parallel()
	dir := goodBundle(t)
	if err := mkfifo(filepath.Join(dir, "pipe")); err != nil {
		t.Skip("no fifo:", err)
	}
	if _, err := CheckBundle(dir); err == nil || !strings.Contains(err.Error(), "special") {
		t.Fatalf("err = %v", err)
	}
}

func TestVerifyBundleDetectsTamper(t *testing.T) {
	t.Parallel()
	dir := goodBundle(t)
	b, _ := CheckBundle(dir)
	if _, raw, err := VerifyBundle(dir, b.SHA256); err != nil || string(raw) != goodManifest {
		t.Fatalf("raw=%q err=%v", raw, err)
	}
	write(t, dir, "index.html", "tampered")
	if _, _, err := VerifyBundle(dir, b.SHA256); err == nil {
		t.Fatal("tamper not detected")
	}
}
