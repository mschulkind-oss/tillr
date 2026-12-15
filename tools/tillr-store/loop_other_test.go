//go:build !linux

package main_test

import (
	"os"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func TestLoopRefusesUnsupportedRuntimeBeforeStartup(t *testing.T) {
	binary := utilityBinary("drain").Path(t)
	for _, flags := range [][]string{
		{"--exit-when-drained"},
		{"--check"},
		{"--check", "--json"},
		{"--migrate-owner-questions"},
	} {
		t.Run(strings.Join(flags, " "), func(t *testing.T) {
			root := t.TempDir()
			args := append([]string{"loop", "--root", root}, flags...)
			cmd := exec.Command(binary, args...)
			out, err := cmd.Output()
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 4 || len(out) != 0 {
				t.Fatalf("loop: want exit 4 and empty stdout, got %v, stdout %q", err, out)
			}
			want := "tillr-drain loop: process ownership and recovery are unsupported on " + runtime.GOOS + "; run the loop on a Linux host or in a Linux VM\n"
			if string(exit.Stderr) != want {
				t.Fatalf("stderr = %q, want %q", exit.Stderr, want)
			}
			if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
				t.Fatalf("loop touched checkout before refusing: %v, %v", entries, err)
			}
		})
	}
}
