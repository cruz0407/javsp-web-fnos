package txn

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// TransactionRecord is one transaction entry returned by Inspect. Successful
// records marshal as {journal,state,files}; unreadable journals marshal as
// {journal,error}, matching transaction_recovery.inspect.
type TransactionRecord struct {
	Journal string
	State   any
	Files   int
	Error   string
}

func (r TransactionRecord) MarshalJSON() ([]byte, error) {
	if r.Error != "" {
		return json.Marshal(struct {
			Journal string `json:"journal"`
			Error   string `json:"error"`
		}{Journal: r.Journal, Error: r.Error})
	}
	return json.Marshal(struct {
		Journal string `json:"journal"`
		State   any    `json:"state"`
		Files   int    `json:"files"`
	}{Journal: r.Journal, State: r.State, Files: r.Files})
}

// InspectResult is the JSON-compatible result of Inspect.
type InspectResult struct {
	Output       string              `json:"output"`
	Locked       bool                `json:"locked"`
	Transactions []TransactionRecord `json:"transactions"`
}

// Inspect mirrors transaction_recovery.inspect: resolve output, report whether
// .javsp-organize.lock exists, and summarize every .javsp-txn-*/journal.json
// in lexicographic order without mutating anything.
func Inspect(output string) (InspectResult, error) {
	resolved, err := resolvePath(output)
	if err != nil {
		return InspectResult{}, err
	}
	result := InspectResult{
		Output:       resolved,
		Locked:       pathExists(filepath.Join(resolved, OrganizeLockName)),
		Transactions: []TransactionRecord{},
	}
	folders, err := sortedTxnEntries(resolved)
	if err != nil {
		return result, err
	}
	for _, folder := range folders {
		journalPath := filepath.Join(folder, JournalFileName)
		raw, err := os.ReadFile(journalPath)
		if err != nil {
			result.Transactions = append(result.Transactions, TransactionRecord{
				Journal: journalPath,
				Error:   err.Error(),
			})
			continue
		}
		state, files, err := inspectJournalData(raw)
		if err != nil {
			result.Transactions = append(result.Transactions, TransactionRecord{
				Journal: journalPath,
				Error:   err.Error(),
			})
			continue
		}
		result.Transactions = append(result.Transactions, TransactionRecord{
			Journal: journalPath,
			State:   state,
			Files:   files,
		})
	}
	return result, nil
}

func inspectJournalData(raw []byte) (any, int, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var data map[string]any
	if err := dec.Decode(&data); err != nil {
		return nil, 0, err
	}
	if data == nil {
		return nil, 0, fmt.Errorf("invalid journal object")
	}
	state := data["state"]
	opsCount := 0
	if operations, ok := data["operations"]; ok && operations != nil {
		list, ok := operations.([]any)
		if !ok {
			return nil, 0, fmt.Errorf("operations is not a list")
		}
		opsCount = len(list)
	}
	return state, opsCount, nil
}

// RecoverResult is the JSON-compatible result of Recover.
type RecoverResult struct {
	Recovered int    `json:"recovered"`
	Output    string `json:"output"`
}

type recoveryPlan struct {
	folder  string
	journal *Journal
}

func parseOwnerPID(raw []byte) (*int64, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var owner any
	if err := dec.Decode(&owner); err != nil {
		return nil, err
	}
	object, ok := owner.(map[string]any)
	if !ok {
		return nil, nil
	}
	value, ok := object["pid"]
	if !ok {
		return nil, nil
	}
	number, ok := value.(json.Number)
	if !ok {
		return nil, nil
	}
	if parsed, err := strconv.ParseInt(string(number), 10, 64); err == nil {
		return &parsed, nil
	}
	floating, err := strconv.ParseFloat(string(number), 64)
	if err != nil || floating != math.Trunc(floating) {
		return nil, nil
	}
	parsed := int64(floating)
	return &parsed, nil
}

