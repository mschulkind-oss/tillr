// Package cred implements the secret-by-pointer credentials.toml loader, the
// literal-secret refusal scanner, ambient secret-environment scrubbing, and
// secret redaction for failure logs (portable-domain-packs §4, D-PDP2).
//
// credentials.toml layout:
//
//	[slots.<slot>]
//	source = "env:<VAR_NAME>"         # VAR_NAME matches ^[A-Z_][A-Z0-9_]*$
//	# or source = "file:<PATH>"       # PATH must be mode 0600, read at exec time
//	# or source = "helper"
//	# argv = ["helper", "arg"]        # prints {"value":"..."} on stdout
//	# helper_timeout = "10s"          # default 10s
//
// The file itself must be mode 0600. Literal secret values are refused.
package cred

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/pelletier/go-toml/v2"
)

// Error codes. Error messages never contain secret values or helper stderr.
const (
	CodeMissing       = "missing"
	CodeMode          = "mode"
	CodeParse         = "parse"
	CodeBadSlot       = "bad_slot"
	CodeBadSource     = "bad_source"
	CodeBadTimeout    = "bad_timeout"
	CodeLiteralSecret = "literal_secret"
	CodeUnbound       = "unbound_slot"
	CodeEnvUnset      = "env_unset"
	CodeFileRead      = "file_read"
	CodeEmpty         = "empty_value"
	CodeHelperTimeout = "helper_timeout"
	CodeHelperFailed  = "helper_failed"
	CodeHelperOutput  = "helper_output"
)

// DefaultHelperTimeout is used when a helper slot omits helper_timeout.
const DefaultHelperTimeout = 10 * time.Second

// RedactedMarker replaces every resolved secret value in captured logs.
const RedactedMarker = "[REDACTED]"

