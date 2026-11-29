package main

import (
	"slices"

	"github.com/mschulkind-oss/tillr-watch/internal/wire"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/eventcontract"
	"github.com/mschulkind-oss/tillr/store"
)

// Rule tests append events and read projections the way a real store holds
// them, but tillr-watch links no producing utility. This init registers every
// manifest kind with its provider's owner and the items table, so a fixture
// store behaves like a drain store. The production binary does neither.
func init() {
	providers := eventcontract.Providers()
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for n := range providers {
			if !yield(n) {
				return
			}
		}
	}) {
		p := providers[name]
		for _, kind := range p.Kinds {
			if _, err := event.Lookup(kind); err == nil {
				continue
			}
			if err := event.Register(kind, p.Owners[0]); err != nil {
				panic(err)
			}
		}
	}
	if err := store.RegisterDDL("item-fixture", wire.ItemsDDL); err != nil {
		panic(err)
	}
}
