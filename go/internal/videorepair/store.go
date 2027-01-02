package videorepair

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const repairDBFileName = "video-repair.sqlite3"
const repairSchemaVersion = 2

var activeStatuses = []string{
	"queued", "running", "verifying", "backing_up", "replacing", "post_verifying",
	"refreshing", "cleaning", "paused", "restoring", "refresh_pending",
	"awaiting_playback", "needs_attention", "cleanup_failed", "cleanup_unknown",
}

func activeStatusList() string {
	quoted := make([]string, len(activeStatuses))
	for i, s := range activeStatuses {
		quoted[i] = "'" + s + "'"
	}
	return strings.Join(quoted, ",")
}

var repairSchema = []string{
	`CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL)`,
	`CREATE TABLE IF NOT EXISTS settings (
		id INTEGER PRIMARY KEY CHECK (id = 1),
		version INTEGER NOT NULL,
		enabled INTEGER NOT NULL DEFAULT 0,
		max_active INTEGER NOT NULL DEFAULT 1,
		priority TEXT NOT NULL DEFAULT 'low',
		decode_threads INTEGER NOT NULL DEFAULT 0,
		io_mib_s INTEGER NOT NULL DEFAULT 0,
		cpu_percent INTEGER NOT NULL DEFAULT 0,
		rss_mib INTEGER NOT NULL DEFAULT 512,
		reserve_gib INTEGER NOT NULL DEFAULT 5,
		adaptive_yield INTEGER NOT NULL DEFAULT 1,
		hardware_decode TEXT NOT NULL DEFAULT 'auto',
		hardware_encode TEXT NOT NULL DEFAULT 'off',
		window_enabled INTEGER NOT NULL DEFAULT 0,
		window_start TEXT NOT NULL DEFAULT '01:00',
		window_end TEXT NOT NULL DEFAULT '06:00',
		auto_delete_verified_backup INTEGER NOT NULL DEFAULT 1,
		require_playback INTEGER NOT NULL DEFAULT 0,
		updated_at TEXT NOT NULL DEFAULT '',
		actor_id TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE TABLE IF NOT EXISTS batches (
		id TEXT PRIMARY KEY,
		actor_id TEXT NOT NULL,
		request_id TEXT NOT NULL,
		payload_hash TEXT NOT NULL,
		created_at TEXT NOT NULL,
		order_mode TEXT NOT NULL,
		schedule TEXT NOT NULL,
		paused INTEGER NOT NULL DEFAULT 0,
		cancel_requested INTEGER NOT NULL DEFAULT 0,
		policy_snapshot TEXT NOT NULL DEFAULT '',
		version INTEGER NOT NULL DEFAULT 1,
		UNIQUE(actor_id, request_id)
	)`,
	`CREATE TABLE IF NOT EXISTS jobs (
		id TEXT PRIMARY KEY,
		batch_id TEXT NOT NULL REFERENCES batches(id),
		ordinal INTEGER NOT NULL,
		film_id TEXT NOT NULL,
		source_key TEXT NOT NULL,
		root_id TEXT NOT NULL DEFAULT '',
		relative_name TEXT NOT NULL,
		src_stat TEXT NOT NULL DEFAULT '',
		fps_num INTEGER NOT NULL DEFAULT 0,
		fps_den INTEGER NOT NULL DEFAULT 0,
		status TEXT NOT NULL,
		stage TEXT NOT NULL DEFAULT '',
		stage_done INTEGER NOT NULL DEFAULT 0,
		stage_total INTEGER NOT NULL DEFAULT 0,
		attempt INTEGER NOT NULL DEFAULT 1,
		retry_of TEXT NOT NULL DEFAULT '',
		cancel_requested INTEGER NOT NULL DEFAULT 0,
		error_code TEXT NOT NULL DEFAULT '',
		error_detail TEXT NOT NULL DEFAULT '',
		version INTEGER NOT NULL DEFAULT 1,
		plan_json TEXT NOT NULL DEFAULT '',
		checks_json TEXT NOT NULL DEFAULT '',
		created_at TEXT NOT NULL,
		started_at TEXT NOT NULL DEFAULT '',
		updated_at TEXT NOT NULL,
		finished_at TEXT NOT NULL DEFAULT '',
		awaiting_playback INTEGER NOT NULL DEFAULT 0,
		schedule TEXT NOT NULL DEFAULT 'now',
		seed_actor_id TEXT NOT NULL DEFAULT '',
		pause_requested INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE TABLE IF NOT EXISTS commits (
		job_id TEXT PRIMARY KEY REFERENCES jobs(id),
		phase TEXT NOT NULL,
		original_sha256 TEXT NOT NULL,
		output_sha256 TEXT NOT NULL,
		output_stat TEXT NOT NULL DEFAULT '',
		backup_stat TEXT NOT NULL DEFAULT '',
		backup_state TEXT NOT NULL DEFAULT 'none',
		backup_bytes INTEGER NOT NULL DEFAULT 0,
		created_at TEXT NOT NULL,
		refreshed_at TEXT NOT NULL DEFAULT '',
		policy_snapshot TEXT NOT NULL DEFAULT '',
		check_version INTEGER NOT NULL DEFAULT 0,
		checks_json TEXT NOT NULL DEFAULT '',
		postchecked_at TEXT NOT NULL DEFAULT '',
		cleanup_intent_at TEXT NOT NULL DEFAULT '',
		deleted_at TEXT NOT NULL DEFAULT '',
		cleanup_code TEXT NOT NULL DEFAULT '',
		original_meta TEXT NOT NULL DEFAULT '',
		output_meta TEXT NOT NULL DEFAULT '',
		backup_meta TEXT NOT NULL DEFAULT '',
		plan_json TEXT NOT NULL DEFAULT '',
		work_job_id TEXT NOT NULL DEFAULT '',
		origin_relative_name TEXT NOT NULL DEFAULT '',
		origin_root_id TEXT NOT NULL DEFAULT ''
	)`,
	`CREATE TABLE IF NOT EXISTS events (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		job_id TEXT NOT NULL,
		actor_id TEXT NOT NULL DEFAULT '',
		stage TEXT NOT NULL DEFAULT '',
		code TEXT NOT NULL DEFAULT '',
		at TEXT NOT NULL,
		done INTEGER NOT NULL DEFAULT 0,
		total INTEGER NOT NULL DEFAULT 0
	)`,
	`CREATE TABLE IF NOT EXISTS requests (
		actor_id TEXT NOT NULL,
		request_id TEXT NOT NULL,
		kind TEXT NOT NULL,
		payload_hash TEXT NOT NULL,
		response_json TEXT NOT NULL,
		created_at TEXT NOT NULL,
		PRIMARY KEY(actor_id, request_id)
	)`,
}

