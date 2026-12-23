package boundary

import (
	"os"
	"strings"
)

func mkdirAll(dir string) error { return os.MkdirAll(dir, 0o755) }

func writeFile(path, body string) error { return os.WriteFile(path, []byte(body), 0o644) }

func trimNL(s string) string { return strings.TrimSpace(s) }
