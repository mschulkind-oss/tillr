package settings

import "fmt"

// Default [storage] values (tiered-storage-and-event-compaction.md, Section 3 and Section 4).
const (
	DefaultStorageTerminalGraceDays             int64 = 7
	DefaultStorageArchiveRetentionDays          int64 = 0
	DefaultStorageRawRetentionHours             int64 = 24
	DefaultStorageRollup5mDays                  int64 = 14
	DefaultStorageRollup1hDays                  int64 = 90
	DefaultStoragePayloadCompressThresholdBytes int64 = 1024
	DefaultStorageCompactionSizeThresholdMB     int64 = 50
)

// Storage configures tier retention and compaction thresholds ([storage] in .tillr.toml).
// ArchiveRetentionDays of 0 keeps archive bundles permanently; TerminalGraceDays of 0
// makes terminal items eligible for compaction immediately.
type Storage struct {
	TerminalGraceDays             int64
	ArchiveRetentionDays          int64
	RawRetentionHours             int64
	Rollup5mDays                  int64
	Rollup1hDays                  int64
	PayloadCompressThresholdBytes int64
	CompactionSizeThresholdMB     int64
}

// DefaultStorage returns the defaults used when [storage] is absent.
func DefaultStorage() Storage {
	return Storage{
		TerminalGraceDays:             DefaultStorageTerminalGraceDays,
		ArchiveRetentionDays:          DefaultStorageArchiveRetentionDays,
		RawRetentionHours:             DefaultStorageRawRetentionHours,
		Rollup5mDays:                  DefaultStorageRollup5mDays,
		Rollup1hDays:                  DefaultStorageRollup1hDays,
		PayloadCompressThresholdBytes: DefaultStoragePayloadCompressThresholdBytes,
		CompactionSizeThresholdMB:     DefaultStorageCompactionSizeThresholdMB,
	}
}

func parseStorage(path string, values map[string]any) (Storage, error) {
	s := DefaultStorage()
	for _, key := range keys(values) {
		full := "storage." + key
		val := values[key]
		var target *int64
		minimum := int64(1)
		switch key {
		case "terminal_grace_days":
			target, minimum = &s.TerminalGraceDays, 0
		case "archive_retention_days":
			target, minimum = &s.ArchiveRetentionDays, 0
		case "raw_retention_hours":
			target = &s.RawRetentionHours
		case "rollup_5m_days":
			target = &s.Rollup5mDays
		case "rollup_1h_days":
			target = &s.Rollup1hDays
		case "payload_compress_threshold_bytes":
			target = &s.PayloadCompressThresholdBytes
		case "compaction_size_threshold_mb":
			target = &s.CompactionSizeThresholdMB
		default:
			return Storage{}, fmt.Errorf("%s: %s: expected a known storage key (terminal_grace_days, archive_retention_days, raw_retention_hours, rollup_5m_days, rollup_1h_days, payload_compress_threshold_bytes or compaction_size_threshold_mb)", path, full)
		}
		n, ok := val.(int64)
		if !ok || n < minimum {
			if minimum == 0 {
				return Storage{}, fmt.Errorf("%s: %s: expected a non-negative integer", path, full)
			}
			return Storage{}, fmt.Errorf("%s: %s: expected a positive integer", path, full)
		}
		*target = n
	}
	return s, nil
}