func activeIndexSQL(table, name, column string) string {
	return fmt.Sprintf(`CREATE UNIQUE INDEX IF NOT EXISTS %s ON %s(%s) WHERE status IN (%s)`,
		name, table, column, activeStatusList())
}

func schemaStatements() []string {
	stmts := append([]string{}, repairSchema...)
	stmts = append(stmts,
		activeIndexSQL("jobs", "jobs_active_relative", "relative_name"),
		activeIndexSQL("jobs", "jobs_active_source", "source_key"),
		`CREATE INDEX IF NOT EXISTS jobs_batch ON jobs(batch_id, ordinal)`,
		`CREATE INDEX IF NOT EXISTS jobs_status ON jobs(status)`,
		`CREATE INDEX IF NOT EXISTS events_job ON events(job_id, id)`,
		`CREATE INDEX IF NOT EXISTS commits_phase ON commits(phase)`,
	)
	return stmts
}

// Store is the independent persistent repair database. A corrupt database is
// never quarantined/rebuilt or degraded to memory: open fails closed so the
// manager stops writes and asks for manual recovery (unlike the rebuildable
// 322 compatibility cache).
type Store struct {
	mu     sync.Mutex
	db     *sql.DB
	path   string
	closed bool
	unlock func()
}

// OpenStore opens <dataDir>/video-repair.sqlite3 with strict pragmas and a
// process instance lock. Any failure returns an error (store unavailable).
func OpenStore(dataDir string) (*Store, error) {
	if strings.TrimSpace(dataDir) == "" {
		return nil, failf(CodeStoreUnavailable, "未配置数据目录")
	}
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		return nil, failf(CodeStoreUnavailable, "无法创建数据目录")
	}
	unlock, err := acquireStoreLock(dataDir)
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "修复数据库已被其他进程占用")
	}
	path := filepath.Join(dataDir, repairDBFileName)
	if info, serr := os.Stat(path); errors.Is(serr, os.ErrNotExist) {
		f, cerr := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
		if cerr == nil {
			_ = f.Close()
		} else if !errors.Is(cerr, os.ErrExist) {
			unlock()
			return nil, failf(CodeStoreUnavailable, "无法创建修复数据库")
		}
	} else if serr != nil {
		unlock()
		return nil, failf(CodeStoreUnavailable, "无法读取修复数据库")
	} else if info.IsDir() {
		unlock()
		return nil, failf(CodeStoreUnavailable, "修复数据库路径是目录")
	}
	_ = os.Chmod(path, 0o600)
	dsn := "file:" + filepath.ToSlash(path) +
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=synchronous(FULL)&_pragma=foreign_keys(1)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		unlock()
		return nil, failf(CodeStoreUnavailable, "无法打开修复数据库")
	}
	db.SetMaxOpenConns(1)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := ensureRepairSchema(ctx, db); err != nil {
		_ = db.Close()
		unlock()
		return nil, failf(CodeStoreUnavailable, "修复数据库结构校验失败（需人工恢复）")
	}
	var check string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check(1)").Scan(&check); err != nil || check != "ok" {
		_ = db.Close()
		unlock()
		return nil, failf(CodeStoreUnavailable, "修复数据库损坏，已停止写入并需人工恢复")
	}
	st := &Store{db: db, path: path, unlock: unlock}
	if err := st.ensureSettingsRow(ctx); err != nil {
		_ = db.Close()
		unlock()
		return nil, failf(CodeStoreUnavailable, "无法初始化修复策略")
	}
	return st, nil
}

func ensureRepairSchema(ctx context.Context, db *sql.DB) error {
	for _, statement := range schemaStatements() {
		if _, err := db.ExecContext(ctx, statement); err != nil {
			return err
		}
	}
	var version int
	if err := db.QueryRowContext(ctx, "PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version > repairSchemaVersion {
		return failf(CodeStoreUnavailable, "修复数据库版本高于当前程序")
	}
	if version < repairSchemaVersion {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		// Old releases persisted 1 even when the administrator never set it.
		// Migrate once; an explicit single-thread choice after upgrade survives.
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET decode_threads=0, version=version+1 WHERE id=1 AND decode_threads=1`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `PRAGMA user_version=2`); err != nil {
			return err
		}
		return tx.Commit()
	}
	return nil
}

func (s *Store) ensureSettingsRow(ctx context.Context) error {
	var count int
	if err := s.db.QueryRowContext(ctx, "SELECT COUNT(1) FROM settings WHERE id=1").Scan(&count); err != nil {
		return err
	}
	if count > 0 {
		return nil
	}
	p := DefaultPolicy()
	_, err := s.db.ExecContext(ctx, `INSERT INTO settings(id, version, enabled, max_active, priority, decode_threads,
		io_mib_s, cpu_percent, rss_mib, reserve_gib, adaptive_yield, hardware_decode, hardware_encode,
		window_enabled, window_start, window_end, auto_delete_verified_backup, require_playback, updated_at, actor_id)
		VALUES(1,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.Version, boolToInt(p.Enabled), p.MaxActive, p.Priority, p.DecodeThreads,
		p.IOMiBS, p.CPUPercent, p.RSSMiB, p.ReserveGiB, boolToInt(p.AdaptiveYield),
		p.HardwareDecode, p.HardwareEncode, boolToInt(p.WindowEnabled), p.WindowStart, p.WindowEnd,
		boolToInt(p.AutoDeleteVerifiedBackup), boolToInt(p.RequirePlayback), nowUTC(), "")
	return err
}

func (s *Store) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	if s.db != nil {
		_ = s.db.Close()
		s.db = nil
	}
	if s.unlock != nil {
		s.unlock()
		s.unlock = nil
	}
}

func (s *Store) closedErr() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.db == nil {
		return failf(CodeStoreUnavailable, "修复数据库不可用")
	}
	return nil
}

func nowUTC() string { return time.Now().UTC().Format(time.RFC3339) }

func newID(prefix string) string {
	var buf [8]byte
	_, _ = rand.Read(buf[:])
	return prefix + "_" + hex.EncodeToString(buf[:])
}

func boolToInt(v bool) int {
	if v {
		return 1
	}
	return 0
}

