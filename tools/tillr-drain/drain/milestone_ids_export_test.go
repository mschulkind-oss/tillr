package drain

import "testing"

// SeedMilestoneIDsForTest lets the external drain_test package seed milestone IDs in its fixtures.
func SeedMilestoneIDsForTest(t testing.TB, storePath string) { seedMilestoneIDs(t, storePath) }
