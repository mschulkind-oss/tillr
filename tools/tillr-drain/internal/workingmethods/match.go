package workingmethods

import (
	"path/filepath"
	"regexp"
	"strings"
)

var envAssignPrefix = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

func matchCommand(declared []string, rawCommand string) bool {
	fullCmd := strings.Join(strings.Fields(rawCommand), " ")
	if fullCmd == "" {
		return false
	}
	bareCmd := stripLeadingEnv(fullCmd)
	for _, c := range declared {
		norm := strings.Join(strings.Fields(c), " ")
		if norm == "" {
			continue
		}
		if fullCmd == norm || bareCmd == norm ||
			strings.HasPrefix(fullCmd, norm+" ") || strings.HasPrefix(bareCmd, norm+" ") {
			return true
		}
	}
	return false
}

func stripLeadingEnv(cmd string) string {
	fields := strings.Fields(cmd)
	for len(fields) > 0 && envAssignPrefix.MatchString(fields[0]) {
		fields = fields[1:]
	}
	return strings.Join(fields, " ")
}

func pathsOverlap(methodPaths, targetPaths []string) bool {
	if len(methodPaths) == 0 {
		return true
	}
	if len(targetPaths) == 0 {
		return false
	}
	for _, mp := range methodPaths {
		mClean := cleanPrefix(mp)
		if mClean == "" {
			continue
		}
		for _, tp := range targetPaths {
			tClean := cleanPrefix(tp)
			if tClean == "" {
				continue
			}
			if mClean == tClean || strings.HasPrefix(tClean, mClean+"/") || strings.HasPrefix(mClean, tClean+"/") {
				return true
			}
		}
	}
	return false
}

func cleanPrefix(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	p = filepath.ToSlash(filepath.Clean(p))
	p = strings.TrimRight(p, "/")
	if p == "." {
		return ""
	}
	return p
}
