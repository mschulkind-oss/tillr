package main

import (
	"bytes"
	"context"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mschulkind-oss/tillr-item/internal/cli"
	"github.com/mschulkind-oss/tillr-item/item"
	"github.com/mschulkind-oss/tillr-item/itemmeta"
	"github.com/mschulkind-oss/tillr/definition"
	"github.com/mschulkind-oss/tillr/record"
	"github.com/mschulkind-oss/tillr/store"
)

const contractClock = "2026-11-16T00:00:00Z"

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
		t.Errorf("contract/%s differs from what tillr-item now produces; rewrite with TILLR_CONTRACT_UPDATE=1 and update consumers in the same commit.\n--- committed\n%s\n--- produced\n%s", rel, got, want)
	}
}

func nameSetBytes(names []string) []byte {
	sorted := append([]string(nil), names...)
	sort.Strings(sorted)
	return []byte(strings.Join(sorted, "\n") + "\n")
}

func readNameSet(t *testing.T, rel string) []string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("contract", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
}

func TestContractItemStates(t *testing.T) {
	def, err := definition.GitLanding()
	if err != nil {
		t.Fatal(err)
	}
	defStates := append([]string(nil), def.States...)
	metaStates := append([]string(nil), itemmeta.AllStates()...)
	sort.Strings(defStates)
	sort.Strings(metaStates)
	if strings.Join(defStates, ",") != strings.Join(metaStates, ",") {
		t.Fatalf("itemmeta.AllStates() = %v, want %v", metaStates, defStates)
	}
	checkContractFile(t, "names/states.txt", nameSetBytes(metaStates))
}

func TestContractRejectionRules(t *testing.T) {
	rules := map[string]bool{}
	fset := token.NewFileSet()
	for _, dir := range []string{".", "internal/cli", "item"} {
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") || strings.HasSuffix(entry.Name(), "_test.go") {
				continue
			}
			f, err := parser.ParseFile(fset, filepath.Join(dir, entry.Name()), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || len(call.Args) == 0 {
					return true
				}
				var name string
				switch fn := call.Fun.(type) {
				case *ast.Ident:
					name = fn.Name
				case *ast.SelectorExpr:
					name = fn.Sel.Name
				}
				if name != "Rejectionf" && name != "reject" {
					return true
				}
				if lit, ok := call.Args[0].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if val, err := strconv.Unquote(lit.Value); err == nil && val != "" {
						rules[val] = true
					}
				}
				return true
			})
		}
	}
	var list []string
	for r := range rules {
		list = append(list, r)
	}
	sort.Strings(list)
	checkContractFile(t, "names/rejection-rules.txt", nameSetBytes(list))
}

