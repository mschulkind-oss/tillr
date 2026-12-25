package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/mschulkind-oss/tillr-drain/drain"
)

func workflowFace(args []string) int {
	help := func() {
		fmt.Printf("Usage: tillr drain workflow check <path>...\nReports executable nodes, depth (longest dependency path in nodes), and fan-out (most direct successors).\nRules: %s\n", drain.WorkflowRules)
		fmt.Print(workflowShowUsage)
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
		help()
		return 0
	}
	if len(args) >= 1 && args[0] == "show" {
		return workflowShow(args[1:], os.Stdout, os.Stderr)
	}
	if len(args) < 2 || args[0] != "check" {
		help()
		return 2
	}
	if args[1] == "--help" || args[1] == "-h" {
		help()
		return 0
	}
	var targets []string
	for _, arg := range args[1:] {
		target, err := filepath.Abs(arg)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		info, statErr := os.Stat(target)
		if statErr != nil || !info.IsDir() {
			targets = append(targets, target)
			continue
		}
		files, err := os.ReadDir(target)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s stage=graph workflow-file: %v\n", target, err)
			return 1
		}
		found := 0
		for _, file := range files {
			if file.IsDir() {
				continue
			}
			ext := filepath.Ext(file.Name())
			if ext == ".json" || ext == ".toml" {
				targets = append(targets, filepath.Join(target, file.Name()))
				found++
			}
		}
		if found == 0 {
			fmt.Fprintf(os.Stderr, "%s stage=graph workflow-file: directory contains no .json or .toml workflow files\n", target)
			return 2
		}
	}

	ok := true
	for _, target := range targets {
		// Find the target's root, not the process cwd (the gate runs the binary
		// from its module). Non-Git roots resolve by walking up to the nearest
		// command registry or tillr layout before falling back to Git or the file's directory.
		root := workflowRoot(filepath.Dir(target))
		if !drain.CheckWorkflows(root, target, os.Stdout) {
			ok = false
		}
	}
	if ok {
		return 0
	}
	return 1
}

func workflowRoot(directory string) string {
	for dir := directory; ; dir = filepath.Dir(dir) {
		if info, err := os.Stat(filepath.Join(dir, "config", "tillr", "commands.json")); err == nil && !info.IsDir() {
			return dir
		}
		// A charter bundle keeps commands.json at its root. The config/tillr layout directory
		// also holds one, but its root is the directory above, so it is not a bundle.
		inLayout := filepath.Base(dir) == "tillr" && filepath.Base(filepath.Dir(dir)) == "config"
		if info, err := os.Stat(filepath.Join(dir, "commands.json")); err == nil && !info.IsDir() && !inLayout {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
	}
	if raw, err := exec.Command("git", "-C", directory, "rev-parse", "--show-toplevel").Output(); err == nil {
		return strings.TrimSpace(string(raw))
	}
	for dir := directory; ; dir = filepath.Dir(dir) {
		for _, marker := range []string{filepath.Join("config", "tillr", "workflows"), ".tillr"} {
			if info, err := os.Stat(filepath.Join(dir, marker)); err == nil && info.IsDir() {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
	}
	return directory
}
