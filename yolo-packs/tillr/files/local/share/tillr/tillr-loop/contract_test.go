package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/mschulkind-oss/tillr-loop/loop"
)

func updatingContract() bool { return os.Getenv("TILLR_CONTRACT_UPDATE") == "1" }

func checkContractFile(t *testing.T, rel string, want []byte) {
	t.Helper()
	path := filepath.Join("contract", filepath.FromSlash(rel))
	if updatingContract() {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("contract/%s is missing: %v (rewrite with TILLR_CONTRACT_UPDATE=1)", rel, err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("contract/%s differs from what tillr-loop now produces; rewrite with TILLR_CONTRACT_UPDATE=1.\n--- committed\n%s\n--- produced\n%s", rel, got, want)
	}
}

func TestContractTillrLoopProvides(t *testing.T) {
	var descOut, descErr bytes.Buffer
	code := loop.Main([]string{"describe"}, strings.NewReader(""), &descOut, &descErr)
	if code != loop.ExitPass {
		t.Fatalf("describe exited %d: %s", code, descErr.String())
	}
	var descDoc struct {
		Hooks map[string][]string `json:"hooks"`
	}
	if err := json.Unmarshal(descOut.Bytes(), &descDoc); err != nil {
		t.Fatalf("invalid describe JSON: %v\n%s", err, descOut.String())
	}
	var prettyDesc bytes.Buffer
	if err := json.Indent(&prettyDesc, descOut.Bytes(), "", "  "); err != nil {
		t.Fatal(err)
	}
	checkContractFile(t, "faces/describe.json", append(bytes.TrimSpace(prettyDesc.Bytes()), '\n'))

	for _, face := range []string{"gate", "land", "verdict", "fixer-gate", "replay", "rolling"} {
		flags, ok := descDoc.Hooks[face]
		if !ok {
			t.Fatalf("describe missing hook %s", face)
		}
		var helpOut, helpErr bytes.Buffer
		if c := loop.Main([]string{face, "--help"}, strings.NewReader(""), &helpOut, &helpErr); c != loop.ExitPass {
			t.Fatalf("%s --help exited %d: %s", face, c, helpErr.String())
		}
		help := helpOut.String()
		allFlags := append(append([]string(nil), flags...), "--check-argv")
		for _, fl := range allFlags {
			if !strings.Contains(help, fl) {
				t.Errorf("%s --help missing flag %s", face, fl)
			}
		}
		doc := struct {
			Face  string   `json:"face"`
			Flags []string `json:"flags"`
		}{
			Face:  face,
			Flags: allFlags,
		}
		raw, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		checkContractFile(t, "faces/"+face+".json", append(raw, '\n'))
	}

	exitText := fmt.Sprintf(
		"# tillr-loop exit codes: <code> <name>\n%d ok\n%d negative\n%d usage\n%d external\n%d stalled\n",
		loop.ExitPass, loop.ExitFail, loop.ExitUsage, loop.ExitExternal, loop.ExitStalled,
	)
	checkContractFile(t, "exit-codes.txt", []byte(exitText))

	// Pin exported symbols in tools/tillr-loop/loop against contract/readers/loop.txt.
	rawSymbols, err := os.ReadFile(filepath.Join("contract", "readers", "loop.txt"))
	if err != nil {
		t.Fatal(err)
	}
	exported := map[string]bool{}
	fset := token.NewFileSet()
	entries, err := os.ReadDir("loop")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join("loop", entry.Name()), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			switch d := decl.(type) {
			case *ast.FuncDecl:
				if d.Recv == nil && d.Name.IsExported() {
					exported[d.Name.Name] = true
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch s := spec.(type) {
					case *ast.TypeSpec:
						if s.Name.IsExported() {
							exported[s.Name.Name] = true
						}
					case *ast.ValueSpec:
						for _, id := range s.Names {
							if id.IsExported() {
								exported[id.Name] = true
							}
						}
					}
				}
			}
		}
	}
	for _, line := range strings.Split(string(rawSymbols), "\n") {
		sym := strings.TrimSpace(line)
		if sym == "" || strings.HasPrefix(sym, "#") {
			continue
		}
		if !exported[sym] {
			t.Errorf("contract/readers/loop.txt lists %q, which is not exported by tools/tillr-loop/loop", sym)
		}
	}
}

type providerFaceContract struct {
	Face  string   `json:"face"`
	Verb  string   `json:"verb"`
	Flags []string `json:"flags"`
}

func loadProviderFace(t *testing.T, util, face string) providerFaceContract {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", util, "contract", "faces", face+".json"))
	if err != nil {
		t.Fatalf("read %s/contract/faces/%s.json: %v", util, face, err)
	}
	var c providerFaceContract
	if err := json.Unmarshal(raw, &c); err != nil {
		t.Fatalf("decode %s/contract/faces/%s.json: %v", util, face, err)
	}
	return c
}

