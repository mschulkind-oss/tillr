package settings_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/settings"
)

func TestLaneEnvSettings(t *testing.T) {
	t.Run("absent file, absent [lanes], and empty [lanes.env] return nil and omit StartupLine token", func(t *testing.T) {
		absentDir := t.TempDir()
		s, err := settings.Read(absentDir)
		if err != nil {
			t.Fatalf("Read(absent): %v", err)
		}
		if len(s.Lanes.Env) != 0 {
			t.Fatalf("Lanes.Env = %v, want empty", s.Lanes.Env)
		}
		if strings.Contains(s.StartupLine(), "lanes.env=") {
			t.Fatalf("unset lanes.env rendered in StartupLine: %s", s.StartupLine())
		}
		if got, err := settings.ReadLaneEnv(absentDir); err != nil || len(got) != 0 {
			t.Fatalf("ReadLaneEnv(absent) = %v, %v; want nil, nil", got, err)
		}

		noLanesDir := t.TempDir()
		writeSettingsFile(t, noLanesDir, "[trunk]\nbranch = \"main\"\n")
		s, err = settings.Read(noLanesDir)
		if err != nil || len(s.Lanes.Env) != 0 || strings.Contains(s.StartupLine(), "lanes.env=") {
			t.Fatalf("Read(no [lanes]) = %+v, %v, line=%s", s.Lanes.Env, err, s.StartupLine())
		}

		emptyEnvDir := t.TempDir()
		writeSettingsFile(t, emptyEnvDir, "[lanes]\nexpress = 1\n[lanes.env]\n")
		s, err = settings.Read(emptyEnvDir)
		if err != nil || len(s.Lanes.Env) != 0 || strings.Contains(s.StartupLine(), "lanes.env=") {
			t.Fatalf("Read(empty [lanes.env]) = %+v, %v, line=%s", s.Lanes.Env, err, s.StartupLine())
		}
		if got, err := settings.ReadLaneEnv(emptyEnvDir); err != nil || len(got) != 0 {
			t.Fatalf("ReadLaneEnv(empty) = %v, %v; want nil, nil", got, err)
		}
	})

	t.Run("valid declarations, StartupLine sorted key names only, and ReadLaneEnv ignores unknown tables", func(t *testing.T) {
		dir := t.TempDir()
		writeSettingsFile(t, dir, `
[lanes]
express = 2

[lanes.env]
SHARED_DURABLE_DIR = "${YOLO_DURABLE_DIR}/shared-tools"
REPO_TOOL_MODE = "shared"
PRICE_FORMAT = "$$0.00"
TOOL_CACHE_MODE = "${REPO_CACHE_MODE:-readonly}"
EMPTY_VAL = ""
`)
		s, err := settings.Read(dir)
		if err != nil {
			t.Fatalf("Read: %v", err)
		}
		want := map[string]string{
			"EMPTY_VAL":          "",
			"PRICE_FORMAT":       "$$0.00",
			"REPO_TOOL_MODE":     "shared",
			"SHARED_DURABLE_DIR": "${YOLO_DURABLE_DIR}/shared-tools",
			"TOOL_CACHE_MODE":    "${REPO_CACHE_MODE:-readonly}",
		}
		if !reflect.DeepEqual(s.Lanes.Env, want) {
			t.Fatalf("Lanes.Env = %#v, want %#v", s.Lanes.Env, want)
		}
		line := s.StartupLine()
		wantToken := `lanes.env=["EMPTY_VAL","PRICE_FORMAT","REPO_TOOL_MODE","SHARED_DURABLE_DIR","TOOL_CACHE_MODE"]`
		if !strings.Contains(line, wantToken) {
			t.Fatalf("StartupLine = %s, missing %s", line, wantToken)
		}
		for _, secretLike := range []string{"shared-tools", "readonly", "YOLO_DURABLE_DIR"} {
			if strings.Contains(line, secretLike) {
				t.Fatalf("StartupLine leaked value %q: %s", secretLike, line)
			}
		}

		// ReadLaneEnv ignores unknown top-level tables and keys.
		futureDir := t.TempDir()
		writeSettingsFile(t, futureDir, `
[future_table]
future_key = "anything"

[lanes.env]
SHARED_DURABLE_DIR = "${YOLO_DURABLE_DIR}"
`)
		got, err := settings.ReadLaneEnv(futureDir)
		if err != nil {
			t.Fatalf("ReadLaneEnv(unknown table): %v", err)
		}
		if got["SHARED_DURABLE_DIR"] != "${YOLO_DURABLE_DIR}" {
			t.Fatalf("ReadLaneEnv = %#v", got)
		}
	})

	t.Run("ResolveLaneEnv handles unset, empty, fallback, literal $$, and single-pass safety", func(t *testing.T) {
		decls := map[string]string{
			"SHARED":    "${YOLO_DURABLE_DIR}/tools",
			"EMPTY_VAR": "${EMPTY_SRC}",
			"FALLBACK":  "${MISSING_SRC:-default_val}",
			"FALLBACK2": "${EMPTY_SRC:-default_when_empty}",
			"LITERAL":   "$$0.00",
			"NO_RESCAN": "${TRICKY}",
		}
		caller := map[string]string{
			"EMPTY_SRC": "",
			"TRICKY":    "${HOME}/$(evil)",
		}
		resolved := settings.ResolveLaneEnv(decls, func(k string) (string, bool) {
			v, ok := caller[k]
			return v, ok
		})
		byName := make(map[string]settings.ResolvedLaneEnv, len(resolved))
		for _, r := range resolved {
			byName[r.Name] = r
		}
		if !byName["SHARED"].SkippedUnset || byName["SHARED"].MissingVar != "YOLO_DURABLE_DIR" {
			t.Fatalf("SHARED = %+v, want SkippedUnset with MissingVar=YOLO_DURABLE_DIR", byName["SHARED"])
		}
		if byName["EMPTY_VAR"].SkippedUnset || byName["EMPTY_VAR"].Value != "" {
			t.Fatalf("EMPTY_VAR = %+v, want empty string without SkippedUnset", byName["EMPTY_VAR"])
		}
		if byName["FALLBACK"].Value != "default_val" {
			t.Fatalf("FALLBACK = %+v, want default_val", byName["FALLBACK"])
		}
		if byName["FALLBACK2"].Value != "default_when_empty" {
			t.Fatalf("FALLBACK2 = %+v, want default_when_empty", byName["FALLBACK2"])
		}
		if byName["LITERAL"].Value != "$0.00" {
			t.Fatalf("LITERAL = %+v, want $0.00", byName["LITERAL"])
		}
		if byName["NO_RESCAN"].Value != "${HOME}/$(evil)" {
			t.Fatalf("NO_RESCAN = %+v, want literal single-pass value", byName["NO_RESCAN"])
		}
	})

	t.Run("denylist, source denylist, syntax, and type refusals name .tillr.toml and lanes.env.<KEY>", func(t *testing.T) {
		forbiddenKeys := []string{
			"TILLR_RUN_ID",
			"__TILLR_INTERNAL",
			"YOLO_DURABLE_DIR",
			"yolo_durable_dir",
			"BOARD_DRAIN_BRIEF",
			"PATH",
			"BASH_ENV",
			"ENV",
			"CDPATH",
			"IFS",
			"SHELLOPTS",
			"BASHOPTS",
			"LD_PRELOAD",
			"DYLD_INSERT_LIBRARIES",
			"HOME",
			"TMPDIR",
			"GOTMPDIR",
			"PI_CODING_AGENT_DIR",
			"GIT_DIR",
			"GIT_CONFIG_GLOBAL",
			"GITHUB_TOKEN",
			"GH_TOKEN",
			"AWS_ACCESS_KEY_ID",
			"AWS_SECRET_ACCESS_KEY",
			"AWS_SESSION_TOKEN",
			"AWS_BEARER_TOKEN_BEDROCK",
			"COPILOT_TOKEN",
			"CUSTOM_API_KEY",
			"APP_SECRET",
			"DB_PASSWORD",
			"USER_PASSWD",
		}
		for _, key := range forbiddenKeys {
			dir := t.TempDir()
			writeSettingsFile(t, dir, "[lanes.env]\n"+key+" = \"x\"\n")
			for _, fn := range []struct {
				name string
				call func(string) error
			}{
				{"Read", func(d string) error { _, err := settings.Read(d); return err }},
				{"ReadLaneEnv", func(d string) error { _, err := settings.ReadLaneEnv(d); return err }},
			} {
				err := fn.call(dir)
				if err == nil {
					t.Fatalf("%s(%s): expected refusal, got nil", fn.name, key)
				}
				if !strings.Contains(err.Error(), ".tillr.toml") || !strings.Contains(err.Error(), "lanes.env."+key) {
					t.Fatalf("%s(%s): error %q missing .tillr.toml or lanes.env.%s", fn.name, key, err.Error(), key)
				}
				if strings.EqualFold(key, "YOLO_DURABLE_DIR") && !strings.Contains(err.Error(), "${YOLO_DURABLE_DIR}") {
					t.Fatalf("%s(%s): error %q missing remedy naming ${YOLO_DURABLE_DIR}", fn.name, key, err.Error())
				}
			}
		}

		badCases := []struct {
			name string
			toml string
			want string
		}{
			{
				name: "denied source TILLR_LOOP_STORE",
				toml: "[lanes.env]\nFOO = \"${TILLR_LOOP_STORE}\"\n",
				want: "lanes.env.FOO",
			},
			{
				name: "denied source AWS_SECRET_ACCESS_KEY",
				toml: "[lanes.env]\nFOO = \"${AWS_SECRET_ACCESS_KEY}\"\n",
				want: "lanes.env.FOO",
			},
			{
				name: "denied source SERVICE_TOKEN",
				toml: "[lanes.env]\nFOO = \"${SERVICE_TOKEN}\"\n",
				want: "lanes.env.FOO",
			},
			{
				name: "invalid identifier",
				toml: "[lanes.env]\n\"1BAD\" = \"x\"\n",
				want: "lanes.env.1BAD",
			},
			{
				name: "bare $VAR",
				toml: "[lanes.env]\nFOO = \"$VAR\"\n",
				want: "lanes.env.FOO",
			},
			{
				name: "command substitution",
				toml: "[lanes.env]\nFOO = \"$(pwd)\"\n",
				want: "lanes.env.FOO",
			},
			{
				name: "backtick",
				toml: "[lanes.env]\nFOO = \"`pwd`\"\n",
				want: "lanes.env.FOO",
			},
			{
				name: "unclosed ${",
				toml: "[lanes.env]\nFOO = \"${VAR\"\n",
				want: "lanes.env.FOO",
			},
			{
				name: "unsupported operator",
				toml: "[lanes.env]\nFOO = \"${VAR-default}\"\n",
				want: "lanes.env.FOO",
			},
			{
				name: "NUL byte",
				toml: "[lanes.env]\nFOO = \"a\\u0000b\"\n",
				want: "lanes.env.FOO",
			},
			{
				name: "non-string value",
				toml: "[lanes.env]\nFOO = 42\n",
				want: "lanes.env.FOO",
			},
			{
				name: "non-table lanes.env",
				toml: "[lanes]\nenv = \"bad\"\n",
				want: "lanes.env",
			},
		}
		for _, tc := range badCases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				writeSettingsFile(t, dir, tc.toml)
				if _, err := settings.Read(dir); err == nil || !strings.Contains(err.Error(), ".tillr.toml") || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Read(%s): got %v, want .tillr.toml and %q", tc.name, err, tc.want)
				}
				if _, err := settings.ReadLaneEnv(dir); err == nil || !strings.Contains(err.Error(), ".tillr.toml") || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("ReadLaneEnv(%s): got %v, want .tillr.toml and %q", tc.name, err, tc.want)
				}
			})
		}
	})
}

func writeSettingsFile(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, ".tillr.toml"), []byte(content), 0o644); err != nil {
		t.Fatalf("writing .tillr.toml: %v", err)
	}
}
