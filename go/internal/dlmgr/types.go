// Package dlmgr implements JavSP's optional magnet download scheduler.
//
// JavSP is the only entry point: it pairs with an external Guangyapan download
// service through an admin-approved pairing request, submits magnet jobs with
// the issued credential, persists only jobs it created itself, polls their
// stage, verifies the completed file manifest against its own linked-directory
// whitelist, and triggers a single precise scan (exact input_files list)
// through taskscan.
//
// The package is disabled by default and never exposes the pairing credential
// to the browser or to logs. The linked directory is derived from the existing
// fnOS scrape root and path map instead of user-maintained directory fields.
package dlmgr

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"javsp-go/internal/tasks"
)

const (
	configFileName = "download-manager.json"
	jobsFileName   = "download-manager-jobs.json"

	statusCreating     = "creating"
	statusCloudPending = "cloud_pending"
	statusCloudDone    = "cloud_done"
	statusDownloading  = "downloading"
	statusLocalDone    = "local_done"
	statusFailed       = "failed"
	statusCancelled    = "cancelled"

	scrapeNone        = "none"
	scrapeSubmitting  = "submitting"
	scrapeSubmitted   = "submitted"
	scrapeFailed      = "failed"
	scrapeNeedsReview = "needs_review"
	scrapeCancelled   = "cancelled"
	incompleteDirName = ".guangyapan-incomplete"
)

var btihPattern = regexp.MustCompile(`(?i)urn:btih:([A-Za-z0-9]{32,40})`)

// PathMapping maps a service-side download root to a local JavSP path. It is
// internal only: the single linked directory is derived from the existing
// fnOS media root + host path map and approved through pairing.
type PathMapping struct {
	ServicePath string `json:"service_path"`
	LocalPath   string `json:"local_path"`
}

// LinkedDir is the single read-only download linkage directory. LocalPath is
// where JavSP sees the files; ServicePath is the Guangyapan host path that is
// submitted as the job target_dir.
type LinkedDir struct {
	LocalPath   string `json:"local_path"`
	ServicePath string `json:"service_path"`
}

// Config is data/download-manager.json (server-only, 0600). Credential is
// issued by pairing after the Guangyapan administrator approves the request
// and must never be returned to the browser or written to logs.
type Config struct {
	Enabled             bool   `json:"enabled"`
	ServiceURL          string `json:"service_url"`
	ClientID            string `json:"client_id,omitempty"`
	ClientName          string `json:"client_name,omitempty"`
	Credential          string `json:"credential,omitempty"`
	ServiceIdentity     string `json:"service_identity,omitempty"`
	LinkedLocalDir      string `json:"linked_local_dir,omitempty"`
	LinkedServiceDir    string `json:"linked_service_dir,omitempty"`
	AutoScrape          bool   `json:"auto_scrape"`
	PresetID            string `json:"preset_id"`
	PollIntervalSeconds int    `json:"poll_interval_seconds"`
	StabilitySeconds    int    `json:"stability_seconds"`
}

func defaultConfig() Config {
	return Config{
		PresetID:            "default",
		PollIntervalSeconds: 10,
		StabilitySeconds:    15,
	}
}

// PublicSettings is returned by GET /api/download-manager/settings. It never
// contains the pairing credential, the old manual token, or manual directory
// fields: the linked directory is read-only and derived from existing config.
type PublicSettings struct {
	Enabled             bool          `json:"enabled"`
	LedgerError         string        `json:"ledger_error,omitempty"`
	ServiceURL          string        `json:"service_url"`
	Connected           bool          `json:"connected"`
	ClientID            string        `json:"client_id,omitempty"`
	ClientName          string        `json:"client_name,omitempty"`
	LinkedDir           *LinkedDir    `json:"linked_dir,omitempty"`
	AutoScrape          bool          `json:"auto_scrape"`
	PresetID            string        `json:"preset_id"`
	PollIntervalSeconds int           `json:"poll_interval_seconds"`
	StabilitySeconds    int           `json:"stability_seconds"`
	Pair                *PairSnapshot `json:"pair,omitempty"`
}

// PairSnapshot is the browser-facing pairing/connection state. It never
// contains request_id, poll_token or credential.
type PairSnapshot struct {
	Status        string     `json:"status"`
	Connected     bool       `json:"connected"`
	ExpiresAt     int64      `json:"expires_at,omitempty"`
	ServiceURL    string     `json:"service_url,omitempty"`
	LinkedDir     *LinkedDir `json:"linked_dir,omitempty"`
	ClientID      string     `json:"client_id,omitempty"`
	ClientName    string     `json:"client_name,omitempty"`
	Message       string     `json:"message,omitempty"`
	RemoteRevoked *bool      `json:"remote_revoked,omitempty"`
}

