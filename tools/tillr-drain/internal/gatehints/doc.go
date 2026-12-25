// tillr-arch: layer=3 imports=gatespans

// Package gatehints plans per-check fail-fast hints for ordinary candidate gates on a
// known-red trunk. The planner is pure and treats check and unit IDs as opaque strings;
// goadapter.go holds the only Go-selector knowledge.
package gatehints