// ---------------------------------------------------------------------------
// Policy + idempotent requests
// ---------------------------------------------------------------------------

func (s *Store) Policy() (Policy, error) {
	if err := s.closedErr(); err != nil {
		return Policy{}, err
	}
	row := s.db.QueryRow(`SELECT version, enabled, max_active, priority, decode_threads, io_mib_s, cpu_percent,
		rss_mib, reserve_gib, adaptive_yield, hardware_decode, hardware_encode, window_enabled, window_start,
		window_end, auto_delete_verified_backup, require_playback, updated_at FROM settings WHERE id=1`)
	var p Policy
	var enabled, adaptive, window, autoDelete, requirePlayback int
	err := row.Scan(&p.Version, &enabled, &p.MaxActive, &p.Priority, &p.DecodeThreads, &p.IOMiBS,
		&p.CPUPercent, &p.RSSMiB, &p.ReserveGiB, &adaptive, &p.HardwareDecode, &p.HardwareEncode,
		&window, &p.WindowStart, &p.WindowEnd, &autoDelete, &requirePlayback, &p.UpdatedAt)
	if err != nil {
		return Policy{}, failf(CodeStoreUnavailable, "读取修复策略失败")
	}
	p.Enabled = enabled == 1
	p.AdaptiveYield = adaptive == 1
	p.WindowEnabled = window == 1
	p.AutoDeleteVerifiedBackup = autoDelete == 1
	p.RequirePlayback = requirePlayback == 1
	return p, nil
}

// UpdatePolicyCAS saves the policy if the stored version matches expected.
func (s *Store) UpdatePolicyCAS(expectedVersion int64, p Policy, actorID string) error {
	if err := s.closedErr(); err != nil {
		return err
	}
	res, err := s.db.Exec(`UPDATE settings SET version=?, enabled=?, max_active=?, priority=?, decode_threads=?,
		io_mib_s=?, cpu_percent=?, rss_mib=?, reserve_gib=?, adaptive_yield=?, hardware_decode=?, hardware_encode=?,
		window_enabled=?, window_start=?, window_end=?, auto_delete_verified_backup=?, require_playback=?,
		updated_at=?, actor_id=? WHERE id=1 AND version=?`,
		p.Version, boolToInt(p.Enabled), p.MaxActive, p.Priority, p.DecodeThreads,
		p.IOMiBS, p.CPUPercent, p.RSSMiB, p.ReserveGiB, boolToInt(p.AdaptiveYield),
		p.HardwareDecode, p.HardwareEncode, boolToInt(p.WindowEnabled), p.WindowStart, p.WindowEnd,
		boolToInt(p.AutoDeleteVerifiedBackup), boolToInt(p.RequirePlayback), nowUTC(), actorID, expectedVersion)
	if err != nil {
		return failf(CodeStoreUnavailable, "保存修复策略失败")
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return failf(CodeConflict, "策略版本已变化，请刷新后重试")
	}
	return nil
}

type StoredRequest struct {
	Kind        string
	PayloadHash string
	Response    []byte
}

func (s *Store) FindRequest(actorID, requestID string) (*StoredRequest, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	if requestID == "" {
		return nil, nil
	}
	var out StoredRequest
	err := s.db.QueryRow(`SELECT kind, payload_hash, response_json FROM requests WHERE actor_id=? AND request_id=?`,
		actorID, requestID).Scan(&out.Kind, &out.PayloadHash, &out.Response)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "读取幂等记录失败")
	}
	return &out, nil
}

func (s *Store) SaveRequest(actorID, requestID, kind, payloadHash string, response any) error {
	if err := s.closedErr(); err != nil {
		return err
	}
	raw, err := json.Marshal(response)
	if err != nil {
		return failf(CodeInvalidRequest, "无法编码响应")
	}
	_, err = s.db.Exec(`INSERT INTO requests(actor_id, request_id, kind, payload_hash, response_json, created_at)
		VALUES(?,?,?,?,?,?)`, actorID, requestID, kind, payloadHash, string(raw), nowUTC())
	if err != nil && !strings.Contains(strings.ToLower(err.Error()), "unique") {
		return failf(CodeStoreUnavailable, "保存幂等记录失败")
	}
	return nil
}

// ---------------------------------------------------------------------------
// Jobs / batches / events
// ---------------------------------------------------------------------------

// JobRecord is the persistent job row (queue fields + internal media binding).
type JobRecord struct {
	ID               string `json:"id"`
	BatchID          string `json:"batch_id"`
	Ordinal          int    `json:"ordinal"`
	FilmID           string `json:"film_id"`
	SourceKey        string `json:"-"`
	RootID           string `json:"-"`
	RelativeName     string `json:"-"`
	SrcStat          string `json:"-"`
	FPSNum           int64  `json:"-"`
	FPSDen           int64  `json:"-"`
	Status           string `json:"status"`
	Stage            string `json:"stage"`
	StageDone        int64  `json:"stage_done"`
	StageTotal       int64  `json:"stage_total"`
	Attempt          int    `json:"attempt"`
	RetryOf          string `json:"retry_of,omitempty"`
	CancelRequested  bool   `json:"-"`
	ErrorCode        string `json:"code,omitempty"`
	ErrorDetail      string `json:"detail,omitempty"`
	Version          int64  `json:"version"`
	PlanJSON         string `json:"-"`
	ChecksJSON       string `json:"-"`
	CreatedAt        string `json:"created_at"`
	StartedAt        string `json:"started_at,omitempty"`
	UpdatedAt        string `json:"updated_at"`
	FinishedAt       string `json:"finished_at,omitempty"`
	AwaitingPlayback bool   `json:"awaiting_playback,omitempty"`
	Schedule         string `json:"-"`
	SeedActorID      string `json:"-"`
	PauseRequested   bool   `json:"-"`
}

// BatchRecord is the persistent batch row.
type BatchRecord struct {
	ID              string `json:"id"`
	ActorID         string `json:"-"`
	RequestID       string `json:"-"`
	PayloadHash     string `json:"-"`
	CreatedAt       string `json:"created_at"`
	OrderMode       string `json:"order_mode"`
	Schedule        string `json:"schedule"`
	Paused          bool   `json:"paused"`
	CancelRequested bool   `json:"cancel_requested"`
	PolicySnapshot  string `json:"-"`
	Version         int64  `json:"version"`
}

