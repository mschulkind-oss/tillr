package cred

import (
	"context"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

var literalPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(^|[^A-Za-z0-9])(ghp_|github_pat_|sk-|AKIA|xoxb-)`),
	regexp.MustCompile(`-----BEGIN ([A-Z0-9]+ )*PRIVATE KEY-----`),
}

// refuseLiteralValue returns a CodeLiteralSecret error when value looks like a
// literal secret. The error names where the value was found, never the value.
func refuseLiteralValue(where, value string) error {
	for _, re := range literalPatterns {
		if re.MatchString(value) {
			return errf(CodeLiteralSecret,
				"%s: literal secret value refused; store a pointer instead: source = \"env:<VAR_NAME>\", \"file:<PATH>\" (mode 0600), or \"helper\" with argv = [...], and list the slot in requires_credentials",
				where)
		}
	}
	return nil
}

// RefuseLiteralSecrets scans every string value in a TOML document (pack.toml,
// credentials.toml) and refuses literal secrets. Documents that do not parse
// return nil here so the strict decoder can report the syntax error.
func RefuseLiteralSecrets(path string, raw []byte) error {
	var doc map[string]any
	if err := toml.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	return walkLiterals(path, "", doc)
}

func walkLiterals(path, key string, v any) error {
	switch t := v.(type) {
	case string:
		return refuseLiteralValue(fmt.Sprintf("%s: %s", path, key), t)
	case []any:
		for i, item := range t {
			if err := walkLiterals(path, fmt.Sprintf("%s[%d]", key, i), item); err != nil {
				return err
			}
		}
	case map[string]any:
		names := make([]string, 0, len(t))
		for k := range t {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, k := range names {
			child := k
			if key != "" {
				child = key + "." + k
			}
			if err := walkLiterals(path, child, t[k]); err != nil {
				return err
			}
		}
	}
	return nil
}

// refuseLiteralSlot applies the literal scanner to an AddPointer input.
func refuseLiteralSlot(slot string, s Slot) error {
	if err := refuseLiteralValue("slot "+slot+" source", s.Source); err != nil {
		return err
	}
	for i, a := range s.Argv {
		if err := refuseLiteralValue(fmt.Sprintf("slot %s argv[%d]", slot, i), a); err != nil {
			return err
		}
	}
	return nil
}

// ambientMarkers are substrings that mark an inherited environment name as secret.
var ambientMarkers = []string{"TOKEN", "SECRET", "PASSWORD", "PRIVATE_KEY", "API_KEY", "ACCESS_KEY", "CREDENTIAL"}

// IsAmbientSecretName reports whether an inherited variable name contains a secret marker.
func IsAmbientSecretName(name string) bool {
	up := strings.ToUpper(name)
	for _, m := range ambientMarkers {
		if strings.Contains(up, m) {
			return true
		}
	}
	return false
}

// ScrubbedEnv drops inherited KEY=VALUE entries whose names contain a secret marker.
func ScrubbedEnv(inherited []string) []string {
	out := make([]string, 0, len(inherited))
	for _, kv := range inherited {
		name, _, _ := strings.Cut(kv, "=")
		if IsAmbientSecretName(name) {
			continue
		}
		out = append(out, kv)
	}
	return out
}

// BuildEnv builds a child environment: ambient secret variables are stripped,
// then only the slots named in requires are resolved and injected. Each slot is
// injected as the upper-cased slot name. It returns the environment and the
// resolved secret values so callers can redact them from logs.
func BuildEnv(ctx context.Context, inherited []string, requires []string, f File) ([]string, []string, error) {
	env := ScrubbedEnv(inherited)
	var secrets []string
	for _, slot := range requires {
		s, ok := f.Slots[slot]
		if !ok {
			return nil, nil, errf(CodeUnbound, "required credential slot %q is not bound in credentials.toml", slot)
		}
		val, err := Resolve(ctx, slot, s)
		if err != nil {
			return nil, nil, err
		}
		secrets = append(secrets, val)
		env = append(env, strings.ToUpper(slot)+"="+val)
	}
	return env, secrets, nil
}

// Redact replaces every resolved secret value in text with RedactedMarker.
// Longer secrets are replaced first so a secret that contains another is fully hidden.
func Redact(text string, secrets []string) string {
	sorted := make([]string, 0, len(secrets))
	for _, s := range secrets {
		if s != "" {
			sorted = append(sorted, s)
		}
	}
	sort.Slice(sorted, func(i, j int) bool { return len(sorted[i]) > len(sorted[j]) })
	for _, s := range sorted {
		text = strings.ReplaceAll(text, s, RedactedMarker)
	}
	return text
}