// Selection optionally restricts multi-file resources.
type Selection struct {
	FileIndexes []int    `json:"file_indexes,omitempty"`
	FileNames   []string `json:"file_names,omitempty"`
}

func (s Selection) empty() bool {
	return len(s.FileIndexes) == 0 && len(s.FileNames) == 0
}

// ResolveFile is one file entry returned by the Guangyapan task-resolve API.
// Selected is the authoritative default selection supplied by the service.
type ResolveFile struct {
	FileIndex     int    `json:"fileIndex"`
	FileName      string `json:"fileName"`
	FileSize      int64  `json:"fileSize"`
	FormattedSize string `json:"formattedSize"`
	Selected      bool   `json:"selected"`
}

// ResolveResult is the typed result of POST /api/integration/resolve. It
// mirrors Guangyapan's cloud-add resolve payload.
type ResolveResult struct {
	Success            bool          `json:"success"`
	Type               string        `json:"type"`
	Title              string        `json:"title"`
	TotalSize          int64         `json:"totalSize"`
	FormattedTotalSize string        `json:"formattedTotalSize"`
	URL                string        `json:"url"`
	HasSubfiles        bool          `json:"hasSubfiles"`
	Files              []ResolveFile `json:"files"`
	Error              string        `json:"error,omitempty"`
	Code               string        `json:"code,omitempty"`
}

// ServiceJob mirrors the Guangyapan public job view.
type ServiceJob struct {
	JobID          string        `json:"job_id"`
	IdempotencyKey string        `json:"idempotency_key"`
	Name           string        `json:"name"`
	Status         string        `json:"status"`
	CloudTaskID    string        `json:"cloud_task_id"`
	TargetDir      string        `json:"target_dir"`
	LandingDir     string        `json:"landing_dir"`
	Attempts       int           `json:"attempts"`
	LastError      string        `json:"last_error"`
	CanRetry       bool          `json:"can_retry"`
	CreatedAt      float64       `json:"created_at"`
	UpdatedAt      float64       `json:"updated_at"`
	QuarantineDir  string        `json:"quarantine_dir"`
	Progress       Progress      `json:"progress"`
	Files          []ServiceFile `json:"files"`
}

// ServiceFile is one file in the Guangyapan manifest.
type ServiceFile struct {
	FileID       string `json:"file_id"`
	FileName     string `json:"file_name"`
	Size         int64  `json:"size"`
	Path         string `json:"path"`
	State        string `json:"state"`
	VerifiedSize int64  `json:"verified_size"`
}

// Progress is the service-reported file progress.
type Progress struct {
	CompletedFiles int `json:"completed_files"`
	VerifiedFiles  int `json:"verified_files"`
	TotalFiles     int `json:"total_files"`
	Percent        int `json:"percent"`
}

type serviceEnvelope struct {
	Job          ServiceJob `json:"job"`
	Deduplicated bool       `json:"deduplicated"`
	Error        string     `json:"error"`
	Code         string     `json:"code"`
}

// ScrapeState records the at-most-once scan reconciliation for a job.
// ExternalRef is the stable job id persisted on the scan task for recovery.
type ScrapeState struct {
	Status string `json:"status"`
	// ManualPending records an explicit manual scrape request that hit the
	// file-stability/aria2 gate: it is retried after the gate clears even when
	// auto_scrape is off.
	ManualPending bool     `json:"manual_pending,omitempty"`
	TaskID        string   `json:"task_id"`
	ExternalRef   string   `json:"external_ref"`
	Reused        bool     `json:"reused"`
	Files         []string `json:"files"`
	Error         string   `json:"error"`
	SubmittedAt   int64    `json:"submitted_at"`
}