const jobColumns = `id, batch_id, ordinal, film_id, source_key, root_id, relative_name, src_stat, fps_num, fps_den,
	status, stage, stage_done, stage_total, attempt, retry_of, cancel_requested, error_code, error_detail,
	version, plan_json, checks_json, created_at, started_at, updated_at, finished_at, awaiting_playback, schedule, seed_actor_id, pause_requested`

const jobColumnsJ = `j.id, j.batch_id, j.ordinal, j.film_id, j.source_key, j.root_id, j.relative_name, j.src_stat, j.fps_num, j.fps_den,
	j.status, j.stage, j.stage_done, j.stage_total, j.attempt, j.retry_of, j.cancel_requested, j.error_code, j.error_detail,
	j.version, j.plan_json, j.checks_json, j.created_at, j.started_at, j.updated_at, j.finished_at, j.awaiting_playback, j.schedule, j.seed_actor_id, j.pause_requested`

type rowScanner interface{ Scan(dest ...any) error }

func scanJob(row rowScanner) (*JobRecord, error) {
	var j JobRecord
	var cancel, await, pause int
	err := row.Scan(&j.ID, &j.BatchID, &j.Ordinal, &j.FilmID, &j.SourceKey, &j.RootID, &j.RelativeName,
		&j.SrcStat, &j.FPSNum, &j.FPSDen, &j.Status, &j.Stage, &j.StageDone, &j.StageTotal, &j.Attempt,
		&j.RetryOf, &cancel, &j.ErrorCode, &j.ErrorDetail, &j.Version, &j.PlanJSON, &j.ChecksJSON,
		&j.CreatedAt, &j.StartedAt, &j.UpdatedAt, &j.FinishedAt, &await, &j.Schedule, &j.SeedActorID, &pause)
	if err != nil {
		return nil, err
	}
	j.CancelRequested = cancel == 1
	j.AwaitingPlayback = await == 1
	j.PauseRequested = pause == 1
	return &j, nil
}

func scanBatch(row rowScanner) (*BatchRecord, error) {
	var b BatchRecord
	var paused, cancel int
	err := row.Scan(&b.ID, &b.ActorID, &b.RequestID, &b.PayloadHash, &b.CreatedAt, &b.OrderMode,
		&b.Schedule, &paused, &cancel, &b.PolicySnapshot, &b.Version)
	if err != nil {
		return nil, err
	}
	b.Paused = paused == 1
	b.CancelRequested = cancel == 1
	return &b, nil
}

const batchColumns = `id, actor_id, request_id, payload_hash, created_at, order_mode, schedule, paused, cancel_requested, policy_snapshot, version`

func (s *Store) GetBatch(id string) (*BatchRecord, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	b, err := scanBatch(s.db.QueryRow(`SELECT `+batchColumns+` FROM batches WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, failf(CodeNotFound, "批次不存在")
	}
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "读取批次失败")
	}
	return b, nil
}

func (s *Store) GetJob(id string) (*JobRecord, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	j, err := scanJob(s.db.QueryRow(`SELECT `+jobColumns+` FROM jobs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, failf(CodeNotFound, "任务不存在")
	}
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "读取任务失败")
	}
	return j, nil
}

// CreateBatchAndJobs inserts the batch and its jobs in one transaction.
// Unique partial indexes reject concurrent active jobs on the same source or
// relative path (ACTIVE_JOB).
func (s *Store) CreateBatchAndJobs(batch *BatchRecord, jobs []*JobRecord) error {
	if err := s.closedErr(); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return failf(CodeStoreUnavailable, "无法开启事务")
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec(`INSERT INTO batches(`+batchColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		batch.ID, batch.ActorID, batch.RequestID, batch.PayloadHash, batch.CreatedAt, batch.OrderMode,
		batch.Schedule, boolToInt(batch.Paused), boolToInt(batch.CancelRequested), batch.PolicySnapshot, 1); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return failf(CodeActiveJob, "请求已存在或存在活动批次")
		}
		return failf(CodeStoreUnavailable, "创建批次失败")
	}
	stmt, err := tx.Prepare(`INSERT INTO jobs(` + jobColumns + `) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`)
	if err != nil {
		return failf(CodeStoreUnavailable, "准备任务写入失败")
	}
	defer stmt.Close()
	for _, j := range jobs {
		_, err := stmt.Exec(j.ID, j.BatchID, j.Ordinal, j.FilmID, j.SourceKey, j.RootID, j.RelativeName,
			j.SrcStat, j.FPSNum, j.FPSDen, j.Status, j.Stage, j.StageDone, j.StageTotal, j.Attempt,
			j.RetryOf, boolToInt(j.CancelRequested), j.ErrorCode, j.ErrorDetail, j.Version, j.PlanJSON,
			j.ChecksJSON, j.CreatedAt, j.StartedAt, j.UpdatedAt, j.FinishedAt, boolToInt(j.AwaitingPlayback),
			j.Schedule, j.SeedActorID, boolToInt(j.PauseRequested))
		if err != nil {
			if strings.Contains(strings.ToLower(err.Error()), "unique") {
				return failf(CodeActiveJob, "该视频已有进行中的修复任务")
			}
			return failf(CodeStoreUnavailable, "创建任务失败")
		}
	}
	if err := tx.Commit(); err != nil {
		return failf(CodeStoreUnavailable, "提交批次失败")
	}
	return nil
}

var jobMutableColumns = map[string]bool{
	"status": true, "stage": true, "stage_done": true, "stage_total": true, "attempt": true,
	"cancel_requested": true, "error_code": true, "error_detail": true, "plan_json": true,
	"checks_json": true, "started_at": true, "updated_at": true, "finished_at": true,
	"awaiting_playback": true, "fps_num": true, "fps_den": true, "root_id": true, "src_stat": true,
	"relative_name": true, "source_key": true, "pause_requested": true,
}

// UpdateJob updates whitelisted columns and bumps version atomically.
func (s *Store) UpdateJob(id string, fields map[string]any) (*JobRecord, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	if len(fields) == 0 {
		return s.GetJob(id)
	}
	sets := []string{"version = version + 1", "updated_at = ?"}
	args := []any{nowUTC()}
	for key, value := range fields {
		if !jobMutableColumns[key] {
			return nil, failf(CodeInvalidRequest, "不允许更新该字段")
		}
		sets = append(sets, key+" = ?")
		args = append(args, value)
	}
	args = append(args, id)
	res, err := s.db.Exec(`UPDATE jobs SET `+strings.Join(sets, ", ")+` WHERE id=?`, args...)
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "更新任务失败")
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, failf(CodeNotFound, "任务不存在")
	}
	return s.GetJob(id)
}

