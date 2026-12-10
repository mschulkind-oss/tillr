package drain

import (
	"time"

	"github.com/mschulkind-oss/tillr-drain/internal/prepausecompact"
)

const (
	PrePauseCompactKind     = prepausecompact.EventKind
	PrePauseWarmCacheWindow = prepausecompact.WarmCacheWindow
	PrePauseMinDuration     = prepausecompact.MinPauseDuration
	PrePauseReasonGateWait  = prepausecompact.ReasonGateWait
	PrePauseReasonQuota     = prepausecompact.ReasonQuotaPause
	PrePauseReasonScale     = prepausecompact.ReasonScalePause
)

type (
	PrePauseCompactor       = prepausecompact.Compactor
	PrePauseCompactRequest  = prepausecompact.Request
	PrePauseCompactReceipt  = prepausecompact.Receipt
	PrePauseCompactPayload  = prepausecompact.EventPayload
	PrePauseCompactFunc     = prepausecompact.CompactFunc
	PrePauseRecordEventFunc = prepausecompact.RecordEventFunc
)

func ShouldPrePauseCompact(lastLLMTurnAt, now time.Time, expectedPause time.Duration, alreadyCompacted bool) bool {
	return prepausecompact.ShouldPrePauseCompact(lastLLMTurnAt, now, expectedPause, alreadyCompacted)
}

func NewPrePauseCompactor(compact PrePauseCompactFunc, record PrePauseRecordEventFunc, now func() time.Time, reportf func(string, ...any)) *PrePauseCompactor {
	return prepausecompact.NewCompactor(compact, record, now, reportf)
}
