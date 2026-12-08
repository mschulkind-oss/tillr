package main

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

var testMainCleanupSelfTriggers = map[string]bool{
	"tests/tillr-testmain_test.go":            true,
	"tests/tillr_scratch_test.go":             true,
	"tools/gate/testmain_cleanup.go":          true,
	"tools/gate/checks/testmain-cleanup.json": true,
}

func fileDefinesTestMain(filePath string, src []byte) bool {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, filePath, src, 0)
	if err != nil {
		return bytes.Contains(src, []byte("TestMain"))
	}
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if ok && fn.Recv == nil && fn.Name != nil && fn.Name.Name == "TestMain" {
			return true
		}
	}
	return false
}

func testMainCleanupTriggers(root, base, head string) ([]string, error) {
	diffOut, err := gitRun(root, true, "diff", "--name-only", "--no-renames", "-z", base, head)
	if err != nil {
		return nil, err
	}
	var triggers []string
	for _, p := range strings.Split(diffOut, "\x00") {
		if p == "" {
			continue
		}
		if testMainCleanupSelfTriggers[p] {
			triggers = append(triggers, p)
			continue
		}
		if !isLintedGoTestPath(p) {
			continue
		}
		headBytes, hasHead, err := blobBytes(root, head, p)
		if err != nil {
			return nil, err
		}
		if hasHead && fileDefinesTestMain(p, headBytes) {
			triggers = append(triggers, p)
			continue
		}
		baseBytes, hasBase, err := blobBytes(root, base, p)
		if err != nil {
			return nil, err
		}
		if hasBase && fileDefinesTestMain(p, baseBytes) {
			triggers = append(triggers, p)
		}
	}
	sort.Strings(triggers)
	return triggers, nil
}

func runTestMainCleanupCheck(root string) int {
	testFile := filepath.Join(root, "tests", "tillr-testmain_test.go")
	if info, err := os.Stat(testFile); err != nil || info.IsDir() {
		fmt.Fprintln(os.Stderr, "testmain-cleanup: could not judge: missing tests/tillr-testmain_test.go")
		return 4
	}
	cmd := exec.Command(
		"go", "test", "-count=1", "-run", "^TestRepositoryTestMainCleanup$",
		"tests/tillr-testmain_test.go",
	)
	cmd.Dir = root
	cmd.Env = os.Environ()
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	err := cmd.Run()
	if err == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		if ee.ExitCode() == 4 {
			return 4
		}
		return 1
	}
	fmt.Fprintf(os.Stderr, "testmain-cleanup: could not judge: %v\n", err)
	return 4
}

func cmdTestMainCleanup(args []string) int {
	if len(args) != 2 {
		fmt.Fprintln(os.Stderr, "testmain-cleanup: supply base and head arguments")
		return 4
	}
	root, err := os.Getwd()
	if err != nil {
		fmt.Fprintf(os.Stderr, "testmain-cleanup: could not judge: %v\n", err)
		return 4
	}
	base, head := args[0], args[1]
	if err := validateBaseHead(root, base, head); err != nil {
		fmt.Fprintf(os.Stderr, "testmain-cleanup: could not judge: %v\n", err)
		return 4
	}
	triggers, err := testMainCleanupTriggers(root, base, head)
	if err != nil {
		fmt.Fprintf(os.Stderr, "testmain-cleanup: could not judge: %v\n", err)
		return 4
	}
	if len(triggers) == 0 {
		return 0
	}
	fmt.Printf("testmain-cleanup: triggered by %s\n", strings.Join(triggers, ", "))
	return runTestMainCleanupCheck(root)
}
