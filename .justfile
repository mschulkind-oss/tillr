# =============================================================================
# TILLR BUILD SYSTEM
# =============================================================================
# Recipes for building, testing and operating tillr; see README.md

# Default command - show help
default:
    @just --list

# The standard recipe set. `check` is what to run while working; `check-ci` is what CI
# runs and never rewrites a file. `done` (below) is the full local gate.
check: format lint test

check-ci: lint-ci test

# Cursory macOS CI check: format + vet every module, build every module, and run
# fast portable unit tests across modules that do not depend on Linux-only kernel
# features (Landlock, CLONE_NEWPID, F_SETLEASE, pidfd, cgroup v2, /proc).
# The store suite checks native loop refusal here; Linux check-ci runs real drains.
check-ci-macos: lint-ci
    #!/usr/bin/env bash
    set -euo pipefail
    build_dir="$(mktemp -d)"
    trap 'rm -rf "$build_dir"' EXIT
    for mod in tools/*/go.mod; do
        (cd "$(dirname "$mod")" && go build -o "$build_dir/" ./...)
    done
    (cd tools/statemap && go test ./...)
    (cd tools/tillr-bridge && go test ./...)
    (cd tools/tillr-cli && go test ./...)
    (cd tools/tillr-item && go test ./...)
    (cd tools/tillr-land && go test ./land)
    (cd tools/tillr-loop && go test ./...)
    (cd tools/tillr-store && go test .)
    (cd tools/tillr-trace && go test ./...)
    (cd tools/tillr-view && go test ./internal/...)
    (cd tools/tillr-watch && go test ./...)

# Fetch every Go module's dependencies and the observatory front end's packages.
setup:
    #!/usr/bin/env bash
    set -euo pipefail
    for mod in tools/*/go.mod; do (cd "$(dirname "$mod")" && go mod download); done
    (cd tools/tillr-view/web && npm ci)

# Vet every Go module.
lint:
    #!/usr/bin/env bash
    set -euo pipefail
    for mod in tools/*/go.mod; do (cd "$(dirname "$mod")" && go vet ./...); done

# The same, after refusing unformatted Go instead of rewriting it.
lint-ci:
    @just format --check
    @just lint

# Run every Go module's tests; arguments go to `go test`. With no arguments the drain
# runs in parallel shards, because its whole suite exceeds `go test`'s ten-minute limit.
[positional-arguments]
test *args:
    #!/usr/bin/env bash
    set -euo pipefail
    if [ -z "${YOLO_DURABLE_DIR:-}" ] && [ -n "${TMPDIR:-}" ]; then
        YOLO_DURABLE_DIR="$TMPDIR"
    fi
    if [ -n "${YOLO_DURABLE_DIR:-}" ]; then
        case "$YOLO_DURABLE_DIR" in
            /*) ;;
            *) YOLO_DURABLE_DIR="$(python3 -c 'import os, sys; print(os.path.abspath(sys.argv[1]))' "$YOLO_DURABLE_DIR")" ;;
        esac
        export YOLO_DURABLE_DIR
    fi
    for mod in tools/*/go.mod; do
        dir="$(dirname "$mod")"
        if [ "$#" -eq 0 ] && [ "$dir" = "tools/tillr-drain" ]; then
            go run -C tools/tillr-gate . shards "$dir" -k 6
        else
            # Go's -skip has no package qualifier, so a listed test is skipped per package:
            # packages with none run together, each listed package runs on its own.
            listed="$(go run -C tools/tillr-gate . disabled-args --root "$PWD" --module "$dir" --packages)"
            if [ -z "$listed" ]; then
                (cd "$dir" && go test ./... "$@")
                continue
            fi
            unlisted=()
            while IFS= read -r pkg; do
                case $'\n'"$listed"$'\n' in
                    *$'\n'"$pkg"$'\n'*) ;;
                    *) unlisted+=("$pkg") ;;
                esac
            done < <(cd "$dir" && go list ./...)
            if [ "${#unlisted[@]}" -gt 0 ]; then
                (cd "$dir" && go test "${unlisted[@]}" "$@")
            fi
            while IFS= read -r pkg; do
                skip=()
                while IFS= read -r arg; do
                    skip+=("$arg")
                done < <(go run -C tools/tillr-gate . disabled-args --root "$PWD" --module "$dir" --package "$pkg")
                (cd "$dir" && go test "${skip[@]}" "$pkg" "$@")
            done <<< "$listed"
        fi
    done

