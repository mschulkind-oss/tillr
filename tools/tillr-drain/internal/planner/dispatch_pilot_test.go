package planner

import (
	"path/filepath"
	"testing"

	"github.com/mschulkind-oss/tillr-drain/internal/runtimeconfig"
	"github.com/mschulkind-oss/tillr-drain/schema/ddl"
	"github.com/mschulkind-oss/tillr/heavy"
	"github.com/mschulkind-oss/tillr/store"
)

func TestPilotRecoveryAttachmentNeedsCredentials(t *testing.T) {
	ctx := t.Context()
	s, err := store.Open(ctx, filepath.Join(t.TempDir(), "state.db"), true)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		for _, q := range []string{
			ddl.RecoveryEpisodeDDL, heavy.RoadmapMilestonesDDL,
			`INSERT INTO roadmap_milestones(roadmap_file,position,heading,milestone_id,line) VALUES('roadmap.md',1,'Milestone','ms-pilot',1)`,
			`INSERT INTO items(item_id,title,state,roadmap_file,roadmap_milestone,intake_source,repair_kind,updated_at) VALUES
    ('root','root','in-queue','roadmap.md','Milestone','','',1),
    ('generated','generated','in-queue','','','generated','defect',1),
    ('unrecognized','unrecognized','in-queue','','','generated','bogus',1),
    ('wrong-source','wrong-source','in-queue','','','request','defect',1),
    ('member','member','in-queue','','','','',1),
    ('settled','settled','in-queue','','','generated','defect',1)`,
			`INSERT INTO recovery_episodes(episode_id,root_id,item_id,slot,cause,state,child_id,created_at,updated_at)
    SELECT item_id,'root','root',item_id,'test',CASE WHEN item_id='settled' THEN 'settled' ELSE 'awaiting' END,item_id,1,1 FROM items WHERE item_id!='root'`,
		} {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		cutoff := &heavy.MilestoneCutoff{Kind: "milestone", MilestoneID: "ms-pilot", Rank: "a"}
		pilot := &runtimeconfig.DispatchPilot{State: runtimeconfig.PilotActive, MilestoneID: "ms-pilot", RootIDs: []string{"root"}}
		admitted, err := pilotDispatchAdmitted(r, pilot, cutoff, map[string]bool{"root": true, "member": true})
		if err != nil {
			return err
		}
		if len(admitted) != 3 || !admitted["root"] || !admitted["member"] || !admitted["generated"] {
			t.Fatalf("admitted=%v", admitted)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
