// Package reviewcheck holds the pure helpers of the review-rules readers
// (docs/design/tillr-review-rules.md): the multi-policy compliance brief and its
// strict verdict, the three review-seat briefs (landing review, companion-plan
// readiness, live-design fact audit) with their verdict validators, the
// wording-independent repeat keys, and the combined return of simultaneous
// objections (D-RJ4). It reads no store and runs no process.
//
// tillr-arch: layer=2 imports=diffreview
package reviewcheck
