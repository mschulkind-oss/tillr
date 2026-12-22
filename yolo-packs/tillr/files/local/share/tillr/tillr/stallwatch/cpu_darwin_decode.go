package stallwatch

import (
	"encoding/binary"
	"fmt"
)

func decodeDarwinProcTaskInfo(buf []byte) (uint64, error) {
	if len(buf) < 32 {
		return 0, fmt.Errorf("proc_pidinfo returned %d bytes, want >= 32", len(buf))
	}
	user := binary.LittleEndian.Uint64(buf[16:24])
	sys := binary.LittleEndian.Uint64(buf[24:32])
	return user + sys, nil
}