# Python is excluded: adopting its formatter would rewrite 84 files at once.
# shell, TypeScript, and Lua are excluded because they have no pinned formatter.
# Adding a language means pinning its formatter in mise.toml and landing the reformat
# as its own commit. Only tracked source is ours; vendor trees are not.
# Format Go with gofmt; --check lists changes without writing and exits 1 on drift.
[positional-arguments]
format *args:
    #!/bin/sh
    set -eu
    if [ -x tools/gate/repo-gate ]; then
        exec tools/gate/repo-gate format "$@"
    fi
    check=0
    case "$#" in
        0) ;;
        1)
            if [ "$1" != "--check" ]; then
                printf 'usage: just format [--check]\n' >&2
                exit 2
            fi
            check=1
            ;;
        *)
            printf 'usage: just format [--check]\n' >&2
            exit 2
            ;;
    esac
    files=$(git ls-files -- 'tools/' 'yolo-packs/tillr/files/local/share/tillr/' | grep -E '(^|/)[^/]+\.go$' || true)
    if [ -z "$files" ]; then
        exit 0
    fi
    if [ "$check" -eq 1 ]; then
        dirty=$(printf '%s\n' "$files" | xargs gofmt -l)
        if [ -n "$dirty" ]; then
            printf '%s\n' "$dirty"
            exit 1
        fi
        exit 0
    fi
    printf '%s\n' "$files" | xargs gofmt -w

# Install this repository's git hooks (hooks/*) into the shared hooks directory, so they
# run from the main checkout and every linked worktree.
# A copy git already runs is replaced when it carries this repository's marker, and a
# hook without the marker is left alone -- kept as <name>.local, which our hook runs
# first -- so every run reports installed, replaced, left alone or drifted (see
# hooks/README.md and bin/hooks-install).
hooks-install *args:
    @bin/hooks-install {{args}}

# Install the tracked commit identity and pre-push hooks for this worktree and linked worktrees.
install-hooks:
    @git config core.hooksPath .githooks
    @printf 'install-hooks: git core.hooksPath=.githooks\n'

# Fast local tests for the hooks in .githooks/.
test-hooks:
    @.githooks/test_commit-msg.sh
    @.githooks/test_pre-push.sh

# Mirror the tillr pack's copy of every `tools/tillr*` module into
# yolo-packs/tillr/files/local/share/tillr/<module>. The copy is committed because the
# pack -- not this checkout -- is what puts `tillr` on PATH in a workspace that has no
# tools/. `go run -C tools/tillr ./cmd/pack-sync-check` fails when the copy diverges from its source.
# With module arguments, render only those modules. The drain calls the same
# `packmirror.Sync` implementation so it can work on candidates with earlier versions of this recipe.
[positional-arguments]
pack-sync *modules:
    #!/usr/bin/env bash
    set -euo pipefail
    root="$(cd "$(dirname "{{justfile()}}")" && pwd)"
    exec go run -C "$root/tools/tillr" ./cmd/pack-mirror --sync "$root" "$@"

# Install the eleven tillr programs and their sidecar files under <prefix> (default ~/.local):
# binaries in <prefix>/bin; workflows, backend adapters and skills in <prefix>/share/tillr.
# It builds the working tree and needs no scratch directory or environment variable. One Go
# installer, shared with release archives, assembles the tree (docs/design/installing-tillr-outside-yolo.md).
install prefix="~/.local":
    go run -C tools/tillr ./cmd/install-prefix --prefix "{{prefix}}"

