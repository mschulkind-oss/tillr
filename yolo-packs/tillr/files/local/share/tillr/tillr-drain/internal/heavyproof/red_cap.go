package heavyproof

import (
	"errors"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr-drain/redcap"
	"github.com/mschulkind-oss/tillr/event"
)

const RedCapHeldKind = "drain.red-cap"

var ErrRedCapHeld = errors.New("landing waits on green proof at red cap")

func init() {
	if err := event.Register(RedCapHeldKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

func CapDeferredBy(cap *redcap.Hold) string {
	if cap == nil {
		return ""
	}
	if len(cap.FixerItems) > 0 {
		return strings.Join(cap.FixerItems, ", ")
	}
	return cap.FixerItem
}
