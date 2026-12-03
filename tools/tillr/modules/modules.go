// Package modules holds the single authoritative manifest of tillr Go modules
// under tools/, embedded for Go callers inside tools/tillr and stored as JSON
// so external callers (such as standalone tests) can read the same file.
package modules

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
)

//go:embed modules.json
var raw []byte

// Module describes one tillr module directory under tools/.
type Module struct {
	Name       string `json:"name"`
	Binary     string `json:"binary,omitempty"`
	Mirrored   bool   `json:"mirrored,omitempty"`
	CoreBinary bool   `json:"core_binary,omitempty"`
	SourceOnly bool   `json:"source_only,omitempty"`
}

// Manifest is the decoded modules.json file.
type Manifest struct {
	Modules []Module `json:"modules"`
}

var manifest = mustDecode(raw)

func mustDecode(data []byte) Manifest {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		panic(fmt.Sprintf("modules: decode modules.json: %v", err))
	}
	seen := make(map[string]bool, len(m.Modules))
	for _, mod := range m.Modules {
		if mod.Name == "" {
			panic("modules: modules.json contains an entry with an empty name")
		}
		if seen[mod.Name] {
			panic(fmt.Sprintf("modules: duplicate module %q in modules.json", mod.Name))
		}
		seen[mod.Name] = true
		if mod.CoreBinary && mod.Binary == "" {
			panic(fmt.Sprintf("modules: core binary module %q must declare binary", mod.Name))
		}
	}
	return m
}

// All returns a copy of every module entry in manifest order.
func All() []Module {
	return slices.Clone(manifest.Modules)
}

// Mirrored returns the module names mirrored into the tillr pack, in manifest order.
func Mirrored() []string {
	var out []string
	for _, mod := range manifest.Modules {
		if mod.Mirrored {
			out = append(out, mod.Name)
		}
	}
	return out
}

// SourceOnly returns the mirrored module names that ship without a PATH launcher.
func SourceOnly() []string {
	var out []string
	for _, mod := range manifest.Modules {
		if mod.SourceOnly {
			out = append(out, mod.Name)
		}
	}
	return out
}

// CoreBinaries returns the core binary module names, in manifest order.
func CoreBinaries() []string {
	var out []string
	for _, mod := range manifest.Modules {
		if mod.CoreBinary {
			out = append(out, mod.Name)
		}
	}
	return out
}

// CoreBinaryMap maps each core binary module name to its built executable name.
func CoreBinaryMap() map[string]string {
	out := make(map[string]string)
	for _, mod := range manifest.Modules {
		if mod.CoreBinary {
			out[mod.Name] = mod.Binary
		}
	}
	return out
}