# Build the eight tillr programs from refs/tillr/green (the last trunk commit proved by
# the heavy runner), never from the newer tip or working tree. The pack's rendered copy
# is a separate owner-run deployment and is not changed here.
#
# The output directory must be prepended to PATH for the loop AND its children, not just used by
# name: `tillr` resolves `tillr-<noun>` through PATH and `ProcessSteps` resolves `tillr-run` and
# `tillr-item` through PATH, so a directory holding only `tillr` hands the loop the launched
# siblings. Build all eight together and run:
#
#   PATH="$YOLO_DURABLE_DIR/bin:$PATH" tillr drain loop ...
#
# Run it against a SCRATCH store, never the launched binaries' store: a newer binary migrates a
# store, and the launched binaries then refuse it. docs/reference/tillr-distribution.md,
# "Running a tree the pack has not rendered", states the rule.
#
# Bootstrap, the one exception: when the deployed loop itself cannot prove the trunk (it
# crashes, or predates the fix the heavy run needs), the pointer can never reach the fix
# that would move it. An operator then names the commit explicitly:
#
#   TILLR_BUILD_UNPROVED=<commit> just tillr-build
#
# That build says UNPROVED on every run, never moves or reads the pointer as its proof, and
# stamps no green commit, so the loop's `loop: build` line reads `green unknown` until the
# next ordinary build from refs/tillr/green replaces it.
[positional-arguments]
tillr-build *args:
    #!/usr/bin/env bash
    set -euo pipefail
    proof="-X github.com/mschulkind-oss/tillr-drain/drain.greenRevision="
    if [ -n "${TILLR_BUILD_UNPROVED:-}" ]; then
        if ! green=$(git rev-parse --verify --quiet "${TILLR_BUILD_UNPROVED}^{commit}"); then
            printf 'tillr-build: TILLR_BUILD_UNPROVED=%s names no commit\n' "$TILLR_BUILD_UNPROVED" >&2
            exit 1
        fi
        proved=$(git rev-parse --verify --quiet 'refs/tillr/green^{commit}' || printf 'absent')
        printf 'tillr-build: UNPROVED build of %s (TILLR_BUILD_UNPROVED); refs/tillr/green is %s and stays unchanged\n' "$green" "$proved" >&2
        proof=""
    elif ! green=$(git rev-parse --verify 'refs/tillr/green^{commit}'); then
        printf 'tillr-build: no valid refs/tillr/green; the heavy run at `tillr drain loop` startup (with after-merge checks enabled) creates it after proving the trunk; TILLR_BUILD_UNPROVED=<commit> is the documented bootstrap\n' >&2
        exit 1
    else
        proof="-X github.com/mschulkind-oss/tillr-drain/drain.greenRevision=$green -X github.com/mschulkind-oss/tillr/buildstamp.greenRevision=$green"
    fi
    durable="${YOLO_DURABLE_DIR:?tillr-build needs YOLO_DURABLE_DIR for build output and scratch}"
    mkdir -p "$durable"
    durable=$(cd "$durable" && pwd)
    out="$durable/bin"
    work=$(mktemp -d "$durable/tillr-build-XXXXXXXX")
    trap 'rm -rf "$work"' EXIT
    # This independent, sparse clone borrows read-only objects, not the source's refs
    # or index. Its detached HEAD pins one green commit even if the proof ref moves.
    # Keeping Git metadata preserves native build stamps in older source trees and
    # in every sibling program; the view uses that revision to reject stale planners.
    git clone --shared --no-checkout --quiet . "$work/source"
    git -C "$work/source" sparse-checkout set --cone tools
    git -C "$work/source" checkout --detach --quiet "$green"
    mkdir -p "$work/bin"
    if [ -n "$proof" ]; then
        printf 'tillr-build: green %s\n' "$green"
    else
        printf 'tillr-build: UNPROVED %s\n' "$green"
    fi
    # `tillr-cli` builds the dispatcher named `tillr`; the shared library module of that name is
    # not a program, so it is built through its dependents rather than emitted here.
    #
    # Every binary is keyed for the shared binary cache by the trees of the modules it builds
    # from, not the whole tools/ tree and not its own module alone: sibling modules reach each
    # other through `replace` directives (tools/tillr-store, tools/tillr-view and others), so
    # module_tree_sha hashes its module's closure of siblings. A missing tree id, or a missing
    # Go toolchain version, disables the cache for that binary and it is rebuilt.
    goos=$(go env GOOS)
    goarch=$(go env GOARCH)
    go_version=$(go version)
    proof_hash=$(printf '%s' "$proof" | sha256sum | cut -d' ' -f1)
    cache_dir="${TILLR_BIN_CACHE_DIR:-${GOCACHE:-$HOME/.cache/go-build}/tillr-bin-cache}"
    telemetry="${TILLR_BUILD_LOG:-${GOCACHE:-$HOME/.cache/go-build}/tillr-build-telemetry.jsonl}"
    workspace_json=$(printf '%s' "$PWD" | sed 's/\\/\\\\/g; s/"/\\"/g')
    launch_id="${TILLR_LAUNCH_ID:-$(date -u +%Y%m%dT%H%M%SZ)-$$}"
    export work proof green goos goarch go_version proof_hash cache_dir telemetry workspace_json launch_id

    # Best-effort: a telemetry line that cannot be written never fails the build.
    log_build() {
        { mkdir -p "$(dirname "$telemetry")" && printf '{"ts":"%s","binary":"%s","module_tree_sha":"%s","commit_sha":"%s","proof_hash":"%s","cgo_enabled":false,"trimpath":true,"result":"%s","duration_ms":%s,"workspace":"%s","launch_id":"%s"}\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$1" "$2" "$green" "$proof_hash" "$3" "$4" "$workspace_json" "$launch_id" >> "$telemetry"; } 2>/dev/null || true
    }
    export -f log_build

    # The sibling closure of one tools/ module: the module itself, then every `replace X => ../Y`
    # target of it and of each sibling, transitively. A go.mod that cannot be read fails the
    # closure, so the caller disables the cache instead of keying on an incomplete set.
    module_closure() {
        local module=$1 next found sibling seen=" " pending=()
        pending=("$module")
        while [ "${#pending[@]}" -gt 0 ]; do
            next=${pending[0]}
            pending=("${pending[@]:1}")
            case "$seen" in *" $next "*) continue ;; esac
            seen="$seen$next "
            printf '%s\n' "$next"
            found=$(go -C "$work/source/tools/$next" mod edit -print) || return 1
            while IFS= read -r sibling; do
                pending+=("$sibling")
            done < <(printf '%s\n' "$found" | sed -n 's#^.*=>[[:space:]]*\.\./\([^[:space:]/]*\)[[:space:]]*$#\1#p')
        done
    }
    export -f module_closure

    # The cache input of one binary: the git tree id of each module in its closure at the green
    # commit, hashed in order. Empty when any id is missing, which disables the cache.
    module_tree_sha() {
        local module=$1 members member tree listing=""
        members=$(module_closure "$module") || return 0
        while IFS= read -r member; do
            tree=$(git -C "$work/source" rev-parse --verify --quiet "$green:tools/$member" || true)
            [ -n "$tree" ] || return 0
            listing="$listing$member $tree"$'\n'
        done <<< "$members"
        printf '%s' "$listing" | sha256sum | cut -d' ' -f1
    }
    export -f module_tree_sha

    # One module: a cache hit copies the cached binary; otherwise go build -trimpath (so the
    # build from $work/source shares the host GOCACHE with every other staging directory) and
    # the result is stored for the next identical build.
    build_one() {
        set -euo pipefail
        local module=$1 name tags="" key="" cached tmp result started tree
        name="$module"
        [ "$module" = "tillr-cli" ] && name="tillr"
        if [ "$module" = "tillr-view" ]; then
            # A view built without the tag serves the API and answers 404 for the UI with
            # "this binary carries no built front end". Embed the front end when there is one
            # to embed, and say which line to run when there is not, so the message arrives
            # here rather than from a browser a day later.
            if [ -f "$work/source/tools/tillr-view/web/dist/index.html" ]; then
                tags="-tags observatory"
            else
                printf 'tillr-build: %s carries no front end in green %s; pass --web-dist to its serve face for external assets\n' "$name" "$green"
            fi
        fi
        tree=$(module_tree_sha "$module")
        if [ -n "$tree" ] && [ -n "$go_version" ]; then
            key=$(printf '%s\n' "$name" "$tree" "$goos" "$goarch" "CGO_ENABLED=0" "$tags" "$go_version" "$green" "$proof_hash" | sha256sum | cut -d' ' -f1)
        fi
        cached="$cache_dir/$name-$key"
        started=$(date +%s%3N)
        if [ -n "$key" ] && [ -x "$cached" ] && cp "$cached" "$work/bin/$name" 2>/dev/null; then
            result=cache_hit
        else
            ( cd "$work/source/tools/$module" && CGO_ENABLED=0 go build -trimpath -buildvcs=true $tags -ldflags "$proof" -o "$work/bin/$name" . )
            result=rebuilt
            if [ -n "$key" ] && mkdir -p "$cache_dir" 2>/dev/null; then
                tmp="$cache_dir/.$name-$key.$$"
                if cp "$work/bin/$name" "$tmp" 2>/dev/null && mv -f "$tmp" "$cached" 2>/dev/null; then
                    :
                else
                    rm -f "$tmp"
                fi
            fi
        fi
        log_build "$name" "$tree" "$result" "$(( $(date +%s%3N) - started ))"
    }
    export -f build_one

    # At most four binaries build at once. A failed build makes xargs exit non-zero, which
    # stops the install before the first rename.
    modules=()
    for module in tillr-cli tillr-drain tillr-gate tillr-item tillr-land tillr-loop tillr-run tillr-store tillr-trace tillr-view tillr-watch; do
        [ -f "$work/source/tools/$module/go.mod" ] || continue
        modules+=("$module")
    done
    if ! printf '%s\n' "${modules[@]}" | xargs -P 4 -I{} bash -c 'build_one "$1"' _ {}; then
        printf 'tillr-build: a binary failed to build; no program was installed\n' >&2
        exit 1
    fi
    # Keep the existing install untouched until every staged check passes. Each staged program
    # must run with --help, so a program that cannot start is refused before the first rename.
    for program in "$work/bin/"*; do
        if ! "$program" --help >/dev/null 2>"$work/help.err"; then
            printf 'tillr-build: staged %s failed --help; no program was installed\n' "${program##*/}" >&2
            cat "$work/help.err" >&2
            exit 1
        fi
    done
    # Arguments name a staged tillr-drain run, such as `loop --check` from `keep --restart`. It
    # runs with the staging directory first on PATH and without the installed launcher's
    # environment, so it checks the new programs and not the ones they would replace.
    if [ "$#" -gt 0 ]; then
        if ! env -u TILLR_LAUNCHER -u TILLR_INSTALL_ROOT PATH="$work/bin:$PATH" "$work/bin/tillr-drain" "$@"; then
            printf 'tillr-build: staged tillr-drain check failed; no program was installed\n' >&2
            exit 1
        fi
    fi
    # Keep the existing install untouched until all eight builds succeed. From the first rename
    # to the last, a signal cannot leave a mix of old and new programs.
    mkdir -p "$out"
    trap '' HUP INT TERM
    for program in "$work/bin/"*; do
        mv -f "$program" "$out/${program##*/}"
        printf 'tillr-build: %s/%s\n' "$out" "${program##*/}"
    done
    printf 'tillr-build: prepend %s to PATH for the loop and its children: PATH=%s:$PATH\n' "$out" "$out"