// Error is a secret-safe failure with a stable Code.
type Error struct {
	Code string
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

func errf(code, format string, args ...any) error {
	return &Error{Code: code, Msg: fmt.Sprintf(format, args...)}
}

// CodeOf returns the Code of an *Error, or "" when err is not one.
func CodeOf(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// Slot binds one credential slot to a pointer.
type Slot struct {
	Source        string   `toml:"source"`
	Argv          []string `toml:"argv,omitempty"`
	HelperTimeout string   `toml:"helper_timeout,omitempty"`
}

// File is a decoded credentials.toml.
type File struct {
	Slots map[string]Slot `toml:"slots,omitempty"`
}

var (
	envNamePattern = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	slotPattern    = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

// Load reads and validates a credentials.toml file. The file must be mode 0600.
func Load(path string) (File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return File{}, errf(CodeMissing, "%s: %v", filepath.ToSlash(path), err)
	}
	if err := checkMode(path, info); err != nil {
		return File{}, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return File{}, errf(CodeFileRead, "%s: %v", filepath.ToSlash(path), err)
	}
	return Parse(path, raw)
}

// Parse validates credentials.toml bytes: literal secrets are refused, unknown
// keys are rejected, and every slot must hold a well-formed pointer.
func Parse(path string, raw []byte) (File, error) {
	name := filepath.ToSlash(path)
	if err := RefuseLiteralSecrets(name, raw); err != nil {
		return File{}, err
	}
	dec := toml.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var f File
	if err := dec.Decode(&f); err != nil {
		return File{}, errf(CodeParse, "%s: %v", name, err)
	}
	for slot, s := range f.Slots {
		if err := ValidateSlot(slot, s); err != nil {
			return File{}, fmt.Errorf("%s: %w", name, err)
		}
	}
	return f, nil
}

// ValidateSlot checks the slot name and pointer shape without resolving it.
func ValidateSlot(slot string, s Slot) error {
	if !slotPattern.MatchString(slot) {
		return errf(CodeBadSlot, "credential slot %q must match ^[a-z][a-z0-9_]*$", slot)
	}
	switch {
	case strings.HasPrefix(s.Source, "env:"):
		v := strings.TrimPrefix(s.Source, "env:")
		if !envNamePattern.MatchString(v) {
			return errf(CodeBadSource, "slot %q: env variable name %q must match ^[A-Z_][A-Z0-9_]*$", slot, v)
		}
		if len(s.Argv) > 0 || s.HelperTimeout != "" {
			return errf(CodeBadSource, "slot %q: argv and helper_timeout apply only to source = \"helper\"", slot)
		}
	case strings.HasPrefix(s.Source, "file:"):
		if strings.TrimPrefix(s.Source, "file:") == "" {
			return errf(CodeBadSource, "slot %q: file pointer needs a path", slot)
		}
		if len(s.Argv) > 0 || s.HelperTimeout != "" {
			return errf(CodeBadSource, "slot %q: argv and helper_timeout apply only to source = \"helper\"", slot)
		}
	case s.Source == "helper":
		if len(s.Argv) == 0 {
			return errf(CodeBadSource, "slot %q: helper pointer needs argv = [...]", slot)
		}
		if _, err := HelperTimeout(s); err != nil {
			return fmt.Errorf("slot %q: %w", slot, err)
		}
	default:
		return errf(CodeBadSource, "slot %q: source must be \"env:<VAR_NAME>\", \"file:<PATH>\", or \"helper\"", slot)
	}
	return nil
}

// HelperTimeout returns the helper timeout for a helper slot (default 10s).
func HelperTimeout(s Slot) (time.Duration, error) {
	if s.HelperTimeout == "" {
		return DefaultHelperTimeout, nil
	}
	d, err := time.ParseDuration(s.HelperTimeout)
	if err != nil || d <= 0 {
		return 0, errf(CodeBadTimeout, "helper_timeout %q must be a positive duration such as \"10s\"", s.HelperTimeout)
	}
	return d, nil
}

func checkMode(path string, info os.FileInfo) error {
	if info.Mode().Perm() != 0o600 {
		return errf(CodeMode, "%s: mode %04o must be 0600", filepath.ToSlash(path), info.Mode().Perm())
	}
	return nil
}

// Resolve turns one pointer into its secret value. Errors carry codes and
// paths, never secret values or helper stderr.
func Resolve(ctx context.Context, slot string, s Slot) (string, error) {
	if err := ValidateSlot(slot, s); err != nil {
		return "", err
	}
	switch {
	case strings.HasPrefix(s.Source, "env:"):
		name := strings.TrimPrefix(s.Source, "env:")
		val, ok := os.LookupEnv(name)
		if !ok || val == "" {
			return "", errf(CodeEnvUnset, "slot %q: environment variable %s is unset or empty", slot, name)
		}
		return val, nil
	case strings.HasPrefix(s.Source, "file:"):
		p := strings.TrimPrefix(s.Source, "file:")
		info, err := os.Stat(p)
		if err != nil {
			return "", errf(CodeFileRead, "slot %q: %s: %v", slot, filepath.ToSlash(p), err)
		}
		if err := checkMode(p, info); err != nil {
			return "", err
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return "", errf(CodeFileRead, "slot %q: %s: %v", slot, filepath.ToSlash(p), err)
		}
		val := strings.TrimRight(string(raw), "\r\n")
		if val == "" {
			return "", errf(CodeEmpty, "slot %q: file %s is empty", slot, filepath.ToSlash(p))
		}
		return val, nil
	default:
		return runHelper(ctx, slot, s)
	}
}

// runHelper runs a non-interactive helper that prints {"value":"..."} on stdout.
// The helper gets the scrubbed environment, no stdin, and its stderr is discarded.
func runHelper(ctx context.Context, slot string, s Slot) (string, error) {
	timeout, err := HelperTimeout(s)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, s.Argv[0], s.Argv[1:]...)
	cmd.Env = ScrubbedEnv(os.Environ())
	cmd.Stdin = nil
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = io.Discard
	cmd.WaitDelay = time.Second
	runErr := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "", errf(CodeHelperTimeout, "slot %q: helper exceeded helper_timeout %s", slot, timeout)
	}
	if runErr != nil {
		return "", errf(CodeHelperFailed, "slot %q: helper exited without a value", slot)
	}
	var payload struct {
		Value string `json:"value"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(out.Bytes(), &payload); err != nil {
		return "", errf(CodeHelperOutput, "slot %q: helper stdout is not JSON", slot)
	}
	if payload.Error != "" {
		return "", errf(CodeHelperFailed, "slot %q: helper reported error code %q", slot, payload.Error)
	}
	if payload.Value == "" {
		return "", errf(CodeHelperOutput, "slot %q: helper JSON has no value", slot)
	}
	return payload.Value, nil
}

// AddPointer adds or replaces one slot in the credentials.toml at path, writing
// it with mode 0600. Literal secrets in the slot are refused before anything is written.
func AddPointer(path, slot string, s Slot) error {
	if err := refuseLiteralSlot(slot, s); err != nil {
		return err
	}
	if err := ValidateSlot(slot, s); err != nil {
		return err
	}
	f := File{Slots: map[string]Slot{}}
	if _, err := os.Stat(path); err == nil {
		existing, err := Load(path)
		if err != nil {
			return err
		}
		for k, v := range existing.Slots {
			f.Slots[k] = v
		}
	}
	f.Slots[slot] = s
	raw, err := toml.Marshal(f)
	if err != nil {
		return errf(CodeParse, "encode credentials.toml: %v", err)
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
