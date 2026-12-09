package landlock

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode"
)

// GoCacheOverlayFace is the tillr-gate subcommand implementing a read-through
// GOCACHEPROG overlay that serves hits from --rw then --ro and writes only to --rw.
const GoCacheOverlayFace = "gocache-overlay"

type cacheProgRequest struct {
	ID       int64  `json:"ID"`
	Command  string `json:"Command"`
	ActionID []byte `json:"ActionID,omitempty"`
	OutputID []byte `json:"OutputID,omitempty"`
	BodySize int64  `json:"BodySize,omitempty"`
}

type cacheProgResponse struct {
	ID            int64      `json:"ID"`
	Err           string     `json:"Err,omitempty"`
	KnownCommands []string   `json:"KnownCommands,omitempty"`
	Miss          bool       `json:"Miss,omitempty"`
	OutputID      []byte     `json:"OutputID,omitempty"`
	Size          int64      `json:"Size,omitempty"`
	Time          *time.Time `json:"Time,omitempty"`
	DiskPath      string     `json:"DiskPath,omitempty"`
}

// QuotedGoCacheOverlayCommand formats `<exePath> gocache-overlay --ro <roDir> --rw <rwDir>`
// using Go cmd/internal/quoted-compatible quoting for arguments containing whitespace or quotes.
func QuotedGoCacheOverlayCommand(exePath, roDir, rwDir string) string {
	args := []string{exePath, GoCacheOverlayFace, "--ro", roDir, "--rw", rwDir}
	var buf strings.Builder
	for i, arg := range args {
		if i > 0 {
			buf.WriteByte(' ')
		}
		buf.WriteString(quoteGoCommandArg(arg))
	}
	return buf.String()
}

func quoteGoCommandArg(arg string) string {
	if arg == "" {
		return "''"
	}
	var sawSpace, sawSingleQuote, sawDoubleQuote bool
	for _, c := range arg {
		switch {
		case c > unicode.MaxASCII:
			continue
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			sawSpace = true
		case c == '\'':
			sawSingleQuote = true
		case c == '"':
			sawDoubleQuote = true
		}
	}
	switch {
	case !sawSpace && !sawSingleQuote && !sawDoubleQuote:
		return arg
	case !sawSingleQuote:
		return "'" + arg + "'"
	case !sawDoubleQuote:
		return `"` + arg + `"`
	default:
		// cmd/internal/quoted.Split cannot parse an argument containing both quote types.
		return "'" + arg + "'"
	}
}

// RunGoCacheOverlay executes the `tillr-gate gocache-overlay` GOCACHEPROG face.
func RunGoCacheOverlay(args []string) int {
	flags := flag.NewFlagSet(GoCacheOverlayFace, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	roDir := flags.String("ro", "", "read-only shared GOCACHE directory")
	rwDir := flags.String("rw", "", "read-write private GOCACHE directory (required)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			flags.SetOutput(os.Stdout)
			flags.Usage()
			return 0
		}
		return 2
	}
	if strings.TrimSpace(*rwDir) == "" {
		fmt.Fprintf(os.Stderr, "tillr-gate %s: --rw is required\n", GoCacheOverlayFace)
		return 2
	}
	if err := serveGoCacheOverlay(*roDir, *rwDir, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "tillr-gate %s: %v\n", GoCacheOverlayFace, err)
		return 1
	}
	return 0
}

func serveGoCacheOverlay(roDir, rwDir string, in io.Reader, out io.Writer) error {
	rwAbs := cleanAbs(rwDir)
	roAbs := cleanAbs(roDir)

	br := bufio.NewReaderSize(in, 64*1024)
	bw := bufio.NewWriter(out)

	writeResp := func(resp cacheProgResponse) error {
		raw, err := json.Marshal(resp)
		if err != nil {
			return err
		}
		if _, err := bw.Write(raw); err != nil {
			return err
		}
		if err := bw.WriteByte('\n'); err != nil {
			return err
		}
		return bw.Flush()
	}

	if err := writeResp(cacheProgResponse{
		ID:            0,
		KnownCommands: []string{"get", "put", "close"},
	}); err != nil {
		return err
	}

	for {
		line, err := readNonEmptyLine(br)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}

		var req cacheProgRequest
		if err := json.Unmarshal(line, &req); err != nil {
			return fmt.Errorf("decode request: %w", err)
		}

		switch req.Command {
		case "get":
			resp := handleOverlayGet(req, rwAbs, roAbs)
			if err := writeResp(resp); err != nil {
				return err
			}

		case "put":
			resp, fatalErr := handleOverlayPut(req, rwAbs, br)
			if fatalErr != nil {
				return fatalErr
			}
			if err := writeResp(resp); err != nil {
				return err
			}

		case "close":
			return writeResp(cacheProgResponse{ID: req.ID})

		default:
			if err := writeResp(cacheProgResponse{
				ID:  req.ID,
				Err: fmt.Sprintf("unsupported command %q", req.Command),
			}); err != nil {
				return err
			}
		}
	}
}

