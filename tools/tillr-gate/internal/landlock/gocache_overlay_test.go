package landlock

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	if len(os.Args) >= 2 && os.Args[1] == GoCacheOverlayFace {
		os.Exit(RunGoCacheOverlay(os.Args[2:]))
	}
	if len(os.Args) >= 2 && os.Args[1] == ExecFace {
		os.Exit(Exec("", os.Args[2:]))
	}
	os.Exit(m.Run())
}

func seedDiskCacheEntry(t *testing.T, dir string, actionID, outputID []byte, body []byte, unixNano int64) (string, string) {
	t.Helper()
	actionHex := hex.EncodeToString(actionID)
	outHex := hex.EncodeToString(outputID)
	outSubdir := filepath.Join(dir, outHex[:2])
	if err := os.MkdirAll(outSubdir, 0o755); err != nil {
		t.Fatal(err)
	}
	dataPath := filepath.Join(outSubdir, outHex+"-d")
	if err := os.WriteFile(dataPath, body, 0o644); err != nil {
		t.Fatal(err)
	}
	actionSubdir := filepath.Join(dir, actionHex[:2])
	if err := os.MkdirAll(actionSubdir, 0o755); err != nil {
		t.Fatal(err)
	}
	actionPath := filepath.Join(actionSubdir, actionHex+"-a")
	entry := fmt.Sprintf("v1 %s %s %20d %20d\n", actionHex, outHex, len(body), unixNano)
	if err := os.WriteFile(actionPath, []byte(entry), 0o644); err != nil {
		t.Fatal(err)
	}
	return actionPath, dataPath
}

func runOverlayTranscript(t *testing.T, roDir, rwDir, transcript string) []cacheProgResponse {
	t.Helper()
	var out bytes.Buffer
	if err := serveGoCacheOverlay(roDir, rwDir, strings.NewReader(transcript), &out); err != nil {
		t.Fatalf("serveGoCacheOverlay: %v", err)
	}
	var resps []cacheProgResponse
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var r cacheProgResponse
		if err := json.Unmarshal([]byte(line), &r); err != nil {
			t.Fatalf("unmarshal response %q: %v", line, err)
		}
		resps = append(resps, r)
	}
	return resps
}

func TestQuotedGoCacheOverlayCommand(t *testing.T) {
	plain := QuotedGoCacheOverlayCommand("/usr/bin/tillr-gate", "/cache/ro", "/scratch/go-cache")
	wantPlain := "/usr/bin/tillr-gate gocache-overlay --ro /cache/ro --rw /scratch/go-cache"
	if plain != wantPlain {
		t.Fatalf("plain = %q, want %q", plain, wantPlain)
	}

	spaced := QuotedGoCacheOverlayCommand("/path with spaces/tillr-gate", "/ro dir/cache", `/rw "quoted"/cache`)
	wantSpaced := `'/path with spaces/tillr-gate' gocache-overlay --ro '/ro dir/cache' --rw '/rw "quoted"/cache'`
	if spaced != wantSpaced {
		t.Fatalf("spaced = %q, want %q", spaced, wantSpaced)
	}

	singleQuoted := QuotedGoCacheOverlayCommand("/tmp/o'reilly/tillr-gate", "/ro", "/rw")
	wantSingle := `"/tmp/o'reilly/tillr-gate" gocache-overlay --ro /ro --rw /rw`
	if singleQuoted != wantSingle {
		t.Fatalf("singleQuoted = %q, want %q", singleQuoted, wantSingle)
	}
}

