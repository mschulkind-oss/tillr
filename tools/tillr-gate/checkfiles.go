package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/mschulkind-oss/tillr-gate/checkdecl"
)

const defaultUnavailableExitCode = 75

// loadCheckDirectory loads every direct *.json child, in filename order. Other
// files are programs or tests, not declarations. Loading is read-only and completes
// validation of the entire directory before a caller can plan or run any check.
func loadCheckDirectory(dir string) (*Registry, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, externalf("reading check directory %s: %v", dir, err)
	}
	reg := &Registry{Declarations: []Declaration{}, InProcess: []InProcessCheck{}}
	hash := sha256.New()
	seen := map[string]string{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return nil, externalf("check declaration %s: expected a regular file", path)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, externalf("reading check declaration %s: %v", path, err)
		}
		decl, err := parseCheckDeclaration(path, raw)
		if err != nil {
			return nil, err
		}
		if previous, ok := seen[decl.ID]; ok {
			return nil, externalf("check declaration %s: id %q is already declared in %s", path, decl.ID, previous)
		}
		seen[decl.ID] = path
		reg.Declarations = append(reg.Declarations, decl)
		// The digest binds the filenames and bytes without depending on the absolute
		// directory, so copies of the same declarations plan identically.
		fmt.Fprintf(hash, "%d:%s%d:", len(entry.Name()), entry.Name(), len(raw))
		hash.Write(raw)
	}
	if len(reg.Declarations) == 0 {
		return nil, externalf("check directory %s: no *.json declarations", dir)
	}
	reg.Digest = hex.EncodeToString(hash.Sum(nil))
	return reg, nil
}

func parseCheckDeclaration(path string, raw []byte) (Declaration, error) {
	file, err := checkdecl.Parse(raw)
	if err != nil {
		return Declaration{}, externalf("check declaration %s: %v", path, err)
	}
	declarationHash := sha256.Sum256(raw)
	decl := Declaration{
		DeclarationDigest: hex.EncodeToString(declarationHash[:]),

		ID: file.ID, Kind: file.ID, Label: file.Label, Command: file.Command,
		Scope: file.Scope, Tier: file.Tier, Offer: file.Offer, Environment: file.Environment, Tools: file.Tools, Needs: file.Needs,
		OutsideInputs: slices.Clone(file.OutsideInputs),
		Remember:      file.Remember, Writes: file.Writes, Exclusive: file.Exclusive,
	}
	if file.Tier == "live" {
		code := defaultUnavailableExitCode
		if file.UnavailableExitCode != nil {
			code = *file.UnavailableExitCode
		}
		decl.UnavailableExitCode = code
	}
	if decl.Remember == nil {
		remember := len(file.OutsideInputs) == 0
		decl.Remember = &remember
	}
	if file.BudgetMS != nil {
		decl.BudgetMS = *file.BudgetMS
	}
	if file.CPUBudgetMS != nil {
		decl.CPUBudgetMS = *file.CPUBudgetMS
	}
	if file.TimeoutMS != nil {
		decl.TimeoutMS = *file.TimeoutMS
	}
	if len(file.Reads) == 0 {
		decl.undeclaredReads = true
		file.Reads = []string{"."}
	}
	for _, readPath := range file.Reads {
		decl.Watches = append(decl.Watches, Pattern{Path: readPath})
		decl.Selects = append(decl.Selects, Pattern{Path: readPath})
		if readPath == "." {
			decl.Forced = "whole-tree"
		}
	}
	for _, selectPath := range file.LaneGateSelects {
		decl.LaneGateSelects = append(decl.LaneGateSelects, Pattern{Path: selectPath})
	}
	if file.Scope == "change" {
		decl.Forced = "change"
	}
	return decl, nil
}

// isOfferCheck reports whether check belongs to the cheap pre-verify (--offer) set
// under OQ-OCH1 Option C: return *check.Offer when explicitly set, else check.Tier == "fast".
func isOfferCheck(check Declaration) bool {
	if check.Offer != nil {
		return *check.Offer
	}
	return check.Tier == "fast"
}
