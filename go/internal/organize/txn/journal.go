package txn

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"javsp-go/internal/organize"
)

const (
	// JournalVersion mirrors OrganizationTransaction._journal version field.
	JournalVersion = 1
	// TransactionPrefix and OrganizeLockName mirror organization.py names.
	TransactionPrefix = organize.TransactionPrefix
	OrganizeLockName  = organize.OrganizeLockName
	// RecoveryLockName is the mutex guard used by transaction_recovery.recover.
	RecoveryLockName = ".javsp-recovery.lock"
	// JournalFileName is stored inside every .javsp-txn-* stage directory.
	JournalFileName = "journal.json"
	// ImagePartialPrefix/Suffix form .javsp-image-<32 hex>.part.
	ImagePartialPrefix = ".javsp-image-"
	ImagePartialSuffix = ".part"
)

// Journal state machine values mirror OrganizationTransaction.state.
const (
	StateStaging                  = "staging"
	StatePreparing                = "preparing"
	StatePublishing               = "publishing"
	StateCommitted                = "committed"
	StateCommittedCleanupRequired = "committed_cleanup_required"
	StateRolledBack               = "rolled_back"
	StateRecoveryRequired         = "recovery_required"
)

// Conflict journals the expected signature of an existing target.
type Conflict struct {
	Path      string  `json:"path"`
	Signature []int64 `json:"signature"`
}

// Operation mirrors one OrganizationTransaction.operations entry.
type Operation struct {
	Source    string     `json:"source"`
	Target    string     `json:"target"`
	Kind      string     `json:"kind"`
	Hardlink  bool       `json:"hardlink"`
	Same      bool       `json:"same"`
	Signature []int64    `json:"signature"`
	Conflicts []Conflict `json:"conflicts"`
	Staged    string     `json:"staged,omitempty"`
}

// Backup mirrors one OrganizationTransaction.backups entry.
type Backup struct {
	Path      string  `json:"path"`
	Signature []int64 `json:"signature"`
	Backup    string  `json:"backup"`
	Removed   bool    `json:"removed"`
}

// Published mirrors one OrganizationTransaction.published entry.
type Published struct {
	Path      string  `json:"path"`
	Staged    string  `json:"staged"`
	Signature []int64 `json:"signature"`
}

// Journal is the durable journal.json payload.
type Journal struct {
	Version    int         `json:"version"`
	State      string      `json:"state"`
	Output     string      `json:"output"`
	Operations []Operation `json:"operations"`
	Backups    []Backup    `json:"backups"`
	Published  []Published `json:"published"`
	Partials   []string    `json:"partials"`
}

func ensureSlices(j *Journal) {
	if j.Operations == nil {
		j.Operations = []Operation{}
	}
	if j.Backups == nil {
		j.Backups = []Backup{}
	}
	if j.Published == nil {
		j.Published = []Published{}
	}
	if j.Partials == nil {
		j.Partials = []string{}
	}
	for i := range j.Operations {
		if j.Operations[i].Conflicts == nil {
			j.Operations[i].Conflicts = []Conflict{}
		}
	}
}

// encode mirrors json.dumps(..., ensure_ascii=False, indent=2): UTF-8,
// two-space indentation, no HTML escaping and no trailing newline.
func (j *Journal) encode() ([]byte, error) {
	ensureSlices(j)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(j); err != nil {
		return nil, err
	}
	out := buf.Bytes()
	if len(out) > 0 && out[len(out)-1] == '\n' {
		out = out[:len(out)-1]
	}
	return out, nil
}

func decodeJournal(data []byte) (*Journal, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	if raw == nil {
		return nil, fmt.Errorf("invalid journal object")
	}
	for _, key := range []string{"version", "state", "output", "operations", "backups", "published"} {
		value, ok := raw[key]
		if !ok {
			return nil, fmt.Errorf("missing field %q", key)
		}
		if string(bytes.TrimSpace(value)) == "null" {
			return nil, fmt.Errorf("missing field %q", key)
		}
	}
	if value, ok := raw["partials"]; ok && string(bytes.TrimSpace(value)) == "null" {
		return nil, fmt.Errorf("missing field %q", "partials")
	}
	var journal Journal
	if err := json.Unmarshal(data, &journal); err != nil {
		return nil, err
	}
	return &journal, nil
}

// sortedTxnEntries returns names in output/ matching .javsp-txn-* sorted
// lexicographically, mirroring sorted(output.glob('.javsp-txn-*')).
func sortedTxnEntries(output string) ([]string, error) {
	entries, err := os.ReadDir(output)
	if err != nil {
		if os.IsNotExist(err) {
			return []string{}, nil
		}
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), TransactionPrefix) {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, filepath.Join(output, name))
	}
	return out, nil
}
