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
