// Architecture and invariants: docs/reference/tillr-per-step-question-holds.md Section 4.3
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/mschulkind-oss/tillr-item/docshare"
	"github.com/mschulkind-oss/tillr-item/rollup"
	"github.com/mschulkind-oss/tillr-view/internal/roadmaporder"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/store"
	"github.com/mschulkind-oss/tillr/vantage"
)

// roadmapEntry is one design the mirrored roadmap links in its spine, with the live build
// state of its companion tasks. Status is `partly built` while a task is unfinished,
// `built` when every task landed and `not planned` when the design has no companion task.
type roadmapEntry struct {
	Position int            `json:"position"`
	Design   string         `json:"design"`
	Status   string         `json:"status"`
	Summary  string         `json:"summary,omitempty"`
	Rollup   *rollup.Design `json:"rollup"`
	// Waiting are the unfinished tasks held on an open question, with those questions.
	Waiting []rollup.Task `json:"waiting"`
}

type roadmapData struct {
	Entries []roadmapEntry `json:"entries"`
}

// buildRoadmap joins the roadmap's ordered designs with the live roll-ups.
func buildRoadmap(order []string, rollups questionRollups) []roadmapEntry {
	entries := []roadmapEntry{}
	for i, design := range order {
		e := roadmapEntry{Position: i + 1, Design: design, Status: "not planned", Waiting: []rollup.Task{}}
		if roll, ok := rollups.designs[design]; ok {
			e.Rollup = &roll
			e.Summary = roll.Summary()
			e.Status = "built"
			if roll.Partly() {
				e.Status = "partly built"
			}
			for _, t := range roll.Tasks {
				if len(t.Questions) > 0 {
					e.Waiting = append(e.Waiting, t)
				}
			}
		}
		entries = append(entries, e)
	}
	return entries
}

// readRoadmapEntries reads the tracked documents under root for the roadmap order and the
// store for the roll-ups.
func readRoadmapEntries(root string, r *store.Reader, source vantage.QuestionSource) ([]roadmapEntry, error) {
	docs, err := docshare.ReadTracked(root)
	if err != nil {
		return nil, err
	}
	scope, err := designRoadmapScope(root)
	if err != nil {
		return nil, err
	}
	cfg, err := settings.Read(root)
	if err != nil {
		return nil, err
	}
	rollups, err := readQuestionRollups(r, source)
	if err != nil {
		return nil, err
	}
	return buildRoadmap(roadmaporder.RoadmapDesignOrderWithDirs(docs, scope, cfg.Sync.EffectiveDesignDirs()), rollups), nil
}

func (s *server) roadmapPayload(r *store.Reader, req *http.Request) (any, *apiFailure) {
	return s.roadmapShare.get(req.Context(), r, "roadmap", func() string {
		return fmt.Sprintf("v=%d", s.vantage.versionNum())
	}, func() shareBuild {
		entries, err := readRoadmapEntries(s.root, r, s.vantage.source(req.Context()))
		if err != nil {
			return shareBuild{failure: failure(codeStoreUnreadable, "roadmap could not be read: %v", err)}
		}
		return shareBuild{value: roadmapData{Entries: entries}}
	})
}

// printRoadmap is the `tillr view waiting --by-roadmap` text: one line per design in the
// roadmap's order, then one indented line per task held on an open question.
func printRoadmap(w io.Writer, entries []roadmapEntry) error {
	for _, e := range entries {
		var err error
		switch e.Status {
		case "partly built":
			_, err = fmt.Fprintf(w, "%d. %s  [partly built: %d/%d landed, %d draining, %d waiting]\n", e.Position, e.Design, e.Rollup.Landed, e.Rollup.Total, e.Rollup.Draining, e.Rollup.Waiting)
		case "built":
			_, err = fmt.Fprintf(w, "%d. %s  [built: %d/%d landed]\n", e.Position, e.Design, e.Rollup.Landed, e.Rollup.Total)
		default:
			_, err = fmt.Fprintf(w, "%d. %s  [not planned]\n", e.Position, e.Design)
		}
		if err != nil {
			return err
		}
		for _, t := range e.Waiting {
			for _, q := range t.Questions {
				line := fmt.Sprintf("    - %s  waits on %s", t.ItemID, q.Ref)
				if q.Title != "" {
					line += fmt.Sprintf(" (%q)", q.Title)
				}
				if _, err = fmt.Fprintln(w, line); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// byRoadmapFace answers `tillr view waiting --by-roadmap`.
func byRoadmapFace(w io.Writer, path, root string, source vantage.QuestionSource, asJSON bool) error {
	ctx := context.Background()
	s, err := store.OpenRead(ctx, path)
	if err != nil {
		return err
	}
	defer s.Close()
	var entries []roadmapEntry
	err = s.ReadTx(ctx, func(r *store.Reader) error {
		var e error
		entries, e = readRoadmapEntries(root, r, source)
		return e
	})
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(w).Encode(roadmapData{Entries: entries})
	}
	return printRoadmap(w, entries)
}
