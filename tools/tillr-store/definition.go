package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/settings"
	"github.com/mschulkind-oss/tillr/setupcheck"
	"github.com/mschulkind-oss/tillr/store"
)

// readDefinitionFile does all file work and validation before a writable open.
// It also accepts a built-in charter name (such as "git-lean") when no file exists
// at that path.
func readDefinitionFile(path string) ([]byte, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			if builtinRaw, ok := definition.BuiltinDefinitionBytes(strings.TrimSpace(path)); ok {
				if _, readErr := definition.Read(bytes.NewReader(builtinRaw)); readErr != nil {
					return nil, readErr
				}
				return builtinRaw, nil
			}
		}
		return nil, err
	}
	if _, err := definition.Read(bytes.NewReader(raw)); err != nil {
		return nil, err
	}
	return raw, nil
}

// resolveInitCharterFromSettings checks whether the store sits at <root>/.tillr/<file>
// inside a repository whose .tillr.toml configures a charter (including built-in names
// like git-lean) and returns its validated definition JSON bytes when one should be
// recorded at init time.
func resolveInitCharterFromSettings(storePath string) ([]byte, bool, error) {
	absStore, err := filepath.Abs(storePath)
	if err != nil {
		return nil, false, nil
	}
	storeDir := filepath.Dir(absStore)
	if filepath.Base(storeDir) != ".tillr" {
		return nil, false, nil
	}
	repoRoot := filepath.Dir(storeDir)
	if _, err := os.Stat(filepath.Join(repoRoot, ".tillr.toml")); err != nil {
		return nil, false, nil
	}
	cfg, err := settings.Read(repoRoot)
	if err != nil {
		return nil, false, err
	}
	resolved, err := setupcheck.ResolveCharter(repoRoot, cfg)
	if err != nil {
		return nil, false, err
	}
	if !resolved.Configured {
		return nil, false, nil
	}
	if resolved.Builtin {
		if resolved.Name == definition.GitLandingName {
			return nil, false, nil
		}
		raw, ok := definition.BuiltinDefinitionBytes(resolved.Name)
		if !ok {
			return nil, false, nil
		}
		if _, err := definition.Read(bytes.NewReader(raw)); err != nil {
			return nil, false, err
		}
		return raw, true, nil
	}
	raw, err := readDefinitionFile(resolved.DefinitionPath)
	if err != nil {
		return nil, false, err
	}
	return raw, true, nil
}

func definitionFailure(err error) int {
	var occupied *definition.OccupiedStatesError
	if errors.As(err, &occupied) {
		return usagef("%v", err)
	}
	return storeFailure(err)
}

func definitionFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("definition")
	path := fs.String("store", "", "existing store whose definition to read or replace")
	input := fs.String("set", "", "validated definition file to replace the stored declaration")
	if code := parseFlags(fs, args); code != record.ExitOK {
		return record.Envelope{}, code
	}
	if *path == "" {
		return record.Envelope{}, usagef("definition needs --store <path>")
	}
	var content []byte
	if *input != "" {
		var err error
		content, err = readDefinitionFile(*input)
		if err != nil {
			return record.Envelope{}, usagef("%v", err)
		}
	}
	ctx := context.Background()
	if env, code := schemaGate(ctx, *path, "definition"); code != record.ExitOK {
		return env, code
	}
	var s *store.Store
	var err error
	if *input == "" {
		s, err = store.OpenRead(ctx, *path)
	} else {
		s, err = store.Open(ctx, *path, false)
	}
	if err != nil {
		return record.Envelope{}, openFailure(err)
	}
	defer s.Close()
	var result definition.Record
	if *input == "" {
		result, err = definition.ForStore(ctx, s)
	} else {
		result, err = definition.Set(ctx, s, content)
	}
	if err != nil {
		return record.Envelope{}, definitionFailure(err)
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return record.Envelope{}, storeFailure(err)
	}
	return record.Envelope{
		RecordVersion: record.SupportedVersion, Kind: "store.definition", ID: newID(),
		Producer:  record.Producer{System: record.System, Utility: utility, Version: version},
		CreatedAt: time.Now().UTC(), Payload: raw,
	}, record.ExitOK
}