// Job is the persisted JavSP-side record of a job JavSP submitted itself.
type Job struct {
	ID string `json:"id"`
	// RemoteID is the Guangyapan job id when it differs from the local record
	// id (two different paired services may reuse the same remote job id).
	RemoteID       string        `json:"remote_id,omitempty"`
	IdempotencyKey string        `json:"idempotency_key"`
	Name           string        `json:"name"`
	MagnetHash     string        `json:"magnet_hash"`
	Status         string        `json:"status"`
	CloudTaskID    string        `json:"cloud_task_id"`
	TargetDir      string        `json:"target_dir"`
	LandingDir     string        `json:"landing_dir"`
	Attempts       int           `json:"attempts"`
	Error          string        `json:"error"`
	PollError      string        `json:"poll_error"`
	CanRetry       bool          `json:"can_retry"`
	Progress       Progress      `json:"progress"`
	Files          []ServiceFile `json:"files"`
	Scrape         ScrapeState   `json:"scrape"`
	// ServiceIdentity binds this record to the paired service that accepted it.
	// Empty means an old record whose ownership was never confirmed.
	ServiceIdentity string `json:"service_identity,omitempty"`
	// Magnet/Selection/WrapFolderName are only stored while a create intent is
	// pending reconciliation; they are cleared once the remote job is persisted
	// and are never exposed in PublicJob.
	Magnet         string    `json:"magnet,omitempty"`
	Selection      Selection `json:"selection,omitempty"`
	WrapFolderName string    `json:"wrap_folder_name,omitempty"`
	CreatedAt      int64     `json:"created_at"`
	UpdatedAt      int64     `json:"updated_at"`
	// Legacy marks a job migrated from the removed manual-token configuration.
	// It is kept for review and is never auto-scraped or silently dropped.
	Legacy bool `json:"legacy,omitempty"`
}

type jobsFile struct {
	Version int   `json:"version"`
	Jobs    []Job `json:"jobs"`
}

// PublicFile is the browser-facing file entry with the mapped local path.
type PublicFile struct {
	FileID       string `json:"file_id"`
	FileName     string `json:"file_name"`
	Size         int64  `json:"size"`
	ServicePath  string `json:"service_path"`
	LocalPath    string `json:"local_path"`
	State        string `json:"state"`
	VerifiedSize int64  `json:"verified_size"`
}

// PublicScrape is the browser-facing scrape status.
type PublicScrape struct {
	Status        string   `json:"status"`
	ManualPending bool     `json:"manual_pending,omitempty"`
	TaskID        string   `json:"task_id"`
	ExternalRef   string   `json:"external_ref"`
	Reused        bool     `json:"reused"`
	Files         []string `json:"files"`
	Error         string   `json:"error"`
	SubmittedAt   int64    `json:"submitted_at"`
}

// PublicJob is the browser-facing job view (no magnet, no token).
type PublicJob struct {
	ID          string       `json:"id"`
	Name        string       `json:"name"`
	MagnetHash  string       `json:"magnet_hash"`
	Status      string       `json:"status"`
	Stage       string       `json:"stage"`
	CloudTaskID string       `json:"cloud_task_id"`
	TargetDir   string       `json:"target_dir"`
	LandingDir  string       `json:"landing_dir"`
	Attempts    int          `json:"attempts"`
	Error       string       `json:"error"`
	PollError   string       `json:"poll_error"`
	CanRetry    bool         `json:"can_retry"`
	CreatedAt   int64        `json:"created_at"`
	UpdatedAt   int64        `json:"updated_at"`
	Progress    Progress     `json:"progress"`
	Files       []PublicFile `json:"files"`
	Scrape      PublicScrape `json:"scrape"`
	CanScrape   bool         `json:"can_scrape"`
	Legacy      bool         `json:"legacy,omitempty"`
	// ServiceMismatch marks a record created by a different paired service;
	// Unowned marks an old record with no recorded service ownership. Both are
	// isolated from polling/operations and may be explicitly archived.
	ServiceMismatch bool `json:"service_mismatch,omitempty"`
	Unowned         bool `json:"unowned,omitempty"`
}

func normalizeStatus(value string) string {
	switch strings.TrimSpace(value) {
	case statusCloudPending, statusCloudDone, statusDownloading, statusLocalDone, statusFailed, statusCancelled:
		return strings.TrimSpace(value)
	default:
		if strings.TrimSpace(value) == "" {
			return statusCloudPending
		}
		return strings.TrimSpace(value)
	}
}

