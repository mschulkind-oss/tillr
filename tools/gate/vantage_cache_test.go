package main

import "testing"

func TestVantageCacheFreshOutlivesAnHour(t *testing.T) {
	now := int64(1_000_000)
	if !vantageCacheFresh(now-2*3600, now) {
		t.Fatal("a record two hours old should still be fresh; validation is by mtime")
	}
	if vantageCacheFresh(now-vantageCacheTTL, now) {
		t.Fatal("a record at the TTL should be stale")
	}
}