# Reconcile the tillr-build telemetry: total cache hits against rebuilds, duplicate rebuilds of one
# (binary, module_tree_sha, cgo_enabled), and builds without -trimpath. `--strict` exits non-zero
# when any of those is present. Pass `--log <file>` to read a log other than the default.
[positional-arguments]
tillr-build-audit *args:
    @go run -C tools/tillr ./cmd/tillr-build-audit "$@"

# Test, build and smoke the committed checkout before updating the live bin directory.
[positional-arguments]
tillr-roll *args:
    @CGO_ENABLED=0 go run -C tools/tillr-roll . "$@"

# Keep this checkout's loop alive; --stop stops only the keeper. Pass loop options after --.
# Positional arguments keep each one intact, including an empty `--rolling ''`.
[positional-arguments]
tillr-keep *args:
    @tillr-drain keep "$@"

# Build from HEAD first, before anything is stopped: a source checkout that fails to build stops
# nothing. Then stand the keeper down, stop the loop, wait for exit, and restart the keeper with
# the running loop's (or recorded launch's) policy and lane count. Safe when no loop runs.
[positional-arguments]
tillr-restart *args:
    @tillr-drain keep --restart "$@"

# Create, stage, run, check, and list throwaway scripted-fake scenarios against real tillr binaries.
[positional-arguments]
tillr-scenario *args:
    @go run -C tools/tillr ./cmd/tillr-scenario "$@"