func TestGoCacheOverlayProtocolReadThroughAndShadowing(t *testing.T) {
	roDir := t.TempDir()
	rwDir := t.TempDir()

	roAction := sha256.Sum256([]byte("action-ro"))
	roOutput := sha256.Sum256([]byte("output-ro"))
	roBody := []byte("cached-in-ro")
	roTime := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC).UnixNano()
	roActionPath, roDataPath := seedDiskCacheEntry(t, roDir, roAction[:], roOutput[:], roBody, roTime)

	// Record mtime on --ro before running overlay to verify --ro is never modified.
	roDataBefore, err := os.Stat(roDataPath)
	if err != nil {
		t.Fatal(err)
	}
	roActionBefore, err := os.Stat(roActionPath)
	if err != nil {
		t.Fatal(err)
	}

	// Seed a directory -d entry in --ro (like DiskCache.PutExecutable creates); must be treated as miss.
	dirAction := sha256.Sum256([]byte("action-dir-d"))
	dirOutput := sha256.Sum256([]byte("output-dir-d"))
	dirOutHex := hex.EncodeToString(dirOutput[:])
	dirActionHex := hex.EncodeToString(dirAction[:])
	if err := os.MkdirAll(filepath.Join(roDir, dirOutHex[:2], dirOutHex+"-d"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(roDir, dirActionHex[:2]), 0o755); err != nil {
		t.Fatal(err)
	}
	dirEntry := fmt.Sprintf("v1 %s %s %20d %20d\n", dirActionHex, dirOutHex, 0, roTime)
	if err := os.WriteFile(filepath.Join(roDir, dirActionHex[:2], dirActionHex+"-a"), []byte(dirEntry), 0o644); err != nil {
		t.Fatal(err)
	}

	missAction := sha256.Sum256([]byte("action-miss"))
	zeroAction := sha256.Sum256([]byte("action-zero"))
	zeroOutput := sha256.Sum256([]byte("output-zero"))
	shadowOutput := sha256.Sum256([]byte("output-shadow"))
	shadowBody := []byte("shadowed-in-rw")

	var reqBuf bytes.Buffer
	writeReq := func(r cacheProgRequest) {
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		reqBuf.Write(b)
		reqBuf.WriteString("\n\n")
	}

	// 1: miss on unknown action
	writeReq(cacheProgRequest{ID: 1, Command: "get", ActionID: missAction[:]})
	// 2: hit from --ro
	writeReq(cacheProgRequest{ID: 2, Command: "get", ActionID: roAction[:]})
	// 3: directory -d entry in --ro is treated as miss
	writeReq(cacheProgRequest{ID: 3, Command: "get", ActionID: dirAction[:]})
	// 4: put with BodySize == 0 (no body line follows!)
	writeReq(cacheProgRequest{ID: 4, Command: "put", ActionID: zeroAction[:], OutputID: zeroOutput[:], BodySize: 0})
	// 5: get the zero-byte entry back from --rw
	writeReq(cacheProgRequest{ID: 5, Command: "get", ActionID: zeroAction[:]})
	// 6: put non-zero body shadowing roAction in --rw
	writeReq(cacheProgRequest{ID: 6, Command: "put", ActionID: roAction[:], OutputID: shadowOutput[:], BodySize: int64(len(shadowBody))})
	reqBuf.WriteString(`"` + base64.StdEncoding.EncodeToString(shadowBody) + "\"\n")
	// 7: get roAction again -> must now hit --rw shadow, not --ro
	writeReq(cacheProgRequest{ID: 7, Command: "get", ActionID: roAction[:]})
	// 8: close
	writeReq(cacheProgRequest{ID: 8, Command: "close"})

	resps := runOverlayTranscript(t, roDir, rwDir, reqBuf.String())
	if len(resps) != 9 {
		t.Fatalf("got %d responses, want 9: %+v", len(resps), resps)
	}

	// 0: startup capabilities
	if resps[0].ID != 0 || strings.Join(resps[0].KnownCommands, ",") != "get,put,close" {
		t.Fatalf("startup response = %+v", resps[0])
	}
	// 1: miss
	if resps[1].ID != 1 || !resps[1].Miss || resps[1].Err != "" {
		t.Fatalf("resp[1] = %+v, want miss", resps[1])
	}
	// 2: hit from --ro
	if resps[2].ID != 2 || resps[2].Miss || resps[2].DiskPath != roDataPath || !bytes.Equal(resps[2].OutputID, roOutput[:]) || resps[2].Size != int64(len(roBody)) {
		t.Fatalf("resp[2] = %+v, want hit at %s", resps[2], roDataPath)
	}
	// 3: directory -d treated as miss
	if resps[3].ID != 3 || !resps[3].Miss {
		t.Fatalf("resp[3] = %+v, want miss for directory -d", resps[3])
	}
	// 4: zero-byte put
	if resps[4].ID != 4 || resps[4].Err != "" || !strings.HasPrefix(resps[4].DiskPath, rwDir+string(filepath.Separator)) {
		t.Fatalf("resp[4] = %+v, want DiskPath under rwDir %s", resps[4], rwDir)
	}
	if data, err := os.ReadFile(resps[4].DiskPath); err != nil || len(data) != 0 {
		t.Fatalf("zero-byte put file: len=%d err=%v", len(data), err)
	}
	// 5: get zero-byte entry
	if resps[5].ID != 5 || resps[5].Miss || resps[5].Size != 0 || resps[5].DiskPath != resps[4].DiskPath {
		t.Fatalf("resp[5] = %+v, want zero-byte hit at %s", resps[5], resps[4].DiskPath)
	}
	// 6: non-zero put shadowing roAction
	if resps[6].ID != 6 || resps[6].Err != "" || !strings.HasPrefix(resps[6].DiskPath, rwDir+string(filepath.Separator)) {
		t.Fatalf("resp[6] = %+v, want DiskPath under rwDir %s", resps[6], rwDir)
	}
	if data, err := os.ReadFile(resps[6].DiskPath); err != nil || !bytes.Equal(data, shadowBody) {
		t.Fatalf("shadow put file = %q (err=%v), want %q", data, err, shadowBody)
	}
	// 7: get roAction now hits --rw shadow
	if resps[7].ID != 7 || resps[7].Miss || resps[7].DiskPath != resps[6].DiskPath || !bytes.Equal(resps[7].OutputID, shadowOutput[:]) {
		t.Fatalf("resp[7] = %+v, want --rw shadow hit at %s", resps[7], resps[6].DiskPath)
	}
	// 8: close
	if resps[8].ID != 8 || resps[8].Err != "" {
		t.Fatalf("resp[8] = %+v, want clean close", resps[8])
	}

	// Verify --ro was never modified.
	roDataAfter, err := os.Stat(roDataPath)
	if err != nil || !roDataAfter.ModTime().Equal(roDataBefore.ModTime()) {
		t.Fatalf("--ro data file modified: before=%v after=%v err=%v", roDataBefore.ModTime(), roDataAfter.ModTime(), err)
	}
	roActionAfter, err := os.Stat(roActionPath)
	if err != nil || !roActionAfter.ModTime().Equal(roActionBefore.ModTime()) {
		t.Fatalf("--ro action file modified: before=%v after=%v err=%v", roActionBefore.ModTime(), roActionAfter.ModTime(), err)
	}
	if _, err := os.Stat(filepath.Join(roDir, "trim.txt")); !os.IsNotExist(err) {
		t.Fatalf("overlay created trim.txt in --ro")
	}
}

