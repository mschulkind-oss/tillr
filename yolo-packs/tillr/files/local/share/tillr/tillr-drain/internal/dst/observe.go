package dst

import (
	"context"
	"fmt"

	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

type Event struct {
	Seq                      int64
	Kind, ObjectType, Object string
}
type Lane struct {
	ID               string
	Found            bool
	State, Retention string
	Epoch            int64
	Owner            *string
	Until            *int64
}
type Item struct{ ID, State string }
type Snapshot struct {
	Events []Event
	Items  []Item
	Lanes  []Lane
}
type Cursor int64

// Capture reads one consistent cut. The adapter copies pending work and
// selected event payloads inside the same transaction. Even ignored events
// advance the cursor, but only after the entire observation succeeds.
func (c *Cursor) Capture(ctx context.Context, path string, items, lanes []string, selectEvent func(event.Event) bool, read func(*store.Reader, []event.Event) error) (Snapshot, error) {
	var s Snapshot
	db, err := store.OpenRead(ctx, path)
	if err != nil {
		return s, err
	}
	defer db.Close()
	next := int64(*c)
	err = db.ReadTx(ctx, func(r *store.Reader) error {
		events, err := r.Events(next)
		if err != nil {
			return err
		}
		var selected []event.Event
		for _, e := range events {
			if e.Seq <= next {
				return fmt.Errorf("event sequence %d after %d", e.Seq, next)
			}
			next = e.Seq
			if !selectEvent(e) {
				continue
			}
			v := Event{Seq: e.Seq, Kind: e.Kind, ObjectType: e.ObjectType}
			if e.ObjectID != nil {
				v.Object = *e.ObjectID
			}
			s.Events = append(s.Events, v)
			selected = append(selected, e)
		}
		for _, id := range items {
			row := Item{ID: id}
			if err := r.QueryRow(`SELECT state FROM items WHERE item_id=?`, id).Scan(&row.State); err != nil {
				return err
			}
			s.Items = append(s.Items, row)
		}
		for _, id := range lanes {
			l := Lane{ID: id}
			l.Retention, l.Epoch, l.Owner, l.Until, l.Found, err = run.ReadLaneEpoch(r, id)
			if err != nil {
				return err
			}
			if l.Found {
				if err := r.QueryRow(`SELECT state FROM lanes WHERE lane_id=?`, id).Scan(&l.State); err != nil {
					return err
				}
			}
			s.Lanes = append(s.Lanes, l)
		}
		return read(r, selected)
	})
	if err == nil {
		*c = Cursor(next)
	}
	return s, err
}
