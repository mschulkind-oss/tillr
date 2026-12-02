package main

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

func exportFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("export")
	path := fs.String("store", "", "the store to read")
	out := fs.String("out", "", "the file to write the item.queue-export envelope to (default: stdout)")
	includeFinished := fs.Bool("include-finished", false, "include finished items alongside active items")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: deterministic epoch)")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" {
		return record.Envelope{}, fail(item.Usagef("export needs --store <path>"))
	}
	var at time.Time
	if *now != "" {
		var err error
		at, err = time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now: %v", err))
		}
	}
	env, code := readStore(*path, func(ctx context.Context, r *store.Reader) (record.Envelope, error) {
		return item.Export(ctx, r, item.ExportOptions{
			IncludeFinished: *includeFinished,
			StoreDir:        filepath.Dir(*path),
			At:              at,
		})
	})
	if code != record.ExitOK {
		return env, code
	}
	if *out != "" {
		raw, err := encodeEnvelope(env)
		if err != nil {
			return record.Envelope{}, fail(item.Internalf("encoding export envelope: %v", err))
		}
		if err := os.WriteFile(*out, append(raw, '\n'), 0o600); err != nil {
			return record.Envelope{}, fail(item.Internalf("writing export file %s: %v", *out, err))
		}
		return record.Envelope{}, record.ExitOK
	}
	return env, record.ExitOK
}

func importFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("import")
	path := fs.String("store", "", "the store to write")
	input := fs.String("input", "", "the item.queue-export JSON file to import (default: stdin)")
	now := fs.String("now", "", "the injected clock, RFC 3339 (default: current UTC time)")
	if err := parseFlags(fs, args); err != nil {
		return record.Envelope{}, fail(err)
	}
	if *path == "" {
		return record.Envelope{}, fail(item.Usagef("import needs --store <path>"))
	}
	at := time.Now().UTC()
	if *now != "" {
		var err error
		at, err = time.Parse(time.RFC3339, *now)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("--now: %v", err))
		}
	}
	var raw []byte
	var err error
	if *input != "" {
		raw, err = os.ReadFile(*input)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("reading import file %s: %v", *input, err))
		}
	} else {
		raw, err = io.ReadAll(os.Stdin)
		if err != nil {
			return record.Envelope{}, fail(item.Usagef("reading import from stdin: %v", err))
		}
	}
	var env record.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return record.Envelope{}, fail(item.Usagef("decoding item.queue-export envelope: %v", err))
	}
	return writeStore(*path, at, func(ctx context.Context, tx *store.Tx) (record.Envelope, error) {
		report, err := item.Import(ctx, tx, env, item.ImportOptions{
			StoreDir: filepath.Dir(*path),
			At:       at,
		})
		if err != nil {
			return record.Envelope{}, err
		}
		payload, err := json.Marshal(report)
		if err != nil {
			return record.Envelope{}, item.Internalf("encoding import report: %v", err)
		}
		return record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          item.QueueImportKind,
			ID:            "import-" + env.ID,
			Producer: record.Producer{
				System:  record.System,
				Utility: item.Utility,
				Version: item.Version,
			},
			CreatedAt: at.UTC(),
			Payload:   payload,
		}, nil
	})
}