# Check the one generated pack copy: the tillr pack's tree against tools/tillr*,
# module by module, byte for byte, with the README rewrite, the exec bits, and the
# launchers' shared body.
pack-sync-test:
    @go run -C tools/tillr ./cmd/pack-sync-check

# Refresh the tillr pack's dated snapshot of tillr's design documentation: the status
# index docs/tillr/design-status.md and every document its tables mark `shipped`, copied
# from HEAD into yolo-packs/tillr/files/local/share/tillr/docs/ (`tools/tillr/cmd/pack-docs`), then
# judged current against HEAD. Commit the result. Deliberately NOT part of `pack-sync`:
# lanes run pack-sync, the docs tree is outside a lane's fence, and the drain edits design
# documents on every landing, so the snapshot is refreshed by hand, never per landing.
pack-docs:
    @go run -C tools/tillr ./cmd/pack-docs sync
    @go run -C tools/tillr ./cmd/pack-sync-check --fresh

# Serve the drain observatory for THIS checkout on http://127.0.0.1:<port> (`just observatory
# 5000`; the default is 4318), from one process with the front end embedded. It builds
# tillr-view and the tillr-drain it asks for Waiting from this tree (static, so a host and a
# container can run each other's builds) into one directory per checkout, passes the store,
# root and planner as absolute paths, and runs with any working directory, mount path or
# PATH that holds the toolchain. `--store`, `--root`, `--addr` and the rest pass through to
# `tillr-view serve` and beat the defaults. No Node is needed once the front end is built.
# A port held by this same build serving this store answers with its URL; one held by an
# older build or anything else is refused with the command that frees it. In a yolo jail the
# recipe binds 0.0.0.0 only for a port published in yolo-jail.toml, and otherwise prints the
# line to add. tools/tillr-view/README.md ("Starting the observatory") states every refusal.
[doc("Serve this checkout's observatory, built from this checkout, on 127.0.0.1:<port> (default 4318)")]
[no-exit-message]
observatory port="4318" *args:
    @exec bash "{{justfile_directory()}}/tools/observatory/run.sh" serve "{{port}}" {{args}}

