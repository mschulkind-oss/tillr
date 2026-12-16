package run

import (
	"os"
	"path/filepath"
	"strings"
)

const (
	EndingFooter          = "footer"
	EndingCallSuspends    = "call-suspends"
	EndingCallBlocks      = "call-blocks"
	EndingCallThenMessage = "call-then-message"
)

// IsEndingCapability reports whether capability is a recognized ending mode.
func IsEndingCapability(capability string) bool {
	switch capability {
	case EndingFooter, EndingCallSuspends, EndingCallBlocks, EndingCallThenMessage:
		return true
	default:
		return false
	}
}

// SupportsCallBlocks reports whether a capability keeps the ending call live until settlement.
func SupportsCallBlocks(capability string) bool {
	return capability == EndingCallBlocks
}

// IsCallEnding reports whether a capability delivers a landing call as an ending interaction.
func IsCallEnding(capability string) bool {
	switch capability {
	case EndingCallSuspends, EndingCallBlocks, EndingCallThenMessage:
		return true
	default:
		return false
	}
}

// ReadEndingCapability reads the declaration beside the adapter, never from policy.
func ReadEndingCapability(backendsDir, adapter string) (string, error) {
	extractor := extractorFor(backendsDir, adapter)
	if extractor == "" {
		return "", Usagef("adapter %q has no directory for its ending-capability declaration", adapter)
	}
	path := filepath.Join(filepath.Dir(extractor), "ending-capability")
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", Usagef("reading adapter ending-capability at %s: %v", path, err)
	}
	capability := strings.TrimSuffix(string(raw), "\n")
	if IsEndingCapability(capability) {
		return capability, nil
	}
	return "", Usagef("%s holds %q: want one line, footer, call-suspends, call-blocks or call-then-message", path, raw)
}
