package desk

import (
	"bufio"
	"encoding/json"
	"os"

	"github.com/mschulkind-oss/tillr-run/run"
)

// DesignTranscriptAvailable reports whether a recorded designer transcript
// is still present on disk (or was not recorded, leaving SessionTurn to the adapter).
func DesignTranscriptAvailable(rec *run.Record) bool {
	if rec == nil {
		return false
	}
	transcript := ""
	for _, ref := range rec.ArtifactRefs {
		switch ref.Kind {
		case "transcript":
			transcript = ref.Ref
		case "log":
			f, err := os.Open(ref.Ref)
			if err != nil {
				continue
			}
			scan := bufio.NewScanner(f)
			scan.Buffer(make([]byte, 64<<10), 16<<20)
			for scan.Scan() {
				var event struct{ Type, Transcript string }
				if json.Unmarshal(scan.Bytes(), &event) == nil && event.Type == "session" && event.Transcript != "" {
					transcript = event.Transcript
				}
			}
			f.Close()
		}
	}
	if transcript == "" {
		return true
	}
	info, err := os.Stat(transcript)
	return err == nil && info.Mode().IsRegular()
}
