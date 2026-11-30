// tillr-arch: layer=0 imports=

// Package holdalert records the two events behind the shipped drain-operator-hold watch
// rule: drain.operator-hold when an item's hold decision first takes a reason whose mover
// is the operator, and drain.operator-hold-cleared when the item leaves that hold.
//
// The classifier reads holdrules.For, the same table `tillr drain why` falls back to,
// so there is no second table of who moves a reason. Holds an existing shipped rule
// already alerts on are excluded, so no hold alerts twice (see Excluded).
package holdalert
