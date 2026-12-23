package intake

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
)

// internalIDPattern matches internal tillr identifiers that D-ETB14 forbids in outbound
// tracker comments and idempotency keys.
var internalIDPattern = regexp.MustCompile(`(?i)\b(?:item-[a-z0-9-]+|fixer-main-[0-9a-f]+|rewrite-item-[a-z0-9-]+)`)

// outboundKey derives the per-link idempotency key tillr:<action>:<digest32> (D-ETB14), where
// digest32 is the first 32 lowercase hex characters of sha256 over the NUL-delimited tuple
// (action, parts...). The digest contains no hyphens, so no admitted bridge, external ID,
// link ID or suffix can produce a key matching the internal-ID guard.
func outboundKey(action string, parts ...string) string {
	h := sha256.New()
	h.Write([]byte(action))
	for _, p := range parts {
		h.Write([]byte{0})
		h.Write([]byte(p))
	}
	return "tillr:" + action + ":" + hex.EncodeToString(h.Sum(nil))[:32]
}

// RejectInternalIDs fails closed when outbound text contains an internal tillr identifier.
func RejectInternalIDs(text string) error {
	if m := internalIDPattern.FindString(text); m != "" {
		return fmt.Errorf("internal-id-forbidden: outbound text contains internal tillr id %q", m)
	}
	return nil
}
