package main

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"

	"github.com/mschulkind-oss/tillr-bridge/contract"
)

// internalIDPattern matches internal tillr identifiers that D-ETB14 forbids in outbound
// Flapboard comments, titles, bodies and idempotency keys.
var internalIDPattern = regexp.MustCompile(`(?i)\b(?:item-[a-z0-9-]+|fixer-main-[0-9a-f]+|rewrite-item-[a-z0-9-]+)`)

// internalIDViolation returns the first forbidden internal tillr identifier in any of the
// outbound fields, or "" when none is present.
func internalIDViolation(fields ...string) string {
	for _, f := range fields {
		if m := internalIDPattern.FindString(f); m != "" {
			return m
		}
	}
	return ""
}

// rejectInternalID emits internal_id_forbidden on stdout and returns ExitNegative. It runs
// before any flapboard subprocess, so a rejected payload leaves no partial change behind.
func rejectInternalID(stdout io.Writer, match string) int {
	b, _ := json.Marshal(contract.AdapterError{
		Code:    "internal_id_forbidden",
		Message: fmt.Sprintf("outbound payload contains internal tillr id %q", match),
	})
	_, _ = stdout.Write(append(b, '\n'))
	return contract.ExitNegative
}