# Summarize the observatory's performance log: per-route and per-page p50/p95/max, the slowest
# requests with their phase breakdown, the browser-versus-server gap, the live channel's
# traffic and each start's phases. `just observatory` and `observatory-dev` write that log
# under this checkout's durable scratch directory (tools/tillr-view/README.md, "The
# performance log"), which the host and its jails share, so this reads what the HOST's server recorded
# too. Arguments pass through to `tillr-view perf-log` (`--since 1h`, `--top 20`, `--json`, or
# a log file or directory instead of every server's).
[doc("Summarize the observatory's performance log (what the host's or this jail's server recorded)")]
[no-exit-message]
observatory-perf *args:
    @cd "{{justfile_directory()}}/tools/tillr-view" && go run . perf-log --logs "{{justfile_directory()}}/.yolo/durable/tillr-observatory/logs" --from "{{invocation_directory()}}" {{args}}

# Develop against the observatory with hot reload. The port you name is the one you OPEN --
# Vite serves the UI there and proxies `/api` to a Go server one port above it (so two dev
# runs do not collide); a caller-named `--addr` moves the API and the proxy follows it.
# Live reload is for code, not data (design Section 5.3). The same guarantees as
# `observatory`: both programs built from this tree, every path absolute, nothing found on
# PATH but the toolchain. No `npm run build` and no `observatory` tag: Vite serves the UI
# from source, so embedded assets would be a stale snapshot of it.
#
# WHAT RELOADS: the UI through Vite, and the API through `air` (pinned in `mise.toml`, configured
# in `tools/tillr-view/.air.toml`): a change to a Go source tillr-view is built from, including
# commits landing on this checkout and the local modules it replaces, is rebuilt once per burst
# and replaces the API on its port. A failed build prints its error here and leaves the old API
# answering.
#
# ONE SUPERVISED TREE, NOT TWO BACKGROUND JOBS. The processes are declared in
# `tools/tillr-view/Procfile.dev` and run under hivemind (pinned in `mise.toml`): a child that
# dies takes the other with it, and SIGINT or SIGTERM tears down both process groups. A port
# that is already answering is refused before any build, and Vite runs with `--strictPort`,
# because the last way to serve the wrong board is to serve an old process's.
[doc("Hot-reload observatory for this checkout: Vite on <port>, the API on <port>+1")]
[no-exit-message]
observatory-dev port="4318" *args:
    @exec bash "{{justfile_directory()}}/tools/observatory/run.sh" dev "{{port}}" {{args}}

# Run the fast change checks (elapsed-time, documents, pack-sync, format) on the committed
# candidate. Safe to run in a lane: uses TILLR_GOAL_BASE or ../base_sha as the base.
fast-checks *args:
    @tools/gate/repo-gate fast-checks {{args}}

# End of task: judge the committed tree with every declared check
# (tools/gate/checks/, one JSON file each), using tillr-gate built from this checkout.
# First the change checks and the fast whole-tree checks over BASE..HEAD, then the
# heavy whole-tree checks (the Go suites and the script suites) on HEAD. BASE is
# refs/tillr/green, else the upstream branch, else HEAD's first parent. Commit first:
# the checks judge HEAD. --since <base> names the range; --fast runs the first pass
# only; --only <id> runs one heavy check. It writes no verdict record and moves no ref.
done *args:
    @tools/gate/repo-gate done {{args}}

# Whole-module execution; prefer targeted `go test -run` while editing.
go-test-shards module="tools/tillr-drain" *args:
    @go run -C tools/tillr-gate . shards {{module}} {{args}}