// Recover mirrors transaction_recovery.recover. confirmedStopped must be true;
// expectedPID, when non-nil, only recovers when the existing organizer lock is a
// regular file owned by that PID. A .javsp-recovery.lock O_EXCL guard prevents
// concurrent recovery. Every journal is validated before any filesystem writes.
func Recover(output string, confirmedStopped bool, expectedPID *int) (RecoverResult, error) {
	if !confirmedStopped {
		return RecoverResult{}, valueError("先停止对应 JavSP 工作进程，再明确确认恢复")
	}
	resolved, err := resolvePath(output)
	if err != nil {
		return RecoverResult{}, err
	}
	result := RecoverResult{Recovered: 0, Output: resolved}
	lock := filepath.Join(resolved, OrganizeLockName)
	if expectedPID != nil && !pathIsFile(lock) {
		return result, nil
	}
	guard := filepath.Join(resolved, RecoveryLockName)
	guardFile, err := os.OpenFile(guard, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		if errors.Is(err, fs.ErrExist) {
			return RecoverResult{}, recoveryError(err, "已有恢复操作或遗留恢复锁：%s", guard)
		}
		return RecoverResult{}, err
	}
	if err := guardFile.Close(); err != nil {
		return RecoverResult{}, err
	}
	defer func() { _ = unlinkMissingOK(guard) }()

	if expectedPID != nil {
		if pathIsSymlink(lock) {
			return result, nil
		}
		raw, err := os.ReadFile(lock)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return result, nil
			}
			return RecoverResult{}, err
		}
		ownerPID, err := parseOwnerPID(raw)
		if err != nil {
			return result, nil
		}
		if ownerPID == nil || *ownerPID != int64(*expectedPID) {
			return result, nil
		}
	}
	if !pathLexists(lock) {
		file, err := os.OpenFile(lock, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			return RecoverResult{}, err
		}
		if err := file.Close(); err != nil {
			return RecoverResult{}, err
		}
	}
	if pathIsSymlink(lock) {
		return RecoverResult{}, recoveryMessage("整理锁为符号链接，停止恢复")
	}
	folders, err := sortedTxnEntries(resolved)
	if err != nil {
		return RecoverResult{}, err
	}
	plans := make([]recoveryPlan, 0, len(folders))
	for _, folder := range folders {
		journal, err := loadAndValidateJournal(resolved, folder)
		if err != nil {
			return RecoverResult{}, recoveryError(err, "恢复日志校验失败：%v", err)
		}
		plans = append(plans, recoveryPlan{folder: folder, journal: journal})
	}
	var errorsList []string
	recovered := 0
	for _, plan := range plans {
		var current []string
		journal := plan.journal
		committed := journal.State == StateCommitted || journal.State == StateCommittedCleanupRequired
		if committed {
			for _, entry := range journal.Published {
				same, err := sameFile(entry.Path, entry.Staged)
				if err != nil {
					current = append(current, entry.Path+": "+err.Error())
					continue
				}
				if !same {
					current = append(current, entry.Path+": 已提交目标被替换或内容属性已变化")
					continue
				}
				cur, err := Signature(entry.Path)
				if err != nil {
					current = append(current, entry.Path+": "+err.Error())
					continue
				}
				if !signatureEqual(cur, entry.Signature) {
					current = append(current, entry.Path+": 已提交目标被替换或内容属性已变化")
				}
			}
			if len(current) == 0 {
				for _, op := range journal.Operations {
					if op.Kind != "video" || op.Hardlink || op.Same {
						continue
					}
					source := op.Source
					if _, err := os.Stat(source); err != nil {
						continue
					}
					cur, err := Signature(source)
					if err != nil {
						current = append(current, source+": "+err.Error())
						continue
					}
					if !signatureEqual(cur, op.Signature) {
						current = append(current, source+": 源文件被更改，保留原文件")
						continue
					}
					if err := unlinkStrict(source); err != nil {
						current = append(current, source+": "+err.Error())
					}
				}
			}
		} else {
			for i := len(journal.Published) - 1; i >= 0; i-- {
				entry := journal.Published[i]
				target := entry.Path
				if !pathExists(target) {
					continue
				}
				restored, err := recoveryBackupRestores(target, journal.Backups)
				if err != nil {
					current = append(current, target+": "+err.Error())
					continue
				}
				if restored {
					continue
				}
				same, err := sameFile(target, entry.Staged)
				if err != nil {
					current = append(current, target+": "+err.Error())
					continue
				}
				if !same {
					current = append(current, target+": 目标不是此事务发布的文件，未删除")
					continue
				}
				if err := unlinkStrict(target); err != nil {
					current = append(current, target+": "+err.Error())
				}
			}
			for i := len(journal.Backups) - 1; i >= 0; i-- {
				entry := journal.Backups[i]
				target := entry.Path
				backup := entry.Backup
				if !pathExists(backup) {
					if entry.Removed {
						current = append(current, fmt.Sprintf("%s <- %s: 原文件备份缺失", target, backup))
					}
					continue
				}
				cur, err := Signature(backup)
				if err != nil {
					current = append(current, fmt.Sprintf("%s <- %s: %v", target, backup, err))
					continue
				}
				if !signatureEqual(cur, entry.Signature) {
					current = append(current, fmt.Sprintf("%s <- %s: 原文件备份已变化", target, backup))
					continue
				}
				if pathExists(target) {
					same, err := sameFile(target, backup)
					if err != nil {
						current = append(current, fmt.Sprintf("%s <- %s: %v", target, backup, err))
						continue
					}
					if !same {
						current = append(current, fmt.Sprintf("%s <- %s: 旧文件恢复目标被占用", target, backup))
					}
					continue
				}
				if err := linkFile(backup, target); err != nil {
					current = append(current, fmt.Sprintf("%s <- %s: %v", target, backup, err))
				}
			}
		}
		for _, value := range journal.Partials {
			if err := unlinkMissingOK(value); err != nil {
				current = append(current, value+": "+err.Error())
			}
		}
		if len(current) > 0 {
			errorsList = append(errorsList, current...)
			continue
		}
		if err := os.RemoveAll(plan.folder); err != nil {
			return RecoverResult{}, err
		}
		recovered++
	}
	if len(errorsList) > 0 {
		return RecoverResult{}, recoveryMessage("恢复尚未完成，已保留备份和日志：" + strings.Join(errorsList, "；"))
	}
	if err := unlinkMissingOK(lock); err != nil {
		return RecoverResult{}, err
	}
	if err := syncDir(resolved); err != nil {
		return RecoverResult{}, err
	}
	result.Recovered = recovered
	return result, nil
}

