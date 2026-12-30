package store

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// DefaultBusyTimeout is how long SQLite waits for another connection's lock.
const DefaultBusyTimeout = 30 * time.Second

// pooledConnMaxIdleTime bounds how long burst connections stay idle in multi-connection
// pools (shared writable pools and multi-connection read pools), releasing their SQLite
// pager caches and prepared statements without disturbing dedicated stampDB or sidecar
// connections.
const pooledConnMaxIdleTime = 30 * time.Second

type openConfig struct {
	busyTimeout         time.Duration
	preserveJournalMode bool
	readConns           int
	owner               bool // the checkpoint owner's own connections (ownerConnections)
	private             bool // connections of this handle alone (WithPrivateConnections)
	guardActiveOwner    bool // refuse to migrate an older schema while a checkpoint owner runs
}

// OpenOption configures one store handle, including its read-only sidecar.
type OpenOption func(*openConfig) error

// WithPrivateConnections opens a handle whose connections no other handle in the process
// shares (share.go). SQLite's PRAGMA data_version changes only when another connection
// commits, so a program that watches for commits through its own handle needs connections
// that no other handle in the process commits through.
func WithPrivateConnections() OpenOption {
	return func(c *openConfig) error {
		c.private = true
		return nil
	}
}

// WithBusyTimeout sets SQLite's lock wait for this open. Zero disables waiting;
// positive values must be whole milliseconds, SQLite's unit for this setting.
func WithBusyTimeout(wait time.Duration) OpenOption {
	return func(c *openConfig) error {
		if wait < 0 || wait%time.Millisecond != 0 {
			return fmt.Errorf("store: busy timeout must be a non-negative whole number of milliseconds, got %s", wait)
		}
		c.busyTimeout = wait
		return nil
	}
}

// WithReadConnections lets a read-only handle (OpenRead) hold up to n connections, so reads
// overlap. SQLite's WAL gives each connection its own snapshot and never blocks a reader on
// a writer. Every answer still runs inside one ReadTx, which is one transaction on one
// connection, so it describes one moment whatever else is read beside it. The default is one
// connection, which is what every short-lived face wants. The option does not apply to a
// writable handle, whose single connection serializes the append-only triggers and the
// migration.
func WithReadConnections(n int) OpenOption {
	return func(c *openConfig) error {
		if n < 1 {
			return fmt.Errorf("store: a handle needs at least one read connection, got %d", n)
		}
		c.readConns = n
		return nil
	}
}

// BusyTimeoutEnv names a whole-millisecond override of DefaultBusyTimeout for handles that
// pass no WithBusyTimeout. Tests use it to make a held lock refuse in milliseconds instead
// of waiting out the production default; an unset or invalid value leaves the default.
const BusyTimeoutEnv = "TILLR_STORE_BUSY_TIMEOUT_MS"

func defaultBusyTimeout() time.Duration {
	if ms, err := strconv.Atoi(os.Getenv(BusyTimeoutEnv)); err == nil && ms > 0 {
		return time.Duration(ms) * time.Millisecond
	}
	return DefaultBusyTimeout
}

func storeOpenConfig(options []OpenOption) (openConfig, error) {
	c := openConfig{busyTimeout: defaultBusyTimeout(), readConns: 1}
	for _, option := range options {
		if option == nil {
			return c, fmt.Errorf("store: a nil open option is not valid")
		}
		if err := option(&c); err != nil {
			return c, err
		}
	}
	return c, nil
}

// ownerConnections marks the handles a checkpoint owner's cycle uses (its writer, the
// writer's sidecar and its keeper): their connections never wait at the read fence
// (read_fence.go), or the cycle would wait on itself.
func ownerConnections() OpenOption {
	return func(c *openConfig) error {
		c.owner = true
		return nil
	}
}