// UpdateJobCAS updates fields only when the current version matches.
func (s *Store) UpdateJobCAS(id string, expectedVersion int64, fields map[string]any) (*JobRecord, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	sets := []string{"version = version + 1", "updated_at = ?"}
	args := []any{nowUTC()}
	for key, value := range fields {
		if !jobMutableColumns[key] {
			return nil, failf(CodeInvalidRequest, "不允许更新该字段")
		}
		sets = append(sets, key+" = ?")
		args = append(args, value)
	}
	args = append(args, id, expectedVersion)
	res, err := s.db.Exec(`UPDATE jobs SET `+strings.Join(sets, ", ")+` WHERE id=? AND version=?`, args...)
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "更新任务失败")
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return nil, failf(CodeConflict, "任务状态已变化，请刷新后重试")
	}
	return s.GetJob(id)
}

// ListJobs returns jobs filtered by batch/status with simple cursor pagination.
func (s *Store) ListJobs(batchID, status, cursor string, limit int) ([]*JobRecord, string, error) {
	if err := s.closedErr(); err != nil {
		return nil, "", err
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	query := `SELECT ` + jobColumns + ` FROM jobs WHERE 1=1`
	var args []any
	if batchID != "" {
		query += ` AND batch_id=?`
		args = append(args, batchID)
	}
	if status != "" {
		query += ` AND status=?`
		args = append(args, status)
	}
	if cursor != "" {
		query += ` AND rowid > (SELECT rowid FROM jobs WHERE id=?)`
		args = append(args, cursor)
	}
	query += ` ORDER BY rowid ASC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, "", failf(CodeStoreUnavailable, "读取任务列表失败")
	}
	defer rows.Close()
	var out []*JobRecord
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, "", failf(CodeStoreUnavailable, "读取任务列表失败")
		}
		out = append(out, j)
	}
	next := ""
	if len(out) > limit {
		next = out[limit-1].ID
		out = out[:limit]
	}
	return out, next, nil
}

func (s *Store) ListBatches(limit int) ([]*BatchRecord, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	rows, err := s.db.Query(`SELECT `+batchColumns+` FROM batches ORDER BY rowid DESC LIMIT ?`, limit)
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "读取批次失败")
	}
	defer rows.Close()
	var out []*BatchRecord
	for rows.Next() {
		b, err := scanBatch(rows)
		if err != nil {
			return nil, failf(CodeStoreUnavailable, "读取批次失败")
		}
		out = append(out, b)
	}
	return out, nil
}

// FindBatchByRequest finds a batch created by the same idempotent request.
func (s *Store) FindBatchByRequest(actorID, requestID string) (*BatchRecord, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	b, err := scanBatch(s.db.QueryRow(`SELECT `+batchColumns+` FROM batches WHERE actor_id=? AND request_id=?`, actorID, requestID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return b, nil
}

// UpdateBatch updates pause/cancel flags.
func (s *Store) UpdateBatch(id string, paused, cancel *bool) error {
	if err := s.closedErr(); err != nil {
		return err
	}
	sets := []string{}
	args := []any{}
	if paused != nil {
		sets = append(sets, "paused=?")
		args = append(args, boolToInt(*paused))
	}
	if cancel != nil {
		sets = append(sets, "cancel_requested=?")
		args = append(args, boolToInt(*cancel))
	}
	if len(sets) == 0 {
		return nil
	}
	sets = append(sets, "version = version + 1")
	args = append(args, id)
	res, err := s.db.Exec(`UPDATE batches SET `+strings.Join(sets, ", ")+` WHERE id=?`, args...)
	if err != nil {
		return failf(CodeStoreUnavailable, "更新批次失败")
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return failf(CodeNotFound, "批次不存在")
	}
	return nil
}

// ClaimNextJob picks the next queued job in fair order (batch creation order,
// then ordinal) and CAS-marks it running. Paused batches and paused queue
// (max_active=0) are skipped by the caller.
func (s *Store) ClaimNextJob(now string) (*JobRecord, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "无法开启事务")
	}
	defer func() { _ = tx.Rollback() }()
	row := tx.QueryRow(`SELECT ` + jobColumnsJ + ` FROM jobs j
		LEFT JOIN batches b ON b.id = j.batch_id
		WHERE j.status='queued' AND j.cancel_requested=0
		  AND COALESCE(b.paused,0)=0 AND COALESCE(b.cancel_requested,0)=0
		  AND (j.schedule='now' OR j.schedule='')
		ORDER BY b.created_at ASC, j.ordinal ASC, j.rowid ASC LIMIT 1`)
	job, jerr := scanJob(row)
	if errors.Is(jerr, sql.ErrNoRows) {
		// Window-scheduled jobs may be claimed only when the manager says the
		// window is open; that claim uses ClaimNextWindowJob.
		return nil, nil
	}
	if jerr != nil {
		return nil, failf(CodeStoreUnavailable, "读取待执行任务失败")
	}
	if _, err := tx.Exec(`UPDATE jobs SET status='running', stage='preflight', started_at=?, updated_at=?, version=version+1 WHERE id=? AND status='queued'`,
		now, now, job.ID); err != nil {
		return nil, failf(CodeStoreUnavailable, "领取任务失败")
	}
	if err := tx.Commit(); err != nil {
		return nil, failf(CodeStoreUnavailable, "提交领取任务失败")
	}
	job.Status = "running"
	job.Stage = "preflight"
	job.StartedAt = now
	return job, nil
}

// ClaimNextWindowJob claims a job scheduled for the optional low-load window.
func (s *Store) ClaimNextWindowJob(now string) (*JobRecord, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "无法开启事务")
	}
	defer func() { _ = tx.Rollback() }()
	row := tx.QueryRow(`SELECT ` + jobColumnsJ + ` FROM jobs j
		LEFT JOIN batches b ON b.id = j.batch_id
		WHERE j.status='queued' AND j.cancel_requested=0 AND j.schedule='window'
		  AND COALESCE(b.paused,0)=0 AND COALESCE(b.cancel_requested,0)=0
		ORDER BY b.created_at ASC, j.ordinal ASC, j.rowid ASC LIMIT 1`)
	job, jerr := scanJob(row)
	if errors.Is(jerr, sql.ErrNoRows) {
		return nil, nil
	}
	if jerr != nil {
		return nil, failf(CodeStoreUnavailable, "读取待执行任务失败")
	}
	if _, err := tx.Exec(`UPDATE jobs SET status='running', stage='preflight', started_at=?, updated_at=?, version=version+1 WHERE id=? AND status='queued'`,
		now, now, job.ID); err != nil {
		return nil, failf(CodeStoreUnavailable, "领取任务失败")
	}
	if err := tx.Commit(); err != nil {
		return nil, failf(CodeStoreUnavailable, "提交领取任务失败")
	}
	job.Status = "running"
	job.Stage = "preflight"
	job.StartedAt = now
	return job, nil
}

// ListJobsByStatuses returns jobs in any of the given statuses (recovery/queue).
func (s *Store) ListJobsByStatuses(statuses ...string) ([]*JobRecord, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	if len(statuses) == 0 {
		return nil, nil
	}
	placeholders := make([]string, len(statuses))
	args := make([]any, len(statuses))
	for i, st := range statuses {
		placeholders[i] = "?"
		args[i] = st
	}
	rows, err := s.db.Query(`SELECT `+jobColumns+` FROM jobs WHERE status IN (`+strings.Join(placeholders, ",")+`) ORDER BY rowid ASC`, args...)
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "读取任务失败")
	}
	defer rows.Close()
	var out []*JobRecord
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			return nil, failf(CodeStoreUnavailable, "读取任务失败")
		}
		out = append(out, j)
	}
	return out, nil
}

// CountActiveJobs counts jobs currently occupying the execution slot.
func (s *Store) CountActiveJobs() (int, error) {
	if err := s.closedErr(); err != nil {
		return 0, err
	}
	var count int
	err := s.db.QueryRow(`SELECT COUNT(1) FROM jobs WHERE status IN ('running','verifying','backing_up','replacing','post_verifying','refreshing','cleaning','restoring')`).Scan(&count)
	if err != nil {
		return 0, failf(CodeStoreUnavailable, "统计活动任务失败")
	}
	return count, nil
}

// AddEvent records a path-free audit event (stage, enum code, counts).
func (s *Store) AddEvent(jobID, actorID, stage, code string, done, total int64) error {
	if err := s.closedErr(); err != nil {
		return err
	}
	_, err := s.db.Exec(`INSERT INTO events(job_id, actor_id, stage, code, at, done, total) VALUES(?,?,?,?,?,?,?)`,
		jobID, actorID, stage, code, nowUTC(), done, total)
	if err != nil {
		return failf(CodeStoreUnavailable, "写入任务事件失败")
	}
	return nil
}

// EventRecord is one safe job event.
type EventRecord struct {
	Stage string `json:"stage"`
	Code  string `json:"code,omitempty"`
	At    string `json:"at"`
	Done  int64  `json:"done,omitempty"`
	Total int64  `json:"total,omitempty"`
}

func (s *Store) ListEvents(jobID string, limit int) ([]EventRecord, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 50
	}
	rows, err := s.db.Query(`SELECT stage, code, at, done, total FROM events WHERE job_id=? ORDER BY id DESC LIMIT ?`, jobID, limit)
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "读取事件失败")
	}
	defer rows.Close()
	out := make([]EventRecord, 0, limit)
	for rows.Next() {
		var e EventRecord
		if err := rows.Scan(&e.Stage, &e.Code, &e.At, &e.Done, &e.Total); err != nil {
			return nil, failf(CodeStoreUnavailable, "读取事件失败")
		}
		out = append(out, e)
	}
	// Reverse to chronological order.
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, nil
}

// ---------------------------------------------------------------------------
// Commits (backup / replace / cleanup ledger)
// ---------------------------------------------------------------------------

// CommitRecord is the durable commit intent/evidence row (325 fields).
type CommitRecord struct {
	JobID           string
	Phase           string
	OriginalSHA256  string
	OutputSHA256    string
	OutputStat      string
	BackupStat      string
	BackupState     string
	BackupBytes     int64
	CreatedAt       string
	RefreshedAt     string
	PolicySnapshot  string
	CheckVersion    int
	ChecksJSON      string
	PostCheckedAt   string
	CleanupIntentAt string
	DeletedAt       string
	CleanupCode     string
	OriginalMeta    string
	OutputMeta      string
	BackupMeta      string
	PlanJSON        string
	WorkJobID       string
	OriginRelative  string
	OriginRootID    string
}

const commitColumns = `job_id, phase, original_sha256, output_sha256, output_stat, backup_stat, backup_state,
	backup_bytes, created_at, refreshed_at, policy_snapshot, check_version, checks_json, postchecked_at,
	cleanup_intent_at, deleted_at, cleanup_code, original_meta, output_meta, backup_meta, plan_json,
	work_job_id, origin_relative_name, origin_root_id`

func scanCommit(row rowScanner) (*CommitRecord, error) {
	c := &CommitRecord{}
	err := row.Scan(&c.JobID, &c.Phase, &c.OriginalSHA256, &c.OutputSHA256, &c.OutputStat, &c.BackupStat,
		&c.BackupState, &c.BackupBytes, &c.CreatedAt, &c.RefreshedAt, &c.PolicySnapshot, &c.CheckVersion,
		&c.ChecksJSON, &c.PostCheckedAt, &c.CleanupIntentAt, &c.DeletedAt, &c.CleanupCode,
		&c.OriginalMeta, &c.OutputMeta, &c.BackupMeta, &c.PlanJSON, &c.WorkJobID,
		&c.OriginRelative, &c.OriginRootID)
	if err != nil {
		return nil, err
	}
	return c, nil
}

// UpsertCommit inserts or replaces one commit row.
func (s *Store) UpsertCommit(c *CommitRecord) error {
	if err := s.closedErr(); err != nil {
		return err
	}
	if c.CreatedAt == "" {
		c.CreatedAt = nowUTC()
	}
	_, err := s.db.Exec(`INSERT INTO commits(`+commitColumns+`) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(job_id) DO UPDATE SET phase=excluded.phase, original_sha256=excluded.original_sha256,
			output_sha256=excluded.output_sha256, output_stat=excluded.output_stat, backup_stat=excluded.backup_stat,
			backup_state=excluded.backup_state, backup_bytes=excluded.backup_bytes, refreshed_at=excluded.refreshed_at,
			policy_snapshot=excluded.policy_snapshot, check_version=excluded.check_version, checks_json=excluded.checks_json,
			postchecked_at=excluded.postchecked_at, cleanup_intent_at=excluded.cleanup_intent_at,
			deleted_at=excluded.deleted_at, cleanup_code=excluded.cleanup_code, original_meta=excluded.original_meta,
			output_meta=excluded.output_meta, backup_meta=excluded.backup_meta, plan_json=excluded.plan_json,
			work_job_id=excluded.work_job_id, origin_relative_name=excluded.origin_relative_name,
			origin_root_id=excluded.origin_root_id`,
		c.JobID, c.Phase, c.OriginalSHA256, c.OutputSHA256, c.OutputStat, c.BackupStat, c.BackupState,
		c.BackupBytes, c.CreatedAt, c.RefreshedAt, c.PolicySnapshot, c.CheckVersion, c.ChecksJSON,
		c.PostCheckedAt, c.CleanupIntentAt, c.DeletedAt, c.CleanupCode, c.OriginalMeta, c.OutputMeta,
		c.BackupMeta, c.PlanJSON, c.WorkJobID, c.OriginRelative, c.OriginRootID)
	if err != nil {
		return failf(CodeStoreUnavailable, "保存提交记录失败")
	}
	return nil
}

// UpdateCommit updates whitelisted commit columns.
func (s *Store) UpdateCommit(jobID string, fields map[string]any) error {
	if err := s.closedErr(); err != nil {
		return err
	}
	allowed := map[string]bool{
		"phase": true, "original_sha256": true, "output_sha256": true, "output_stat": true,
		"backup_stat": true, "backup_state": true, "backup_bytes": true, "refreshed_at": true,
		"policy_snapshot": true, "check_version": true, "checks_json": true, "postchecked_at": true,
		"cleanup_intent_at": true, "deleted_at": true, "cleanup_code": true, "original_meta": true,
		"output_meta": true, "backup_meta": true, "plan_json": true, "work_job_id": true,
	}
	if len(fields) == 0 {
		return nil
	}
	sets := []string{}
	args := []any{}
	for key, value := range fields {
		if !allowed[key] {
			return failf(CodeInvalidRequest, "不允许更新该字段")
		}
		sets = append(sets, key+" = ?")
		args = append(args, value)
	}
	args = append(args, jobID)
	res, err := s.db.Exec(`UPDATE commits SET `+strings.Join(sets, ", ")+` WHERE job_id=?`, args...)
	if err != nil {
		return failf(CodeStoreUnavailable, "更新提交记录失败")
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return failf(CodeNotFound, "提交记录不存在")
	}
	return nil
}

// PreviousOriginalMeta returns the newest commits.original_meta JSON recorded
// for another commit of the same film, or "" when none exists. It lets a
// consecutive lossless repair carry the already-recorded original birth time
// forward instead of replacing it with the previous repair's new inode btime.
func (s *Store) PreviousOriginalMeta(filmID, excludeJobID string) string {
	if err := s.closedErr(); err != nil {
		return ""
	}
	filmID = strings.TrimSpace(filmID)
	if filmID == "" {
		return ""
	}
	var raw string
	err := s.db.QueryRow(`SELECT c.original_meta FROM commits c JOIN jobs j ON j.id=c.job_id
		WHERE j.film_id=? AND c.job_id<>? AND c.original_meta<>''
		ORDER BY c.created_at DESC, c.job_id DESC LIMIT 1`, filmID, excludeJobID).Scan(&raw)
	if err != nil {
		return ""
	}
	return raw
}

func (s *Store) GetCommit(jobID string) (*CommitRecord, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	c, err := scanCommit(s.db.QueryRow(`SELECT `+commitColumns+` FROM commits WHERE job_id=?`, jobID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "读取提交记录失败")
	}
	return c, nil
}

// ListCommitsByPhases returns commit rows needing recovery or cleanup audit.
func (s *Store) ListCommitsByPhases(phases ...string) ([]*CommitRecord, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	if len(phases) == 0 {
		return nil, nil
	}
	placeholders := make([]string, len(phases))
	args := make([]any, len(phases))
	for i, p := range phases {
		placeholders[i] = "?"
		args[i] = p
	}
	rows, err := s.db.Query(`SELECT `+commitColumns+` FROM commits WHERE phase IN (`+strings.Join(placeholders, ",")+`) ORDER BY created_at ASC`, args...)
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "读取提交记录失败")
	}
	defer rows.Close()
	var out []*CommitRecord
	for rows.Next() {
		c, err := scanCommit(rows)
		if err != nil {
			return nil, failf(CodeStoreUnavailable, "读取提交记录失败")
		}
		out = append(out, c)
	}
	return out, nil
}

// CommitRowsWithBackup returns commit rows referencing kept backups (retained bytes).
func (s *Store) CommitRowsWithBackup() ([]*CommitRecord, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT ` + commitColumns + ` FROM commits WHERE backup_state IN ('ready','cleanup_intent','cleanup_failed','cleanup_unknown','deleted') ORDER BY created_at ASC`)
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "读取备份记录失败")
	}
	defer rows.Close()
	var out []*CommitRecord
	for rows.Next() {
		c, err := scanCommit(rows)
		if err != nil {
			return nil, failf(CodeStoreUnavailable, "读取备份记录失败")
		}
		out = append(out, c)
	}
	return out, nil
}

