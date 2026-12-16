package fnos

import (
	md5hash "crypto/md5" // nosemgrep: go.lang.security.audit.crypto.use_of_weak_crypto.use-of-md5 -- path-shard parity only
	"encoding/hex"
	"regexp"
	"sort"
	"strconv"
	"sync"
)

// VERSIONS_FILE is the artwork-version registry shared by the sync writer and
// force refresh (pins.py).
const VersionsFileName = "fnos_poster_versions.json"

var (
	pinsMu       sync.Mutex
	pinsFilmMu   sync.Mutex
	pinsFilmLock = map[string]*sync.Mutex{}
)

// VersionsPath is DATA_DIR/fnos_poster_versions.json.
func VersionsPath() string { return dataPath(VersionsFileName) }

// PinEntry is one film/kind record. Kept as a generic map so unknown fields
// written by older/newer Python versions survive a read-modify-write.
type PinEntry map[string]any

func pinsRead() map[string]map[string]any {
	data, err := readJSONFile(VersionsPath())
	if err != nil || data == nil {
		return map[string]map[string]any{}
	}
	out := make(map[string]map[string]any, len(data))
	for guid, value := range data {
		if record, ok := value.(map[string]any); ok {
			out[guid] = record
		}
	}
	return out
}

// PinEntryFor mirrors pins.entry: the current pin for one film/kind, or an
// empty map. Poster fields also stay at the top level so the registry keeps
// the documented flat shape; fanart is an extra key beside them.
func PinEntryFor(guid, kind string) PinEntry {
	records := pinsRead()
	record, ok := records[guid]
	if !ok {
		return PinEntry{}
	}
	if value, ok := record[kind].(map[string]any); ok {
		return PinEntry(cloneMap(value))
	}
	if kind == "poster" {
		out := PinEntry{}
		for k, v := range record {
			if k != "fanart" {
				out[k] = v
			}
		}
		return out
	}
	return PinEntry{}
}

func cloneMap(in map[string]any) map[string]any {
	out := make(map[string]any, len(in))
	for k, v := range in {
		out[k] = v
	}
	return out
}

// PinsRemember persists one film/kind pin atomically, keeping the other kind
// intact (pins.remember).
func PinsRemember(guid, kind string, values map[string]any) error {
	pinsMu.Lock()
	defer pinsMu.Unlock()
	data := pinsRead()
	record := data[guid]
	if record == nil {
		record = map[string]any{}
	}
	if kind == "poster" {
		for k, v := range values {
			record[k] = v
		}
	}
	record[kind] = cloneMap(values)
	data[guid] = record
	encoded := map[string]any{}
	for k, v := range data {
		encoded[k] = v
	}
	payload, err := marshalIndentSorted(encoded)
	if err != nil {
		return err
	}
	if err := ensureParent(VersionsPath()); err != nil {
		return err
	}
	return writeFileAtomic0600(VersionsPath(), payload)
}

// FilmLock returns the per-film mutex so refresh and the sync writer never race
// a version.
func FilmLock(guid string) *sync.Mutex {
	pinsFilmMu.Lock()
	defer pinsFilmMu.Unlock()
	lock, ok := pinsFilmLock[guid]
	if !ok {
		lock = &sync.Mutex{}
		pinsFilmLock[guid] = lock
	}
	return lock
}

// PinRelative mirrors pins.relative: md5-sharded versioned artwork path.
//
// The md5 digest is a directory-sharding contract copied from the Python
// implementation (/<md5[0:2]>/<md5[2:4]>/poster-<guid>.webp); it is not used
// for any security purpose and cannot be swapped for sha256 without breaking
// every existing fnOS artwork path.
//
// #nosec G401 -- required parity path shard, not a security primitive
func PinRelative(guid, kind string, version int) string {
	// nosemgrep: go.lang.security.audit.crypto.use_of_weak_crypto.use-of-md5
	sum := md5hash.Sum([]byte(guid))
	digest := hex.EncodeToString(sum[:])
	suffix := ""
	if version != 0 {
		suffix = "-v" + strconv.Itoa(version)
	}
	return "/" + digest[0:2] + "/" + digest[2:4] + "/" + kind + "-" + guid + suffix + ".webp"
}

// PinPattern mirrors pins.pattern, anchored like Python's re.match on a
// fullmatch-style pattern.
func PinPattern(guid, kind string) *regexp.Regexp {
	return regexp.MustCompile(`^/[0-9A-Za-z]{2}/[0-9A-Za-z]{2}/` +
		regexp.QuoteMeta(kind) + `-` + regexp.QuoteMeta(guid) + `(?:-v(\d+))?\.webp$`)
}

// PinVersionOf mirrors pins.version_of: the version encoded in a target path.
// ok=false means the path belongs to another film/kind (Python returns None).
// A path matching without -vN is version 0 (the legacy fixed name).
func PinVersionOf(guid, kind, relativePath string) (int, bool) {
	match := PinPattern(guid, kind).FindStringSubmatch(relativePath)
	if match == nil {
		return 0, false
	}
	if match[1] == "" {
		return 0, true
	}
	version, err := strconv.Atoi(match[1])
	if err != nil {
		return 0, false
	}
	return version, true
}

// PinNextVersion mirrors pins.next_version.
func PinNextVersion(guid, kind string, floor int) int {
	record := PinEntryFor(guid, kind)
	current := intValue(record["version"])
	if version, ok := PinVersionOf(guid, kind, stringValue(record["rel"])); ok && version > current {
		current = version
	}
	if floor > current {
		current = floor
	}
	return current + 1
}

// PinPinned mirrors pins.pinned: true when this exact path is the recorded pin
// and its source digest still matches (an empty digest matches anything).
func PinPinned(guid, kind, relativePath, digest string) bool {
	record := PinEntryFor(guid, kind)
	if len(record) == 0 || stringValue(record["rel"]) != relativePath {
		return false
	}
	sourceDigest := stringValue(record["source_sha256"])
	return digest == "" || sourceDigest == "" || sourceDigest == digest
}

func stringValue(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return ""
}

func intValue(value any) int {
	if number, ok := asInt64(value); ok {
		return int(number)
	}
	if boolean, ok := value.(bool); ok && boolean {
		return 1
	}
	return 0
}

// sortedKeys returns map keys sorted for deterministic JSON output.
func sortedKeys(m map[string]any) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
