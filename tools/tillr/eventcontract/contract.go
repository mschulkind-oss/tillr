// Package eventcontract holds the embedded manifest of every event kind the
// tillr utilities register, grouped by the provider module that owns it.
//
// The watcher validates shipped rules against this manifest instead of
// inspecting the process's runtime event registry, so a binary does not need to
// link another utility just to know its kinds. Each provider module pins its own
// slice in a fast unit test, so a provider change fails that provider first.
package eventcontract

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
)

//go:embed contract.json
var raw []byte

// Provider is one module's slice of the manifest.
type Provider struct {
	// Owners are the event.Kind owner names the provider registers under.
	Owners []string `json:"owners"`
	// Kinds are the sorted, unique kinds the provider registers.
	Kinds []string `json:"kinds"`
}

// Manifest is the decoded contract manifest.
type Manifest struct {
	Providers map[string]Provider `json:"providers"`
}

var manifest = mustDecode(raw)

func mustDecode(data []byte) Manifest {
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		panic(fmt.Sprintf("eventcontract: decode contract.json: %v", err))
	}
	for name, p := range m.Providers {
		if !slices.IsSorted(p.Kinds) || len(slices.Compact(slices.Clone(p.Kinds))) != len(p.Kinds) {
			panic(fmt.Sprintf("eventcontract: provider %q kinds must be sorted and unique", name))
		}
	}
	return m
}

// Providers answers the manifest keyed by provider module name.
func Providers() map[string]Provider {
	out := make(map[string]Provider, len(manifest.Providers))
	for name, p := range manifest.Providers {
		out[name] = Provider{Owners: slices.Clone(p.Owners), Kinds: slices.Clone(p.Kinds)}
	}
	return out
}

// ProviderKinds answers one provider's kinds, and whether the provider is named.
func ProviderKinds(provider string) ([]string, bool) {
	p, ok := manifest.Providers[provider]
	return slices.Clone(p.Kinds), ok
}

// Kinds answers every kind in the manifest, sorted and unique.
func Kinds() []string {
	var all []string
	for _, p := range manifest.Providers {
		all = append(all, p.Kinds...)
	}
	sort.Strings(all)
	return slices.Compact(all)
}

// Has reports whether any provider lists kind.
func Has(kind string) bool {
	for _, p := range manifest.Providers {
		if _, found := slices.BinarySearch(p.Kinds, kind); found {
			return true
		}
	}
	return false
}
