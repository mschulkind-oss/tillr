package watch

// UnroutedEpisode is a resolved episode nobody has investigated and no queue
// item answers: the input to the drain's auto-filing (D-TW-AF5, OQ-TWAF2).
type UnroutedEpisode struct {
	AlertID    string `json:"alert_id"`
	RuleID     string `json:"rule_id"`
	SubjectKey string `json:"subject_key"`
	Severity   string `json:"severity"`
}

// ReadUnroutedResolvedEpisodes lists resolved, uninvestigated episodes that have
// no tracking item, no filed or fix link, and no triage claim or outcome. It is
// read-only: tillr-watch observes, and tillr-drain files the item.
func ReadUnroutedResolvedEpisodes(rd StateQuerier) ([]UnroutedEpisode, error) {
	hasAlerts, err := tableExists(rd, "alert_episodes")
	if err != nil || !hasAlerts {
		return nil, err
	}
	hasSettle, err := hasSettlementColumns(rd)
	if err != nil || !hasSettle {
		return nil, err
	}
	conds := []string{
		`state = 'resolved'`,
		`COALESCE(NULLIF(settlement_state, ''), 'uninvestigated') = 'uninvestigated'`,
	}
	for _, col := range []struct{ name, cond string }{
		{"tracking_item_id", `COALESCE(tracking_item_id, '') = ''`},
		{"active_triage_run_id", `active_triage_run_id IS NULL`},
		{"triage_state", `COALESCE(NULLIF(triage_state, ''), 'untriaged') = 'untriaged'`},
	} {
		ok, err := alertEpisodesHasColumn(rd, col.name)
		if err != nil {
			return nil, err
		}
		if ok {
			conds = append(conds, col.cond)
		}
	}
	hasLinks, err := tableExists(rd, "alert_item_links")
	if err != nil {
		return nil, err
	}
	if hasLinks {
		conds = append(conds, `NOT EXISTS (SELECT 1 FROM alert_item_links l WHERE l.alert_id = alert_episodes.alert_id AND l.relation IN ('filed', 'fix-fault', 'fix-rule'))`)
	}
	q := `SELECT alert_id, rule_id, subject_key, severity FROM alert_episodes WHERE `
	for i, c := range conds {
		if i > 0 {
			q += ` AND `
		}
		q += c
	}
	q += ` ORDER BY opened_seq ASC, alert_id ASC`
	rows, err := rd.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []UnroutedEpisode
	for rows.Next() {
		var ep UnroutedEpisode
		if err := rows.Scan(&ep.AlertID, &ep.RuleID, &ep.SubjectKey, &ep.Severity); err != nil {
			return nil, err
		}
		out = append(out, ep)
	}
	return out, rows.Err()
}
