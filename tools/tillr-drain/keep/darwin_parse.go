package keep

import (
	"encoding/binary"
	"path/filepath"
	"strings"
)

func parseDarwinProcArgs(buf []byte) (string, []string, bool) {
	if len(buf) < 4 {
		return "", nil, false
	}
	argc := int(binary.LittleEndian.Uint32(buf[:4]))
	pos := 4
	execEnd := pos
	for execEnd < len(buf) && buf[execEnd] != 0 {
		execEnd++
	}
	exe := string(buf[pos:execEnd])
	pos = execEnd
	for pos < len(buf) && buf[pos] == 0 {
		pos++
	}
	var argv []string
	for i := 0; i < argc && pos < len(buf); i++ {
		start := pos
		for pos < len(buf) && buf[pos] != 0 {
			pos++
		}
		argv = append(argv, string(buf[start:pos]))
		if pos < len(buf) {
			pos++
		}
	}
	return exe, argv, len(argv) > 0
}

func loopArgvFromArgs(argv []string) ([]string, bool) {
	limit := 2
	if len(argv) < limit {
		limit = len(argv)
	}
	for i := 0; i < limit; i++ {
		if drainNameRE.MatchString(filepath.Base(argv[i])) {
			return argv[i+1:], true
		}
	}
	return nil, false
}

func parseLsofFieldN(out []byte) []string {
	var paths []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "n") && len(line) > 1 {
			paths = append(paths, line[1:])
		}
	}
	return paths
}
