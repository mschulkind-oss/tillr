package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"

	"github.com/mschulkind-oss/tillr-drain/drain"
	"github.com/mschulkind-oss/tillr-drain/internal/pprofsock"
)

func pprofFace(args []string) int {
	fs := newFlagSet("pprof")
	root := fs.String("root", ".", "the repository whose loop is being profiled")
	kind := fs.String("kind", "cpu", "profile kind: cpu, goroutine, heap, allocs, mutex, block, or trace")
	seconds := fs.Int("seconds", 10, "duration for cpu and trace profiles")
	top := fs.Int("top", 20, "number of functions to show")
	out := fs.String("out", "", "write the raw profile to this file")
	list := fs.Bool("list", false, "list automatic performance captures")
	latest := fs.Bool("latest", false, "show the newest automatic performance capture")
	if err := parseFlags(fs, args); err != nil {
		return fail(err)
	}
	if *list || *latest {
		return listAutomaticProfiles(*root, *latest)
	}
	if *seconds < 1 || *seconds > 300 || *top < 1 {
		return fail(drain.Usagef("--seconds must be 1..300 and --top must be positive"))
	}
	valid := map[string]string{"cpu": "profile", "goroutine": "goroutine", "heap": "heap", "allocs": "allocs", "mutex": "mutex", "block": "block", "trace": "trace"}
	endpoint, ok := valid[*kind]
	if !ok {
		return fail(drain.Usagef("unknown --kind %q", *kind))
	}
	path := filepath.Join(*root, ".tillr", "loop", pprofsock.SocketName)
	u := url.URL{Scheme: "http", Host: "localhost", Path: "/debug/pprof/" + endpoint}
	q := u.Query()
	if *kind == "cpu" || *kind == "trace" {
		q.Set("seconds", strconv.Itoa(*seconds))
	}
	if *kind == "goroutine" {
		q.Set("debug", "2")
	}
	u.RawQuery = q.Encode()
	resp, err := pprofsock.Client(path).Get(u.String())
	if err != nil {
		return fail(fmt.Errorf("connect to loop pprof socket %s: %w", path, err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fail(fmt.Errorf("pprof endpoint returned %s", resp.Status))
	}
	if *kind == "trace" {
		if *out == "" {
			return fail(drain.Usagef("--kind trace requires --out FILE (Go execution traces are not pprof profiles)"))
		}
		if err := writePprofOutput(*out, resp.Body); err != nil {
			return fail(err)
		}
		fmt.Printf("trace written to %s\n", *out)
		return 0
	}
	if *kind == "goroutine" {
		if *out != "" {
			if err := writePprofOutput(*out, resp.Body); err != nil {
				return fail(err)
			}
			fmt.Printf("goroutine stacks written to %s\n", *out)
			return 0
		}
		if _, err := io.Copy(os.Stdout, resp.Body); err != nil {
			return fail(err)
		}
		return 0
	}
	tmp, err := os.CreateTemp("", "tillr-pprof-*.pprof")
	if err != nil {
		return fail(err)
	}
	defer os.Remove(tmp.Name())
	if _, err = io.Copy(tmp, resp.Body); err != nil {
		tmp.Close()
		return fail(err)
	}
	if err = tmp.Close(); err != nil {
		return fail(err)
	}
	if *out != "" {
		raw, e := os.ReadFile(tmp.Name())
		if e != nil {
			return fail(e)
		}
		if e = os.WriteFile(*out, raw, 0o600); e != nil {
			return fail(e)
		}
		fmt.Printf("profile written to %s\n", *out)
	}
	cmd := exec.Command("go", "tool", "pprof", "-top", "-nodecount="+strconv.Itoa(*top), tmp.Name())
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fail(fmt.Errorf("go tool pprof: %w", err))
	}
	return 0
}

func writePprofOutput(path string, r io.Reader) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, r)
	closeErr := f.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func listAutomaticProfiles(root string, latest bool) int {
	dir := filepath.Join(root, ".tillr", "loop", "profiles")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Println("no automatic pprof captures")
		return 0
	}
	if err != nil {
		return fail(err)
	}
	var dirs []string
	for _, e := range entries {
		if e.IsDir() {
			dirs = append(dirs, e.Name())
		}
	}
	if len(dirs) == 0 {
		fmt.Println("no automatic pprof captures")
		return 0
	}
	if latest {
		dirs = dirs[len(dirs)-1:]
	}
	for _, d := range dirs {
		fmt.Println(filepath.Join(dir, d))
	}
	return 0
}
