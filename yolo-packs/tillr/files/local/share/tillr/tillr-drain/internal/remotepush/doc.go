// Package remotepush holds the loop-free remote-push and remote-sync helpers for
// tillr-drain: publication pointer tracking, push command classification, refused-push
// error types, conflict-stage reading, and linear suffix replay. Loop-bound
// orchestration, store/trunk-history locking, and item filing stay in drain.
//
// tillr-arch: layer=12 imports=drainmodel,boundary,runhistory,gatespans,docintake,triage,lanepool
package remotepush
