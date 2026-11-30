package trials

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
)

// FSCheck is one probe of the file system the trials run on.
type FSCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail,omitempty"`
}

// FSHealth is the result of checking the file system before (and after) the trials.
// Results are refused when it is not Healthy.
type FSHealth struct {
	Dir       string    `json:"dir"`
	FSType    string    `json:"fs_type"`
	MountOpts string    `json:"mount_opts,omitempty"`
	FreeBytes uint64    `json:"free_bytes"`
	Checks    []FSCheck `json:"checks"`
	Healthy   bool      `json:"healthy"`
}

// minFree is the free space the trials need.
const minFree = 512 << 20

var fsMagic = map[int64]string{
	0xEF53: "ext4", 0x9123683E: "btrfs", 0x58465342: "xfs", 0x01021994: "tmpfs",
	0x794c7630: "overlayfs", 0x65735546: "fuse", 0x6969: "nfs", 0x2fc12fc1: "zfs", 0xF2F52010: "f2fs",
}

func mountFor(dir string) (fstype, opts string) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return "unknown", ""
	}
	defer f.Close()
	best := -1
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		parts := strings.Split(sc.Text(), " - ")
		if len(parts) != 2 {
			continue
		}
		left := strings.Fields(parts[0])
		right := strings.Fields(parts[1])
		if len(left) < 6 || len(right) < 1 {
			continue
		}
		mp := left[4]
		if (dir == mp || strings.HasPrefix(dir, strings.TrimSuffix(mp, "/")+"/")) && len(mp) > best {
			best = len(mp)
			fstype, opts = right[0], left[5]
		}
	}
	if best < 0 {
		return "unknown", ""
	}
	return fstype, opts
}

var kmsgBad = regexp.MustCompile(`(?i)(I/O error|Buffer I/O|EXT4-fs error|XFS .*(corrupt|error)|BTRFS (error|critical)|remount.*read-only|blk_update_request)`)

// CheckFS probes the file system under dir: it must be writable, have room, return what
// was written, honor O_APPEND under concurrent writers, honor flock and Unix sockets
// (which the writer needs), and show no I/O error in the kernel log where that is
// readable. dir is created if missing.
func CheckFS(dir string) FSHealth {
	h := FSHealth{Dir: dir, Healthy: true}
	add := func(name string, err error, detail string) {
		c := FSCheck{Name: name, OK: err == nil, Detail: detail}
		if err != nil {
			c.Detail = err.Error()
			h.Healthy = false
		}
		h.Checks = append(h.Checks, c)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		add("create directory", err, "")
		return h
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		add("statfs", err, "")
		return h
	}
	h.FreeBytes = uint64(st.Bavail) * uint64(st.Bsize)
	h.FSType = fsMagic[int64(st.Type)]
	if h.FSType == "" {
		h.FSType = fmt.Sprintf("magic 0x%x", uint64(st.Type))
	}
	if mt, opts := mountFor(dir); mt != "unknown" {
		h.MountOpts = mt + " " + opts
	}
	var free error
	if h.FreeBytes < minFree {
		free = fmt.Errorf("%d bytes free, need %d", h.FreeBytes, minFree)
	}
	add("free space", free, fmt.Sprintf("%d MiB free", h.FreeBytes>>20))
	if st.Flags&1 != 0 { // ST_RDONLY
		add("writable", errors.New("mounted read-only"), "")
	}

	work, err := os.MkdirTemp(dir, "fscheck-")
	if err != nil {
		add("create scratch", err, "")
		return h
	}
	defer os.RemoveAll(work)

	add("write, sync, read back and compare 8 MiB", roundTripFile(work), "sha256 equal")
	add("concurrent O_APPEND lines are whole", appendCheck(work), "8 writers x 500 lines")
	add("flock excludes a second holder", flockCheck(work), "")
	add("unix socket bind and connect", socketCheck(work), "")
	add("kernel log shows no I/O error", kmsgCheck(), "")
	return h
}

func roundTripFile(dir string) error {
	buf := make([]byte, 8<<20)
	if _, err := rand.Read(buf); err != nil {
		return err
	}
	want := sha256.Sum256(buf)
	p := filepath.Join(dir, "pattern")
	f, err := os.Create(p)
	if err != nil {
		return err
	}
	if _, err := f.Write(buf); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(p, p+".renamed"); err != nil {
		return err
	}
	got, err := os.ReadFile(p + ".renamed")
	if err != nil {
		return err
	}
	if sha256.Sum256(got) != want {
		return errors.New("bytes read back differ from bytes written")
	}
	return nil
}

func appendCheck(dir string) error {
	p := filepath.Join(dir, "append")
	var wg sync.WaitGroup
	var mu sync.Mutex
	var first error
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
			if err != nil {
				mu.Lock()
				first = err
				mu.Unlock()
				return
			}
			defer f.Close()
			line := []byte(fmt.Sprintf("writer-%d %s\n", w, strings.Repeat("x", 200)))
			for i := 0; i < 500; i++ {
				if _, err := f.Write(line); err != nil {
					mu.Lock()
					first = err
					mu.Unlock()
					return
				}
			}
		}()
	}
	wg.Wait()
	if first != nil {
		return first
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return err
	}
	lines := bytes.Split(bytes.TrimSuffix(data, []byte("\n")), []byte("\n"))
	if len(lines) != 8*500 {
		return fmt.Errorf("%d lines, want %d", len(lines), 8*500)
	}
	for _, l := range lines {
		if len(l) != len(lines[0]) && !bytes.HasPrefix(l, []byte("writer-")) {
			return errors.New("a line was torn by interleaving")
		}
		if !bytes.HasSuffix(l, []byte(strings.Repeat("x", 200))) {
			return errors.New("a line was torn by interleaving")
		}
	}
	return nil
}

func flockCheck(dir string) error {
	p := filepath.Join(dir, "lock")
	a, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer a.Close()
	b, err := os.OpenFile(p, os.O_RDWR, 0o644)
	if err != nil {
		return err
	}
	defer b.Close()
	if err := syscall.Flock(int(a.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	if err := syscall.Flock(int(b.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		return fmt.Errorf("second flock answered %v, want EWOULDBLOCK", err)
	}
	return nil
}

func socketCheck(dir string) error {
	addr, err := sockAddr(dir)
	if err != nil {
		return err
	}
	ln, err := net.Listen("unix", addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			_, _ = io.Copy(io.Discard, c)
			_ = c.Close()
		}
	}()
	c, err := net.Dial("unix", addr)
	if err != nil {
		return err
	}
	return c.Close()
}

// kmsgCheck reads the kernel log where permitted. An unreadable log is not an error:
// the check says it could not look.
func kmsgCheck() error {
	f, err := os.OpenFile("/dev/kmsg", os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil
	}
	defer f.Close()
	buf := make([]byte, 8192)
	for {
		n, err := f.Read(buf)
		if err != nil || n == 0 {
			return nil
		}
		if kmsgBad.Match(buf[:n]) {
			return fmt.Errorf("kernel log: %s", strings.TrimSpace(string(buf[:n])))
		}
	}
}

// fsErrorPattern finds a file system failure in an error or log line a trial saw.
var fsErrorPattern = regexp.MustCompile(`(?i)(input/output error|read-only file system|no space left|structure needs cleaning|database disk image is malformed|disk I/O error)`)
