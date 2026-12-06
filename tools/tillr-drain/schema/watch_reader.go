package schema

import (
	"database/sql"
	"errors"

	"github.com/mschulkind-oss/tillr/watch"
)

func init() {
	if err := watch.RegisterWorkflowTableReader("tillr-drain", workflowTableReader{}); err != nil {
		panic(err)
	}
}

type workflowTableReader struct{}

func (workflowTableReader) ProbeWorkflows(rd watch.StateQuerier) error {
	rows, err := rd.Query(`SELECT workflow FROM workflow_selections WHERE item_id IS NULL LIMIT 0`)
	if err != nil {
		return err
	}
	return rows.Close()
}

func (workflowTableReader) GetWorkflow(rd watch.StateQuerier, itemID string) (string, bool, error) {
	var wf sql.NullString
	err := rd.QueryRow(`SELECT workflow FROM workflow_selections WHERE item_id = ?`, itemID).Scan(&wf)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return wf.String, wf.Valid, nil
}

func (workflowTableReader) ListAllWorkflows(rd watch.StateQuerier) (map[string]string, error) {
	rows, err := rd.Query(`SELECT item_id, workflow FROM workflow_selections`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]string{}
	for rows.Next() {
		var id string
		var wf sql.NullString
		if err := rows.Scan(&id, &wf); err != nil {
			return nil, err
		}
		if wf.Valid {
			out[id] = wf.String
		}
	}
	return out, rows.Err()
}
