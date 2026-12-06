package contradictions

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPendingReadsAndClearRemoves(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "k1"+Suffix)
	if err := os.WriteFile(good, []byte(`{"key":"k1","tests":[{"selector":"go-test:m:p:TestA","first_line":"x"}]}`), 0o644); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"bad" + Suffix: "{", "empty" + Suffix: `{"tests":[]}`, "k.pass.json": "{}"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	recs := Pending(dir)
	if len(recs) != 1 || recs[0].Tests[0].Selector != "go-test:m:p:TestA" {
		t.Fatalf("Pending = %+v, want one record for TestA", recs)
	}
	Clear(recs[0])
	if len(Pending(dir)) != 0 {
		t.Fatal("record remained after Clear")
	}
	if len(Pending(filepath.Join(dir, "missing"))) != 0 {
		t.Fatal("missing dir has records")
	}
}