func TestContractStoredWaits(t *testing.T) {
	rt := reflect.TypeOf(itemmeta.WaitingOn{})
	var fields []string
	for i := 0; i < rt.NumField(); i++ {
		tag := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
		if tag != "" && tag != "-" {
			fields = append(fields, tag)
		}
	}
	sort.Strings(fields)

	ctx := context.Background()
	at, _ := time.Parse(time.RFC3339, contractClock)
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "waits.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		apply := func(id string, payload json.RawMessage) error {
			_, err := item.Apply(ctx, tx, record.Envelope{
				RecordVersion: record.SupportedVersion,
				Kind:          item.RecordKind,
				ID:            "rec-" + id,
				CreatedAt:     at,
				Producer:      record.Producer{System: "tillr", Utility: item.Utility},
				Payload:       payload,
			})
			return err
		}
		if err := apply("item-dep", []byte(`{"item_id":"item-dep","title":"Dependency","state":"in-queue","criteria":[{"criterion_id":"c1","text":"done","state":"pending"}]}`)); err != nil {
			return err
		}
		for _, id := range []string{"item-owner", "item-design", "item-plan", "item-dep-wait"} {
			raw, _ := json.Marshal(map[string]any{
				"item_id": id,
				"title":   id,
				"state":   "in-queue",
				"criteria": []map[string]string{
					{"criterion_id": "c1", "text": "done", "state": "pending"},
				},
			})
			if err := apply(id, raw); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		key    string
		itemID string
		wait   item.WaitingOn
	}{
		{"owner", "item-owner", item.WaitingOn{Waiter: "owner", Reason: "needs owner decision", Source: "state"}},
		{"design", "item-design", item.WaitingOn{Waiter: "design", Reason: "needs design update", Source: "state"}},
		{"plan", "item-plan", item.WaitingOn{Waiter: "plan", Reason: "needs plan split", Source: "state"}},
		{"item", "item-dep-wait", item.WaitingOn{Waiter: "item:item-dep", Reason: "waiting on item-dep", Source: "state"}},
	}

	examples := map[string]json.RawMessage{}
	for _, tc := range cases {
		if err := s.WriteTx(ctx, func(tx *store.Tx) error {
			_, err := item.SetState(ctx, tx, tc.itemID, itemmeta.StateBlocked, at, tc.wait)
			return err
		}); err != nil {
			t.Fatalf("%s SetState: %v", tc.key, err)
		}
		var raw string
		if err := s.ReadTx(ctx, func(r *store.Reader) error {
			w, _, err := itemmeta.ReadWaitingOn(r, tc.itemID)
			if err != nil {
				return err
			}
			if w == nil || *w != tc.wait {
				t.Fatalf("%s ReadWaitingOn = %+v, want %+v", tc.key, w, tc.wait)
			}
			return r.QueryRow(`SELECT waiting_on FROM items WHERE item_id = ?`, tc.itemID).Scan(&raw)
		}); err != nil {
			t.Fatal(err)
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(raw), &decoded); err != nil {
			t.Fatal(err)
		}
		for k := range decoded {
			found := false
			for _, f := range fields {
				if f == k {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("stored wait JSON key %q is not in WaitingOn fields %v", k, fields)
			}
		}
		examples[tc.key] = json.RawMessage(raw)
	}

	doc := struct {
		Fields   []string                   `json:"fields"`
		Examples map[string]json.RawMessage `json:"examples"`
	}{
		Fields:   fields,
		Examples: examples,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	checkContractFile(t, "records/stored-wait.json", append(raw, '\n'))
}

func TestContractItemRecord(t *testing.T) {
	ctx := context.Background()
	at, _ := time.Parse(time.RFC3339, contractClock)
	s, err := store.InitFixture(ctx, filepath.Join(t.TempDir(), "record.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()

	var env record.Envelope
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		var err error
		env, err = item.Apply(ctx, tx, record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          item.RecordKind,
			ID:            "rec-item-example",
			CreatedAt:     at,
			Producer:      record.Producer{System: "tillr", Utility: item.Utility},
			Payload: []byte(`{
			"item_id": "item-example",
			"title": "Example item",
			"body_ref": "docs/example.md",
			"state": "in-queue",
			"design_doc": "docs/example.md",
			"allowed_paths": ["tools/tillr-item/"],
			"rank": "m",
			"criteria": [{"criterion_id": "c1", "text": "example passes", "state": "pending"}]
		}`),
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(env, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	checkContractFile(t, "records/item-record.json", append(raw, '\n'))
}

func TestContractPlaceFace(t *testing.T) {
	ctx := context.Background()
	at, _ := time.Parse(time.RFC3339, contractClock)
	storePath := filepath.Join(t.TempDir(), "place.sqlite3")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		return item.SeedItems(tx,
			item.SeedItem{ItemID: "item-a", Title: "A", State: itemmeta.StateInQueue, Rank: "a", UpdatedAt: at.UnixMilli()},
			item.SeedItem{ItemID: "item-b", Title: "B", State: itemmeta.StateInQueue, Rank: "b", UpdatedAt: at.UnixMilli()},
			item.SeedItem{ItemID: "item-parked", Title: "Parked", State: itemmeta.StateNotStarted, UpdatedAt: at.UnixMilli()},
		)
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	envOK, codeOK := cli.PlaceFace([]string{"--store", storePath, "--item", "item-b", "--to", "first", "--by", "owner", "--via", "view", "--now", contractClock})
	if codeOK != record.ExitOK {
		t.Fatalf("place ok exit = %d, want 0 (%+v)", codeOK, envOK)
	}
	envUnknown, codeUnknown := cli.PlaceFace([]string{"--store", storePath, "--item", "item-missing", "--to", "first", "--now", contractClock})
	if codeUnknown != record.ExitNegative {
		t.Fatalf("place unknown exit = %d, want 1", codeUnknown)
	}
	envParked, codeParked := cli.PlaceFace([]string{"--store", storePath, "--item", "item-parked", "--to", "first", "--now", contractClock})
	if codeParked != record.ExitNegative {
		t.Fatalf("place parked exit = %d, want 1", codeParked)
	}
	_, codeUsage := cli.PlaceFace([]string{"--store", storePath, "--item", "item-b"})
	if codeUsage != record.ExitUsage {
		t.Fatalf("place usage exit = %d, want 2", codeUsage)
	}
	envUnknown.ID = "rejection-unknown-item"
	envParked.ID = "rejection-not-in-order"

	doc := struct {
		Face      string            `json:"face"`
		Flags     []string          `json:"flags"`
		ExitCodes map[string]int    `json:"exit_codes"`
		Moved     record.Envelope   `json:"moved"`
		Rejected  []record.Envelope `json:"rejected"`
	}{
		Face:  "place",
		Flags: []string{"--store", "--item", "--to", "--before", "--after", "--by", "--via", "--why", "--now"},
		ExitCodes: map[string]int{
			"ok":        codeOK,
			"rejection": codeUnknown,
			"usage":     codeUsage,
		},
		Moved:    envOK,
		Rejected: []record.Envelope{envUnknown, envParked},
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	checkContractFile(t, "faces/place.json", append(raw, '\n'))
}

func withStdin(t *testing.T, input string, fn func()) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.WriteString(input); err != nil {
		t.Fatal(err)
	}
	w.Close()
	old := os.Stdin
	os.Stdin = r
	defer func() {
		os.Stdin = old
		r.Close()
	}()
	fn()
}

func TestContractIdeaFaceAndWordsPlace(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".tillr.toml"), []byte("[intake]\ndir = 'docs/ideas'\npaths = ['docs/design/', 'docs/roadmap.md']\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	storeDir := filepath.Join(root, ".tillr")
	if err := os.MkdirAll(storeDir, 0o755); err != nil {
		t.Fatal(err)
	}
	storePath := filepath.Join(storeDir, "state.db")
	s, err := store.Open(ctx, storePath, true)
	if err != nil {
		t.Fatal(err)
	}
	s.Close()

	var envOK record.Envelope
	var codeOK int
	withStdin(t, "First contract idea\n\nMore details here.\n", func() {
		envOK, codeOK = cli.IdeaFace([]string{"--store", storePath, "--root", root, "--to", "last", "--by", "owner", "--via", "view", "--now", contractClock})
	})
	if codeOK != record.ExitOK {
		t.Fatalf("idea ok exit = %d, want 0 (%s)", codeOK, string(envOK.Payload))
	}
	var envEmpty record.Envelope
	var codeEmpty int
	withStdin(t, "   \n", func() {
		envEmpty, codeEmpty = cli.IdeaFace([]string{"--store", storePath, "--root", root, "--to", "last", "--now", contractClock})
	})
	if codeEmpty != record.ExitNegative {
		t.Fatalf("idea empty exit = %d, want 1", codeEmpty)
	}
	_, codeUsage := cli.IdeaFace([]string{"--store", storePath})
	if codeUsage != record.ExitUsage {
		t.Fatalf("idea usage exit = %d, want 2", codeUsage)
	}
	envEmpty.ID = "rejection-words-empty"

	var ideaPayload struct {
		ItemID string `json:"item_id"`
	}
	if err := json.Unmarshal(envOK.Payload, &ideaPayload); err != nil {
		t.Fatal(err)
	}
	wantWordsPath := filepath.Join(storeDir, "intake", ideaPayload.ItemID+".txt")
	if got := itemmeta.IdeaWordsPath(storePath, ideaPayload.ItemID); got != wantWordsPath {
		t.Fatalf("IdeaWordsPath = %q, want %q", got, wantWordsPath)
	}

	doc := struct {
		Face      string          `json:"face"`
		Flags     []string        `json:"flags"`
		ExitCodes map[string]int  `json:"exit_codes"`
		Saved     record.Envelope `json:"saved"`
		Rejected  record.Envelope `json:"rejected"`
	}{
		Face:  "idea",
		Flags: []string{"--store", "--root", "--to", "--before", "--after", "--by", "--via", "--now"},
		ExitCodes: map[string]int{
			"ok":        codeOK,
			"rejection": codeEmpty,
			"usage":     codeUsage,
		},
		Saved:    envOK,
		Rejected: envEmpty,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	checkContractFile(t, "faces/idea.json", append(raw, '\n'))
	checkContractFile(t, "places/idea-words.txt", []byte("<store-dir>/intake/<item_id>.txt\n"))
}

func TestContractReaderSymbols(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("contract", "readers", "*.txt"))
	if err != nil || len(files) == 0 {
		t.Fatalf("want reader lists under contract/readers/, got %d (%v)", len(files), err)
	}
	fset := token.NewFileSet()
	for _, file := range files {
		pkg := strings.TrimSuffix(filepath.Base(file), ".txt")
		exported := map[string]bool{}
		goFiles, err := filepath.Glob(filepath.Join(pkg, "*.go"))
		if err != nil || len(goFiles) == 0 {
			t.Fatalf("no Go files for reader package %s", pkg)
		}
		for _, gf := range goFiles {
			if strings.HasSuffix(gf, "_test.go") {
				continue
			}
			parsed, err := parser.ParseFile(fset, gf, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			for _, decl := range parsed.Decls {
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
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, sym := range strings.Fields(string(raw)) {
			if !exported[sym] {
				t.Errorf("%s lists %s, which is not an exported declaration of package %s", file, sym, pkg)
			}
		}
	}
}

// helpOf runs one face's --help through the real dispatcher and answers what it printed.
func helpOf(t *testing.T, face string) string {
	return helpArgsOf(t, face, "--help")
}

func helpArgsOf(t *testing.T, args ...string) string {
	t.Helper()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	saved := os.Stdout
	os.Stdout = writer
	code := cli.Run(args)
	os.Stdout = saved
	writer.Close()
	var out bytes.Buffer
	if _, err := out.ReadFrom(reader); err != nil {
		t.Fatal(err)
	}
	if code != record.ExitOK {
		t.Fatalf("%v exited %d", args, code)
	}
	return out.String()
}

// Every flag a contracted face names is a flag the face parses. This is the check the
// drain used to make at run time by reading `state --help`; it is made here, where the flags
// are declared, and the drain reads the committed list.
func requireFaceFlags(t *testing.T, face string, flags []string) {
	t.Helper()
	help := helpOf(t, face)
	for _, flag := range flags {
		if !strings.Contains(help, strings.TrimPrefix(flag, "-")) {
			t.Errorf("%s face does not accept %s", face, flag)
		}
	}
}

func TestContractClaimClasses(t *testing.T) {
	checkContractFile(t, "names/claim-classes.txt", nameSetBytes(item.AllClaimClasses()))
}

func TestContractItemVerdict(t *testing.T) {
	ctx := context.Background()
	at, _ := time.Parse(time.RFC3339, contractClock)
	storePath := filepath.Join(t.TempDir(), "verdict.sqlite3")
	s, err := store.InitFixture(ctx, storePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.WriteTx(ctx, func(tx *store.Tx) error {
		_, err := item.Apply(ctx, tx, record.Envelope{
			RecordVersion: record.SupportedVersion,
			Kind:          item.RecordKind,
			ID:            "rec-item-verdict-example",
			CreatedAt:     at,
			Producer:      record.Producer{System: "tillr", Utility: item.Utility},
			Payload: []byte(`{
				"item_id": "item-example",
				"title": "Example item",
				"body_ref": "docs/example.md",
				"state": "in-queue",
				"design_doc": "docs/example.md",
				"allowed_paths": ["tools/tillr-item/"],
				"rank": "m",
				"criteria": [{"criterion_id": "c1", "text": "example passes", "state": "pending", "claim_class": "verification-only"}]
			}`),
		})
		return err
	}); err != nil {
		s.Close()
		t.Fatal(err)
	}
	s.Close()

	payload, err := json.Marshal(item.VerdictPayload{
		ItemID:        "item-example",
		CriterionID:   "c1",
		CriterionHash: item.CriterionHash("example passes"),
		Verdict:       item.VerdictDone,
		ClaimClass:    item.ClaimVerification,
		Reason:        "gate passed",
		Evidence:      []string{"gate.verdict.json", "run:run-example", "head:1111111111111111111111111111111111111111"},
		EvaluatedHead: "1111111111111111111111111111111111111111",
		ActorKind:     item.ActorMechanical,
	})
	if err != nil {
		t.Fatal(err)
	}
	inputEnv := record.Envelope{
		RecordVersion: record.SupportedVersion,
		Kind:          item.VerdictRecordKind,
		ID:            "verdict-item-example-c1",
		CreatedAt:     at,
		Producer:      record.Producer{System: record.System, Utility: "tillr-loop", Version: "0.1.0"},
		Payload:       payload,
	}
	inputRaw, err := json.MarshalIndent(inputEnv, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	inputPath := filepath.Join(t.TempDir(), "item.verdict.c1.json")
	if err := os.WriteFile(inputPath, append(inputRaw, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}

	outEnv, code := cli.VerdictRecordFace([]string{"--store", storePath, "--input", inputPath, "--now", contractClock})
	if code != record.ExitOK || outEnv.Kind != item.VerdictRecordKind {
		t.Fatalf("verdict record exited %d (%+v)", code, outEnv)
	}
	checkContractFile(t, "records/item-verdict.json", append(inputRaw, '\n'))
}

func TestContractShowFace(t *testing.T) {
	flags := []string{"--store", "--item", "--root", "--questions-cmd", "--text", "--allow-missing-design-doc"}
	requireFaceFlags(t, "show", flags)
	doc := struct {
		Face      string         `json:"face"`
		Flags     []string       `json:"flags"`
		ExitCodes map[string]int `json:"exit_codes"`
		Record    string         `json:"record_kind"`
		Rejection string         `json:"rejection_kind"`
	}{
		Face:  "show",
		Flags: flags,
		ExitCodes: map[string]int{
			"ok":        record.ExitOK,
			"rejection": record.ExitNegative,
			"usage":     record.ExitUsage,
			"external":  record.ExitExternal,
			"internal":  record.ExitInternal,
		},
		Record:    item.RecordKind,
		Rejection: item.RejectionKind,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	checkContractFile(t, "faces/show.json", append(raw, '\n'))
}

func TestContractVerdictFace(t *testing.T) {
	flags := []string{
		"--store", "--input", "--item", "--criterion", "--verdict", "--reason",
		"--actor-kind", "--actor", "--judged-actor", "--claim-class",
		"--evidence", "--landed", "--head", "--workflow", "--evaluator-node",
		"--graph-sha256", "--now",
	}
	help := helpArgsOf(t, "verdict", "record", "--help")
	for _, flag := range flags {
		if !strings.Contains(help, strings.TrimPrefix(flag, "-")) {
			t.Errorf("verdict record face does not accept %s", flag)
		}
	}
	doc := struct {
		Face      string         `json:"face"`
		Verb      string         `json:"verb"`
		Flags     []string       `json:"flags"`
		ExitCodes map[string]int `json:"exit_codes"`
		Record    string         `json:"record_kind"`
		Rejection string         `json:"rejection_kind"`
	}{
		Face:  "verdict",
		Verb:  "record",
		Flags: flags,
		ExitCodes: map[string]int{
			"ok":        record.ExitOK,
			"rejection": record.ExitNegative,
			"usage":     record.ExitUsage,
			"external":  record.ExitExternal,
			"internal":  record.ExitInternal,
		},
		Record:    item.VerdictRecordKind,
		Rejection: item.RejectionKind,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	checkContractFile(t, "faces/verdict.json", append(raw, '\n'))
}

func TestContractStateFace(t *testing.T) {
	flags := []string{"--store", "--item", "--state", "--now", "--reason", "--by", "--resolves-via", "--require-verdicts"}
	requireFaceFlags(t, "state", flags)
	doc := struct {
		Face      string         `json:"face"`
		Flags     []string       `json:"flags"`
		ExitCodes map[string]int `json:"exit_codes"`
		Record    string         `json:"record_kind"`
		Rejection string         `json:"rejection_kind"`
	}{
		Face:  "state",
		Flags: flags,
		ExitCodes: map[string]int{
			"ok":        record.ExitOK,
			"rejection": record.ExitNegative,
			"usage":     record.ExitUsage,
		},
		Record:    item.RecordKind,
		Rejection: item.RejectionKind,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	checkContractFile(t, "faces/state.json", append(raw, '\n'))
}

func TestContractSyncFace(t *testing.T) {
	flags := []string{"--store", "--root", "--now", "--json", "--roadmap", "--questions-cmd"}
	requireFaceFlags(t, "sync", flags)
	doc := struct {
		Face      string         `json:"face"`
		Flags     []string       `json:"flags"`
		ExitCodes map[string]int `json:"exit_codes"`
		Record    string         `json:"record_kind"`
	}{
		Face:  "sync",
		Flags: flags,
		ExitCodes: map[string]int{
			"ok":           record.ExitOK,
			"finding":      record.ExitNegative,
			"usage":        record.ExitUsage,
			"incompatible": record.ExitIncompatible,
			"external":     record.ExitExternal,
		},
		Record: item.SyncRecordKind,
	}
	raw, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	checkContractFile(t, "faces/sync.json", append(raw, '\n'))
}

// Every table tillr-item lists as provided has its CREATE TABLE in the item utility's source.
func TestContractProvidedTables(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("contract", "provides"))
	if err != nil {
		t.Fatal(err)
	}
	var source strings.Builder
	err = filepath.WalkDir(".", func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && path != "." && (d.Name() == "contract" || d.Name() == "testdata" || strings.HasPrefix(d.Name(), ".")) {
			return filepath.SkipDir
		}
		if !d.IsDir() && strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			b, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			source.Write(b)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(line)
		if len(fields) != 2 || fields[0] != "table" {
			continue
		}
		seen++
		if !regexp.MustCompile(`(?i)CREATE TABLE (IF NOT EXISTS )?` + regexp.QuoteMeta(fields[1]) + `\b`).MatchString(source.String()) {
			t.Errorf("provides table %s: no CREATE TABLE in the item utility's source", fields[1])
		}
	}
	if seen == 0 {
		t.Fatal("contract/provides lists no table entry")
	}
}
