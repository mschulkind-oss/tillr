package extract

import (
	"io"
	"os"
)

// ReadPartialUsage reads usage the backend emitted before its run disappeared.
// The returned dialect result is therefore useful as evidence, but is not a
// complete terminal footer.
func ReadPartialUsage(logPath string) (*DialectResult, error) {
	body, err := os.ReadFile(logPath)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	stream := string(body)
	candidates := []DialectResult{
		PiDialect(stream, false),
		ClaudeDialect(stream),
		AgyDialect(stream, io.Discard),
		MuseDialect(stream),
		NativeDialect(stream, false),
	}
	best := -1
	for i := range candidates {
		if candidates[i].Tokens == nil && candidates[i].Cost == nil {
			continue
		}
		if best < 0 || partialUsageScore(candidates[i]) > partialUsageScore(candidates[best]) {
			best = i
		}
	}
	if best < 0 {
		return nil, nil
	}
	found := candidates[best]
	found.PartialTokens = found.Tokens != nil
	return &found, nil
}

func partialUsageScore(result DialectResult) int64 {
	if result.Tokens != nil {
		return *result.Tokens
	}
	if result.Cost != nil {
		return int64(*result.Cost * 1_000_000_000_000)
	}
	return 0
}