func handleOverlayGet(req cacheProgRequest, rwDir, roDir string) cacheProgResponse {
	for _, dir := range []string{rwDir, roDir} {
		if dir == "" {
			continue
		}
		if resp, ok := lookupCacheDir(dir, req.ID, req.ActionID); ok {
			return resp
		}
	}
	return cacheProgResponse{ID: req.ID, Miss: true}
}

func lookupCacheDir(dir string, reqID int64, actionID []byte) (cacheProgResponse, bool) {
	if len(actionID) == 0 {
		return cacheProgResponse{}, false
	}
	actionHex := hex.EncodeToString(actionID)
	if len(actionHex) < 2 {
		return cacheProgResponse{}, false
	}
	actionPath := filepath.Join(dir, actionHex[:2], actionHex+"-a")
	raw, err := os.ReadFile(actionPath)
	if err != nil {
		return cacheProgResponse{}, false
	}
	s := string(raw)
	if !strings.HasPrefix(s, "v1 ") || !strings.HasSuffix(s, "\n") {
		return cacheProgResponse{}, false
	}
	fields := strings.Fields(s)
	if len(fields) != 5 || fields[0] != "v1" {
		return cacheProgResponse{}, false
	}
	if fields[1] != actionHex {
		return cacheProgResponse{}, false
	}
	outHex := fields[2]
	if len(outHex) < 2 {
		return cacheProgResponse{}, false
	}
	outputID, err := hex.DecodeString(outHex)
	if err != nil {
		return cacheProgResponse{}, false
	}
	size, err := strconv.ParseInt(fields[3], 10, 64)
	if err != nil || size < 0 {
		return cacheProgResponse{}, false
	}
	unixNano, err := strconv.ParseInt(fields[4], 10, 64)
	if err != nil {
		return cacheProgResponse{}, false
	}

	dataPath := filepath.Join(dir, outHex[:2], outHex+"-d")
	info, err := os.Stat(dataPath)
	if err != nil || !info.Mode().IsRegular() || info.Size() != size {
		return cacheProgResponse{}, false
	}

	tm := time.Unix(0, unixNano)
	return cacheProgResponse{
		ID:       reqID,
		OutputID: outputID,
		Size:     size,
		Time:     &tm,
		DiskPath: dataPath,
	}, true
}

