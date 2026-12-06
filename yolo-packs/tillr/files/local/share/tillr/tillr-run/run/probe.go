package run

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/mschulkind-oss/tillr/buildstamp"
	"github.com/mschulkind-oss/tillr/setupcheck"
)

// DefaultProbeTimeoutSeconds bounds a derived --probe run when the backend's
// policy sets no shorter positive timeout.
const DefaultProbeTimeoutSeconds = 60

// DefaultRoute returns the backend's primary model route (Model, or Models[0]).
func (b Backend) DefaultRoute() string {
	if b.Model != "" {
		return b.Model
	}
	if len(b.Models) > 0 {
		return b.Models[0]
	}
	return ""
}

// HasRoute reports whether route is declared on b (as Model or an entry in Models).
func (b Backend) HasRoute(route string) bool {
	if route == "" {
		return false
	}
	if b.Model == route {
		return true
	}
	for _, m := range b.Models {
		if m == route {
			return true
		}
	}
	return false
}

// ProbeCommand derives the smoke-check argv for this backend and route.
// When Backend.Probe is configured, it returns that explicit override; otherwise
// it derives `<adapter> --probe --backend <name> --model <route> ...` using the
// same adapter resolution and non-secret policy flags as a worker run.
func (b Backend) ProbeCommand(backendName, route string) ([]string, error) {
	if len(b.Probe) > 0 {
		out := make([]string, len(b.Probe))
		copy(out, b.Probe)
		return out, nil
	}
	if b.Adapter == "" {
		return nil, Usagef("backend %q names no adapter", backendName)
	}
	adapter, err := ResolvePolicyAdapter(b.Adapter)
	if err != nil {
		return nil, err
	}
	if route == "" {
		route = b.DefaultRoute()
	}
	if route == "" {
		return nil, Usagef("backend %q names no model route", backendName)
	}
	timeout := DefaultProbeTimeoutSeconds
	if b.TimeoutSeconds > 0 && b.TimeoutSeconds < timeout {
		timeout = b.TimeoutSeconds
	}
	argv := []string{adapter, "--probe", "--backend", backendName, "--model", route}
	if b.Effort != "" {
		argv = append(argv, "--effort", b.Effort)
	}
	if b.Account != "" {
		argv = append(argv, "--account", b.Account)
	}
	if b.CacheRetention != "" {
		argv = append(argv, "--cache-retention", b.CacheRetention)
	}
	argv = append(argv, "--timeout", strconv.Itoa(timeout))
	if len(b.HarnessArgs) > 0 {
		argv = append(argv, "--")
		argv = append(argv, b.HarnessArgs...)
	}
	return argv, nil
}

// InputsDigest computes a deterministic SHA-256 hex digest of the non-secret
// inputs that affect a backend's probe behavior: its policy entry and route,
// its adapter scripts, pi harness/extension keys (for pi), and tillr-run
// revision (for native). Secret values and credential files are never read.
func InputsDigest(root, backendName string, b Backend, route string) string {
	if route == "" {
		route = b.DefaultRoute()
	}
	h := sha256.New()
	writePart := func(label string, data []byte) {
		h.Write([]byte(label))
		h.Write([]byte{0})
		h.Write([]byte(strconv.Itoa(len(data))))
		h.Write([]byte{0})
		h.Write(data)
		h.Write([]byte{0})
	}

	writePart("backend", []byte(backendName))
	writePart("route", []byte(route))
	if policyJSON, err := json.Marshal(b); err == nil {
		writePart("policy", policyJSON)
	}

	adapterPath := b.Adapter
	if resolved, err := ResolvePolicyAdapter(b.Adapter); err == nil {
		adapterPath = resolved
	}
	if root != "" && adapterPath != "" && !filepath.IsAbs(adapterPath) && strings.ContainsRune(adapterPath, filepath.Separator) {
		adapterPath = filepath.Join(root, adapterPath)
	}
	if adapterPath != "" {
		writePart("adapter-path", []byte(adapterPath))
		if raw, err := os.ReadFile(adapterPath); err == nil {
			writePart("adapter-bytes", raw)
		}
		adapterDir := filepath.Dir(adapterPath)
		if filepath.Base(filepath.Dir(adapterDir)) == "backends" {
			preflight := filepath.Join(filepath.Dir(adapterDir), "preflight.sh")
			if raw, err := os.ReadFile(preflight); err == nil {
				writePart("preflight.sh", raw)
			}
			if entries, err := os.ReadDir(adapterDir); err == nil {
				var names []string
				for _, e := range entries {
					if e.IsDir() {
						continue
					}
					n := e.Name()
					if strings.HasSuffix(n, ".sh") || strings.HasSuffix(n, ".ts") || strings.HasSuffix(n, ".js") {
						names = append(names, n)
					}
				}
				sort.Strings(names)
				for _, n := range names {
					if raw, err := os.ReadFile(filepath.Join(adapterDir, n)); err == nil {
						writePart("adapter-helper:"+n, raw)
					}
				}
			}
		}
	}

	adapterBase := filepath.Base(adapterPath)
	if b.Adapter == "pi" || adapterBase == "run-pi" {
		hashPiInputs(root, writePart)
	}
	if b.Adapter == "native" || adapterBase == "run-native" {
		hashNativeInputs(writePart)
	}

	return hex.EncodeToString(h.Sum(nil))
}

