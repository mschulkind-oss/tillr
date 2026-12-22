#!/bin/sh
set -eu
dir=$(dirname "$0")
# Reuse one compiled hook per hook.go content: `go run` relinks on every call.
# Fall back to `go run` when the cache or sha256sum is unavailable.
cache_root=${XDG_CACHE_HOME:-${HOME:-/tmp}/.cache}/tillr/recorded-verdict-hook
if digest=$(sha256sum "$dir/hook.go" 2>/dev/null | cut -d' ' -f1) && [ -n "$digest" ] &&
	mkdir -p "$cache_root" 2>/dev/null; then
	bin="$cache_root/hook-$digest"
	if [ ! -x "$bin" ]; then
		tmp="$bin.tmp.$$"
		if go build -o "$tmp" "$dir/hook.go"; then
			mv -f "$tmp" "$bin"
		else
			rm -f "$tmp"
			exec go run "$dir/hook.go" "$@"
		fi
	fi
	exec "$bin" "$@"
fi
exec go run "$dir/hook.go" "$@"
