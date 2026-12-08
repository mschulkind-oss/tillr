package domainpolicy

import (
	"bytes"
	"fmt"
	"path/filepath"

	"github.com/pelletier/go-toml/v2"
)

// DecodeStrictTOML decodes raw TOML bytes into dst using DisallowUnknownFields(),
// rejecting unknown keys, duplicate keys, and malformed TOML with deterministic
// file-path diagnostics.
func DecodeStrictTOML(path string, raw []byte, dst any) error {
	cleanPath := filepath.ToSlash(path)
	dec := toml.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%s: %w", cleanPath, err)
	}
	return nil
}

// hasPackTable reports whether raw TOML bytes declare a top-level [pack] table.
// Malformed TOML or duplicate keys are returned as file-path errors.
func hasPackTable(path string, raw []byte) (bool, error) {
	cleanPath := filepath.ToSlash(path)
	var doc map[string]any
	if err := toml.Unmarshal(raw, &doc); err != nil {
		return false, fmt.Errorf("%s: %w", cleanPath, err)
	}
	_, ok := doc["pack"].(map[string]any)
	return ok, nil
}
