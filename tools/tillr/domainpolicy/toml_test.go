package domainpolicy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStrictTOMLRejectsUnknownKeys(t *testing.T) {
	raw := []byte(`
[pack]
name = "sample-pack"
schema = 1
unknown_field = "nope"
`)
	var m PackManifest
	err := DecodeStrictTOML("policy/pack.toml", raw, &m)
	if err == nil {
		t.Fatal("expected error for unknown key, got nil")
	}
	if !strings.HasPrefix(err.Error(), "policy/pack.toml: ") {
		t.Fatalf("expected deterministic file-path diagnostic prefix, got %q", err.Error())
	}
}

func TestStrictTOMLRejectsDuplicateKeys(t *testing.T) {
	raw := []byte(`
[pack]
name = "sample-pack"
name = "other"
schema = 1
`)
	var m PackManifest
	err := DecodeStrictTOML("policy/pack.toml", raw, &m)
	if err == nil {
		t.Fatal("expected error for duplicate key, got nil")
	}
	if !strings.HasPrefix(err.Error(), "policy/pack.toml: ") {
		t.Fatalf("expected deterministic file-path diagnostic prefix, got %q", err.Error())
	}
}

func TestStrictTOMLRejectsMalformedTOML(t *testing.T) {
	raw := []byte(`
[pack
name = "unterminated"
`)
	var m PackManifest
	err := DecodeStrictTOML("policy/broken.toml", raw, &m)
	if err == nil {
		t.Fatal("expected error for malformed TOML, got nil")
	}
	if !strings.HasPrefix(err.Error(), "policy/broken.toml: ") {
		t.Fatalf("expected deterministic file-path diagnostic prefix, got %q", err.Error())
	}
}

func TestStrictTOMLDecodesBuiltinDefaultBaseline(t *testing.T) {
	packPath := filepath.Join("builtin", "default", "pack.toml")
	packRaw, err := os.ReadFile(packPath)
	if err != nil {
		t.Fatalf("read %s: %v", packPath, err)
	}
	var manifest PackManifest
	if err := DecodeStrictTOML(packPath, packRaw, &manifest); err != nil {
		t.Fatalf("decode %s: %v", packPath, err)
	}
	if err := defaultValidatePack(PackValidationContext{
		ManifestFile: packPath,
		Manifest:     manifest,
	}); err != nil {
		t.Fatalf("validate %s: %v", packPath, err)
	}

	escPath := filepath.Join("builtin", "default", "escalation", "default.toml")
	escRaw, err := os.ReadFile(escPath)
	if err != nil {
		t.Fatalf("read %s: %v", escPath, err)
	}
	var esc EscalationSpec
	if err := DecodeStrictTOML(escPath, escRaw, &esc); err != nil {
		t.Fatalf("decode %s: %v", escPath, err)
	}
	if err := defaultValidateEscalation(EscalationValidationContext{
		Escalations: []LoadedEscalation{{File: escPath, Spec: esc}},
	}); err != nil {
		t.Fatalf("validate %s: %v", escPath, err)
	}

	loopPath := filepath.Join("builtin", "default", "loops", "post-gate-review.toml")
	loopRaw, err := os.ReadFile(loopPath)
	if err != nil {
		t.Fatalf("read %s: %v", loopPath, err)
	}
	var loop LoopSpec
	if err := DecodeStrictTOML(loopPath, loopRaw, &loop); err != nil {
		t.Fatalf("decode %s: %v", loopPath, err)
	}
	if err := defaultValidateLoops(LoopsValidationContext{
		Loops: []LoadedLoop{{File: loopPath, Spec: loop}},
	}); err != nil {
		t.Fatalf("validate %s: %v", loopPath, err)
	}
}
