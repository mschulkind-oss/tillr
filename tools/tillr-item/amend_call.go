package main

import (
	"context"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// amendCallFace records an operator's call for a request amendment: the flaw and the
// evidence. It decides nothing; the design seat answers the call. A pending call on the
// item takes this one in, so one design turn answers both.
func amendCallFace(args []string) (record.Envelope, int) {
	var id string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
	}
	fs := newFlagSet("amend-call")
	path := fs.String("store", "", "the store to write")
	evidence := fs.String("evidence", "", "what in the request, the tree or a ruling shows the flaw")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: wall clock)")
	var flaws []string
	fs.Func("flaw", "a flaw from config/tillr/request-flaws.json (F1 to F7); repeat for each", func(f string) error {
		flaws = append(flaws, f)
		return nil
	})
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if id == "" || *path == "" || len(flaws) == 0 || strings.TrimSpace(*evidence) == "" {
		return record.Envelope{}, fail(item.Usagef("amend-call needs an item id, --store <path>, at least one --flaw <F1..F7> and --evidence <text>: tillr item amend-call <id> --flaw F1 --evidence <text>"))
	}
	at := time.Now().UTC()
	if *now != "" {
		parsed, err := time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now %q is not an RFC 3339 timestamp: %v", *now, err))
		}
		at = parsed.UTC()
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		call, err := item.RecordRewriteCall(ctx, tx, item.RewriteCallInput{
			ItemID: id, Caller: item.RewriteCallerOperator, Flaws: flaws, Evidence: *evidence, At: at,
		})
		if err != nil {
			return record.Envelope{}, err
		}
		return item.RewriteCallEnvelope(call, at)
	})
}
