package fnos

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// dataPath resolves a file under the configured DataDir.
func dataPath(name string) string { return filepath.Join(DataDir, name) }

func ensureParent(path string) error {
	return os.MkdirAll(filepath.Dir(path), 0o755)
}

// readJSONFile decodes a JSON object. A missing or malformed file returns
// (nil, nil) so callers can apply their own "start from empty" defaults.
func readJSONFile(path string) (map[string]any, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return map[string]any{}, nil
	}
	payload := map[string]any{}
	if err := json.Unmarshal(data, &payload); err != nil {
		return nil, err
	}
	return payload, nil
}

// marshalIndentSorted produces Python json.dump(..., ensure_ascii=False,
// indent=2, sort_keys=True) bytes for generic map data.
func marshalIndentSorted(payload any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(payload); err != nil {
		return nil, err
	}
	// Go's Encoder appends a trailing newline; Python json.dump does not.
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// marshalCompactSorted produces Python
// json.dumps(..., ensure_ascii=False, sort_keys=True, separators=(",",":")) bytes.
// encoding/json already emits struct/map keys in deterministic order; for
// maps, keys are sorted lexicographically, which matches Python's sort_keys.
func marshalCompactSorted(payload any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(payload); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// randomHex8 returns 8 lowercase hex characters (uuid4().hex[:8] equivalent).
func randomHex8() string {
	buf := make([]byte, 4)
	if _, err := rand.Read(buf); err != nil {
		return "00000000"
	}
	return hex.EncodeToString(buf)
}

func randomBytes(n int) ([]byte, error) {
	buf := make([]byte, n)
	if _, err := rand.Read(buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// joinChinese joins names the way the Python logs do with "、".
func joinChinese(items []string) string { return strings.Join(items, "、") }
