package triage

import (
	"strings"

	"github.com/mschulkind-oss/tillr-item/item"
)

// DecorateOwnerQuestion attaches a landed owner question's provenance to c.
func DecorateOwnerQuestion(c item.Conflict, runID, report, file, id string) item.Conflict {
	c.QuestionRef = file + "#" + id
	c.QuestionRunID = runID
	if !strings.Contains(c.Text, "\n\nDesign run "+runID+":\n") || !strings.Contains(c.Text, "\n\nOwner question: "+c.QuestionRef) {
		c.Text += "\n\nDesign run " + runID + ":\n" + strings.TrimSpace(report) + "\n\nOwner question: " + c.QuestionRef
	}
	c.DesignRunID = runID
	return c
}
