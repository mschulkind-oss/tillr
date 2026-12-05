package main

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/mschulkind-oss/tillr/tools/statemap/check"
	"github.com/mschulkind-oss/tillr/tools/statemap/codegen"
	"github.com/mschulkind-oss/tillr/tools/statemap/export"
	"github.com/mschulkind-oss/tillr/tools/statemap/spec"
)

const packMirrorPrefix = "yolo-packs/tillr/files/local/share/tillr/"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	var root string
	switch len(args) {
	case 0:
		out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
		if err != nil {
			fmt.Fprintf(stderr, "statemap: could not locate repository root: %v\n", err)
			return 4
		}
		root = strings.TrimSpace(string(out))
	case 1:
		root = args[0]
	default:
		fmt.Fprintln(stderr, "usage: statemap-repo-check [repo-root]")
		return 2
	}

	findings, err := repoFindings(root)
	if err != nil {
		fmt.Fprintf(stderr, "statemap: could not judge: %v\n", err)
		return 4
	}
	for _, f := range findings {
		fmt.Fprintf(stdout, "statemap: %s\n", f)
	}
	if len(findings) > 0 {
		return 1
	}
	return 0
}

func docPathForSpec(specRel string) string {
	stem := strings.TrimSuffix(filepath.Base(filepath.FromSlash(specRel)), ".sm")
	if strings.HasSuffix(stem, "-transitions") {
		return filepath.ToSlash(filepath.Join("docs", "reference", stem+".md"))
	}
	return filepath.ToSlash(filepath.Join("docs", "reference", stem+"-transitions.md"))
}

func isSkippedSpec(rel string) bool {
	if strings.HasPrefix(rel, packMirrorPrefix) {
		return true
	}
	if strings.HasPrefix(rel, "testdata/") || strings.Contains(rel, "/testdata/") {
		return true
	}
	return false
}

func repoFindings(root string) ([]string, error) {
	out, err := exec.Command("git", "-C", root, "ls-files", "-z", "--", "*.sm").Output()
	if err != nil {
		return nil, fmt.Errorf("git ls-files: %w", err)
	}
	var specs []string
	for _, raw := range bytes.Split(out, []byte{0}) {
		if len(raw) == 0 {
			continue
		}
		rel := filepath.ToSlash(string(raw))
		if isSkippedSpec(rel) {
			continue
		}
		specs = append(specs, rel)
	}
	sort.Strings(specs)

	var findings []string
	for _, rel := range specs {
		abs := filepath.Join(root, filepath.FromSlash(rel))
		m, err := spec.ParseFile(abs)
		if err != nil {
			findings = append(findings, fmt.Sprintf("%s: parse error: %v", rel, err))
			continue
		}
		res := check.Check(m)
		if !res.OK {
			for _, d := range res.Diagnostics {
				findings = append(findings, fmt.Sprintf("%s: %s", rel, d.String()))
			}
			continue
		}

		goRel := filepath.ToSlash(filepath.Join(filepath.Dir(filepath.FromSlash(rel)), "zz_generated_transitions.go"))
		goAbs := filepath.Join(root, filepath.FromSlash(goRel))
		_, goStatErr := os.Stat(goAbs)
		if m.Package != "" || goStatErr == nil {
			generated, err := codegen.GenerateGo(m, codegen.Options{Package: m.Package})
			if err != nil {
				findings = append(findings, fmt.Sprintf("%s: gen --go: %v", rel, err))
			} else if err := codegen.CheckDrift(goAbs, generated); err != nil {
				findings = append(findings, fmt.Sprintf("%s -> %s: %v", rel, goRel, err))
			}
		}

		mdRel := docPathForSpec(rel)
		mdAbs := filepath.Join(root, filepath.FromSlash(mdRel))
		rendered, err := export.RenderMarkdown(m, export.Options{})
		if err != nil {
			findings = append(findings, fmt.Sprintf("%s: export --md: %v", rel, err))
		} else if err := export.CheckDrift(mdAbs, rendered); err != nil {
			findings = append(findings, fmt.Sprintf("%s -> %s: %v", rel, mdRel, err))
		}
	}
	sort.Strings(findings)
	return findings, nil
}
