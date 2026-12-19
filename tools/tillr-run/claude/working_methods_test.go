package claude

import (
	"errors"
	"os/exec"
	"strings"
	"testing"
)

func TestClaudeWorkingMethods(t *testing.T) {
	// Verify mcpTools schema exposes working_methods on land/no_change, leaving obstacle unchanged.
	tools := mcpTools(true, true)
	byName := map[string]map[string]any{}
	for _, tool := range tools {
		byName[tool["name"].(string)] = tool
	}
	for _, name := range []string{"land", "no_change"} {
		schema := byName[name]["inputSchema"].(map[string]any)
		props := schema["properties"].(map[string]any)
		if _, ok := props["working_methods"]; !ok {
			t.Fatalf("%s inputSchema missing working_methods", name)
		}
	}
	obsProps := byName["obstacle"]["inputSchema"].(map[string]any)["properties"].(map[string]any)
	if _, ok := obsProps["working_methods"]; ok {
		t.Fatal("obstacle inputSchema must not accept working_methods")
	}

	cwd, baseSHA, _, durable, briefPath := setupGitRepoForOutsideWork(t)

	validEntry := map[string]any{
		"method_key":  "pip/offline-wheelhouse",
		"summary":     "Install Python packages from the local wheelhouse without network access",
		"commands":    []any{"pip install", "uv pip install"},
		"paths":       []any{"pyproject.toml", "python/"},
		"symptom":     "Temporary failure in name resolution",
		"recipe":      "pip install --no-index --find-links /opt/wheelhouse -r requirements.txt",
		"retire_when": ".justfile wraps pip install with --find-links by default.",
	}

	// Valid land with working_methods.
	offer, err := BuildEndingOffer(EndingOfferRequest{
		Tool:       "land",
		CallID:     "c-wm-land",
		CWD:        cwd,
		Transcript: "/tmp/t.jsonl",
		DurableDir: durable,
		BaseSHA:    baseSHA,
		BriefPath:  briefPath,
		Input:      map[string]any{"working_methods": []any{validEntry}},
	})
	if err != nil {
		t.Fatalf("BuildEndingOffer(land): %v", err)
	}
	if offer["working_methods"] == nil {
		t.Fatalf("offer missing working_methods: %#v", offer)
	}

	// Valid no_change with working_methods on clean base repo.
	cmd := exec.Command("git", "reset", "--hard", baseSHA)
	cmd.Dir = cwd
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git reset: %v\n%s", err, out)
	}
	ncOffer, err := BuildEndingOffer(EndingOfferRequest{
		Tool:          "no_change",
		CallID:        "c-wm-nc",
		CWD:           cwd,
		Transcript:    "/tmp/t.jsonl",
		DurableDir:    durable,
		BaseSHA:       baseSHA,
		BriefPath:     briefPath,
		AllowNoChange: true,
		Input: map[string]any{
			"cause":           "reproduced",
			"evidence":        "test output",
			"why_no_change":   "already fixed",
			"working_methods": []any{validEntry},
		},
	})
	if err != nil {
		t.Fatalf("BuildEndingOffer(no_change): %v", err)
	}
	if ncOffer["working_methods"] == nil {
		t.Fatalf("no_change offer missing working_methods: %#v", ncOffer)
	}

	// Reject invalid entries pre-park with RefusalError.
	badCases := []struct {
		name string
		in   map[string]any
	}{
		{
			name: "more than 3 entries",
			in: map[string]any{
				"working_methods": []any{validEntry, validEntry, validEntry, validEntry},
			},
		},
		{
			name: "bad method_key",
			in: map[string]any{
				"working_methods": []any{map[string]any{
					"method_key": "Bad_Key!", "summary": "s", "commands": []any{"pip"}, "recipe": "pip", "retire_when": "never",
				}},
			},
		},
		{
			name: "forbidden item id",
			in: map[string]any{
				"working_methods": []any{map[string]any{
					"method_key": "pip/offline", "summary": "fix for item-abc-123", "commands": []any{"pip"}, "recipe": "pip", "retire_when": "never",
				}},
			},
		},
		{
			name: "forbidden run id",
			in: map[string]any{
				"working_methods": []any{map[string]any{
					"method_key": "pip/offline", "summary": "s", "commands": []any{"pip"}, "recipe": "echo run-req-abc-a2-n1", "retire_when": "never",
				}},
			},
		},
		{
			name: "forbidden scratch path",
			in: map[string]any{
				"working_methods": []any{map[string]any{
					"method_key": "pip/offline", "summary": "s", "commands": []any{"pip"}, "recipe": "cat $YOLO_DURABLE_DIR/foo", "retire_when": "never",
				}},
			},
		},
		{
			name: "recipe too many lines",
			in: map[string]any{
				"working_methods": []any{map[string]any{
					"method_key": "pip/offline", "summary": "s", "commands": []any{"pip"}, "recipe": "1\n2\n3\n4\n5\n6\n7\n8\n9", "retire_when": "never",
				}},
			},
		},
		{
			name: "duplicate method_key",
			in: map[string]any{
				"working_methods": []any{validEntry, validEntry},
			},
		},
		{
			name: "escaping path",
			in: map[string]any{
				"working_methods": []any{map[string]any{
					"method_key": "pip/offline", "summary": "s", "commands": []any{"pip"}, "paths": []any{"../etc"}, "recipe": "pip", "retire_when": "never",
				}},
			},
		},
		{
			name: "summary exceeds 120 bytes",
			in: map[string]any{
				"working_methods": []any{map[string]any{
					"method_key": "pip/offline", "summary": strings.Repeat("a", 121), "commands": []any{"pip"}, "recipe": "pip", "retire_when": "never",
				}},
			},
		},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := BuildEndingOffer(EndingOfferRequest{
				Tool:          "no_change",
				CallID:        "c-bad",
				CWD:           cwd,
				Transcript:    "/tmp/t.jsonl",
				DurableDir:    durable,
				BaseSHA:       baseSHA,
				BriefPath:     briefPath,
				AllowNoChange: true,
				Input: func() map[string]any {
					m := map[string]any{
						"cause": "c", "evidence": "e", "why_no_change": "w",
					}
					for k, v := range tc.in {
						m[k] = v
					}
					return m
				}(),
			})
			var ref *RefusalError
			if !errors.As(err, &ref) {
				t.Fatalf("expected RefusalError for %s, got %v", tc.name, err)
			}
		})
	}
}
