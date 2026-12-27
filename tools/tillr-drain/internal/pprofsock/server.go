package pprofsock

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

const SocketName = "pprof.sock"

const maxUnixSocketPath = 107

// SocketPath returns the private endpoint for root. Long filesystem roots use a
// deterministic Linux abstract socket name so the endpoint cannot exceed sun_path.
func SocketPath(root string) string {
	path := filepath.Join(root, ".tillr", "loop", SocketName)
	if len(path) <= maxUnixSocketPath {
		return path
	}
	sum := sha256.Sum256([]byte(filepath.Clean(root)))
	return "@tillr-pprof-" + hex.EncodeToString(sum[:])[:16]
}

func isAbstractSocket(path string) bool { return len(path) > 0 && path[0] == '@' }

type uidUnixListener struct {
	net.Listener
	uid uint32
}

func (l *uidUnixListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		unix, ok := conn.(*net.UnixConn)
		if !ok {
			conn.Close()
			continue
		}
		raw, err := unix.SyscallConn()
		if err != nil {
			conn.Close()
			continue
		}
		var peer *syscall.Ucred
		if err := raw.Control(func(fd uintptr) {
			peer, err = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
		}); err != nil || peer == nil || peer.Uid != l.uid {
			conn.Close()
			continue
		}
		return conn, nil
	}
}

type Server struct {
	path      string
	listener  net.Listener
	http      *http.Server
	lock      *os.File
	closeOnce sync.Once
	closeErr  error

	profileMu     sync.Mutex
	profileCtx    context.Context
	cancelProfile context.CancelFunc
	profiles      sync.WaitGroup
}

// Start binds the private pprof endpoint under root. It never uses DefaultServeMux.
// A per-path flock held until Close makes socket ownership exclusive, so a second
// server refuses instead of unlinking a live socket.
func Start(root string) (*Server, error) {
	dir := filepath.Join(root, ".tillr", "loop")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	path := SocketPath(root)
	lock, err := lockSocket(filepath.Join(dir, SocketName+".lock"))
	if err != nil {
		return nil, err
	}
	if !isAbstractSocket(path) {
		if info, err := os.Lstat(path); err == nil {
			if info.Mode()&os.ModeSocket == 0 {
				lock.Close()
				return nil, fmt.Errorf("refusing to remove non-socket pprof path %s", path)
			}
			if err := os.Remove(path); err != nil {
				lock.Close()
				return nil, err
			}
		} else if !os.IsNotExist(err) {
			lock.Close()
			return nil, err
		}
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		lock.Close()
		return nil, err
	}
	if isAbstractSocket(path) {
		ln = &uidUnixListener{Listener: ln, uid: uint32(os.Getuid())}
	}
	if !isAbstractSocket(path) {
		if err := os.Chmod(path, 0o600); err != nil {
			ln.Close()
			lock.Close()
			return nil, err
		}
	}
	profileCtx, cancelProfile := context.WithCancel(context.Background())
	s := &Server{path: path, listener: ln, lock: lock, profileCtx: profileCtx, cancelProfile: cancelProfile}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", s.serveCPUProfile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	for _, name := range []string{"goroutine", "heap", "allocs", "block", "mutex", "threadcreate"} {
		mux.Handle("/debug/pprof/"+name, pprof.Handler(name))
	}
	s.http = &http.Server{Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	go func() { _ = s.http.Serve(ln) }()
	return s, nil
}

func (s *Server) serveCPUProfile(w http.ResponseWriter, r *http.Request) {
	s.profileMu.Lock()
	ctx, cancel := context.WithCancel(r.Context())
	cancelled := make(chan struct{})
	stop := context.AfterFunc(s.profileCtx, func() {
		// The handler reads the form and flushes the profile; neither operation
		// may wait for a stalled client while the drain is replacing itself.
		conn := http.NewResponseController(w)
		now := time.Now()
		_ = conn.SetReadDeadline(now)
		_ = conn.SetWriteDeadline(now)
		cancel()
		close(cancelled)
	})
	s.profiles.Add(1)
	s.profileMu.Unlock()
	defer func() {
		if !stop() {
			<-cancelled
		}
		cancel()
		s.profiles.Done()
	}()
	pprof.Profile(w, r.WithContext(ctx))
}

// Exec cancels and joins CPU profiles before replacing the process. Linux preserves
// ITIMER_PROF across exec while resetting the Go SIGPROF handler to its default;
// a profiling tick can kill the new image before the runtime installs its handler.
func (s *Server) Exec(path string, argv, env []string) error {
	s.profileMu.Lock()
	defer s.profileMu.Unlock()
	s.cancelProfile()
	s.profiles.Wait()
	defer func() {
		// Exec returns only on failure. Keep the old loop's profile endpoint usable.
		s.profileCtx, s.cancelProfile = context.WithCancel(context.Background())
	}()
	return syscall.Exec(path, argv, env)
}

// lockSocket takes a nonblocking exclusive flock on lockPath. The lock file is left in
// place on release: removing it would let two servers lock different inodes.
func lockSocket(lockPath string) (*os.File, error) {
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("pprof socket already owned by another server: %s", lockPath)
		}
		return nil, err
	}
	return f, nil
}

func (s *Server) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Close stops serving, removes the socket, and releases socket ownership. Repeated
// calls return the first result and touch nothing, so a stale Close cannot remove a
// socket that a later server has bound.
func (s *Server) Close() error {
	if s == nil {
		return nil
	}
	s.closeOnce.Do(func() { s.closeErr = s.close() })
	return s.closeErr
}

func (s *Server) close() error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := s.http.Shutdown(ctx); err != nil {
		_ = s.http.Close()
	}
	// Closing a Unix listener unlinks the socket path it created.
	_ = s.listener.Close()
	return s.lock.Close()
}

// Client returns an HTTP client whose transport dials only the private Unix socket.
func Client(path string) *http.Client {
	tr := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", path)
	}}
	return &http.Client{Transport: tr, Timeout: 30 * time.Second}
}