func hashPiInputs(root string, writePart func(string, []byte)) {
	if root != "" {
		if raw, err := os.ReadFile(filepath.Join(root, "bin", "pi-forks.list")); err == nil {
			writePart("pi-forks.list", raw)
		}
		if raw, err := os.ReadFile(filepath.Join(root, "yolo-packs", "matt", "pack.json")); err == nil {
			writePart("pi-matt-pack.json", raw)
		}
		if _, err := os.Stat(filepath.Join(root, "bin", "pi-forks.list")); err == nil {
			if _, err := os.Stat(filepath.Join(root, "yolo-packs", "matt", "pack.json")); err == nil {
				tillrRun := os.Getenv("TILLR_RUN_BIN")
				if tillrRun == "" {
					tillrRun = "tillr-run"
				}
				cmd := exec.Command(tillrRun, "pi-build-agent-dir", "--key")
				cmd.Dir = root
				var out bytes.Buffer
				cmd.Stdout = &out
				if err := cmd.Run(); err == nil {
					if key := strings.TrimSpace(out.String()); key != "" {
						writePart("pi-extensions-key", []byte(key))
					}
				}
			}
		}
	}
	if buildsDir := strings.TrimSpace(os.Getenv("TILLR_PI_BUILDS_DIR")); buildsDir != "" {
		if raw, err := os.ReadFile(filepath.Join(buildsDir, "current.json")); err == nil {
			var cur struct {
				Key string `json:"key"`
				Pi  string `json:"pi"`
				Dir string `json:"dir"`
			}
			if json.Unmarshal(raw, &cur) == nil {
				if cur.Key != "" || cur.Pi != "" || cur.Dir != "" {
					writePart("pi-harness-current", []byte(cur.Key+"\x00"+cur.Pi+"\x00"+cur.Dir))
				}
			}
		}
	}
	if deployed := strings.TrimSpace(os.Getenv("TILLR_DEPLOYED_PI_AGENT_DIR")); deployed != "" {
		writePart("pi-deployed-agent-dir", []byte(deployed))
	} else if agentDir := strings.TrimSpace(os.Getenv("PI_CODING_AGENT_DIR")); agentDir != "" {
		writePart("pi-agent-dir", []byte(agentDir))
	}
}

func hashNativeInputs(writePart func(string, []byte)) {
	if stamp := strings.TrimSpace(buildstamp.Read().String()); stamp != "" {
		writePart("native-buildstamp", []byte(stamp))
	}
	if installRoot, err := setupcheck.ResolveInstallRoot(); err == nil {
		if rev, _, err := setupcheck.ReadInstallSupportRevision(installRoot); err == nil && strings.TrimSpace(rev) != "" {
			writePart("native-support-revision", []byte(strings.TrimSpace(rev)))
		}
	}
	if binPath := strings.TrimSpace(os.Getenv("TILLR_RUN_BIN")); binPath != "" {
		writePart("native-run-bin", []byte(binPath))
		if raw, err := os.ReadFile(binPath); err == nil {
			sum := sha256.Sum256(raw)
			writePart("native-run-bin-sha256", sum[:])
		}
	}
}
