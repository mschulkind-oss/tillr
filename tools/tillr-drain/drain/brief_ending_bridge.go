package drain

import "github.com/mschulkind-oss/tillr-drain/internal/briefending"

const (
	endingCapabilityFile  = briefending.EndingCapabilityFile
	callEndingRequired    = briefending.CallEndingRequired
	finishing             = briefending.Finishing
	noChangeMarkerLine    = briefending.NoChangeMarkerLine
	noChangeFinishingNote = briefending.NoChangeFinishingNote
)

func stagedEndingCapability(dir string) (string, error) {
	return briefending.StagedEndingCapability(dir)
}

func callEndingBrief(body string) (string, error) {
	return briefending.CallEndingBrief(body)
}

func addNoChangeToFinishing(ending string) string {
	return briefending.AddNoChangeToFinishing(ending)
}
