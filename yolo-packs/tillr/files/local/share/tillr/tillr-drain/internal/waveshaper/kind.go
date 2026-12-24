package waveshaper

import "github.com/mschulkind-oss/tillr/event"

// EventKind is the one event a wave-shaper attempt appends. The drain loop is its only writer.
const EventKind = "drain.wave-shaped"

func init() {
	if err := event.Register(EventKind, "drain"); err != nil {
		panic(err)
	}
}
