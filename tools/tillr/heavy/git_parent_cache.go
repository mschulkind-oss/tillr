package heavy

import (
	"container/list"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

const maxCachedCommitParents = 4096

type commitParentKey struct {
	gitDir string
	sha    string
}

type commitParentEntry struct {
	key     commitParentKey
	parents []string
}

type commitParentCache struct {
	mu      sync.Mutex
	entries map[commitParentKey]*list.Element
	lru     list.List
}

var cachedCommitParents = commitParentCache{entries: make(map[commitParentKey]*list.Element)}

// get returns immutable commit parent pointers, loading and caching only a complete
// successful decode. Git object IDs are immutable, while failures can be transient.
func (c *commitParentCache) get(gitDir, sha string, load func() ([]string, bool)) ([]string, bool) {
	key := commitParentKey{gitDir: filepath.Clean(gitDir), sha: strings.ToLower(sha)}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem := c.entries[key]; elem != nil {
		objectPath := filepath.Join(key.gitDir, "objects", key.sha[:2], key.sha[2:])
		if _, err := os.Stat(objectPath); err == nil {
			c.lru.MoveToFront(elem)
			return elem.Value.(commitParentEntry).parents, true
		}
		delete(c.entries, key)
		c.lru.Remove(elem)
	}
	parents, ok := load()
	if !ok {
		return nil, false
	}
	parents = append([]string(nil), parents...)
	elem := c.lru.PushFront(commitParentEntry{key: key, parents: parents})
	c.entries[key] = elem
	if c.lru.Len() > maxCachedCommitParents {
		oldest := c.lru.Back()
		delete(c.entries, oldest.Value.(commitParentEntry).key)
		c.lru.Remove(oldest)
	}
	return parents, true
}
