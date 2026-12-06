package roll

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestRecordFailureSideDutyAlarm(t *testing.T) {
	dir := t.TempDir()
	// A drain that refuses the record, as for a store it cannot open, leaves the side-duty alarm file.
	installProviders(t).refuseRecords(t)
	missingStore := filepath.Join(dir, "missing.db")
	var stderr bytes.Buffer
	RecordFailure(&Deps{Stderr: &stderr}, missingStore, "abcdef1234567890", "test", "go test failed")

	alarmPath := missingStore + ".roll-side-duty-alarm.json"
	raw, err := os.ReadFile(alarmPath)
	if err != nil {
		t.Fatalf("expected side-duty alarm file %s: %v (stderr: %s)", alarmPath, err, stderr.String())
	}
	var rec rollSideDutyAlarm
	if err := json.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.Duty != "roll-failure-record" || rec.Step != "test" || rec.Error == "" {
		t.Fatalf("unexpected side-duty alarm record: %+v", rec)
	}
}