func stageLabel(status string, scrape ScrapeState) string {
	switch status {
	case statusCreating:
		return "提交中，等待光鸭确认（同步待恢复）"
	case statusCloudPending:
		return "云端离线中"
	case statusCloudDone:
		return "云端完成，等待下载"
	case statusDownloading:
		return "下载到本地"
	case statusLocalDone:
		if scrape.Status == scrapeSubmitted {
			return "已完成并刮削"
		}
		if scrape.Status == scrapeFailed {
			return "下载完成，刮削失败"
		}
		if scrape.Status == scrapeNeedsReview {
			return "下载完成，刮削待核对"
		}
		if scrape.Status == scrapeSubmitting {
			return "下载完成，刮削待确认"
		}
		return "本地已完成"
	case statusFailed:
		return "失败"
	case statusCancelled:
		return "已取消"
	default:
		return status
	}
}

func (s *Service) publicLocked(job *Job) PublicJob {
	rootMap := s.cfg.linkedRootMap()
	out := PublicJob{
		ID:          job.ID,
		Name:        job.Name,
		MagnetHash:  job.MagnetHash,
		Status:      job.Status,
		Stage:       stageLabel(job.Status, job.Scrape),
		CloudTaskID: job.CloudTaskID,
		TargetDir:   job.TargetDir,
		LandingDir:  job.LandingDir,
		Attempts:    job.Attempts,
		Error:       job.Error,
		PollError:   job.PollError,
		CanRetry:    job.CanRetry,
		CreatedAt:   job.CreatedAt,
		UpdatedAt:   job.UpdatedAt,
		Progress:    job.Progress,
		Files:       make([]PublicFile, 0, len(job.Files)),
		Scrape: PublicScrape{
			Status:        job.Scrape.Status,
			ManualPending: job.Scrape.ManualPending,
			TaskID:        job.Scrape.TaskID,
			ExternalRef:   job.Scrape.ExternalRef,
			Reused:        job.Scrape.Reused,
			Files:         append([]string{}, job.Scrape.Files...),
			Error:         job.Scrape.Error,
			SubmittedAt:   job.Scrape.SubmittedAt,
		},
		CanScrape:       job.Status == statusLocalDone && job.Scrape.Status != scrapeSubmitted && job.Scrape.Status != scrapeSubmitting,
		Legacy:          job.Legacy,
		ServiceMismatch: s.jobForeignLocked(job),
		Unowned:         s.jobUnownedLocked(job),
	}
	if out.Scrape.Status == "" {
		out.Scrape.Status = scrapeNone
	}
	for _, file := range job.Files {
		local := ""
		if mapped, ok := mapServicePath(file.Path, rootMap); ok {
			local = mapped
		}
		out.Files = append(out.Files, PublicFile{
			FileID:       file.FileID,
			FileName:     file.FileName,
			Size:         file.Size,
			ServicePath:  file.Path,
			LocalPath:    local,
			State:        file.State,
			VerifiedSize: file.VerifiedSize,
		})
	}
	return out
}

// connected reports whether a pairing-approved credential is stored.
func (c Config) connected() bool {
	return strings.TrimSpace(c.Credential) != "" &&
		strings.TrimSpace(c.ClientID) != "" &&
		strings.TrimSpace(c.ServiceURL) != ""
}

// linkedDir returns the persisted read-only linkage directory, if connected.
func (c Config) linkedDir() *LinkedDir {
	if strings.TrimSpace(c.LinkedLocalDir) == "" || strings.TrimSpace(c.LinkedServiceDir) == "" {
		return nil
	}
	local := strings.TrimSpace(c.LinkedLocalDir)
	service := strings.TrimSpace(c.LinkedServiceDir)
	return &LinkedDir{LocalPath: local, ServicePath: service}
}

// linkedRootMap is the single internal path mapping derived from the approved
// linkage directory.
func (c Config) linkedRootMap() []PathMapping {
	local := cleanLocalPath(c.LinkedLocalDir)
	service := cleanServicePath(c.LinkedServiceDir)
	if local == "" || service == "" {
		return nil
	}
	return []PathMapping{{ServicePath: service, LocalPath: local}}
}

func (c Config) publicBase() PublicSettings {
	return PublicSettings{
		Enabled:             c.Enabled,
		ServiceURL:          c.ServiceURL,
		Connected:           c.connected(),
		ClientID:            strings.TrimSpace(c.ClientID),
		ClientName:          strings.TrimSpace(c.ClientName),
		LinkedDir:           c.linkedDir(),
		AutoScrape:          c.AutoScrape,
		PresetID:            c.PresetID,
		PollIntervalSeconds: c.PollIntervalSeconds,
		StabilitySeconds:    c.StabilitySeconds,
	}
}

