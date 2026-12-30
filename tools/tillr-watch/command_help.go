package main

import (
	"fmt"
	"io"
)

var commandHelpOptions = map[string]string{
	"eval": `  --store PATH | --state PATH
  --once                         required: evaluate one pass
  --rules DIR
  --root DIR
  --no-shipped-rules`,
	"status": `  --store PATH | --state PATH
  --unsettled                    list episodes awaiting action
  --include-resolved             include historical unsettled episodes
  --recent DUR
  --json
  --rules DIR
  --root DIR
  --no-shipped-rules`,
	"wait": `  --store PATH | --state PATH
  --owner ID                     delivery owner (default operator-session with --store, default with --state)
  --follow                       preferred: keep a streaming watcher attached
  --timeout DUR                  bounded probes only; omit for standing watchers
  --seen-through SEQ
  --fallback-poll DUR
  --unsettled-remind-after DUR
  --no-reminders
  --fix-stall-after DUR
  --no-notify
  --verbose                      print out-of-scope charter rule diagnostics
  --rules DIR
  --root DIR
  --no-shipped-rules`,
	"daemon": `  --store PATH | --state PATH
  --rules DIR
  --root DIR
  --no-shipped-rules`,
	"subscribe": `  --store PATH | --state PATH
  --consumer ID                  required
  --once
  --timeout DUR
  --fallback-poll DUR
  --no-notify`,
	"seen": `  --store PATH | --state PATH
  --through SEQ                  required
  --owner ID`,
	"ack": `  ID                             required positional alert ID
  --store PATH | --state PATH
  --by ACTOR                     required
  --note TEXT`,
	"investigate": `  ID                             required positional alert ID
  --store PATH | --state PATH
  --by ACTOR                     required
  --cause TEXT                   required
  --evidence TEXT                required`,
	"settle": `  ID                             required positional alert ID
  --store PATH | --state PATH
  --by ACTOR                     required
  --outcome KIND                 fix-rule, fix-fault, external-fix, or no-change
  --item ID
  --link-kind KIND
  --repo REPO --commit COMMIT | --ref TEXT
  --reason TEXT
  --cause TEXT --evidence TEXT`,
	"claim-triage": `  ID                             required positional alert ID
  --store PATH                   required
  --run RUN_ID                   required`,
	"record-triage": `  ID                             required positional alert ID
  --store PATH                   required
  --run RUN_ID
  --outcome KIND                 filed, linked, or escalated
  --outcome-kind KIND
  --finding TEXT
  --item ID
  --escalate-to TARGET
  --action-needed TEXT
  --question TEXT
  --option TEXT                  repeatable`,
	"silence": `  ID | --rule ID
  --store PATH | --state PATH
  --by ACTOR
  --item ID
  --reason TEXT
  --until DUR_OR_TIME | --until-change
  --var KEY=VALUE                repeatable
  --cause TEXT --evidence TEXT
  --rules DIR --root DIR --no-shipped-rules

Subcommands:
  silence list  [--all] [--json]
  silence lift SILENCE_ID --by ACTOR --reason TEXT`,
	"rule": `  --store PATH | --state PATH
  --rules DIR --root DIR --no-shipped-rules

Subcommands:
  rule list
  rule show RULE_ID
  rule add FILE --by ACTOR
  rule tune RULE_ID --by ACTOR --set KEY=TOML  (--set repeatable)
  rule reset RULE_ID --by ACTOR
  rule export`,
	"add": `  --state PATH                   required
  One source: --jsonl PATH | --log PATH [--matches REGEX] | --git-repo DIR |
              --pid N | --pid-file PATH | --lock-file PATH
  --id ID --owner ID --severity LEVEL --note TEXT
  --where EXPR --clear-where EXPR
  --pattern PATTERN --window DUR --threshold N --group-by FIELD
  --once`,
	"list": `  --state PATH                   required
  --all
  --json`,
	"edit": `  ID                             required positional watch ID
  --state PATH                   required
  --jsonl PATH | --log PATH [--matches REGEX] | --git-repo DIR |
  --pid N | --pid-file PATH | --lock-file PATH
  --where EXPR --clear-where EXPR --pattern PATTERN
  --window DUR --threshold N --group-by FIELD
  --once[=BOOL] --owner ID --severity LEVEL --note TEXT`,
	"drop": `  ID                             required positional watch ID
  --state PATH                   required`,
	"lint": `  [REPO_OR_DIR]                  defaults to the current directory
  --charter PATH
  --workflows PATH
  --policy PATH                  repeatable
  --rules PATH
  --no-shipped-rules`,
}

// commandHelpNotes adds guidance after a command's example.
var commandHelpNotes = map[string]string{
	"wait": `Notes:
  Omitting --timeout blocks indefinitely until a notice arrives. That is the
  default for a persistent watcher: start it once and re-arm with the printed
  re-arm: command. The re-arm: line never carries --timeout, even after a bounded probe.
  Use --timeout only for a bounded probe. It remains available for compatibility with
  bounded scripts (exit 1 means quiet, nothing pending); do not use it for a standing watcher.
  --follow stays attached and never exits on its own; it cannot be combined with --timeout.

`,
}

func printCommandHelp(out io.Writer, face string) bool {
	for _, cmd := range tillrWatchSchema().Commands {
		if cmd.Name != face {
			continue
		}
		fmt.Fprintf(out, "Usage:\n  %s\n\n%s\n\nOptions:\n%s\n\nExample:\n  %s\n\n", cmd.Usage, cmd.Short, commandHelpOptions[face], cmd.Example)
		fmt.Fprint(out, commandHelpNotes[face])
		fmt.Fprint(out, help)
		return true
	}
	return false
}
