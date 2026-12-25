package workflow

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// resolveDescriptionFiles fills the prompt for every step and [steps.check] that
// names a description_file: Prompt, ResolvedDescriptionFile, PromptMode and
// PromptBytes. It runs after condition pruning, so a pruned stage's missing file
// never fails compilation, and before check expansion, so the generated check
// node copies the resolved prompt. Steps without a description_file are left as is.
func resolveDescriptionFiles(stages []Stage, opts CompileOptions, inlineLimit int, source string) ([]Stage, error) {
	for i := range stages {
		s := &stages[i]
		if s.DescriptionFile != "" {
			raw, resolved, err := readDescriptionFile(s.DescriptionFile, opts, source, fmt.Sprintf("step %q", s.ID))
			if err != nil {
				return nil, err
			}
			s.Prompt, s.PromptMode, s.PromptBytes = renderPrompt(raw, resolved, inlineLimit)
			s.ResolvedDescriptionFile = resolved
		}
		if s.Check == nil || s.Check.DescriptionFile == "" {
			continue
		}
		owner := fmt.Sprintf("step %q [steps.check]", s.ID)
		if s.Check.Prompt != "" {
			return nil, fmt.Errorf("workflow-description-conflict: %s: %s sets both prompt and description_file", source, owner)
		}
		raw, resolved, err := readDescriptionFile(s.Check.DescriptionFile, opts, source, owner)
		if err != nil {
			return nil, err
		}
		s.Check.Prompt, s.Check.PromptMode, s.Check.PromptBytes = renderPrompt(raw, resolved, inlineLimit)
		s.Check.ResolvedDescriptionFile = resolved
	}
	return stages, nil
}

// readDescriptionFile resolves one description_file reference. A "../assets/"
// reference searches AssetLayers, and any other relative reference searches
// WorkflowLayers. The highest-priority layer that holds the file wins. A refused
// path fails at once and never falls through to a lower layer.
func readDescriptionFile(ref string, opts CompileOptions, source, owner string) ([]byte, string, error) {
	escape := func(why string) error {
		return fmt.Errorf("workflow-description-escape: %s: %s description_file %q %s", source, owner, ref, why)
	}
	if filepath.IsAbs(ref) || strings.HasPrefix(ref, "/") {
		return nil, "", escape("is absolute")
	}
	var layers []Layer
	var rel string
	if strings.HasPrefix(ref, "../assets/") {
		rel = path.Clean(strings.TrimPrefix(ref, "../"))
		if !strings.HasPrefix(rel, "assets/") || !fs.ValidPath(rel) {
			return nil, "", escape("leaves assets/")
		}
		layers = opts.AssetLayers
	} else {
		rel = path.Clean(ref)
		if rel == ".." || strings.HasPrefix(rel, "../") {
			return nil, "", escape("climbs out of its layer")
		}
		layers = opts.WorkflowLayers
	}
	for _, layer := range layers {
		raw, resolved, err := readLayerFile(layer, rel)
		switch {
		case err == nil:
			return raw, resolved, nil
		case errors.Is(err, fs.ErrNotExist):
			continue
		case errors.Is(err, errLayerEscape):
			return nil, "", fmt.Errorf("workflow-description-escape: %s: %s description_file %q: %w", source, owner, ref, err)
		default:
			return nil, "", fmt.Errorf("workflow-description-read: %s: %s description_file %q: %w", source, owner, ref, err)
		}
	}
	return nil, "", fmt.Errorf("workflow-description-missing: %s: %s description_file %q is not in any layer", source, owner, ref)
}

// renderPrompt inlines a file of at most inlineLimit bytes. A larger file becomes
// a pointer that gives its resolved path, byte size and SHA-256 digest, so the
// worker reads and verifies the file instead of receiving it in the envelope.
func renderPrompt(raw []byte, resolved string, inlineLimit int) (prompt, mode string, size int) {
	size = len(raw)
	if size <= inlineLimit {
		return string(raw), "inline", size
	}
	sum := sha256.Sum256(raw)
	prompt = "Read the file at " + resolved + " before starting. It is " + strconv.Itoa(size) +
		" bytes with SHA-256 " + hex.EncodeToString(sum[:]) + "; verify both before you act on it."
	return prompt, "pointer", size
}
