package competition

import (
	"github.com/mschulkind-oss/tillr/event"
	"github.com/mschulkind-oss/tillr/store"
)

// RoundSettledKind is the event kind appended when a competition round settles.
const RoundSettledKind = "drain.competition-round-settled"

// CompetitionDDL defines the SQLite tables for multi-round competition rounds,
// entries, and 1-5 star ratings.
const CompetitionDDL = `CREATE TABLE IF NOT EXISTS competition_rounds (
	item_id TEXT NOT NULL,
	attempt INTEGER NOT NULL,
	round INTEGER NOT NULL,
	rubric_sha256 TEXT NOT NULL DEFAULT '',
	rubric_json TEXT NOT NULL DEFAULT '',
	entrant_count INTEGER NOT NULL DEFAULT 0,
	advance_limit INTEGER NOT NULL DEFAULT 0,
	variations_per_winner INTEGER NOT NULL DEFAULT 0,
	state TEXT NOT NULL DEFAULT '',
	settled_at TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (item_id, attempt, round)
);
CREATE TABLE IF NOT EXISTS competition_entries (
	item_id TEXT NOT NULL,
	attempt INTEGER NOT NULL,
	entry_id TEXT NOT NULL,
	round INTEGER NOT NULL,
	parent_entry_id TEXT NOT NULL DEFAULT '',
	slot_label TEXT NOT NULL DEFAULT '',
	node_id TEXT NOT NULL DEFAULT '',
	run_id TEXT NOT NULL DEFAULT '',
	seat TEXT NOT NULL DEFAULT '',
	backend TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	bundle_location TEXT NOT NULL DEFAULT '',
	bundle_sha256 TEXT NOT NULL DEFAULT '',
	entrypoint TEXT NOT NULL DEFAULT '',
	git_ref TEXT NOT NULL DEFAULT '',
	rank INTEGER NOT NULL DEFAULT 0,
	advanced INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (item_id, attempt, entry_id)
);
CREATE TABLE IF NOT EXISTS competition_ratings (
	item_id TEXT NOT NULL,
	attempt INTEGER NOT NULL,
	entry_id TEXT NOT NULL,
	round INTEGER NOT NULL,
	judge_node_id TEXT NOT NULL DEFAULT '',
	judge_run_id TEXT NOT NULL DEFAULT '',
	judge_backend TEXT NOT NULL DEFAULT '',
	judge_model TEXT NOT NULL DEFAULT '',
	overall_stars INTEGER NOT NULL CHECK (overall_stars BETWEEN 1 AND 5),
	weighted_score REAL NOT NULL DEFAULT 0,
	criterion_stars_json TEXT NOT NULL DEFAULT '',
	strengths TEXT NOT NULL DEFAULT '',
	weaknesses TEXT NOT NULL DEFAULT '',
	variation_guidance TEXT NOT NULL DEFAULT '',
	recorded_at TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (item_id, attempt, entry_id, round)
);`

func init() {
	if err := store.RegisterDDL("drain-competition", CompetitionDDL); err != nil {
		panic(err)
	}
	if err := event.Register(RoundSettledKind, "drain"); err != nil {
		panic(err)
	}
}
