package drain

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/tlog"
)

func TestTLogStructuredDrainSpans(t *testing.T) {
	var records []map[string]any
	flush, err := tlog.Init(tlog.Config{Levels: "drain=debug", Root: t.TempDir(), Binary: "tillr-drain", Sink: func(b []byte) error {
		var record map[string]any
		if err := json.Unmarshal(b, &record); err != nil {
			return err
		}
		records = append(records, record)
		return nil
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, module := range []tlog.Module{tlog.DrainPass, tlog.DrainWake, tlog.DrainPlan} {
		next, span := tlog.Start(ctx, module, tlog.Debug, "test_boundary")
		ctx = next
		span.End("ok", tlog.Str("wake_reason", "notification"))
	}
	flush()
	if len(records) != 6 {
		t.Fatalf("got %d structured records, want start/end for pass, wake, plan", len(records))
	}
	ends := 0
	for _, record := range records {
		if record["msg"] != "span.end" {
			continue
		}
		ends++
		if _, ok := record["dur_ms"]; !ok {
			t.Fatalf("span end lacks dur_ms: %#v", record)
		}
		if _, ok := record["module"]; !ok {
			t.Fatalf("span end lacks module: %#v", record)
		}
	}
	if ends != 3 {
		t.Fatalf("got %d span ends, want 3", ends)
	}
}

func TestTLogDisabledHasNoOutputOrFilesystemEffects(t *testing.T) {
	root := t.TempDir()
	flush, err := tlog.Init(tlog.Config{Levels: "all=off", Root: root, Binary: "tillr-drain"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, span := tlog.Start(context.Background(), tlog.DrainPass, tlog.Debug, "disabled")
	span.End("ok")
	tlog.Event(ctx, tlog.DrainWake, tlog.Info, "disabled")
	flush()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("disabled logging created filesystem entries: %v", entries)
	}
	if strings.Contains(strings.Join(entriesNames(entries), " "), "tillr-drain") {
		t.Fatal("disabled logging created a log file")
	}
}

func entriesNames(entries []os.DirEntry) []string {
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = filepath.Base(entry.Name())
	}
	return names
}
