package stallwatch

import (
	"encoding/binary"
	"testing"
)

func TestDecodeDarwinProcTaskInfo(t *testing.T) {
	t.Run("valid 96-byte buffer", func(t *testing.T) {
		var buf [96]byte
		binary.LittleEndian.PutUint64(buf[16:24], 1_250_000_000)
		binary.LittleEndian.PutUint64(buf[24:32], 750_000_000)
		got, err := decodeDarwinProcTaskInfo(buf[:])
		if err != nil {
			t.Fatalf("decodeDarwinProcTaskInfo returned unexpected error: %v", err)
		}
		if got != 2_000_000_000 {
			t.Fatalf("decodeDarwinProcTaskInfo = %d, want 2000000000", got)
		}
	})

	t.Run("minimum 32-byte buffer", func(t *testing.T) {
		var buf [32]byte
		binary.LittleEndian.PutUint64(buf[16:24], 42)
		binary.LittleEndian.PutUint64(buf[24:32], 58)
		got, err := decodeDarwinProcTaskInfo(buf[:])
		if err != nil || got != 100 {
			t.Fatalf("decodeDarwinProcTaskInfo = (%d, %v), want (100, nil)", got, err)
		}
	})

	t.Run("short buffer returns error", func(t *testing.T) {
		if _, err := decodeDarwinProcTaskInfo(make([]byte, 31)); err == nil {
			t.Fatalf("expected error for 31-byte buffer")
		}
	})
}
