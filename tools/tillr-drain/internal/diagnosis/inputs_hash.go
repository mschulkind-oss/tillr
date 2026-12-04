package diagnosis

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
)

// Inputs holds the lane execution inputs hashed by ComputeInputsHash.
// Only environment key names are included; values are never hashed or stored.
type Inputs struct {
	Model        string
	Provider     string
	EnvKeys      []string
	BriefRev     string
	BaseTip      string
	GateIdentity string
}

// NormalizedEnvKeys returns a sorted, deduplicated slice of environment key
// names, stripping any accidental "=value" suffix so values are never hashed.
func NormalizedEnvKeys(keys []string) []string {
	seen := make(map[string]struct{}, len(keys))
	out := make([]string, 0, len(keys))
	for _, raw := range keys {
		if k, _, ok := strings.Cut(raw, "="); ok {
			raw = k
		}
		k := strings.TrimSpace(raw)
		if k == "" {
			continue
		}
		if _, dup := seen[k]; dup {
			continue
		}
		seen[k] = struct{}{}
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// ComputeInputsHash computes a deterministic SHA-256 hex digest over the lane
// model string, provider, relevant environment key names (never values), item
// brief revision, base tip, and gate identity.
func ComputeInputsHash(in Inputs) string {
	envKeys := NormalizedEnvKeys(in.EnvKeys)

	h := sha256.New()
	writeField := func(name, val string) {
		h.Write([]byte(name))
		h.Write([]byte("\x00"))
		h.Write([]byte(strings.TrimSpace(val)))
		h.Write([]byte("\x00"))
	}
	writeField("model", in.Model)
	writeField("provider", in.Provider)
	h.Write([]byte("env_keys\x00"))
	for _, k := range envKeys {
		h.Write([]byte(k))
		h.Write([]byte("\x00"))
	}
	writeField("brief_rev", in.BriefRev)
	writeField("base_tip", in.BaseTip)
	writeField("gate_identity", in.GateIdentity)
	return hex.EncodeToString(h.Sum(nil))
}
