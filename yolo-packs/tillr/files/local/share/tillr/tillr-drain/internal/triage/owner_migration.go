package triage

import (
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
)

// OwnerReport is the latest design statement, not the worker report it answered.
func OwnerReport(c item.Conflict) string {
	report := c.Text
	if i := strings.LastIndex(report, "\n\nDesign run "); i >= 0 {
		if _, tail, ok := strings.Cut(report[i+2:], ":\n"); ok {
			return tail
		}
	}
	return report
}
