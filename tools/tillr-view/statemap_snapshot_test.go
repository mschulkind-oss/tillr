package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/testbin"
	"github.com/mschulkind-oss/tillr/tools/statemap/export"
	"github.com/mschulkind-oss/tillr/tools/statemap/verify"
)

func TestPilotAtlasSnapshot(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	specPath := filepath.Join(root, "item.sm")
	source, err := os.ReadFile("../tillr-item/item/item-store.sm")
	if err != nil {
		t.Fatal(err)
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(specPath, source)
	machines, err := verify.LoadCanonical(root, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "state.db")
	writer, err := store.InitFixture(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()

	args := []string{"statemap-snapshot", "--root", root, "--store", path}
	decode := func(t *testing.T, data string) *export.Overlay {
		t.Helper()
		ov, err := export.ParseOverlay(strings.NewReader(data), machines)
		if err != nil {
			t.Fatal(err)
		}
		return ov
	}
	capture := func(t *testing.T) string {
		t.Helper()
		code, out := captureStdoutDiscovery(t, func() int { return run(args) })
		if code != 0 {
			t.Fatalf("statemap-snapshot exit=%d, out=%q", code, out)
		}
		return out
	}
	assertCounts := func(t *testing.T, ov *export.Overlay, items, traced, steps int) {
		t.Helper()
		if ov.Items == nil || *ov.Items != items || ov.Traced == nil || *ov.Traced != traced ||
			ov.Observations == nil || *ov.Observations != steps {
			t.Fatalf("want items=%d traced=%d observations=%d, got %v %v %v", items, traced, steps, ov.Items, ov.Traced, ov.Observations)
		}
	}

	t.Run("help and discovery", func(t *testing.T) {
		for _, command := range [][]string{{"--help"}, {"statemap-snapshot", "--help"}, {"__schema"}} {
			code, out := captureStdoutDiscovery(t, func() int { return run(command) })
			if code != 0 || !strings.Contains(out, "statemap-snapshot") || !strings.Contains(out, "-store") {
				t.Fatalf("%v: exit=%d, out=%q", command, code, out)
			}
		}
	})
	t.Run("empty store", func(t *testing.T) {
		ov := decode(t, capture(t))
		assertCounts(t, ov, 0, 0, 0)
		if len(ov.Machines) != 1 || len(ov.Machines[0].Counts) != 6 || len(ov.Machines[0].Traces) != 0 {
			t.Fatalf("unexpected empty projection: %+v", ov.Machines)
		}
		for _, c := range ov.Machines[0].Counts {
			if *c.Count != 0 {
				t.Fatalf("state %s has nonzero count: %d", c.State, *c.Count)
			}
		}
	})

	const forbidden = "FORBIDDEN-command-prompt-environment"
	var first, last int64
	if err := writer.WriteTx(ctx, func(tx *store.Tx) error {
		for i := 0; i < 21; i++ {
			// All but item-20 tie on timestamp, so item-19 falls out of the
			// sample. The excluded item still contributes to the counts.
			if _, err := tx.Exec(`INSERT INTO items(item_id, title, task, state, updated_at)
				VALUES(?, ?, ?, 'in-queue', ?)`, fmt.Sprintf("item-%02d", i), forbidden, forbidden, 100+i/20); err != nil {
				return err
			}
		}
		for i := 0; i < 51; i++ {
			kind := "item.update"
			if i == 0 {
				kind = "item.add"
			}
			res, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload)
				VALUES(100, ?, 'item', 'item-20', json_object('state','in-queue','prompt',?,'command',?,'env',?))`, kind, forbidden, forbidden, forbidden)
			if err != nil {
				return err
			}
			last, err = res.LastInsertId()
			if err != nil {
				return err
			}
			if i == 0 {
				first = last
			}
		}
		_, err := tx.Exec(`INSERT INTO events(ts, kind, object_type, object_id, payload) VALUES
			(101,'item.update','item','item-20',json_object('state',?)),
			(102,'item.not-allowlisted','item','item-20','{"state":"closed"}'),
			(103,'item.update','run','item-20','{"state":"closed"}')`, forbidden)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	readFile := func(t *testing.T, path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	var overlay string
	t.Run("bounded sparse observations and unchanged store", func(t *testing.T) {
		db, wal := readFile(t, path), readFile(t, path+"-wal")
		head, err := writer.EventHeadSeq()
		if err != nil {
			t.Fatal(err)
		}
		overlay = capture(t)
		if strings.Contains(overlay, forbidden) {
			t.Fatal("snapshot disclosed forbidden text")
		}
		ov := decode(t, overlay)
		assertCounts(t, ov, 21, 20, 50)
		m := ov.Machines[0]
		for _, c := range m.Counts {
			want := 0
			if c.State == "in-queue" {
				want = 21
			}
			if *c.Count != want {
				t.Fatalf("count %s = %d, want %d", c.State, *c.Count, want)
			}
		}
		tr := m.Traces[0]
		if tr.ID != "item-20" || len(tr.Steps) != 50 || tr.Steps[0].Seq != first+1 || tr.Steps[49].Seq != last {
			t.Fatalf("wrong newest mapped observations: %+v", tr)
		}
		for _, st := range tr.Steps {
			if st.State != "in-queue" {
				t.Fatalf("unexpected observed state: %+v", st)
			}
		}
		for i, tr := range m.Traces[1:] {
			if tr.ID != fmt.Sprintf("item-%02d", i) || len(tr.Steps) != 0 {
				t.Fatalf("tie order or trace invented from current state: %+v", tr)
			}
		}
		if got, err := writer.EventHeadSeq(); err != nil || got != head {
			t.Fatalf("event head after capture: %d, %v; want %d", got, err, head)
		}
		if !bytes.Equal(db, readFile(t, path)) || !bytes.Equal(wal, readFile(t, path+"-wal")) {
			t.Fatal("snapshot rewrote database or WAL bytes")
		}
	})
	t.Run("writer commits across capture", func(t *testing.T) {
		baseline, err := definition.ForReader(nil)
		if err != nil {
			t.Fatal(err)
		}
		reader, err := store.OpenRead(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Close()
		if err := reader.ReadTx(ctx, func(r *store.Reader) error {
			// Pin the same committed snapshot the capture uses on its first read.
			if _, err := definition.ForReader(r); err != nil {
				return err
			}
			if err := writer.WriteTx(ctx, func(tx *store.Tx) error {
				_, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES('newest','new','not-started',200);
					INSERT INTO events(ts,kind,object_type,object_id,payload) VALUES(200,'item.add','item','newest','{"state":"not-started"}')`)
				return err
			}); err != nil {
				return err
			}
			ov, err := readStatemapSnapshot(r, baseline)
			if err != nil {
				return err
			}
			assertCounts(t, &ov, 21, 20, 50)
			if got := ov.Machines[0].Traces[0].ID; got != "item-20" {
				t.Fatalf("old snapshot got new trace: %s", got)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		next := decode(t, capture(t))
		assertCounts(t, next, 22, 20, 51)
		if tr := next.Machines[0].Traces[0]; tr.ID != "newest" || len(tr.Steps) != 1 || tr.Steps[0].State != "not-started" {
			t.Fatalf("new snapshot missed commit: %+v", tr)
		}
	})
	t.Run("C8 import and stale rejection", func(t *testing.T) {
		bin := testbin.New("statemap", "../statemap", "./cmd/statemap")
		t.Cleanup(bin.Cleanup)
		out := filepath.Join(t.TempDir(), "atlas.html")
		overlayPath := filepath.Join(t.TempDir(), "snapshot.json")
		write(overlayPath, []byte(overlay))
		importOverlay := func() ([]byte, error) {
			return exec.CommandContext(ctx, bin.Path(t), "export", "--html", "--root", root, "--overlay", overlayPath, "--out", out).CombinedOutput()
		}
		if log, err := importOverlay(); err != nil {
			t.Fatalf("statemap export: %v: %s", err, log)
		}
		atlas := readFile(t, out)
		if !bytes.Contains(atlas, []byte(export.GraphDigest(machines))) || !bytes.Contains(atlas, []byte("items 21 · traced 20 · observations 50")) {
			t.Fatal("atlas missing graph digest or snapshot counts")
		}
		write(specPath, bytes.ReplaceAll(source, []byte("enqueue"), []byte("queue")))
		t.Cleanup(func() { write(specPath, source) })
		if log, err := importOverlay(); err == nil || !bytes.Contains(log, []byte("stale overlay")) {
			t.Fatalf("changed graph accepted overlay: err=%v: %s", err, log)
		}
		if !bytes.Equal(atlas, readFile(t, out)) {
			t.Fatal("stale overlay replaced atlas")
		}
		write(specPath, bytes.ReplaceAll(source, []byte("blocked"), []byte("waiting")))
		if got, err := captureStatemapSnapshot(ctx, root, path); err == nil || len(got) != 0 {
			t.Fatalf("capture accepted incompatible item graph: %v", err)
		}
	})
	t.Run("oversize has no output", func(t *testing.T) {
		if err := writer.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := tx.Exec(`INSERT INTO items(item_id,title,state,updated_at) VALUES(?,'huge','not-started',300)`, strings.Repeat("x", export.MaxOverlayBytes+1))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		code, out := captureStdoutDiscovery(t, func() int { return run(args) })
		if code == 0 || out != "" {
			t.Fatalf("oversize snapshot exit=%d, bytes=%d", code, len(out))
		}
	})
	t.Run("custom charter gives total only", func(t *testing.T) {
		baseline, err := definition.ForReader(nil)
		if err != nil {
			t.Fatal(err)
		}
		custom := strings.Replace(baseline.Content, `"git-lean"`, `"custom"`, 1)
		if _, err := definition.Set(ctx, writer, []byte(custom)); err != nil {
			t.Fatal(err)
		}
		ov := decode(t, capture(t))
		if ov.Items == nil || *ov.Items != 23 || ov.Traced != nil || ov.Observations != nil || len(ov.Machines) != 0 {
			t.Fatalf("unexpected custom charter projection: %+v", ov)
		}
	})
}
