package ticketbridge

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
)

// internalIDPattern matches internal tillr identifiers that D-ETB14 forbids in outbound
// tracker comments and idempotency keys.
var internalIDPattern = regexp.MustCompile(`(?i)\b(?:item-[a-z0-9-]+|fixer-main-[0-9a-f]+|rewrite-item-[a-z0-9-]+)`)

// outboundKey derives the per-link idempotency key tillr:<action>:<digest32> (D-ETB14); see
// the intake package for the tuple definition.
func outboundKey(action string, parts ...string) string {
	h := sha256.New()
	h.Write([]byte(action))
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return "tillr:" + action + ":" + hex.EncodeToString(h.Sum(nil))[:32]
}

// redactInternalIDs replaces internal tillr identifiers in outbound prose (D-ETB14).
func redactInternalIDs(s string) string {
	return internalIDPattern.ReplaceAllString(s, "<internal-id>")
}
