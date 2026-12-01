package main

import (
	"context"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

// releaseDeferredFace records the owner's dated verbatim release of a deferred
// follow-up item, closing it if still open.
func releaseDeferredFace(args []string) (record.Envelope, int) {
	var id string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
	}
	fs := newFlagSet("release-deferred")
	path := fs.String("store", "", "the store to write")
	itemFlag := fs.String("item", "", "the deferred follow-up item id")
	ownerWords := fs.String("owner-words", "", "the owner's dated verbatim quote releasing this deferred case")
	by := fs.String("by", "owner", "the actor recording the release")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: wall clock)")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if id == "" {
		id = *itemFlag
	}
	if id == "" || *path == "" || strings.TrimSpace(*ownerWords) == "" {
		return record.Envelope{}, fail(item.Usagef("release-deferred needs a follow-up item id, --store <path>, and --owner-words <dated-verbatim-quote>: tillr item release-deferred <followup-id> --owner-words <quote>"))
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
		return item.ReleaseDeferred(ctx, tx, id, *ownerWords, *by, at)
	})
}
