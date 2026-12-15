package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr/record"
)

func TestEveryWatchSubcommandHelpIsSelfTeachingOnStdout(t *testing.T) {
	for _, cmd := range tillrWatchSchema().Commands {
		cmd := cmd
		t.Run(cmd.Name, func(t *testing.T) {
			for _, flag := range []string{"--help", "-h"} {
				var stdout, stderr bytes.Buffer
				code := run(context.Background(), []string{cmd.Name, flag}, &stdout, &stderr)
				if code != record.ExitOK || stderr.Len() != 0 {
					t.Fatalf("%s %s: code=%d stderr=%q", cmd.Name, flag, code, stderr.String())
				}
				text := stdout.String()
				for _, want := range []string{"Usage:", cmd.Usage, "Options:", "Example:"} {
					if !strings.Contains(text, want) {
						t.Errorf("%s help missing %q:\n%s", cmd.Name, want, text)
					}
				}
			}
		})
	}
}

func TestWatchHelpLikeNoteValuesAreNotIntercepted(t *testing.T) {
	for _, value := range []string{"--help", "-help"} {
		t.Run(value, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "watch.log")
			if err := os.WriteFile(log, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), []string{"add", "--state", filepath.Join(dir, "watch.db"), "--id", "note-value", "--log", log, "--note", value}, &stdout, &stderr)
			if code != record.ExitOK || stderr.Len() != 0 || !strings.Contains(stdout.String(), "added watch note-value") {
				t.Fatalf("--note %s: code=%d stdout=%q stderr=%q", value, code, stdout.String(), stderr.String())
			}
			if strings.Contains(stdout.String(), "Usage:") {
				t.Fatalf("--note %s was intercepted as help: %q", value, stdout.String())
			}
		})
	}
}

func TestWatchValidationDoesNotOpenStoreAfterBadFlags(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing.db")
	cases := [][]string{
		{"eval", "--store", missing, "--once", "--bogus"},
		{"status", "--store", missing, "--bogus"},
		{"ack", "alrt-1", "--store", missing, "--by", "whale", "--bogus"},
		{"claim-triage", "alrt-1", "--store", missing, "--run", "run-1", "--bogus"},
		{"record-triage", "alrt-1", "--store", missing, "--run", "run-1", "--outcome", "filed", "--finding", "x", "--bogus"},
	}
	for _, args := range cases {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), args, &stdout, &stderr); code != record.ExitUsage {
			t.Errorf("%v: code=%d stdout=%q stderr=%q", args, code, stdout.String(), stderr.String())
		}
		if stdout.Len() != 0 || !strings.Contains(stderr.String(), "flag provided but not defined") {
			t.Errorf("%v: stdout=%q stderr=%q", args, stdout.String(), stderr.String())
		}
	}
}
