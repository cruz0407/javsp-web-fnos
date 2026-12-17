package presets

import (
	"crypto/rand"
	"encoding/hex"
	"strings"

	"javsp-go/internal/tasks"
)

// nowISO mirrors timeutils.now_iso.
func nowISO() string { return tasks.NowISO() }

// randomHex mirrors uuid.uuid4().hex[:n] / secrets.token_hex(n).
func randomHex(n int) string {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return strings.Repeat("0", n*2)
	}
	return hex.EncodeToString(buf)
}
