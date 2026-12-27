package shards

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestShardTimeoutIsolation(t *testing.T) {
	for _, cached := range []bool{false, true} {
		for _, tc := range []struct {
			name      string
			failFast  string
			assigned  []string
			attempts  []string
			verdicts  []string
			fragments []string
		}{
			{
				name:      "preserve and recover verdicts",
				assigned:  []string{"TestPassBefore", "TestHang1", "TestFailAfter", "TestPassAfter", "TestSkipAfter"},
				attempts:  []string{"^(TestPassBefore|TestHang1|TestFailAfter|TestPassAfter|TestSkipAfter)$", "^(TestFailAfter|TestPassAfter|TestSkipAfter)$"},
				verdicts:  []string{"TestPassBefore:pass", "TestHang1:timeout", "TestFailAfter:fail", "TestPassAfter:pass", "TestSkipAfter:skip"},
				fragments: []string{"--- FAIL: TestHang1 (timeout)", "--- FAIL: TestFailAfter (0.00s)", "test TestPassAfter: pass", "test TestSkipAfter: skip"},
			},
			{
				name:      "two successive hangs",
				assigned:  []string{"TestHang1", "TestHang2", "TestPassAfter"},
				attempts:  []string{"^(TestHang1|TestHang2|TestPassAfter)$", "^(TestHang2|TestPassAfter)$", "^(TestPassAfter)$"},
				verdicts:  []string{"TestHang1:timeout", "TestHang2:timeout", "TestPassAfter:pass"},
				fragments: []string{"--- FAIL: TestHang1 (timeout)", "--- FAIL: TestHang2 (timeout)", "test TestPassAfter: pass"},
			},
			{
				name:     "fail fast does not recover",
				failFast: "1",
				assigned: []string{"TestPassBefore", "TestHang1", "TestPassAfter"},
				attempts: []string{"^(TestPassBefore|TestHang1|TestPassAfter)$"},
				verdicts: []string{"TestPassBefore:pass"},
			},
			{
				name:      "unidentified timeout does not retry",
				assigned:  []string{"TestUnknownHang", "TestPassAfter"},
				attempts:  []string{"^(TestUnknownHang|TestPassAfter)$"},
				verdicts:  []string{"TestUnknownHang:timeout", "TestPassAfter:timeout"},
				fragments: []string{"no verdict before shard timeout; hung test not identified"},
			},
			{
				name:      "non-timeout recovery abort",
				assigned:  []string{"TestHang1", "TestCrash", "TestPassAfter"},
				attempts:  []string{"^(TestHang1|TestCrash|TestPassAfter)$", "^(TestCrash|TestPassAfter)$"},
				verdicts:  []string{"TestHang1:timeout", "TestCrash:fail", "TestPassAfter:fail"},
				fragments: []string{"test TestPassAfter: recovery ended without a verdict"},
			},
		} {
			t.Run(fmt.Sprintf("cached=%t/%s", cached, tc.name), func(t *testing.T) {
				root := requireTempDir(t)
				log := filepath.Join(root, "attempts")
				binary := writeFakeScript(t, root, "fixture.test", "#!/bin/sh", "exit 99\n")
				// Feed deterministic test2json/go test -json streams through the actual
				// process runners, including a Go panic block with no run event.
				writeFakeScript(t, root, "go", "#!/usr/bin/env python3", fmt.Sprintf(`
import json, re, sys
pattern = next((a.split('=', 1)[1] for a in sys.argv if a.startswith('-test.run=')), None)
if pattern is None:
    pattern = sys.argv[sys.argv.index('-run') + 1]
with open(%q, 'a') as f:
    print(pattern, file=f)

def event(action, name='', output=''):
    print(json.dumps(dict(Action=action, Package='fixture', Test=name, Output=output)))

failed = False
for name in ['TestPassBefore', 'TestHang1', 'TestHang2', 'TestUnknownHang', 'TestCrash', 'TestFailAfter', 'TestPassAfter', 'TestSkipAfter']:
    if not re.fullmatch(pattern, name):
        continue
    if name == 'TestHang1':
        event('run', name)
        event('output', name, 'panic: test timed out after 1s\n')
        sys.exit(1)
    if name == 'TestHang2':
        event('output', output='panic: test timed out after 1s\nrunning tests:\n\tTestHang2/sub (1s)\n\ngoroutine 1 [running]:\n')
        sys.exit(1)
    if name == 'TestUnknownHang':
        print('panic: test timed out after 1s', file=sys.stderr)
        sys.exit(1)
    if name == 'TestCrash':
        event('output', output='panic: fixture crash\n')
        sys.exit(1)
    action = {'TestFailAfter': 'fail', 'TestSkipAfter': 'skip'}.get(name, 'pass')
    event('run', name)
    event('output', name, '--- %%s: %%s (0.00s)\n' %% (action.upper(), name))
    event(action, name)
    failed |= action == 'fail'
event('fail' if failed else 'pass')
sys.exit(int(failed))
`, log))
				t.Setenv("PATH", root+string(os.PathListSeparator)+os.Getenv("PATH"))
				t.Setenv(FailFastEnv, tc.failFast)
				var err error
				if cached {
					_, _, err = RunCachedGroup("fixture", root, tc.assigned, 0, "fixture", root, "1s", EnvSliceToMap(os.Environ()), nil, false, "", tc.attempts[0], RunOptions{}, nil)
				} else {
					_, err = RunShard("fixture", root, binary, tc.assigned, 0, filepath.Join(root, "scratch"), "1s", [][2]string{}, RunOptions{}, nil)
				}
				var se *ShardError
				if !errors.As(err, &se) || !se.TimedOut || se.Pinned {
					t.Fatalf("expected a red timeout, got %v", err)
				}
				data, err := os.ReadFile(log)
				if err != nil {
					t.Fatal(err)
				}
				if got := strings.Split(strings.TrimSpace(string(data)), "\n"); !reflect.DeepEqual(got, tc.attempts) {
					t.Fatalf("attempt selections = %q, want %q", got, tc.attempts)
				}
				var verdicts []string
				for _, ev := range se.Events {
					if ev.Test == "" {
						continue
					}
					switch ev.Action {
					case "pass", "fail", "skip", "timeout":
						verdicts = append(verdicts, ev.Test+":"+ev.Action)
					}
				}
				if !reflect.DeepEqual(verdicts, tc.verdicts) {
					t.Fatalf("verdicts = %v, want %v\n%s", verdicts, tc.verdicts, se.Message)
				}
				for _, fragment := range tc.fragments {
					if !strings.Contains(se.Message, fragment) {
						t.Errorf("report missing %q:\n%s", fragment, se.Message)
					}
				}
				for _, name := range []string{"TestUnknownHang", "TestCrash", "TestPassAfter"} {
					if strings.Contains(se.Message, "--- FAIL: "+name) {
						t.Errorf("report incorrectly attributes a failure to %s:\n%s", name, se.Message)
					}
				}
			})
		}
	}
}
