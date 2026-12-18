package goaffected

import (
	"encoding/json"
	"os"
	"strings"
)

// Runner hint protocol (per-check-targeted-green D-TG6), shared with tools/tillr-gate/shards.
// Both variables are opt-in: when unset, go-affected runs every selected package in its
// normal order and runs every invocation to completion.
const (
	// FailFastEnv set to "1" cancels invocations that have not started once one fails.
	FailFastEnv = "TILLR_GATE_FAIL_FAST"
	// PriorityUnitsEnv is a path to a JSON array of opaque unit IDs ("pkg", "pkg:Test",
	// or a bare top-level "Test") whose invocations form a first round.
	PriorityUnitsEnv = "TILLR_GATE_PRIORITY_UNITS"
)

// failFastFromEnv reports whether TILLR_GATE_FAIL_FAST=1 is set.
func failFastFromEnv() bool {
	return os.Getenv(FailFastEnv) == "1"
}

// loadPriorityUnitsEnv reads the units file named by TILLR_GATE_PRIORITY_UNITS. Missing,
// unreadable or malformed files yield no units, so the run keeps its default order.
func loadPriorityUnitsEnv() []string {
	path := strings.TrimSpace(os.Getenv(PriorityUnitsEnv))
	if path == "" {
		return nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var units []string
	if json.Unmarshal(raw, &units) != nil {
		return nil
	}
	out := make([]string, 0, len(units))
	for _, u := range units {
		if u = strings.TrimSpace(u); u != "" {
			out = append(out, u)
		}
	}
	return out
}

// priorityPkgMatches reports whether a unit's package part names this package by import
// path, by its repository-relative directory dirRel, or by a trailing import-path suffix.
func priorityPkgMatches(pkgPart, importPath, dirRel string) bool {
	if pkgPart == "" {
		return false
	}
	if pkgPart == importPath || (dirRel != "" && pkgPart == dirRel) {
		return true
	}
	return strings.HasSuffix(importPath, "/"+pkgPart)
}

// invocationHasPriority reports whether one package invocation covers a priority unit.
// tests lists the top-level or subtest names the invocation runs; an empty list means the
// whole package, so any unit naming that package matches.
func invocationHasPriority(units []string, dirRel, importPath string, tests []string) bool {
	if importPath == "" || importPath == "./..." {
		return false
	}
	for _, u := range units {
		pkgPart, testPart, hasColon := strings.Cut(u, ":")
		if !hasColon {
			if priorityPkgMatches(u, importPath, dirRel) {
				return true
			}
			// A bare unit that is not a package names a top-level test.
			if containsString(tests, topOf(u)) {
				return true
			}
			continue
		}
		if !priorityPkgMatches(pkgPart, importPath, dirRel) {
			continue
		}
		if testPart == "" {
			return true
		}
		if len(tests) == 0 || containsString(tests, topOf(testPart)) {
			return true
		}
	}
	return false
}

// priorityTopTests returns the top-level tests of one package that priority units name
// individually, in the order of tests. wide reports whether a unit names the whole package,
// in which case the package invocation as a whole already runs first and needs no split.
func priorityTopTests(units []string, dirRel, importPath string, tests []string) (top []string, wide bool) {
	if importPath == "" || importPath == "./..." {
		return nil, false
	}
	named := map[string]bool{}
	for _, u := range units {
		pkgPart, testPart, hasColon := strings.Cut(u, ":")
		if !hasColon {
			if priorityPkgMatches(u, importPath, dirRel) {
				return nil, true
			}
			named[topOf(u)] = true
			continue
		}
		if !priorityPkgMatches(pkgPart, importPath, dirRel) {
			continue
		}
		if testPart == "" {
			return nil, true
		}
		named[topOf(testPart)] = true
	}
	for _, t := range tests {
		if named[t] {
			top = append(top, t)
		}
	}
	return top, false
}

// topOf returns the top-level test name of a "Test" or "Test/sub" selector.
func topOf(sel string) string {
	top, _, _ := strings.Cut(sel, "/")
	return top
}
