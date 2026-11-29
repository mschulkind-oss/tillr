package roll

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

const (
	// WebDir is the observatory front-end source directory relative to a checkout.
	WebDir = "tools/tillr-view/web"
	// webDigestStamp records, beside web/dist, the source digest that dist was built from.
	webDigestStamp = "dist-source-digest"
	// webInstallStamp records, inside node_modules, the platform and lockfile it was installed for.
	webInstallStamp = ".tillr-install"
)

// isWebBuildInput reports whether rel (relative to the web directory) is an input of the front-end build.
func isWebBuildInput(rel string) bool {
	switch rel {
	case "index.html", "package.json", "package-lock.json", "tsconfig.json", "vite.config.ts":
		return true
	}
	return strings.HasPrefix(rel, "src/")
}

// webSourceDigest returns the deterministic "sha256:<hex>" digest over the web build inputs under webDir.
// It matches the digest the pack mirror stamps beside its copy of web/dist.
func webSourceDigest(webDir string) (string, error) {
	type entry struct{ rel, digest string }
	var entries []entry
	err := filepath.WalkDir(webDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(webDir, path)
		if rerr != nil {
			return rerr
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if rel == "node_modules" || rel == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		if !isWebBuildInput(rel) || !d.Type().IsRegular() {
			return nil
		}
		data, rerr := os.ReadFile(path)
		if rerr != nil {
			return rerr
		}
		sum := sha256.Sum256(data)
		entries = append(entries, entry{rel, hex.EncodeToString(sum[:])})
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("digest web sources under %s: %w", webDir, err)
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })
	h := sha256.New()
	for _, e := range entries {
		fmt.Fprintf(h, "%s\x00%s\n", e.rel, e.digest)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// webInputsChanged reports whether a web build input differs between revision and tip.
// A diff that cannot be computed counts as changed.
func webInputsChanged(source, revision, tip string, deps *Deps) bool {
	out, err := deps.git(source, "diff", "--name-only", revision, tip, "--", WebDir)
	if err != nil {
		return true
	}
	for _, line := range splitLines(out) {
		if isWebBuildInput(strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(line)), WebDir+"/")) {
			return true
		}
	}
	return false
}

func installStamp(lock []byte) string {
	sum := sha256.Sum256(lock)
	return runtime.GOOS + "-" + runtime.GOARCH + " " + hex.EncodeToString(sum[:])
}

// reusableModules returns the shared checkout's node_modules when it is stamped for this
// platform and the lockfile at hand, so npm ci can be skipped.
func reusableModules(shared string, lock []byte) string {
	mods := filepath.Join(shared, WebDir, "node_modules")
	raw, err := os.ReadFile(filepath.Join(mods, webInstallStamp))
	if err != nil || strings.TrimSpace(string(raw)) != installStamp(lock) {
		return ""
	}
	return mods
}

// ensureWebDist makes source/tools/tillr-view/web/dist current for tip before tillr-view is built
// with the observatory tag. It reports whether the front end is part of this build. It runs no
// node or npm process when the inputs are unchanged since the running view build and a dist
// stamped with the same source digest is already present.
func ensureWebDist(root, source, tip string, old map[string]BuildFact, buildEnv []string, deps *Deps) (bool, error) {
	webDir := filepath.Join(source, filepath.FromSlash(WebDir))
	if !isFile(filepath.Join(webDir, "package.json")) {
		return false, nil
	}
	digest, err := webSourceDigest(webDir)
	if err != nil {
		return false, err
	}
	dist := filepath.Join(webDir, "dist")
	stamp := filepath.Join(webDir, webDigestStamp)
	raw, _ := os.ReadFile(stamp)
	matches := isFile(filepath.Join(dist, "index.html")) && strings.TrimSpace(string(raw)) == digest

	view, ok := old["view"]
	unchanged := ok && view.Revision != "" && !view.Modified && !webInputsChanged(source, view.Revision, tip, deps)
	if unchanged && matches {
		return true, nil
	}

	lock, err := os.ReadFile(filepath.Join(webDir, "package-lock.json"))
	if err != nil {
		return false, err
	}
	env := withEnvVar(buildEnv, "NODE_DISABLE_COMPILE_CACHE", "1")
	mods := filepath.Join(webDir, "node_modules")
	if !pathExists(mods) {
		if shared := reusableModules(root, lock); shared != "" {
			if err := os.Symlink(shared, mods); err != nil {
				return false, err
			}
		} else {
			if err := deps.stepped("web npm ci", func() error {
				_, err := deps.run([]string{"npm", "--prefix", webDir, "ci", "--no-audit", "--no-fund"}, RunOpts{Dir: webDir, Env: env})
				return err
			}); err != nil {
				return false, err
			}
			if isDir(mods) {
				if err := os.WriteFile(filepath.Join(mods, webInstallStamp), []byte(installStamp(lock)+"\n"), 0o644); err != nil {
					return false, err
				}
			}
		}
	}
	if err := os.RemoveAll(dist); err != nil {
		return false, err
	}
	if err := os.Remove(stamp); err != nil && !os.IsNotExist(err) {
		return false, err
	}
	if err := deps.stepped("web build", func() error {
		_, err := deps.run([]string{"npm", "--prefix", webDir, "run", "build"}, RunOpts{Dir: webDir, Env: env})
		return err
	}); err != nil {
		return false, err
	}
	if !isFile(filepath.Join(dist, "index.html")) {
		return false, &RollFailedError{Step: "web build", Detail: "npm run build produced no web/dist/index.html"}
	}
	if err := os.WriteFile(stamp, []byte(digest+"\n"), 0o644); err != nil {
		return false, err
	}
	return true, nil
}
