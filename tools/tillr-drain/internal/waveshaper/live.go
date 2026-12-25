package waveshaper

// ItemFact is what a caller knows about one item at the moment it reads hints.
type ItemFact struct {
	Ready       bool   // still ready to start: not started, not held and not faulted
	Finished    bool   // landed or otherwise done
	Fingerprint string // the item's current fingerprint, from Fingerprint
}
