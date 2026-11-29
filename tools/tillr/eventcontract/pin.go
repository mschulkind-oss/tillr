package eventcontract

import (
	"fmt"
	"slices"

	"github.com/mschulkind-oss/tillr/event"
)

// Mismatch compares the kinds this process registered under a provider's owner
// names with the provider's manifest slice. It answers "" when they match, and
// otherwise a message naming the kinds missing from either side. Provider unit
// tests call it after linking the provider's packages.
func Mismatch(provider string) string {
	p, ok := manifest.Providers[provider]
	if !ok {
		return fmt.Sprintf("provider %q is not in the event contract manifest", provider)
	}
	var registered []string
	for _, k := range event.Kinds() {
		if slices.Contains(p.Owners, k.Owner) {
			registered = append(registered, k.Name)
		}
	}
	slices.Sort(registered)
	var msg string
	for _, k := range registered {
		if _, found := slices.BinarySearch(p.Kinds, k); !found {
			msg += fmt.Sprintf("registered but missing from the manifest: %s\n", k)
		}
	}
	for _, k := range p.Kinds {
		if _, found := slices.BinarySearch(registered, k); !found {
			msg += fmt.Sprintf("in the manifest but not registered: %s\n", k)
		}
	}
	return msg
}
