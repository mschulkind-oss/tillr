package competition

import (
	"github.com/mschulkind-oss/tillr-drain/schema/ddl"
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// RoundSettledKind is the event kind appended when a competition round settles.
const RoundSettledKind = "drain.competition-round-settled"

// CompetitionDDL defines the SQLite tables for multi-round competition rounds,
// entries, and 1-5 star ratings.
const CompetitionDDL = ddl.CompetitionDDL

func init() {
	if err := store.RegisterDDL("drain-competition", CompetitionDDL); err != nil {
		panic(err)
	}
	if err := event.Register(RoundSettledKind, "drain"); err != nil {
		panic(err)
	}
}
