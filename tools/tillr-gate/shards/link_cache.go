package shards

import "github.com/mschulkind-oss/tillr-gate/internal/linkcache"

const (
	// LinkCacheFlag is the internal `-toolexec` subcommand flag used by `tillr-gate shards --cache`
	// to deduplicate multi-shard `link` actions by `-buildid`.
	LinkCacheFlag = linkcache.Flag

	// LinkCacheDirEnv names the directory holding cached linked test binaries for one package.
	LinkCacheDirEnv = linkcache.DirEnv
)

func quotedLinkCacheCommand(exePath string) string {
	return linkcache.QuotedCommand(exePath)
}

// LinkCacheMain implements `tillr-gate shards --link-cache <tool> [args...]` as a Go
// `-toolexec` wrapper.
func LinkCacheMain(args []string) int {
	return linkcache.Main(args)
}
