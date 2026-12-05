package item

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// The closed set of dispositions a landing judge gives a recorded shim bypass.
const (
	ShimBypassJustified   = "justified"
	ShimBypassUnjustified = "unjustified"
)

// ShimBypassCorroboratedKind is appended on an open shim-bypass review item when
// another candidate used the same bypass.
const ShimBypassCorroboratedKind = "item.shim-bypass-corroborated"

func init() {
	if err := event.Register(ShimBypassCorroboratedKind, Utility); err != nil {
		panic(err)
	}
}

// RecordedShimBypass names one distinct (tool, rule) bypass the candidate's runs recorded.
type RecordedShimBypass struct {
	Tool string `json:"tool"`
	Rule string `json:"rule"`
}

// ShimBypassReview is the judge's explicit acknowledgment of one recorded bypass.
type ShimBypassReview struct {
	Tool        string `json:"tool"`
	Rule        string `json:"rule"`
	Disposition string `json:"disposition"`
	Note        string `json:"note"`
}

// checkShimBypassReview refuses a pass unless every distinct recorded bypass has a
// justified review entry with a note. It returns the rule and reason of a refusal.
func checkShimBypassReview(recorded []RecordedShimBypass, reviews []ShimBypassReview) (string, string) {
	for i, rv := range reviews {
		if rv.Disposition != ShimBypassJustified && rv.Disposition != ShimBypassUnjustified {
			return "shim-bypass-review", fmt.Sprintf("shim_bypass_review %d: disposition %q must be justified or unjustified", i+1, rv.Disposition)
		}
	}
	for _, b := range recorded {
		found := false
		for _, rv := range reviews {
			if rv.Tool != b.Tool || rv.Rule != b.Rule {
				continue
			}
			found = true
			if rv.Disposition != ShimBypassJustified {
				return "shim-bypass-review", fmt.Sprintf("pass is refused: shim bypass %s/%s was judged unjustified", b.Tool, b.Rule)
			}
			if strings.TrimSpace(rv.Note) == "" {
				return "shim-bypass-review", fmt.Sprintf("shim bypass %s/%s needs a non-empty note", b.Tool, b.Rule)
			}
		}
		if !found {
			return "shim-bypass-review", fmt.Sprintf("pass needs a shim_bypass_review entry for recorded bypass %s/%s", b.Tool, b.Rule)
		}
	}
	return "", ""
}

// CorroborateShimBypass records, on an already-open review item, that another run used
// the same bypass.
func CorroborateShimBypass(tx *store.Tx, reviewItemID, sourceItemID, runID, reason string, at time.Time) error {
	body, err := json.Marshal(map[string]string{"source_item_id": sourceItemID, "run_id": runID, "reason": reason})
	if err != nil {
		return err
	}
	_, err = tx.Append(event.Event{Kind: ShimBypassCorroboratedKind, ObjectType: "item", ObjectID: &reviewItemID, Payload: body, At: at})
	return err
}
