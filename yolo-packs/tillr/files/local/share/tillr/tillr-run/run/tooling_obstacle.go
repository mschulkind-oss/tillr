package run

import (
	"fmt"
	"path/filepath"
	"strings"
	"unicode"
)

const toolingObstacleReproducibleCommand = "tooling obstacle commands must be reproducible from a fresh repo worktree"

// ToolingObstacleCommandProblem rejects command paths that only exist in a run's
// lane-local scratch directory. It lexes shell words before matching cleaned path
// components so quoted arguments, assignments, and shell -c payloads are handled.
func ToolingObstacleCommandProblem(command string) string {
	path, err := laneLocalScratchPath(command, 0)
	if err != nil {
		return fmt.Sprintf("%s: command could not be split into shell words: %v", toolingObstacleReproducibleCommand, err)
	}
	if path != "" {
		return fmt.Sprintf("%s; lane-local scratch path %q is unavailable there", toolingObstacleReproducibleCommand, path)
	}
	return ""
}

func laneLocalScratchPath(command string, depth int) (string, error) {
	if depth > 8 {
		return "", nil
	}
	words, err := splitShellWords(command)
	if err != nil {
		return "", err
	}
	for _, word := range words {
		for _, candidate := range pathCandidates(word) {
			if isLaneLocalScratchPath(candidate) {
				return candidate, nil
			}
		}
	}
	for i := 0; i+1 < len(words); i++ {
		if words[i] == "-c" {
			if path, err := laneLocalScratchPath(words[i+1], depth+1); path != "" || err != nil {
				return path, err
			}
		}
	}
	return "", nil
}

func splitShellWords(command string) ([]string, error) {
	var words []string
	var word strings.Builder
	var quote rune
	escaped := false
	started := false
	flush := func() {
		if started {
			words = append(words, word.String())
			word.Reset()
			started = false
		}
	}
	for _, r := range command {
		if escaped {
			word.WriteRune(r)
			started = true
			escaped = false
			continue
		}
		if r == '\\' && quote != '\'' {
			escaped = true
			started = true
			continue
		}
		if quote != 0 {
			if r == quote {
				quote = 0
			} else {
				word.WriteRune(r)
			}
			started = true
			continue
		}
		switch {
		case r == '\'' || r == '"':
			quote = r
			started = true
		case unicode.IsSpace(r) || strings.ContainsRune(";&|<>()", r):
			flush()
		default:
			word.WriteRune(r)
			started = true
		}
	}
	if escaped {
		word.WriteRune('\\')
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated %q quote", quote)
	}
	flush()
	return words, nil
}

func pathCandidates(word string) []string {
	candidates := []string{word}
	if eq := strings.IndexByte(word, '='); eq > 0 && eq+1 < len(word) {
		candidates = append(candidates, word[eq+1:])
	}
	return candidates
}

func isLaneLocalScratchPath(path string) bool {
	path = strings.TrimSpace(path)
	if path == "" {
		return false
	}
	clean := filepath.Clean(path)
	if clean == "." {
		return false
	}
	parts := strings.Split(filepath.ToSlash(clean), "/")
	for i := 0; i+3 < len(parts); i++ {
		if parts[i] == ".tillr" && (parts[i+1] == "items" || parts[i+1] == "lanes") && parts[i+2] != "" && parts[i+3] == "scratch" {
			return true
		}
	}
	return false
}
