// Package dlmgr implements JavSP's optional magnet download scheduler.
//
// JavSP is the only entry point: it submits magnet jobs to an external
// Guangyapan download service (token-protected generic job API), persists only
// jobs it created itself, polls their stage, verifies the completed file
// manifest against its own path whitelist, and triggers a single precise scan
// (exact input_files list) through taskscan.
//
// The package is disabled by default and never exposes the service token to
// the browser or to logs.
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
	"strings"
	"time"

	"javsp-go/internal/tasks"
)

const (
	configFileName = "download-manager.json"
	jobsFileName   = "download-manager-jobs.json"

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

// PathMapping maps a service-side download root to a local JavSP path.
type PathMapping struct {
	ServicePath string `json:"service_path"`
	LocalPath   string `json:"local_path"`
}

// Config is data/download-manager.json. Token is write-only through the API.
type Config struct {
	Enabled             bool          `json:"enabled"`
	ServiceURL          string        `json:"service_url"`
	Token               string        `json:"token"`
	RootMap             []PathMapping `json:"root_map"`
	AllowedRoots        []string      `json:"allowed_roots"`
	ServiceTargetDir    string        `json:"service_target_dir"`
	AutoScrape          bool          `json:"auto_scrape"`
	PresetID            string        `json:"preset_id"`
	PollIntervalSeconds int           `json:"poll_interval_seconds"`
	StabilitySeconds    int           `json:"stability_seconds"`
}

func defaultConfig() Config {
	return Config{
		PresetID:            "default",
		PollIntervalSeconds: 10,
		StabilitySeconds:    15,
	}
}

// PublicSettings is returned by GET /api/download-manager/settings (never Token).
type PublicSettings struct {
	Enabled             bool          `json:"enabled"`
	ServiceURL          string        `json:"service_url"`
	TokenSet            bool          `json:"token_set"`
	RootMap             []PathMapping `json:"root_map"`
	AllowedRoots        []string      `json:"allowed_roots"`
	ServiceTargetDir    string        `json:"service_target_dir"`
	AutoScrape          bool          `json:"auto_scrape"`
	PresetID            string        `json:"preset_id"`
	PollIntervalSeconds int           `json:"poll_interval_seconds"`
	StabilitySeconds    int           `json:"stability_seconds"`
}

// Selection optionally restricts multi-file resources.
type Selection struct {
	FileIndexes []int    `json:"file_indexes,omitempty"`
	FileNames   []string `json:"file_names,omitempty"`
}

func (s Selection) empty() bool {
	return len(s.FileIndexes) == 0 && len(s.FileNames) == 0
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
	Status      string   `json:"status"`
	TaskID      string   `json:"task_id"`
	ExternalRef string   `json:"external_ref"`
	Reused      bool     `json:"reused"`
	Files       []string `json:"files"`
	Error       string   `json:"error"`
	SubmittedAt int64    `json:"submitted_at"`
}

// Job is the persisted JavSP-side record of a job JavSP submitted itself.
type Job struct {
	ID             string        `json:"id"`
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
	CreatedAt      int64         `json:"created_at"`
	UpdatedAt      int64         `json:"updated_at"`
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
	Status      string   `json:"status"`
	TaskID      string   `json:"task_id"`
	ExternalRef string   `json:"external_ref"`
	Reused      bool     `json:"reused"`
	Files       []string `json:"files"`
	Error       string   `json:"error"`
	SubmittedAt int64    `json:"submitted_at"`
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
			Status:      job.Scrape.Status,
			TaskID:      job.Scrape.TaskID,
			ExternalRef: job.Scrape.ExternalRef,
			Reused:      job.Scrape.Reused,
			Files:       append([]string{}, job.Scrape.Files...),
			Error:       job.Scrape.Error,
			SubmittedAt: job.Scrape.SubmittedAt,
		},
		CanScrape: job.Status == statusLocalDone && job.Scrape.Status != scrapeSubmitted && job.Scrape.Status != scrapeSubmitting,
	}
	if out.Scrape.Status == "" {
		out.Scrape.Status = scrapeNone
	}
	for _, file := range job.Files {
		local := ""
		if mapped, ok := mapServicePath(file.Path, s.cfg.RootMap); ok {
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

func (c Config) public() PublicSettings {
	roots := c.RootMap
	if roots == nil {
		roots = []PathMapping{}
	}
	allowed := c.AllowedRoots
	if allowed == nil {
		allowed = []string{}
	}
	return PublicSettings{
		Enabled:             c.Enabled,
		ServiceURL:          c.ServiceURL,
		TokenSet:            strings.TrimSpace(c.Token) != "",
		RootMap:             roots,
		AllowedRoots:        allowed,
		ServiceTargetDir:    c.ServiceTargetDir,
		AutoScrape:          c.AutoScrape,
		PresetID:            c.PresetID,
		PollIntervalSeconds: c.PollIntervalSeconds,
		StabilitySeconds:    c.StabilitySeconds,
	}
}

// effectiveAllowedRoots returns the explicit whitelist or the mapped locals.
func (c Config) effectiveAllowedRoots() []string {
	if len(c.AllowedRoots) > 0 {
		return c.AllowedRoots
	}
	roots := make([]string, 0, len(c.RootMap))
	for _, mapping := range c.RootMap {
		if strings.TrimSpace(mapping.LocalPath) != "" {
			roots = append(roots, mapping.LocalPath)
		}
	}
	return roots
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
// longest matching root_map entry.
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
		name := strings.TrimSpace(decoded)
		if len(name) > 200 {
			name = name[:200]
		}
		return name
	}
	return ""
}

func idempotencyKey(btih string, selection Selection, targetDir string) string {
	sel := selection
	if sel.FileIndexes == nil {
		sel.FileIndexes = []int{}
	}
	if sel.FileNames == nil {
		sel.FileNames = []string{}
	}
	payload, _ := json.Marshal(sel)
	basis := strings.Join([]string{btih, string(payload), targetDir}, "|")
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
