package testbudgets

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHeavyCadenceAbsentAndDefaults(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p, absent, err := ReadHeavyCadenceRepo(dir)
	if err != nil {
		t.Fatalf("absent file: %v", err)
	}
	if !absent || p.Present || p.Enabled() || p.DecoupleTrunk {
		t.Fatalf("absent = %+v, absent=%v", p, absent)
	}

	p2, err := ParseHeavyCadenceBytes([]byte(`{"landing_strategy":"after-merge"}`), "gate-policy.json")
	if err != nil {
		t.Fatalf("omitted key: %v", err)
	}
	if p2.Present || p2.Enabled() || p2.DecoupleTrunk {
		t.Fatalf("omitted key = %+v", p2)
	}

	p3, err := ParseHeavyCadenceBytes([]byte(`{"heavy_cadence":{}}`), "gate-policy.json")
	if err != nil {
		t.Fatalf("empty heavy_cadence: %v", err)
	}
	if !p3.Present || !p3.DecoupleTrunk || p3.Enabled() {
		t.Fatalf("empty heavy_cadence = %+v, want Present=true DecoupleTrunk=true Enabled=false", p3)
	}
}

func TestHeavyCadenceValidAndInvalid(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "config", "tillr", "gate-policy.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{
		"heavy_cadence": {
			"interval_minutes": 60,
			"commit_threshold": 5,
			"decouple_trunk": true
		}
	}`), 0o644); err != nil {
		t.Fatal(err)
	}
	p, absent, err := ReadHeavyCadenceRepo(dir)
	if err != nil || absent {
		t.Fatalf("valid: p=%+v absent=%v err=%v", p, absent, err)
	}
	if !p.Present || !p.Enabled() || p.IntervalMinutes != 60 || p.CommitThreshold != 5 || !p.DecoupleTrunk {
		t.Fatalf("parsed = %+v", p)
	}

	for _, tc := range []struct {
		raw  string
		want string
	}{
		{`{"heavy_cadence":null}`, "heavy_cadence=null"},
		{`{"heavy_cadence":{"interval_minutes":-1}}`, "interval_minutes"},
		{`{"heavy_cadence":{"commit_threshold":"5"}}`, "commit_threshold"},
		{`{"heavy_cadence":{"decouple_trunk":"yes"}}`, "decouple_trunk"},
		{`{"heavy_cadence":{"extra":1}}`, "unknown field"},
	} {
		if _, err := ParseHeavyCadenceBytes([]byte(tc.raw), "gate-policy.json"); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("raw=%s: got err=%v, want %q", tc.raw, err, tc.want)
		}
	}
}
