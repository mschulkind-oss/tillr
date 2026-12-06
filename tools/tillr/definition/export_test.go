package definition

// ResetOccupiedStatesChecker clears the registered checker so a test can exercise the
// unregistered and registered paths in one process.
func ResetOccupiedStatesChecker() {
	checkerMu.Lock()
	defer checkerMu.Unlock()
	checkerOwner, checker = "", nil
}
