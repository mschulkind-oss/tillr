// tillr-arch: layer=0 imports=

// Package conditionhold is the drain's side of an outside condition hold: it reads the
// active item_condition_waits an item is held on, words the hold the planner records, and
// answers a condition for every waiting item and wakes a live loop. The tables and the
// atomic mutations live in tillr-item (item.WaitCondition, item.AnswerCondition); this
// package owns only what the drain does with them. Design:
// docs/design/tillr-outside-condition-holds.md Section 1.3.
package conditionhold
