package drain_test

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/mschulkind-oss/tillr-drain/restart"
	"github.com/mschulkind-oss/tillr-roll/roll"
	"github.com/mschulkind-oss/tillr/store"
)

// rollFaceStandIn answers the faces the roller runs on tillr-drain from the store the test
// built, through the same reader the real build-facts face uses. The roller opens no store,
// so a test that injects Run must serve these faces, and every other command goes on.
func rollFaceStandInExternal(args []string) (roll.CmdResult, bool, error) {
	if len(args) < 4 || args[0] != roll.DrainProgram || args[1] != "build-facts" || args[2] != "--store" {
		return roll.CmdResult{}, false, nil
	}
	ctx := context.Background()
	s, err := store.OpenRead(ctx, args[3])
	if err != nil {
		return roll.CmdResult{}, true, &roll.ExitError{Cause: err, ExitCode: 1}
	}
	defer s.Close()
	var rows []restart.BuildRow
	if err := s.ReadTx(ctx, func(r *store.Reader) error {
		var err error
		rows, err = restart.LatestBuilds(r)
		return err
	}); err != nil {
		return roll.CmdResult{}, true, errors.Join(err, &roll.ExitError{ExitCode: 1})
	}
	body, err := json.Marshal(rows)
	return roll.CmdResult{Stdout: string(body)}, true, err
}
