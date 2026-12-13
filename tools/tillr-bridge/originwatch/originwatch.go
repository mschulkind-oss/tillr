// Package originwatch provides pluggable watchers for remote repository push events.
package originwatch

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"
)

// KindOriginPushed is the event kind emitted when a tracked remote branch advances.
const KindOriginPushed = "origin.pushed"

// Event represents a normalized remote repository event.
type Event struct {
	Kind      string    `json:"kind"`
	Repo      string    `json:"repo,omitempty"`
	Ref       string    `json:"ref,omitempty"`
	SHA       string    `json:"sha,omitempty"`
	ETag      string    `json:"etag,omitempty"`
	Source    string    `json:"source,omitempty"`
	Timestamp time.Time `json:"timestamp,omitempty"`
}

// CommandRunner executes a command and returns its combined stdout bytes.
type CommandRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

func defaultCommandRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return stdout.Bytes(), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, msg)
		}
		return stdout.Bytes(), fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return stdout.Bytes(), nil
}

// GHPoller polls GitHub's commits endpoint using conditional If-None-Match requests
// so unchanged polls return 304 Not Modified without consuming API rate-limit quota.
type GHPoller struct {
	Owner  string
	Repo   string
	Branch string
	Exec   CommandRunner
	Now    func() time.Time

	mu       sync.Mutex
	lastETag string
	lastSHA  string
}

// NewGHPoller constructs a GHPoller for owner/repo on branch (defaulting to "main").
func NewGHPoller(owner, repo, branch string) *GHPoller {
	if strings.TrimSpace(branch) == "" {
		branch = "main"
	}
	return &GHPoller{
		Owner:  owner,
		Repo:   repo,
		Branch: branch,
		Exec:   defaultCommandRunner,
		Now:    func() time.Time { return time.Now().UTC() },
	}
}

// SetLastSHA seeds the known remote tip SHA so initial polls against an
// unchanged branch do not emit a spurious origin.pushed event.
func (p *GHPoller) SetLastSHA(sha string) {
	p.mu.Lock()
	p.lastSHA = strings.TrimSpace(sha)
	p.mu.Unlock()
}

// Poll checks the remote branch tip once. If unchanged (304 or same SHA), it returns (nil, nil).
func (p *GHPoller) Poll(ctx context.Context) (*Event, error) {
	if strings.TrimSpace(p.Owner) == "" || strings.TrimSpace(p.Repo) == "" {
		return nil, errors.New("originwatch: owner and repo are required")
	}
	branch := p.Branch
	if strings.TrimSpace(branch) == "" {
		branch = "main"
	}
	runner := p.Exec
	if runner == nil {
		runner = defaultCommandRunner
	}
	nowFn := p.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	p.mu.Lock()
	etag := p.lastETag
	p.mu.Unlock()

	endpoint := fmt.Sprintf("repos/%s/%s/commits/%s", p.Owner, p.Repo, branch)
	args := []string{"api", "-i", endpoint}
	if etag != "" {
		args = append(args, "-H", "If-None-Match: "+etag)
	}

	raw, err := runner(ctx, "gh", args...)
	if err != nil {
		return nil, err
	}

	status, headers, body, err := parseHTTPResponse(raw)
	if err != nil {
		return nil, fmt.Errorf("originwatch: parse gh api response: %w", err)
	}

	if status == http.StatusNotModified {
		return nil, nil
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("originwatch: unexpected gh api status %d", status)
	}

	var payload struct {
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("originwatch: decode commit json: %w", err)
	}
	if strings.TrimSpace(payload.SHA) == "" {
		return nil, errors.New("originwatch: commit response missing sha")
	}

	newETag := headers["etag"]

	p.mu.Lock()
	if newETag != "" {
		p.lastETag = newETag
	}
	changed := payload.SHA != p.lastSHA
	if changed {
		p.lastSHA = payload.SHA
	}
	p.mu.Unlock()

	if !changed {
		return nil, nil
	}

	return &Event{
		Kind:      KindOriginPushed,
		Repo:      p.Owner + "/" + p.Repo,
		Ref:       "refs/heads/" + branch,
		SHA:       payload.SHA,
		ETag:      newETag,
		Source:    "gh-poll",
		Timestamp: nowFn(),
	}, nil
}

func parseHTTPResponse(raw []byte) (int, map[string]string, []byte, error) {
	// gh api -i prints HTTP status + headers, a blank line, then the body.
	sep := []byte("\r\n\r\n")
	idx := bytes.Index(raw, sep)
	sepLen := len(sep)
	if idx < 0 {
		sep = []byte("\n\n")
		idx = bytes.Index(raw, sep)
		sepLen = len(sep)
	}

	var headerBlock []byte
	var body []byte
	if idx >= 0 {
		headerBlock = raw[:idx]
		body = bytes.TrimSpace(raw[idx+sepLen:])
	} else {
		headerBlock = raw
	}

	lines := strings.Split(strings.ReplaceAll(string(headerBlock), "\r\n", "\n"), "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) == "" {
		return 0, nil, nil, errors.New("empty HTTP header block")
	}

	parts := strings.Fields(lines[0])
	if len(parts) < 2 || !strings.HasPrefix(parts[0], "HTTP/") {
		return 0, nil, nil, fmt.Errorf("invalid status line %q", lines[0])
	}
	status, err := strconv.Atoi(parts[1])
	if err != nil {
		return 0, nil, nil, fmt.Errorf("invalid status code %q: %w", parts[1], err)
	}

	headers := make(map[string]string)
	for _, line := range lines[1:] {
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		headers[strings.ToLower(strings.TrimSpace(k))] = strings.TrimSpace(v)
	}
	return status, headers, body, nil
}

// AdapterWatcher streams NDJSON Event lines from an external watcher executable.
type AdapterWatcher struct {
	Command string
	Args    []string
	Source  string
}

// Stream runs the external watcher command and passes each decoded Event to onEvent.
func (w *AdapterWatcher) Stream(ctx context.Context, onEvent func(Event) error) error {
	if strings.TrimSpace(w.Command) == "" {
		return errors.New("originwatch: adapter command is required")
	}
	if onEvent == nil {
		return errors.New("originwatch: onEvent callback is required")
	}

	cmd := exec.CommandContext(ctx, w.Command, w.Args...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return fmt.Errorf("originwatch: stdout pipe: %w", err)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	if err := cmd.Start(); err != nil {
		return fmt.Errorf("originwatch: start adapter %q: %w", w.Command, err)
	}

	scanErr := scanEvents(stdout, w.Source, onEvent)
	waitErr := cmd.Wait()
	if scanErr != nil {
		return scanErr
	}
	if waitErr != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return fmt.Errorf("originwatch: adapter %q exited: %w: %s", w.Command, waitErr, msg)
		}
		return fmt.Errorf("originwatch: adapter %q exited: %w", w.Command, waitErr)
	}
	return nil
}

func scanEvents(r io.Reader, defaultSource string, onEvent func(Event) error) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var ev Event
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			return fmt.Errorf("originwatch: decode adapter event: %w", err)
		}
		if strings.TrimSpace(ev.Kind) == "" {
			return errors.New("originwatch: adapter event missing kind")
		}
		if ev.Source == "" && defaultSource != "" {
			ev.Source = defaultSource
		}
		if err := onEvent(ev); err != nil {
			return err
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("originwatch: read adapter stdout: %w", err)
	}
	return nil
}
