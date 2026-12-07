package domainpolicy

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestHolderSwapsOnlyAtPassBoundaries(t *testing.T) {
	dir1 := t.TempDir()
	p1, err := Compile(dir1)
	if err != nil {
		t.Fatalf("Compile default: %v", err)
	}

	dir2 := t.TempDir()
	writeTestFile(t, filepath.Join(dir2, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n")
	p2, err := Compile(dir2)
	if err != nil {
		t.Fatalf("Compile chart: %v", err)
	}

	h := NewHolder(p1)
	if got := h.Current(); got != p1 {
		t.Fatalf("initial Current() = %p, want %p", got, p1)
	}

	// Start a pass: Current() must stay p1 until EndPass().
	passPolicy := h.BeginPass()
	if passPolicy != p1 {
		t.Fatalf("BeginPass() = %p, want %p", passPolicy, p1)
	}

	if swapped := h.Stage(p2); swapped {
		t.Fatalf("Stage during active pass returned swapped=true, want false")
	}
	if !h.HasPending() {
		t.Fatalf("expected HasPending() == true during pass")
	}
	if got := h.Current(); got != p1 {
		t.Fatalf("Current() changed mid-pass to %p, want %p", got, p1)
	}

	// EndPass swaps at the pass boundary.
	h.EndPass()
	if h.HasPending() {
		t.Fatalf("expected HasPending() == false after EndPass")
	}
	if got := h.Current(); got != p2 {
		t.Fatalf("Current() after EndPass = %p, want %p", got, p2)
	}

	// Outside a pass, Stage swaps immediately.
	if swapped := h.Stage(p1); !swapped {
		t.Fatalf("Stage outside pass returned swapped=false, want true")
	}
	if got := h.Current(); got != p1 {
		t.Fatalf("Current() after outside-pass Stage = %p, want %p", got, p1)
	}
}

func TestHolderReloadErrorPreservesActiveAndPending(t *testing.T) {
	validDir := t.TempDir()
	p1, err := Compile(validDir)
	if err != nil {
		t.Fatalf("Compile default: %v", err)
	}
	h := NewHolder(p1)

	badDir := t.TempDir()
	writeTestFile(t, filepath.Join(badDir, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\nbogus = 1\n")

	swapped, err := h.Reload(badDir)
	if err == nil {
		t.Fatalf("expected Reload error on invalid pack.toml")
	}
	if swapped {
		t.Fatalf("expected swapped=false on error")
	}
	if h.HasPending() {
		t.Fatalf("expected HasPending()==false on error")
	}
	if got := h.Current(); got != p1 {
		t.Fatalf("Current() changed on failed Reload")
	}
}

func TestHolderConcurrentPassReadsAndBoundarySwaps(t *testing.T) {
	dir1 := t.TempDir()
	p1, err := Compile(dir1)
	if err != nil {
		t.Fatalf("Compile p1: %v", err)
	}
	dir2 := t.TempDir()
	writeTestFile(t, filepath.Join(dir2, "pack.toml"), "[pack]\nname = \"chart\"\nschema = 1\n")
	p2, err := Compile(dir2)
	if err != nil {
		t.Fatalf("Compile p2: %v", err)
	}

	h := NewHolder(p1)

	const passes = 50
	for i := 0; i < passes; i++ {
		expected := h.BeginPass()
		var wg sync.WaitGroup
		wg.Add(3)
		// Concurrent readers during the pass must all see the exact same pointer.
		for r := 0; r < 2; r++ {
			go func() {
				defer wg.Done()
				for j := 0; j < 20; j++ {
					got := h.Current()
					if got != expected {
						t.Errorf("mid-pass Current() = %p, want %p", got, expected)
						return
					}
					_ = got.PackGraph()
				}
			}()
		}
		// Concurrent writer staging an update during the pass.
		go func(iter int) {
			defer wg.Done()
			next := p2
			if iter%2 == 1 {
				next = p1
			}
			h.Stage(next)
		}(i)
		wg.Wait()
		h.EndPass()
	}
}
