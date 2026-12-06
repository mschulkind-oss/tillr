package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/conditionhold"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// answerConditionFace records the one clearing fact that releases every item waiting on a
// named outside condition, and wakes a live loop. It calls item.AnswerCondition once, so a
// four-item hold is one command: no per-item retry, state change or dependency edit.
func answerConditionFace(args []string) int {
	fs := newFlagSet("answer-condition")
	path := fs.String("store", "", "the store to record the answer in (default <root>/.tillr/state.db)")
	root := fs.String("root", ".", "the repository holding the store")
	condition := fs.String("condition", "", "the outside condition's short name, such as \"models present\"")
	by := fs.String("by", "", "who is answering")
	why := fs.String("why", "", "the clearing fact: what changed in the world")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: current time)")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *path == "" {
		*path = filepath.Join(*root, ".tillr", "state.db")
	}
	if *condition == "" || *by == "" || *why == "" || fs.NArg() != 0 {
		return fail(drain.Usagef("answer-condition needs --condition <name>, --by <who> and --why <fact>"))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return fail(drain.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	if _, err := os.Stat(*path); err != nil {
		return fail(drain.Incompatiblef("the store %s: %v", *path, err))
	}
	ctx := context.Background()
	s, err := store.Open(ctx, *path, true)
	if err != nil {
		return fail(openFailure(err))
	}
	defer s.Close()
	env, err := conditionhold.Answer(ctx, s, item.AnswerConditionRequest{Condition: *condition, By: *by, Why: *why, At: at})
	if err != nil {
		var ie *item.ExitError
		if errors.As(err, &ie) && ie.Code == record.ExitUsage {
			return fail(drain.Usagef("%s", ie.Msg))
		}
		return fail(err)
	}
	raw, err := record.Encode(env)
	if err != nil {
		return fail(drain.Internalf("encoding the condition answer: %v", err))
	}
	fmt.Println(string(raw))
	return record.ExitOK
}