// JobStatusCounts returns the number of jobs per status.
func (s *Store) JobStatusCounts() (map[string]int, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT status, COUNT(1) FROM jobs GROUP BY status`)
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "统计任务状态失败")
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return nil, failf(CodeStoreUnavailable, "统计任务状态失败")
		}
		out[status] = count
	}
	return out, nil
}

// JobStatusCountsByBatch returns per-status counts for one batch.
func (s *Store) JobStatusCountsByBatch(batchID string) (map[string]int, error) {
	if err := s.closedErr(); err != nil {
		return nil, err
	}
	rows, err := s.db.Query(`SELECT status, COUNT(1) FROM jobs WHERE batch_id=? GROUP BY status`, batchID)
	if err != nil {
		return nil, failf(CodeStoreUnavailable, "统计批次任务状态失败")
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var status string
		var count int
		if err := rows.Scan(&status, &count); err != nil {
			return nil, failf(CodeStoreUnavailable, "统计批次任务状态失败")
		}
		out[status] = count
	}
	return out, nil
}

// ClearOutcome is the bounded summary of one list-clear request. It never
// carries paths, film ids or backup locations.
type ClearOutcome struct {
	ClearedJobs    int `json:"cleared_jobs"`
	ClearedBatches int `json:"cleared_batches"`
	ClearedEvents  int `json:"cleared_events"`
	KeptActive     int `json:"kept_active"`
	KeptBackup     int `json:"kept_backup"`
	KeptOther      int `json:"kept_other"`
	RemainingJobs  int `json:"remaining_jobs"`
}

// clearableStatuses are the finished statuses whose list rows may be removed.
// Anything queued, paused, running or awaiting a decision/cleanup is excluded,
// and so are success_retained/rolled_back which always reference a backup.
var clearableStatuses = []string{"success", "failed", "skipped", "cancelled", "interrupted"}

// protectedCommitPredicate matches commit rows whose backup or recovery ledger
// must survive list cleanup: any retained/unknown backup state, or any phase
// that can still drive restore/cleanup, is preserved together with its job.
const protectedCommitPredicate = `c.backup_state NOT IN ('none','deleted')
	OR c.phase IN ('cleanup_intent','restore_intent','replace_intent','installed','post_verified','verified_installed','needs_attention')`

// ClearTerminalRecords removes list-only terminal job rows (and their events,
// non-protected commit rows and now-empty batches) in one transaction, with the
// guards re-evaluated inside the same transaction. It never writes or deletes
// files, backups, media or idempotency request rows, and it never removes jobs
// that are active, queued, unresolved, or referenced by a retained/recoverable
// backup ledger.
func (s *Store) ClearTerminalRecords() (ClearOutcome, error) {
	var out ClearOutcome
	if err := s.closedErr(); err != nil {
		return out, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return out, failf(CodeStoreUnavailable, "无法开启事务")
	}
	defer func() { _ = tx.Rollback() }()

	placeholders := make([]string, len(clearableStatuses))
	args := make([]any, len(clearableStatuses))
	for i, status := range clearableStatuses {
		placeholders[i] = "?"
		args[i] = status
	}
	statusList := strings.Join(placeholders, ",")
	candidateSQL := `SELECT j.id FROM jobs j
		WHERE j.status IN (` + statusList + `)
		  AND NOT EXISTS (SELECT 1 FROM commits c WHERE c.job_id = j.id AND (` + protectedCommitPredicate + `))`
	rows, err := tx.Query(candidateSQL, args...)
	if err != nil {
		return out, failf(CodeStoreUnavailable, "读取可清除任务失败")
	}
	var jobIDs []any
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return out, failf(CodeStoreUnavailable, "读取可清除任务失败")
		}
		jobIDs = append(jobIDs, id)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return out, failf(CodeStoreUnavailable, "读取可清除任务失败")
	}
	_ = rows.Close()

	if len(jobIDs) > 0 {
		in := strings.TrimSuffix(strings.Repeat("?,", len(jobIDs)), ",")
		// Foreign keys require commit rows to go before their jobs. Only
		// non-protected commit rows of candidate jobs are removed; jobs whose
		// commit still exists are never deleted (guards re-checked below).
		if _, cerr := tx.Exec(`DELETE FROM commits WHERE job_id IN (`+in+`)
			AND backup_state IN ('none','deleted')
			AND phase NOT IN ('cleanup_intent','restore_intent','replace_intent','installed','post_verified','verified_installed','needs_attention')`, jobIDs...); cerr != nil {
			return out, failf(CodeStoreUnavailable, "清除任务提交记录失败")
		}
		// Re-check the same status + backup guards on the DELETE itself so a
		// concurrent transition can never remove a live or backup-bound row.
		delSQL := `DELETE FROM jobs WHERE id IN (` + in + `)
			AND status IN (` + statusList + `)
			AND NOT EXISTS (SELECT 1 FROM commits c WHERE c.job_id = jobs.id AND (` + protectedCommitPredicate + `))`
		delArgs := append(append([]any{}, jobIDs...), args...)
		res, derr := tx.Exec(delSQL, delArgs...)
		if derr != nil {
			return out, failf(CodeStoreUnavailable, "清除任务记录失败")
		}
		cleared, _ := res.RowsAffected()
		out.ClearedJobs = int(cleared)
		if out.ClearedJobs > 0 {
			// Events have no foreign key; drop them with the cleared jobs.
			eventRes, eerr := tx.Exec(`DELETE FROM events WHERE job_id IN (`+in+`)`, jobIDs...)
			if eerr != nil {
				return out, failf(CodeStoreUnavailable, "清除任务事件失败")
			}
			if n, _ := eventRes.RowsAffected(); n > 0 {
				out.ClearedEvents = int(n)
			}
		}
	}

	batchRes, berr := tx.Exec(`DELETE FROM batches WHERE id NOT IN (SELECT DISTINCT batch_id FROM jobs)`)
	if berr != nil {
		return out, failf(CodeStoreUnavailable, "清除空批次失败")
	}
	if n, _ := batchRes.RowsAffected(); n > 0 {
		out.ClearedBatches = int(n)
	}

	if err := tx.QueryRow(`SELECT COUNT(1) FROM jobs`).Scan(&out.RemainingJobs); err != nil {
		return out, failf(CodeStoreUnavailable, "统计剩余任务失败")
	}
	if err := tx.QueryRow(`SELECT COUNT(1) FROM jobs j WHERE EXISTS (SELECT 1 FROM commits c WHERE c.job_id = j.id AND c.backup_state NOT IN ('none','deleted'))`).Scan(&out.KeptBackup); err != nil {
		return out, failf(CodeStoreUnavailable, "统计保留备份记录失败")
	}
	activeList := activeStatusList()
	if err := tx.QueryRow(`SELECT COUNT(1) FROM jobs j WHERE j.status IN (` + activeList + `)
		AND NOT EXISTS (SELECT 1 FROM commits c WHERE c.job_id = j.id AND c.backup_state NOT IN ('none','deleted'))`).Scan(&out.KeptActive); err != nil {
		return out, failf(CodeStoreUnavailable, "统计活动任务失败")
	}
	out.KeptOther = out.RemainingJobs - out.KeptBackup - out.KeptActive
	if out.KeptOther < 0 {
		out.KeptOther = 0
	}
	if err := tx.Commit(); err != nil {
		return ClearOutcome{}, failf(CodeStoreUnavailable, "提交清除结果失败")
	}
	return out, nil
}

// DBPath is internal (tests/diagnostics).
func (s *Store) DBPath() string { return s.path }
