package stager

import (
	"fmt"
	"github.com/mschulkind-oss/tillr-drain/internal/drainmodel"
	"github.com/mschulkind-oss/tillr/event"
	"slices"
	"strings"
)

// ForkLeftoverKind records that a run ended leaving uncommitted work or
// unretained commits in its lane's fork checkout. Nothing is cleared
// automatically; the operator inspects, preserves, and resets by hand.
const ForkLeftoverKind = "drain.fork-leftover"

// ForkLeftover is drain.fork-leftover's payload.
type ForkLeftover struct {
	Checkout         string   `json:"checkout"`
	LaneID           string   `json:"lane_id"`
	RunID            string   `json:"run_id"`
	ItemID           string   `json:"item_id"`
	Ref              string   `json:"ref"`
	Holds            string   `json:"holds"`
	UncommittedFiles []string `json:"uncommitted_files,omitempty"`
	UncommittedCount int      `json:"uncommitted_count,omitempty"`
	UnretainedHead   string   `json:"unretained_head,omitempty"`
	DeliveryTip      string   `json:"delivery_tip,omitempty"`
}

const (
	MaxLeftoverPayloadFiles = 20
	MaxLeftoverHoldsFiles   = 5
)

func init() {
	if err := event.Register(ForkLeftoverKind, drainmodel.Utility); err != nil {
		panic(err)
	}
}

func ParsePorcelainZ(out string) []string {
	parts := strings.Split(out, "\x00")
	var paths []string
	for i := 0; i < len(parts); i++ {
		entry := parts[i]
		if len(entry) < 4 {
			continue
		}
		xy := entry[:2]
		path := entry[3:]
		if path != "" {
			paths = append(paths, path)
		}
		if strings.ContainsAny(xy, "RC") && i+1 < len(parts) {
			i++
		}
	}
	slices.Sort(paths)
	return slices.Compact(paths)
}

func FormatForkLeftoverHolds(files []string, totalFiles int, unretainedHead, deliveryTip string) string {
	var parts []string
	if totalFiles > 0 {
		switch {
		case len(files) == 0:
			parts = append(parts, "uncommitted work")
		case totalFiles == 1:
			parts = append(parts, fmt.Sprintf("uncommitted work (1 file: %s)", files[0]))
		case totalFiles <= MaxLeftoverHoldsFiles && len(files) == totalFiles:
			parts = append(parts, fmt.Sprintf("uncommitted work (%d files: %s)", totalFiles, strings.Join(files, ", ")))
		default:
			shown := files
			if len(shown) > MaxLeftoverHoldsFiles {
				shown = shown[:MaxLeftoverHoldsFiles]
			}
			more := totalFiles - len(shown)
			parts = append(parts, fmt.Sprintf("uncommitted work (%d files: %s, and %d more)", totalFiles, strings.Join(shown, ", "), more))
		}
	}
	if unretainedHead != "" {
		parts = append(parts, fmt.Sprintf("unretained commits at %s (delivery tip %s)", ShortLeftoverSHA(unretainedHead), ShortLeftoverSHA(deliveryTip)))
	}
	return strings.Join(parts, " and ")
}

func ShortLeftoverSHA(sha string) string {
	if len(sha) > 8 {
		return sha[:8]
	}
	return sha
}
