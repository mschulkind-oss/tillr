package extract

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	"github.com/mschulkind-oss/tillr-run/run"
)

func FuzzUsageDetails(f *testing.F) {
	// A presence bit distinguishes a measured zero from an omitted counter.
	f.Add(byte(0), uint32(1), uint32(2), uint32(3), uint32(4))
	f.Add(byte(2), uint32(0), uint32(0), uint32(0), uint32(0))
	f.Add(byte(13), uint32(10), uint32(9), uint32(0), uint32(2))
	f.Add(byte(15), ^uint32(0), uint32(17), uint32(31), uint32(5))
	f.Fuzz(func(t *testing.T, mask byte, input, output, read, write uint32) {
		// Even the sum of four uint32 counters is exact in JSON's float64 decoder.
		values := [4]int64{int64(input), int64(output), int64(read), int64(write)}
		model, id := fmt.Sprintf("model-%x", input), fmt.Sprintf("msg-%x", output)
		var want *run.UsageDetails
		var total *int64
		if mask&15 != 0 {
			total = new(int64)
			var counts [4]*int64
			for i := range values {
				if mask&(1<<i) != 0 {
					counts[i] = &values[i]
					*total += values[i]
				}
			}
			row := run.ModelUsage{Model: &model, Tokens: total, Input: counts[0], Output: counts[1], CacheRead: counts[2], CacheWrite: counts[3]}
			want = &run.UsageDetails{Models: []run.ModelUsage{row}, Turns: []run.TurnUsage{{ID: id, ModelUsage: row}}}
		}
		for _, provider := range []struct {
			name, kind string
			keys       [4]string
			parse      func(string) DialectResult
		}{
			{"pi", "turn_end", [4]string{"input", "output", "cacheRead", "cacheWrite"}, func(s string) DialectResult { return PiDialect(s, false) }},
			{"claude", "assistant", [4]string{"input_tokens", "output_tokens", "cache_read_input_tokens", "cache_creation_input_tokens"}, ClaudeDialect},
		} {
			usage := map[string]any{}
			for i, key := range provider.keys {
				if mask&(1<<i) != 0 {
					usage[key] = values[i]
				}
			}
			msg := map[string]any{"role": "assistant", "model": model, "id": id}
			if len(usage) > 0 || mask&16 != 0 {
				msg["usage"] = usage
			}
			noise := map[string]any{provider.keys[0]: 99}
			records := []map[string]any{
				{"type": "diagnostic", "usage": noise, "message": map[string]any{"usage": noise}},
				{"type": provider.kind, "message": msg},
			}
			stream := mustJSONLines(t, records)
			got := provider.parse(stream)
			if !reflect.DeepEqual(got.Tokens, total) || !reflect.DeepEqual(got.UsageDetails, want) {
				actual, _ := json.Marshal(got.UsageDetails)
				gotTokens, _ := json.Marshal(got.Tokens)
				wantTokens, _ := json.Marshal(total)
				expected, _ := json.Marshal(want)
				t.Fatalf("%s: tokens %s, details %s; want tokens %s, details %s\n%s", provider.name, gotTokens, actual, wantTokens, expected, stream)
			}
			again := provider.parse(stream)
			if !reflect.DeepEqual(again.Tokens, total) || !reflect.DeepEqual(again.UsageDetails, want) {
				t.Fatalf("%s: usage changed on replay\n%s", provider.name, stream)
			}
			if !reflect.DeepEqual(Details(records, provider.name), want) || mustJSONLines(t, records) != stream {
				t.Fatalf("%s: Details disagreed or modified records\n%s", provider.name, stream)
			}
		}
	})
}
