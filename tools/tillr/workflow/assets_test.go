package workflow

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
)

// writeAssetTree writes files keyed by a path relative to a fresh tree root and
// returns the root. The workflow lives in <root>/workflows, so CompileFile's
// default asset layer is <root>, and "../assets/x.md" names <root>/assets/x.md.
func writeAssetTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range files {
		writeLayerTestFile(t, root, rel, content)
	}
	return root
}

func compileAssetWorkflow(t *testing.T, root, body string) (*Workflow, error) {
	t.Helper()
	wfPath := filepath.Join(root, "workflows", "w.toml")
	writeLayerTestFile(t, root, "workflows/w.toml", body)
	return CompileFile(wfPath, CompileOptions{})
}

const assetStepHead = "workflow = \"w\"\n[[steps]]\nid = \"a\"\nkind = \"agent\"\n"

func TestCompileDescriptionFileThroughCompileFile(t *testing.T) {
	long4096 := strings.Repeat("x", 4096)
	long4097 := strings.Repeat("y", 4097)
	tests := []struct {
		name    string
		files   map[string]string
		setup   func(t *testing.T, root string)
		body    string
		wantErr string
		check   func(t *testing.T, root string, wf *Workflow)
	}{
		{
			name:  "inline step file",
			files: map[string]string{"assets/a.md": "do the thing"},
			body:  assetStepHead + "description_file = \"../assets/a.md\"\n",
			check: func(t *testing.T, root string, wf *Workflow) {
				s := stageByID(t, wf, "a")
				if s.Prompt != "do the thing" || s.PromptMode != "inline" || s.PromptBytes != 12 {
					t.Fatalf("prompt=%q mode=%q bytes=%d", s.Prompt, s.PromptMode, s.PromptBytes)
				}
				if s.DescriptionFile != "../assets/a.md" || !strings.HasSuffix(s.ResolvedDescriptionFile, filepath.Join("assets", "a.md")) {
					t.Fatalf("description_file=%q resolved=%q", s.DescriptionFile, s.ResolvedDescriptionFile)
				}
			},
		},
		{
			name:  "check file reaches spec and generated check node",
			files: map[string]string{"assets/check.md": "verify it"},
			body:  assetStepHead + "[steps.check]\nmode = \"agent\"\ndescription_file = \"../assets/check.md\"\n",
			check: func(t *testing.T, root string, wf *Workflow) {
				spec := stageByID(t, wf, "a").Check
				if spec == nil || spec.Prompt != "verify it" || spec.PromptMode != "inline" || spec.PromptBytes != 9 {
					t.Fatalf("spec = %+v", spec)
				}
				if !strings.HasSuffix(spec.ResolvedDescriptionFile, filepath.Join("assets", "check.md")) {
					t.Fatalf("spec resolved=%q", spec.ResolvedDescriptionFile)
				}
				node := stageByID(t, wf, "a.check")
				if node.Prompt != "verify it" || node.PromptMode != "inline" || node.PromptBytes != 9 || node.ResolvedDescriptionFile != spec.ResolvedDescriptionFile {
					t.Fatalf("check node did not carry the resolved prompt: %+v", node)
				}
			},
		},
		{
			name:    "missing file fails fast",
			files:   map[string]string{"assets/other.md": "x"},
			body:    assetStepHead + "description_file = \"../assets/none.md\"\n",
			wantErr: "workflow-description-missing",
		},
		{
			name:    "traversal inside assets refused",
			files:   map[string]string{"secret.md": "secret"},
			body:    assetStepHead + "description_file = \"../assets/../secret.md\"\n",
			wantErr: "workflow-description-escape",
		},
		{
			name:    "relative climb refused",
			files:   map[string]string{"secret.md": "secret"},
			body:    assetStepHead + "description_file = \"../secret.md\"\n",
			wantErr: "workflow-description-escape",
		},
		{
			name:    "absolute path refused",
			files:   map[string]string{},
			body:    assetStepHead + "description_file = \"/etc/passwd\"\n",
			wantErr: "workflow-description-escape",
		},
		{
			name:    "check absolute path refused",
			files:   map[string]string{},
			body:    assetStepHead + "[steps.check]\nmode = \"agent\"\ndescription_file = \"/etc/passwd\"\n",
			wantErr: "workflow-description-escape",
		},
		{
			name:    "step prompt and description_file conflict on the check",
			files:   map[string]string{"assets/check.md": "x"},
			body:    assetStepHead + "[steps.check]\nmode = \"agent\"\nprompt = \"p\"\ndescription_file = \"../assets/check.md\"\n",
			wantErr: "workflow-description-conflict",
		},
		{
			name:  "outside symlink refused",
			files: map[string]string{},
			setup: func(t *testing.T, root string) {
				outside := t.TempDir()
				writeLayerTestFile(t, outside, "secret.md", "secret")
				symlinkLayerTest(t, filepath.Join(outside, "secret.md"), filepath.Join(root, "assets", "link.md"))
			},
			body:    assetStepHead + "description_file = \"../assets/link.md\"\n",
			wantErr: "workflow-description-escape",
		},
		{
			name:  "boundary 4096 bytes inline",
			files: map[string]string{"assets/a.md": long4096},
			body:  assetStepHead + "description_file = \"../assets/a.md\"\n",
			check: func(t *testing.T, root string, wf *Workflow) {
				s := stageByID(t, wf, "a")
				if s.PromptMode != "inline" || s.PromptBytes != 4096 || s.Prompt != long4096 {
					t.Fatalf("mode=%q bytes=%d len=%d", s.PromptMode, s.PromptBytes, len(s.Prompt))
				}
			},
		},
		{
			name:  "boundary 4097 bytes pointer",
			files: map[string]string{"assets/a.md": long4097},
			body:  assetStepHead + "description_file = \"../assets/a.md\"\n",
			check: func(t *testing.T, root string, wf *Workflow) {
				s := stageByID(t, wf, "a")
				sum := sha256.Sum256([]byte(long4097))
				if s.PromptMode != "pointer" || s.PromptBytes != 4097 {
					t.Fatalf("mode=%q bytes=%d", s.PromptMode, s.PromptBytes)
				}
				for _, want := range []string{s.ResolvedDescriptionFile, "4097", hex.EncodeToString(sum[:])} {
					if !strings.Contains(s.Prompt, want) {
						t.Fatalf("pointer %q lacks %q", s.Prompt, want)
					}
				}
				if strings.Contains(s.Prompt, long4097[:20]) {
					t.Fatal("pointer must not inline file content")
				}
			},
		},
		{
			name:  "changed limit moves the boundary",
			files: map[string]string{"assets/a.md": "0123456789A"},
			body:  "workflow = \"w\"\n[defaults]\ndescription_file_inline_limit_bytes = 10\n[[steps]]\nid = \"a\"\nkind = \"agent\"\ndescription_file = \"../assets/a.md\"\n",
			check: func(t *testing.T, root string, wf *Workflow) {
				if s := stageByID(t, wf, "a"); s.PromptMode != "pointer" || s.PromptBytes != 11 {
					t.Fatalf("11 bytes over a limit of 10: mode=%q bytes=%d", s.PromptMode, s.PromptBytes)
				}
			},
		},
		{
			name:  "changed limit keeps a file at the new boundary inline",
			files: map[string]string{"assets/a.md": "0123456789"},
			body:  "workflow = \"w\"\n[defaults]\ndescription_file_inline_limit_bytes = 10\n[[steps]]\nid = \"a\"\nkind = \"agent\"\ndescription_file = \"../assets/a.md\"\n",
			check: func(t *testing.T, root string, wf *Workflow) {
				if s := stageByID(t, wf, "a"); s.PromptMode != "inline" || s.Prompt != "0123456789" {
					t.Fatalf("10 bytes at a limit of 10: mode=%q prompt=%q", s.PromptMode, s.Prompt)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := writeAssetTree(t, tt.files)
			if tt.setup != nil {
				tt.setup(t, root)
			}
			wf, err := compileAssetWorkflow(t, root, tt.body)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("want error containing %q, got %v", tt.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("compile: %v", err)
			}
			if tt.check != nil {
				tt.check(t, root, wf)
			}
		})
	}
}

// Layers given through CompileBytes: the highest layer wins, a missing file falls
// through, and a refused path never falls through to a lower layer.
func TestDescriptionFileLayerShadowing(t *testing.T) {
	const body = "workflow = \"w\"\n[[steps]]\nid = \"a\"\nkind = \"agent\"\n"
	high := t.TempDir()
	low := t.TempDir()
	writeLayerTestFile(t, high, "assets/a.md", "high")
	writeLayerTestFile(t, low, "assets/a.md", "low")
	writeLayerTestFile(t, low, "assets/b.md", "low-only")

	lowFS := os.DirFS(low)
	variants := map[string][]Layer{
		"root-over-root": {{Name: "hi", Root: high}, {Name: "lo", Root: low}},
		"fs-over-root":   {{Name: "hi", FS: fstest.MapFS{"assets/a.md": {Data: []byte("high")}}}, {Name: "lo", Root: low}},
		"root-over-fs":   {{Name: "hi", Root: high}, {Name: "lo", FS: lowFS}},
	}
	for name, layers := range variants {
		t.Run(name, func(t *testing.T) {
			opts := CompileOptions{AssetLayers: layers}
			raw := []byte(body + "description_file = \"../assets/a.md\"\n")
			wf, err := CompileBytes(raw, "w.toml", opts)
			if err != nil {
				t.Fatalf("compile: %v", err)
			}
			if got := stageByID(t, wf, "a").Prompt; got != "high" {
				t.Fatalf("highest layer should win: got %q", got)
			}
			raw = []byte(body + "description_file = \"../assets/b.md\"\n")
			wf, err = CompileBytes(raw, "w.toml", opts)
			if err != nil {
				t.Fatalf("compile missing-in-high: %v", err)
			}
			if got := stageByID(t, wf, "a").Prompt; got != "low-only" {
				t.Fatalf("missing file should fall through: got %q", got)
			}
		})
	}
}

func TestDescriptionFileRefusedSymlinkDoesNotFallThrough(t *testing.T) {
	const body = "workflow = \"w\"\n[[steps]]\nid = \"a\"\nkind = \"agent\"\ndescription_file = \"../assets/a.md\"\n"
	outside := t.TempDir()
	writeLayerTestFile(t, outside, "secret.md", "secret")
	high := t.TempDir()
	symlinkLayerTest(t, filepath.Join(outside, "secret.md"), filepath.Join(high, "assets", "a.md"))
	low := t.TempDir()
	writeLayerTestFile(t, low, "assets/a.md", "low valid")

	variants := map[string][]Layer{
		"root": {{Name: "hi", Root: high}, {Name: "lo", Root: low}},
		"fs":   {{Name: "hi", FS: os.DirFS(high)}, {Name: "lo", Root: low}},
	}
	for name, layers := range variants {
		t.Run(name, func(t *testing.T) {
			_, err := CompileBytes([]byte(body), "w.toml", CompileOptions{AssetLayers: layers})
			if err == nil || !strings.Contains(err.Error(), "workflow-description-escape") {
				t.Fatalf("want workflow-description-escape without falling through, got %v", err)
			}
		})
	}
}
