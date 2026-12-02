package drainmodel

import (
	"context"

	"github.com/mschulkind-oss/tillr/checkresult"
)

// ClassifyCheck routes every drain check-result observation through the shared
// classifier.
var ClassifyCheck = checkresult.Classify

// WithClassifyCheck returns a context carrying a per-instance check classifier.
func WithClassifyCheck(ctx context.Context, fn func(checkresult.Observation) checkresult.Result) context.Context {
	return checkresult.WithClassifier(ctx, fn)
}

// ClassifyCheckFromContext classifies obs using the per-instance classifier in ctx when
// present, otherwise falling back to ClassifyCheck.
func ClassifyCheckFromContext(ctx context.Context, obs checkresult.Observation) checkresult.Result {
	return checkresult.ClassifyFromContextOr(ctx, obs, ClassifyCheck)
}

// ClassifyCheckFromContextOr classifies obs using the per-instance classifier in ctx when
// present, otherwise calling fallback (or ClassifyCheck if fallback is nil).
func ClassifyCheckFromContextOr(ctx context.Context, obs checkresult.Observation, fallback func(checkresult.Observation) checkresult.Result) checkresult.Result {
	if fallback == nil {
		fallback = ClassifyCheck
	}
	return checkresult.ClassifyFromContextOr(ctx, obs, fallback)
}