func validateArgsAgainstFace(t *testing.T, util, faceName string, c providerFaceContract, args []string) {
	t.Helper()
	idx := 0
	if c.Verb != "" {
		if len(args) == 0 || args[0] != c.Verb {
			t.Fatalf("%s %s: got args %v, want verb %q", util, faceName, args, c.Verb)
		}
		idx = 1
	}
	for i := idx; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "--") {
			continue
		}
		flagName := arg
		if eq := strings.IndexByte(arg, '='); eq >= 0 {
			flagName = arg[:eq]
		}
		if !slices.Contains(c.Flags, flagName) {
			t.Errorf("%s %s: tillr-loop passed undeclared flag %q (contract allows %v)", util, faceName, flagName, c.Flags)
		}
		if flagName == "--gate-arg" && !strings.Contains(arg, "=") && i+1 < len(args) {
			i++
		}
	}
}

func TestContractProviderFacesValidateComposedInvocations(t *testing.T) {
	gateFaces := map[string]providerFaceContract{
		"change":      loadProviderFace(t, "tillr-gate", "change"),
		"plan":        loadProviderFace(t, "tillr-gate", "plan"),
		"run":         loadProviderFace(t, "tillr-gate", "run"),
		"classify":    loadProviderFace(t, "tillr-gate", "classify"),
		"change-gate": loadProviderFace(t, "tillr-gate", "change-gate"),
		"tree-check":  loadProviderFace(t, "tillr-gate", "tree-check"),
		"checks":      loadProviderFace(t, "tillr-gate", "checks"),
	}
	landPassFace := loadProviderFace(t, "tillr-land", "pass")
	itemFaces := map[string]providerFaceContract{
		"show":    loadProviderFace(t, "tillr-item", "show"),
		"verdict": loadProviderFace(t, "tillr-item", "verdict"),
	}

	itemRecordRaw, err := os.ReadFile(filepath.Join("..", "tillr-item", "contract", "records", "item-record.json"))
	if err != nil {
		t.Fatal(err)
	}
	itemVerdictRaw, err := os.ReadFile(filepath.Join("..", "tillr-item", "contract", "records", "item-verdict.json"))
	if err != nil {
		t.Fatal(err)
	}
	claimClassesRaw, err := os.ReadFile(filepath.Join("..", "tillr-item", "contract", "names", "claim-classes.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var claimClasses []string
	for _, line := range strings.Split(strings.TrimSpace(string(claimClassesRaw)), "\n") {
		if line != "" {
			claimClasses = append(claimClasses, line)
		}
	}

	tmp := resolveSymlinks(t, t.TempDir())
	repo := filepath.Join(tmp, "repo")
	if err := os.MkdirAll(filepath.Join(repo, "tools", "gate", "checks"), 0o755); err != nil {
		t.Fatal(err)
	}
	ident := []string{
		"GIT_AUTHOR_NAME=tillr loop test",
		"GIT_AUTHOR_EMAIL=tillr-loop@example.invalid",
		"GIT_COMMITTER_NAME=tillr loop test",
		"GIT_COMMITTER_EMAIL=tillr-loop@example.invalid",
	}
	runGitMain(t, repo, ident, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "checks", "fast-tree.json"), []byte(`{"id":"fast-tree","scope":"tree","tier":"fast"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tools", "gate", "checks", "heavy-tree.json"), []byte(`{"id":"heavy-tree","scope":"tree","tier":"heavy"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitMain(t, repo, ident, "add", ".")
	runGitMain(t, repo, ident, "commit", "-q", "-m", "base")
	base := runGitMain(t, repo, nil, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(repo, "file.txt"), []byte("change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitMain(t, repo, ident, "add", "file.txt")
	runGitMain(t, repo, ident, "commit", "-q", "-m", "head")
	head := runGitMain(t, repo, nil, "rev-parse", "HEAD")

	binDir := filepath.Join(tmp, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	invocationsLog := filepath.Join(tmp, "invocations.jsonl")
	itemShowPath := filepath.Join(tmp, "item-show.json")
	if err := os.WriteFile(itemShowPath, itemRecordRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	writeRecorderStub := func(name, extra string) string {
		p := filepath.Join(binDir, name)
		script := fmt.Sprintf("#!/bin/sh\n{\n  printf '%s'\n  for a in \"$@\"; do printf '\\t%%s' \"$a\"; done\n  printf '\\n'\n} >> %q\n%s\n", name, invocationsLog, extra)
		if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		return p
	}
	gateBin := writeRecorderStub("tillr-gate", `if [ "$1" = classify ]; then printf '[{"outcome":"pass","detail":"ok"}]\n'; fi; exit 0`)
	landBin := writeRecorderStub("tillr-land", `exit 0`)
	itemBin := writeRecorderStub("tillr-item", fmt.Sprintf(`if [ "$1" = show ]; then cat %q; fi; exit 0`, itemShowPath))

	workDir := filepath.Join(tmp, "work")
	runDir := filepath.Join(workDir, "run-contract")
	if err := os.MkdirAll(runDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Seed gate.verdict.json from tillr-gate's contracted pass example.
	verdictPassRaw, err := os.ReadFile(filepath.Join("..", "tillr-gate", "contract", "verdict", "pass.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(runDir, "gate.verdict.json"), verdictPassRaw, 0o644); err != nil {
		t.Fatal(err)
	}

	common := []string{
		"--item", "item-example", "--lane", "lane-1", "--run", "run-contract",
		"--worktree", repo, "--base", base, "--head", head,
		"--root", repo, "--store", filepath.Join(tmp, "state.db"),
		"--work-dir", workDir, "--now", "2026-12-01T00:00:00Z",
		"--tillr-gate", gateBin, "--tillr-land", landBin, "--tillr-item", itemBin,
	}

	for _, args := range [][]string{
		append([]string{"gate"}, common...),
		append(append([]string{"land"}, common...), "--observed-trunk", base, "--base-ref", "main", "--message-from", head, "--kind", "final"),
		append(append([]string{"verdict"}, common...), "--verdict", "pass"),
	} {
		var outBuf, errBuf bytes.Buffer
		if code := loop.Main(args, strings.NewReader(""), &outBuf, &errBuf); code != loop.ExitPass {
			t.Fatalf("%v exited %d: %s", args[0], code, errBuf.String())
		}
	}

	// Verify revisionCheck invocations (fixer-gate fast/heavy and rolling).
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, args := range [][]string{
		append(append([]string{"fixer-gate"}, common...), "--only", "fast-tree"),
		append(append([]string{"fixer-gate"}, common...), "--only", "heavy-tree"),
	} {
		var outBuf, errBuf bytes.Buffer
		if code := loop.Main(args, strings.NewReader(""), &outBuf, &errBuf); code != loop.ExitPass {
			t.Fatalf("%v exited %d: %s", args, code, errBuf.String())
		}
	}

	// Validate every recorded invocation against the provider's contract/faces/*.json.
	rawLog, err := os.ReadFile(invocationsLog)
	if err != nil {
		t.Fatal(err)
	}
	seenFaces := map[string]bool{}
	for _, line := range strings.Split(strings.TrimSpace(string(rawLog)), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\t")
		prog, face := fields[0], fields[1]
		args := fields[2:]
		seenFaces[prog+" "+face] = true
		switch prog {
		case "tillr-gate":
			fc, ok := gateFaces[face]
			if !ok {
				t.Fatalf("tillr-gate invoked unknown face %q", face)
			}
			validateArgsAgainstFace(t, "tillr-gate", face, fc, args)
			if face == "run" {
				// Also validate --gate-arg values passed to tillr-gate change-gate.
				var cgArgs []string
				for i := 0; i < len(args); i++ {
					if args[i] == "--gate-arg" && i+1 < len(args) {
						cgArgs = append(cgArgs, args[i+1])
						i++
					}
				}
				if len(cgArgs) > 0 && cgArgs[0] == "change-gate" {
					validateArgsAgainstFace(t, "tillr-gate", "change-gate", gateFaces["change-gate"], cgArgs[1:])
				}
			}
		case "tillr-land":
			if face != "pass" {
				t.Fatalf("tillr-land invoked unknown face %q", face)
			}
			validateArgsAgainstFace(t, "tillr-land", "pass", landPassFace, args)
		case "tillr-item":
			fc, ok := itemFaces[face]
			if !ok {
				t.Fatalf("tillr-item invoked unknown face %q", face)
			}
			validateArgsAgainstFace(t, "tillr-item", face, fc, args)
		}
	}
	for _, want := range []string{
		"tillr-gate change", "tillr-gate plan", "tillr-gate run", "tillr-gate classify",
		"tillr-gate tree-check", "tillr-gate checks",
		"tillr-land pass", "tillr-item show", "tillr-item verdict",
	} {
		if !seenFaces[want] {
			t.Errorf("contract test did not exercise %q", want)
		}
	}

	// Validate the written item.verdict.c1.json against tillr-item's contracted item-verdict example and claim-classes.
	var wantVerdictEnv, gotVerdictEnv struct {
		RecordVersion int            `json:"record_version"`
		Kind          string         `json:"kind"`
		Payload       map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(itemVerdictRaw, &wantVerdictEnv); err != nil {
		t.Fatal(err)
	}
	gotVerdictRaw, err := os.ReadFile(filepath.Join(runDir, "item.verdict.c1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(gotVerdictRaw, &gotVerdictEnv); err != nil {
		t.Fatal(err)
	}
	if gotVerdictEnv.Kind != wantVerdictEnv.Kind || gotVerdictEnv.RecordVersion != wantVerdictEnv.RecordVersion {
		t.Fatalf("verdict envelope = (%d, %q), want (%d, %q)",
			gotVerdictEnv.RecordVersion, gotVerdictEnv.Kind, wantVerdictEnv.RecordVersion, wantVerdictEnv.Kind)
	}
	for k := range wantVerdictEnv.Payload {
		if _, ok := gotVerdictEnv.Payload[k]; !ok {
			t.Errorf("written item.verdict payload missing contracted field %q", k)
		}
	}
	cc, _ := gotVerdictEnv.Payload["claim_class"].(string)
	if !slices.Contains(claimClasses, cc) {
		t.Errorf("written item.verdict claim_class %q not in tillr-item claim-classes %v", cc, claimClasses)
	}
}
