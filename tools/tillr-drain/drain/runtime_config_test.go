package drain

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr/store"
)

func TestSeatShareEpochSchemaAndConfigEventsCarryLoopPresence(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "state.db")
	s, err := store.Open(ctx, path, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	if err := Scale(ctx, path, 3); err != nil {
		t.Fatal(err)
	}
	r, err := store.OpenRead(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	err = r.ReadTx(ctx, func(rd *store.Reader) error {
		var cols int
		if err := rd.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('seat_share_epochs') WHERE name IN ('seat','since_seq','shares_json','updated_at')`).Scan(&cols); err != nil {
			return err
		}
		if cols != 4 {
			t.Errorf("seat_share_epochs has %d of its 4 columns", cols)
		}
		var raw []byte
		if err := rd.QueryRow(`SELECT payload FROM events WHERE kind='drain.config-changed'`).Scan(&raw); err != nil {
			return err
		}
		var p map[string]any
		if err := json.Unmarshal(raw, &p); err != nil {
			return err
		}
		if p["key"] != "ordinary_lanes" || p["value"] != float64(3) || p["previous"] != nil || p["source"] != "operator" || p["updated_by"] == "" {
			t.Errorf("event payload = %v", p)
		}
		if live, ok := p["loop_present"].(bool); !ok || live {
			t.Errorf("loop_present = %v, want false with no loop running", p["loop_present"])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