// effectiveAllowedRoots returns the linked local root only.
func (c Config) effectiveAllowedRoots() []string {
	local := cleanLocalPath(c.LinkedLocalDir)
	if local == "" {
		return nil
	}
	return []string{local}
}

func cleanServicePath(value string) string {
	trimmed := strings.TrimSpace(strings.ReplaceAll(value, "\\", "/"))
	if trimmed == "" {
		return ""
	}
	// Preserve Windows drive-letter absolute paths so local isolated tests on
	// Windows can share a real directory with the Python service.
	if len(trimmed) >= 2 && trimmed[1] == ':' {
		return path.Clean(trimmed)
	}
	return path.Clean("/" + strings.TrimPrefix(trimmed, "/"))
}

func cleanLocalPath(value string) string {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return ""
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return filepath.Clean(trimmed)
	}
	return filepath.Clean(abs)
}

// mapServicePath maps a service-side absolute path to a local path using the
// longest matching root mapping entry.
func mapServicePath(servicePath string, rootMap []PathMapping) (string, bool) {
	cleaned := cleanServicePath(servicePath)
	if cleaned == "" || len(rootMap) == 0 {
		return "", false
	}
	best := PathMapping{}
	bestLen := -1
	for _, mapping := range rootMap {
		root := cleanServicePath(mapping.ServicePath)
		local := cleanLocalPath(mapping.LocalPath)
		if root == "" || local == "" {
			continue
		}
		if cleaned != root && !strings.HasPrefix(cleaned, root+"/") {
			continue
		}
		if len(root) > bestLen {
			bestLen = len(root)
			best = PathMapping{ServicePath: root, LocalPath: local}
		}
	}
	if bestLen < 0 {
		return "", false
	}
	relative := strings.TrimPrefix(cleaned, best.ServicePath)
	relative = strings.TrimPrefix(relative, "/")
	if relative == "" {
		return best.LocalPath, true
	}
	return filepath.Clean(filepath.Join(best.LocalPath, filepath.FromSlash(relative))), true
}

// withinPath reports whether candidate is root or inside root (both clean).
func withinPath(candidate, root string) bool {
	c := filepath.Clean(candidate)
	r := filepath.Clean(root)
	rel, err := filepath.Rel(r, c)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// withinServiceRoot reports whether a clean service path is under a rooted path.
func withinServiceRoot(candidate, root string) bool {
	c := cleanServicePath(candidate)
	r := cleanServicePath(root)
	if c == "" || r == "" {
		return false
	}
	return c == r || strings.HasPrefix(c, r+"/")
}

func normalizeSelection(sel Selection) (Selection, error) {
	out := Selection{}
	if len(sel.FileIndexes) > 1000 || len(sel.FileNames) > 1000 {
		return out, errors.New("选择清单最多 1000 项")
	}
	seenIdx := map[int]bool{}
	for _, idx := range sel.FileIndexes {
		if idx < 0 {
			return out, errors.New("file_indexes 必须是非负整数")
		}
		if !seenIdx[idx] {
			seenIdx[idx] = true
			out.FileIndexes = append(out.FileIndexes, idx)
		}
	}
	seenName := map[string]bool{}
	for _, name := range sel.FileNames {
		trimmed := strings.TrimSpace(strings.ReplaceAll(name, "\\", "/"))
		if trimmed == "" {
			return out, errors.New("file_names 必须是非空字符串")
		}
		base := path.Base(trimmed)
		if base == "." || base == "/" || base == "" {
			continue
		}
		if !seenName[base] {
			seenName[base] = true
			out.FileNames = append(out.FileNames, base)
		}
	}
	return out, nil
}

func parseMagnet(raw string) (magnet string, btih string, err error) {
	magnet = strings.TrimSpace(raw)
	if magnet == "" {
		return "", "", errors.New("磁力链接不能为空")
	}
	if len(magnet) > 8192 {
		return "", "", errors.New("磁力链接过长")
	}
	if !strings.HasPrefix(strings.ToLower(magnet), "magnet:") {
		return "", "", errors.New("仅支持磁力链接 (magnet:)")
	}
	match := btihPattern.FindStringSubmatch(magnet)
	if match == nil {
		return "", "", errors.New("磁力链接缺少有效的 btih")
	}
	return magnet, strings.ToUpper(match[1]), nil
}

func magnetDisplayName(magnet string) string {
	// dn=<urlencoded name> in the magnet query
	lower := strings.ToLower(magnet)
	idx := strings.Index(lower, "dn=")
	if idx < 0 {
		return ""
	}
	rest := magnet[idx+3:]
	if end := strings.IndexAny(rest, "&\r\n"); end >= 0 {
		rest = rest[:end]
	}
	if decoded, err := url.QueryUnescape(rest); err == nil && strings.TrimSpace(decoded) != "" {
		return truncateNameRunes(strings.TrimSpace(decoded))
	}
	return ""
}

const maxNameRunes = 200

// truncateNameRunes bounds a display name without splitting a UTF-8 rune.
func truncateNameRunes(value string) string {
	if utf8.RuneCountInString(value) <= maxNameRunes {
		return value
	}
	return string([]rune(value)[:maxNameRunes])
}

// validateWrapFolderName validates the same-name folder sent to the download
// service (261 L-6). Path separators, dot-dot segments, control characters,
// empty names and overlong names are rejected; Chinese/Unicode characters and
// internal spaces are preserved. The returned value is trimmed.
func validateWrapFolderName(raw string) (string, error) {
	for _, r := range raw {
		switch {
		case r == '/' || r == '\\':
			return "", errors.New("同名文件夹名称不能包含路径分隔符")
		case unicode.IsControl(r):
			return "", errors.New("同名文件夹名称不能包含控制字符")
		}
	}
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", errors.New("同名文件夹名称不能为空")
	}
	if name == "." || name == ".." || strings.Contains(name, "..") {
		return "", errors.New("同名文件夹名称不能包含 . 或 .. 路径段")
	}
	if utf8.RuneCountInString(name) > maxNameRunes {
		return "", errors.New("同名文件夹名称过长（最多 200 个字符）")
	}
	return name, nil
}

