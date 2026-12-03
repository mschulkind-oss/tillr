// Architecture and invariants: docs/reference/tillr-designer-sessions.md
package desk

// Runtime Vantage HTTP comment intake (intakeComments) and pre-claim polling
// (checkCommentDispatch) were retired; comment intake now enters through
// `tillr item comment` or `tillr item comments take` without drain HTTP polling.
