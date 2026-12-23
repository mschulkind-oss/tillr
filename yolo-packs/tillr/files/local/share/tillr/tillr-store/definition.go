package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
			trimmed := strings.TrimSpace(path)
			if builtinRaw, ok := definition.BuiltinDefinitionBytes(trimmed); ok {
				if _, readErr := definition.Read(bytes.NewReader(builtinRaw)); readErr != nil {
					return nil, readErr
				}
				return builtinRaw, nil
			}
			if charterRaw, charterErr := readCharterDefinition("", trimmed); charterErr == nil {
				return charterRaw, nil
			}
		}
		return nil, err
	}
	if _, err := definition.Read(bytes.NewReader(raw)); err != nil {
		return nil, err
	}
	return raw, nil
}

func repoRootFromStore(storePath string) string {
	if strings.TrimSpace(storePath) == "" {
		return ""
	}
	absStore, err := filepath.Abs(storePath)
	if err != nil {
		return ""
	}
	storeDir := filepath.Dir(absStore)
	if filepath.Base(storeDir) != ".tillr" {
		return ""
	}
	return filepath.Dir(storeDir)
}

func readCharterDefinition(storePath, ref string) ([]byte, error) {
	resolved, err := setupcheck.ResolveCharterRef(repoRootFromStore(storePath), ref)
	if err != nil {
		return nil, err
	}
	if resolved.Builtin {
		raw, ok := definition.BuiltinDefinitionBytes(resolved.Name)
		if !ok {
			return nil, fmt.Errorf("built-in charter %q definition not found", resolved.Name)
		}
		if _, err := definition.Read(bytes.NewReader(raw)); err != nil {
			return nil, err
		}
		return raw, nil
	}
	raw, err := os.ReadFile(resolved.DefinitionPath)
	if err != nil {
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
		if resolved.Name == definition.GitLeanName {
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

// definitionFace retains the old internal test/call spelling as an alias for the
// preferred charter face.
func definitionFace(args []string) (record.Envelope, int) { return charterFace(args) }

func charterFace(args []string) (record.Envelope, int) {
	fs := newFlagSet("charter")
	path := fs.String("store", "", "existing store whose charter to read or replace")
	input := fs.String("set", "", "validated charter file to replace the stored declaration (definition JSON remains an alias)")
	charter := fs.String("charter", "", "charter name or bundle path to replace the stored declaration")
	if code := parseFlags(fs, args); code != record.ExitOK {
		return record.Envelope{}, code
	}
	if *path == "" {
		return record.Envelope{}, usagef("charter needs --store <path>")
	}
	if *input != "" && *charter != "" {
		return record.Envelope{}, usagef("charter accepts either --set or --charter, not both")
	}
	var content []byte
	setDef := false
	if *charter != "" {
		var err error
		content, err = readCharterDefinition(*path, *charter)
		if err != nil {
			return record.Envelope{}, usagef("%v", err)
		}
		setDef = true
	} else if *input != "" {
		var err error
		content, err = readDefinitionFile(*input)
		if err != nil {
			return record.Envelope{}, usagef("%v", err)
		}
		setDef = true
	}
	ctx := context.Background()
	if env, code := schemaGate(ctx, *path, "charter"); code != record.ExitOK {
		return env, code
	}
	var s *store.Store
	var err error
	if !setDef {
		s, err = store.OpenRead(ctx, *path)
	} else {
		s, err = store.Open(ctx, *path, false)
	}
	if err != nil {
		return record.Envelope{}, openFailure(err)
	}
	defer s.Close()
	var result definition.Record
	if !setDef {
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
		RecordVersion: record.SupportedVersion, Kind: "store.charter", ID: newID(),
		Producer:  record.Producer{System: record.System, Utility: utility, Version: version},
		CreatedAt: time.Now().UTC(), Payload: raw,
	}, record.ExitOK
}
