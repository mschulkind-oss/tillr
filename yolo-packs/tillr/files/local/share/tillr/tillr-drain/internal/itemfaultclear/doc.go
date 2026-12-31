// tillr-arch: layer=2 imports=runhistory,holdlifecycle,runrecovery,drainmodel

// Package itemfaultclear ties an item fault whose clearing fact is an item to that item:
// it records the blocked_by edge and clears the fault when the item lands.
package itemfaultclear