func handleOverlayPut(req cacheProgRequest, rwDir string, br *bufio.Reader) (cacheProgResponse, error) {
	var bodyReader *untilQuoteReader
	if req.BodySize > 0 {
		if err := consumeOpeningQuote(br); err != nil {
			return cacheProgResponse{}, fmt.Errorf("read put body opening quote: %w", err)
		}
		bodyReader = &untilQuoteReader{r: br}
		defer func() {
			if bodyReader != nil && !bodyReader.done {
				_, _ = io.Copy(io.Discard, bodyReader)
			}
		}()
	}

	if req.BodySize < 0 {
		return cacheProgResponse{ID: req.ID, Err: fmt.Sprintf("invalid body size %d", req.BodySize)}, nil
	}
	if len(req.ActionID) == 0 || len(req.OutputID) == 0 {
		return cacheProgResponse{ID: req.ID, Err: "missing ActionID or OutputID"}, nil
	}

	actionHex := hex.EncodeToString(req.ActionID)
	outHex := hex.EncodeToString(req.OutputID)
	if len(actionHex) < 2 || len(outHex) < 2 {
		return cacheProgResponse{ID: req.ID, Err: "ActionID or OutputID too short"}, nil
	}

	outSubdir := filepath.Join(rwDir, outHex[:2])
	if err := os.MkdirAll(outSubdir, 0o755); err != nil {
		return cacheProgResponse{ID: req.ID, Err: err.Error()}, nil
	}

	tmpData, err := os.CreateTemp(outSubdir, ".tmp-d-*")
	if err != nil {
		return cacheProgResponse{ID: req.ID, Err: err.Error()}, nil
	}
	tmpDataPath := tmpData.Name()
	cleanupData := true
	defer func() {
		if cleanupData {
			_ = os.Remove(tmpDataPath)
		}
	}()

	if req.BodySize > 0 {
		dec := base64.NewDecoder(base64.StdEncoding, bodyReader)
		n, copyErr := io.Copy(tmpData, dec)
		if copyErr != nil {
			_ = tmpData.Close()
			return cacheProgResponse{ID: req.ID, Err: fmt.Sprintf("decode put body: %v", copyErr)}, nil
		}
		if n != req.BodySize {
			_ = tmpData.Close()
			return cacheProgResponse{ID: req.ID, Err: fmt.Sprintf("body size mismatch: got %d, want %d", n, req.BodySize)}, nil
		}
	}
	if err := tmpData.Close(); err != nil {
		return cacheProgResponse{ID: req.ID, Err: err.Error()}, nil
	}
	if err := os.Chmod(tmpDataPath, 0o644); err != nil {
		return cacheProgResponse{ID: req.ID, Err: err.Error()}, nil
	}
	dataPath := filepath.Join(outSubdir, outHex+"-d")
	if err := os.Rename(tmpDataPath, dataPath); err != nil {
		return cacheProgResponse{ID: req.ID, Err: err.Error()}, nil
	}
	cleanupData = false

	actionSubdir := filepath.Join(rwDir, actionHex[:2])
	if err := os.MkdirAll(actionSubdir, 0o755); err != nil {
		return cacheProgResponse{ID: req.ID, Err: err.Error()}, nil
	}
	entry := fmt.Sprintf("v1 %s %s %20d %20d\n", actionHex, outHex, req.BodySize, time.Now().UnixNano())
	tmpAction, err := os.CreateTemp(actionSubdir, ".tmp-a-*")
	if err != nil {
		return cacheProgResponse{ID: req.ID, Err: err.Error()}, nil
	}
	tmpActionPath := tmpAction.Name()
	cleanupAction := true
	defer func() {
		if cleanupAction {
			_ = os.Remove(tmpActionPath)
		}
	}()
	if _, err := tmpAction.WriteString(entry); err != nil {
		_ = tmpAction.Close()
		return cacheProgResponse{ID: req.ID, Err: err.Error()}, nil
	}
	if err := tmpAction.Close(); err != nil {
		return cacheProgResponse{ID: req.ID, Err: err.Error()}, nil
	}
	if err := os.Chmod(tmpActionPath, 0o644); err != nil {
		return cacheProgResponse{ID: req.ID, Err: err.Error()}, nil
	}
	actionPath := filepath.Join(actionSubdir, actionHex+"-a")
	if err := os.Rename(tmpActionPath, actionPath); err != nil {
		return cacheProgResponse{ID: req.ID, Err: err.Error()}, nil
	}
	cleanupAction = false

	return cacheProgResponse{ID: req.ID, DiskPath: dataPath}, nil
}

func readNonEmptyLine(br *bufio.Reader) ([]byte, error) {
	for {
		line, err := br.ReadBytes('\n')
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) > 0 {
			return trimmed, nil
		}
		if err != nil {
			return nil, err
		}
	}
}

func consumeOpeningQuote(br *bufio.Reader) error {
	for {
		b, err := br.ReadByte()
		if err != nil {
			return err
		}
		switch b {
		case ' ', '\t', '\r', '\n':
			continue
		case '"':
			return nil
		default:
			return fmt.Errorf("expected '\"' starting base64 body, got %q", b)
		}
	}
}

// untilQuoteReader streams bytes from r until the closing '"' of a JSON string
// literal, consuming the closing quote and returning io.EOF thereafter.
type untilQuoteReader struct {
	r    *bufio.Reader
	done bool
}

func (u *untilQuoteReader) Read(p []byte) (int, error) {
	if u.done {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	if _, err := u.r.Peek(1); err != nil {
		return 0, err
	}
	n := u.r.Buffered()
	if n > len(p) {
		n = len(p)
	}
	buf, _ := u.r.Peek(n)
	if idx := bytes.IndexByte(buf, '"'); idx >= 0 {
		copy(p, buf[:idx])
		_, _ = u.r.Discard(idx + 1)
		u.done = true
		if idx == 0 {
			return 0, io.EOF
		}
		return idx, nil
	}
	copy(p, buf)
	_, _ = u.r.Discard(len(buf))
	return len(buf), nil
}