func recoveryBackupRestores(target string, backups []Backup) (bool, error) {
	for _, entry := range backups {
		if entry.Path != target {
			continue
		}
		if !pathExists(entry.Backup) {
			continue
		}
		cur, err := Signature(entry.Backup)
		if err != nil {
			return false, err
		}
		if !signatureEqual(cur, entry.Signature) {
			continue
		}
		same, err := sameFile(target, entry.Backup)
		if err != nil {
			return false, err
		}
		if same {
			return true, nil
		}
	}
	return false, nil
}

func loadAndValidateJournal(output, folder string) (*Journal, error) {
	if pathIsSymlink(folder) {
		return nil, valueError("事务目录无效")
	}
	resolvedFolder, err := resolvePath(folder)
	if err != nil {
		return nil, err
	}
	if filepath.Clean(filepath.Dir(resolvedFolder)) != filepath.Clean(output) {
		return nil, valueError("事务目录无效")
	}
	raw, err := os.ReadFile(filepath.Join(folder, JournalFileName))
	if err != nil {
		return nil, err
	}
	journal, err := decodeJournal(raw)
	if err != nil {
		return nil, err
	}
	if journal.Version != JournalVersion {
		return nil, valueError("不匹配的恢复日志")
	}
	journalOutput, err := resolvePath(journal.Output)
	if err != nil {
		return nil, err
	}
	if journalOutput != output {
		return nil, valueError("不匹配的恢复日志")
	}
	validateTarget := func(value string) error {
		if pathIsSymlink(value) || !filepath.IsAbs(value) {
			return valueError("无效目标路径：%s", value)
		}
		resolved, err := resolvePath(value)
		if err != nil {
			return err
		}
		if !pathInside(output, resolved) || pathInside(folder, resolved) {
			return valueError("无效目标路径：%s", value)
		}
		return nil
	}
	validateInternal := func(value, prefix string) error {
		if pathIsSymlink(value) {
			return valueError("无效备份/暂存路径")
		}
		resolved, err := resolvePath(value)
		if err != nil {
			return err
		}
		if filepath.Clean(filepath.Dir(resolved)) != filepath.Clean(folder) {
			return valueError("无效备份/暂存路径")
		}
		name := filepath.Base(filepath.Clean(value))
		if name == "." || !strings.HasPrefix(name, prefix) {
			return valueError("无效备份/暂存路径")
		}
		return nil
	}
	for _, entry := range journal.Published {
		if err := validateTarget(entry.Path); err != nil {
			return nil, err
		}
		if err := validateInternal(entry.Staged, "publish-"); err != nil {
			return nil, err
		}
		if len(entry.Signature) != 4 {
			return nil, valueError("缺少已发布文件校验信息")
		}
	}
	for _, entry := range journal.Backups {
		if err := validateTarget(entry.Path); err != nil {
			return nil, err
		}
		if err := validateInternal(entry.Backup, "backup-"); err != nil {
			return nil, err
		}
	}
	for _, entry := range journal.Operations {
		if err := validateTarget(entry.Target); err != nil {
			return nil, err
		}
		if !filepath.IsAbs(entry.Source) || pathIsSymlink(entry.Source) {
			return nil, valueError("无效源路径")
		}
		if len(entry.Signature) != 4 {
			return nil, valueError("缺少源文件校验信息")
		}
		if entry.Staged != "" {
			if err := validateInternal(entry.Staged, "publish-"); err != nil {
				return nil, err
			}
		}
	}
	for _, value := range journal.Partials {
		if err := validateTarget(value); err != nil {
			return nil, err
		}
		name := filepath.Base(value)
		if !validPartialName(name) {
			return nil, valueError("无效图片下载暂存路径：%s", value)
		}
	}
	return journal, nil
}

func validPartialName(name string) bool {
	if !strings.HasPrefix(name, ImagePartialPrefix) || !strings.HasSuffix(name, ImagePartialSuffix) {
		return false
	}
	token := strings.TrimSuffix(strings.TrimPrefix(name, ImagePartialPrefix), ImagePartialSuffix)
	if name != ImagePartialPrefix+token+ImagePartialSuffix || len(token) != 32 {
		return false
	}
	for i := 0; i < len(token); i++ {
		c := token[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
