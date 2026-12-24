package drain

import (
	"context"
	"os"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/internal/flowgraph"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-run/run"
	"github.com/mschulkind-oss/tillr/store"
)

func designContinuationWork(c item.Conflict, work *pendingWork) *pendingWork {
	if c.Status == "raised" && c.DesignRunID != "" && c.TriageVersion == "" && work != nil && work.DesignQuotaBackend == "" && work.Decision.RunRequest != nil && work.Decision.RunRequest.RunID == c.DesignRunID {
		return work
	}
	return nil
}

// A design repair is a new judged run, not a second examination of the refused run.
// Pi identifies its session within the original cwd, so plan reserves that lane.
func (l *Loop) prepareDesignContinuation(ctx context.Context, r *store.Reader, d *Decision, work *pendingWork, base *string) error {
	c := d.BlockConflict
	if c == nil || designContinuationWork(*c, work) == nil {
		return nil
	}
	origin := c.DesignRunID
	sameLane := d.LaneID == work.Decision.LaneID
	rec, err := terminalRecord(r, origin)
	if err != nil {
		return err
	}
	d.DesignContinuationFrom = origin
	var session string
	if sameLane {
		session, err = ReadSessionID(RunDir(l.cfg.Root, origin))
		if err != nil {
			return err
		}
	}
	old := work.Decision.RunRequest
	available := session != "" && designTranscriptAvailable(rec)
	why := "is unavailable"
	if !sameLane {
		why = "is on another lane"
	}
	if available && (old.Backend != d.RunRequest.Backend || old.Route() != d.RunRequest.Route()) {
		available = false
		why = "ran on backend " + old.Backend + " rather than " + d.RunRequest.Backend
	}
	if d.BackendMove == nil && old.Backend != "" && d.RunRequest != nil && old.Backend != d.RunRequest.Backend {
		d.BackendMove = &BackendMove{
			ItemID:      d.ItemID,
			Seat:        "design",
			RunID:       d.RunRequest.RunID,
			FromBackend: old.Backend,
			ToBackend:   d.RunRequest.Backend,
			Reason:      "profile-changed",
		}
	}
	if available && len(old.Command) > 0 {
		capability, err := os.ReadFile(filepath.Join(filepath.Dir(old.Command[0]), "pause-kind"))
		if err == nil && strings.TrimSpace(string(capability)) == run.PauseCannotResume {
			available = false
			why = "cannot be resumed by its adapter"
		}
	}
	next := *c
	next.Text += "\n\nThe recorded session for design run " + origin + " " + why + "; starting a fresh design session."
	if available {
		request := *d.RunRequest
		d.RunRequest = &request
		d.RunRequest.Backend, d.RunRequest.Command = old.Backend, old.Command
		d.RunRequest.SessionTurn = true
		d.RunRequest.ResumePrompt = flowgraph.AppendConflictContinuationPayload("Continue the same design session. The current conflict and feedback follow:", l.cfg.Root, d.RunRequest.RunID, c)
		d.DesignerSessionID = session
		d.SelectSeat = false
		next.Text = c.Text + "\n\nContinuing the recorded designer session from run " + origin + "."
	}
	repairBase, expectedHead := work.BaseSHA, ""
	if work.Candidate != nil {
		expectedHead = work.Candidate.HeadSHA
	}
	_, refusal, err := designOutcome(r, origin, "", "")
	if err != nil {
		return err
	}
	if refusal.DesignHeadSHA != "" {
		repairBase, expectedHead = refusal.DesignBaseSHA, refusal.DesignHeadSHA
	} else if refusal.HeadSHA != "" {
		// A pre-gate fence refusal is recorded on the conflict-answer check run, whose
		// candidate may have left the lane by the time the design continuation is staged.
		// Its durable refusal head is the candidate to repair, not a reason to restart at
		// trunk and reconstruct the same answer.
		repairBase, expectedHead = refusal.BaseSHA, refusal.HeadSHA
	}
	if c.DesignBranchHeadSHA != "" && (refusal.DesignHeadSHA == "" || c.AnswerHead != "" || c.CutSHA != "") {
		expectedHead = c.DesignBranchHeadSHA
		if c.LastTakeInSHA != "" {
			repairBase = c.LastTakeInSHA
		}
		d.DesignContinuationHead = expectedHead
		if repairBase != "" {
			*base = repairBase
		}
		d.BlockConflict = &next
		return nil
	}
	if repairBase != "" {
		pinRef := "refs/tillr/runs/" + origin + "^{commit}"
		pin, pinErr := l.git(ctx, l.cfg.Root, "rev-parse", "--verify", "--quiet", pinRef)
		pin = strings.TrimSpace(pin)
		if l.actorsActive() {
			if expectedHead == "" && pinErr == nil {
				expectedHead = pin
			}
			if expectedHead != "" {
				d.DesignContinuationHead = expectedHead
				*base = repairBase
			}
		} else {
			if expectedHead != "" && (pinErr != nil || pin != expectedHead) {
				return Externalf("cannot stage design continuation of %s: %s does not name the recorded candidate %s", origin, pinRef, expectedHead)
			}
			if pinErr == nil {
				d.DesignContinuationHead = pin
				*base = repairBase
			}
		}
	}
	d.BlockConflict = &next
	return nil
}
