package watch

import (
	"database/sql"
	"strings"
	"testing"
)

func TestActiveAlertQueriesUsePartialIndexes(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(alertEpisodesDDL + alertEpisodesUnsettledIndexDDL); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, query, index string
	}{
		{"live status", `SELECT alert_id FROM alert_episodes WHERE state<>'resolved' ORDER BY opened_seq, alert_id`, "alert_episodes_active_status"},
		{"unsettled reminders", `SELECT alert_id FROM alert_episodes WHERE settlement_state<>'settled' AND state<>'resolved'`, "alert_episodes_unsettled"},
	}
	for _, tc := range cases {
		rows, err := db.Query(`EXPLAIN QUERY PLAN ` + tc.query)
		if err != nil {
			t.Fatal(err)
		}
		var details []string
		for rows.Next() {
			var id, parent, unused int
			var detail string
			if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			details = append(details, detail)
		}
		if err := rows.Close(); err != nil {
			t.Fatal(err)
		}
		if plan := strings.Join(details, "; "); !strings.Contains(plan, tc.index) {
			t.Errorf("%s plan = %q, want %s", tc.name, plan, tc.index)
		}
	}
}
