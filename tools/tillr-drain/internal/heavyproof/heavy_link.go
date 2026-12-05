package heavyproof

import (
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/fixerloop"
	"github.com/mschulkind-oss/tillr-drain/internal/mechanicjob"
)

type TrunkFailureLinked struct {
	ItemID      string `json:"item_id"`
	RedSHA      string `json:"red_sha"`
	CheckID     string `json:"check_id"`
	MatchedName string `json:"matched_name"`
	Detail      string `json:"detail,omitempty"`
	LogRef      string `json:"log_ref,omitempty"`
}

// ItemExplicitlyLinksCheck reports whether an open item has an explicit fixer
// link to checkID (a flaky-<check-id> item or a Disabled test: <checkID>
// selector line in its criteria), rather than a substring mention in prose.
func ItemExplicitlyLinksCheck(itemID string, criteria []string, checkID string) bool {
	if checkID == "" {
		return false
	}
	flakyBase := fixerloop.FlakyRepairBaseID(checkID)
	if itemID == flakyBase || strings.HasPrefix(itemID, flakyBase+"-") {
		return true
	}
	for _, c := range criteria {
		if mechanicjob.Covers(c, checkID) {
			return true
		}
	}
	return false
}

type SkippedCheckLink struct {
	ItemID      string
	MatchedName string
	Why         string
}