// canonicalSelection returns a copy with the indexes and names sorted so the
// same file set in a different order maps to the same idempotency input.
func canonicalSelection(sel Selection) Selection {
	out := Selection{}
	if len(sel.FileIndexes) > 0 {
		out.FileIndexes = append([]int{}, sel.FileIndexes...)
		sort.Ints(out.FileIndexes)
	} else {
		out.FileIndexes = []int{}
	}
	if len(sel.FileNames) > 0 {
		out.FileNames = append([]string{}, sel.FileNames...)
		sort.Strings(out.FileNames)
	} else {
		out.FileNames = []string{}
	}
	return out
}

// serviceIdempotencyKey binds a submission to the paired service identity and
// uses the canonical (sorted) selection set. Older stored keys remain usable
// through the legacy idempotencyKey helper below.
func serviceIdempotencyKey(serviceIdentity, btih string, selection Selection, targetDir string, wrapFolder string) string {
	sel := canonicalSelection(selection)
	payload, _ := json.Marshal(sel)
	parts := []string{strings.ToLower(strings.TrimSpace(serviceIdentity)), btih, string(payload), targetDir}
	if wrapped := strings.TrimSpace(wrapFolder); wrapped != "" {
		parts = append(parts, "wrap:"+wrapped)
	}
	sum := sha256.Sum256([]byte(strings.Join(parts, "|")))
	return hex.EncodeToString(sum[:])
}

func idempotencyKey(btih string, selection Selection, targetDir string, wrapFolder string) string {
	sel := selection
	if sel.FileIndexes == nil {
		sel.FileIndexes = []int{}
	}
	if sel.FileNames == nil {
		sel.FileNames = []string{}
	}
	payload, _ := json.Marshal(sel)
	parts := []string{btih, string(payload), targetDir}
	// Preserve the legacy key exactly when no same-name folder is requested;
	// a wrapped submission must not collide with a plain one for the same
	// magnet/selection/target.
	if wrapped := strings.TrimSpace(wrapFolder); wrapped != "" {
		parts = append(parts, "wrap:"+wrapped)
	}
	basis := strings.Join(parts, "|")
	sum := sha256.Sum256([]byte(basis))
	return hex.EncodeToString(sum[:])
}

func magnetHash(magnet string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(magnet)))
	return hex.EncodeToString(sum[:])
}

func atomicWriteJSON(filePath string, payload any, perm os.FileMode) error {
	data, err := tasks.DumpJSONPretty(payload)
	if err != nil {
		return err
	}
	return tasks.AtomicWriteFile(filePath, []byte(data), perm)
}

func nowUnix(now func() time.Time) int64 {
	if now == nil {
		return time.Now().Unix()
	}
	return now().Unix()
}