func TestGoCacheOverlayMissingRODirDoesNotCreateIt(t *testing.T) {
	missingRO := filepath.Join(t.TempDir(), "does-not-exist")
	rwDir := t.TempDir()
	action := sha256.Sum256([]byte("missing-ro-action"))
	req1, _ := json.Marshal(cacheProgRequest{ID: 1, Command: "get", ActionID: action[:]})
	req2, _ := json.Marshal(cacheProgRequest{ID: 2, Command: "close"})
	resps := runOverlayTranscript(t, missingRO, rwDir, string(req1)+"\n"+string(req2)+"\n")
	if len(resps) != 3 || !resps[1].Miss {
		t.Fatalf("unexpected responses: %+v", resps)
	}
	if _, err := os.Stat(missingRO); !os.IsNotExist(err) {
		t.Fatalf("overlay created missing --ro dir %s", missingRO)
	}
}

func TestGoCacheOverlayServesRealGoBuild(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	modDir := t.TempDir()
	writeTestFile(t, filepath.Join(modDir, "go.mod"), "module example.com/overlaybuild\n\ngo 1.26.0\n")
	writeTestFile(t, filepath.Join(modDir, "main.go"), "package main\nimport \"fmt\"\nfunc main() { fmt.Println(\"overlay-build-ok\") }\n")

	roCache := strings.TrimSpace(os.Getenv("GOCACHE"))
	if roCache == "" || roCache == "off" {
		if out, err := exec.Command("go", "env", "GOCACHE").Output(); err == nil {
			roCache = strings.TrimSpace(string(out))
		}
	}
	if roCache == "" || roCache == "off" {
		roCache = t.TempDir()
	}
	rwCache := filepath.Join(t.TempDir(), "go-cache")
	if err := os.MkdirAll(rwCache, 0o755); err != nil {
		t.Fatal(err)
	}

	outBin := filepath.Join(t.TempDir(), "overlaybuild")
	cmd := exec.Command("go", "build", "-o", outBin, ".")
	cmd.Dir = modDir
	env := os.Environ()
	env = mergeEnvForTest(env, map[string]string{
		"GOCACHE":     rwCache,
		"GOCACHEPROG": QuotedGoCacheOverlayCommand(exe, roCache, rwCache),
	})
	cmd.Env = env
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build via gocache-overlay failed: %v\n%s", err, out)
	}
	if out, err := exec.Command(outBin).CombinedOutput(); err != nil || !strings.Contains(string(out), "overlay-build-ok") {
		t.Fatalf("running built binary failed: %v\n%s", err, out)
	}

	// Verify artifacts were written into rwCache.
	var rwFiles int
	_ = filepath.WalkDir(rwCache, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rwFiles++
		}
		return nil
	})
	if rwFiles == 0 {
		t.Fatalf("expected gocache-overlay to write build entries into rwCache %s", rwCache)
	}
}

func mergeEnvForTest(base []string, overrides map[string]string) []string {
	out := make([]string, 0, len(base)+len(overrides))
	seen := make(map[string]bool, len(overrides))
	for _, entry := range base {
		k, _, ok := strings.Cut(entry, "=")
		if ok {
			if v, exists := overrides[k]; exists {
				if !seen[k] {
					seen[k] = true
					out = append(out, k+"="+v)
				}
				continue
			}
		}
		out = append(out, entry)
	}
	for k, v := range overrides {
		if !seen[k] {
			out = append(out, k+"="+v)
		}
	}
	return out
}
