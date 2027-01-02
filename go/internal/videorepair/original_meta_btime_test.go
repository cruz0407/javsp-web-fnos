package videorepair

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestOriginalMetaPersistsBTimeWithoutChangingFileMeta(t *testing.T) {
	meta := FileMeta{Dev: 7, Ino: 100, Size: 1 << 20, MTimeNS: 1_700_000_000_000_000_000, CTimeNS: 1_700_000_000_000_000_001, Mode: 0100644, UID: 1000, GID: 1000, Nlink: 1, SHA256: strings.Repeat("a", 64)}
	for _, birth := range []int64{0, 1699999999000000000} {
		raw := originalMetaJSON(meta, birth)
		var decoded FileMeta
		var extra originalMetaRecord
		if json.Unmarshal([]byte(raw), &decoded) != nil || decoded != meta || json.Unmarshal([]byte(raw), &extra) != nil || extra.BTimeNS != birth || strings.Contains(raw, "btime_ns") != (birth != 0) {
			t.Fatal(raw)
		}
	}
}
