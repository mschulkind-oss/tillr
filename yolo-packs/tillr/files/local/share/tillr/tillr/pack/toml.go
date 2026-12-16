package pack

import (
	"bytes"
	"fmt"
	"path/filepath"

	"github.com/mschulkind-oss/tillr/pack/cred"
	"github.com/pelletier/go-toml/v2"
)

// DecodeStrictTOML decodes raw TOML bytes into dst using DisallowUnknownFields(),
// rejecting unknown keys, duplicate keys, and malformed TOML with deterministic
// slash-normalized file-path diagnostics.
func DecodeStrictTOML(path string, raw []byte, dst any) error {
	cleanPath := filepath.ToSlash(path)
	dec := toml.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return fmt.Errorf("%s: %w", cleanPath, err)
	}
	return nil
}

// DecodeManifest strictly decodes a pack.toml file into a Manifest.
func DecodeManifest(path string, raw []byte) (Manifest, error) {
	if err := cred.RefuseLiteralSecrets(filepath.ToSlash(path), raw); err != nil {
		return Manifest{}, err
	}
	var m Manifest
	if err := DecodeStrictTOML(path, raw, &m); err != nil {
		return Manifest{}, err
	}
	return m, nil
}

// DecodeLockfile strictly decodes a packs.lock file into a Lockfile.
func DecodeLockfile(path string, raw []byte) (Lockfile, error) {
	var l Lockfile
	if err := DecodeStrictTOML(path, raw, &l); err != nil {
		return Lockfile{}, err
	}
	return l, nil
}

// EncodeLockfile serializes a Lockfile to deterministic TOML bytes.
func EncodeLockfile(l Lockfile) ([]byte, error) {
	var buf bytes.Buffer
	enc := toml.NewEncoder(&buf)
	if err := enc.Encode(l); err != nil {
		return nil, fmt.Errorf("encode packs.lock: %w", err)
	}
	return buf.Bytes(), nil
}
