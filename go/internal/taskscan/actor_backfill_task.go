package taskscan

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/tasks"
)

// actorSidecarMarker is the frozen marker prefix of the one-shot actor sidecar.
const actorSidecarMarker = "JAVSP_WEB_ACTOR_TASK "

// actorSidecarScript mirrors the copy task sidecar for the #215 actor backfill.
// The Go port does not re-implement the crawler registry or the JavDB actor
// parser, so it runs javsp_web.actor_fetch in the shipped Python sidecar with
// the same worker environment as the scrape worker (preset sources, network,
// cookies, manual browser capability). The JSON request is passed on stdin
// (never argv, keeping proxy credentials out of process listings); the script
// prints one marker line with the JSON result.
const actorSidecarScript = `
import json
import sys

if hasattr(sys.stdout, "reconfigure"):
    sys.stdout.reconfigure(encoding="utf-8", errors="replace")

MARKER = "JAVSP_WEB_ACTOR_TASK "
request = json.loads(sys.stdin.buffer.read().decode("utf-8"))
result = {
    "ok": False, "error": "", "status": "", "error_type": "", "attempts": [],
    "source": "", "source_url": "", "source_version": {}, "actress": [],
}
try:
    from javsp_web import actor_fetch
    crawlers = request.get("crawlers")
    fetched = actor_fetch.fetch_actors(
        str(request.get("code") or ""),
        preset_id=str(request.get("preset_id") or "default"),
        network=request.get("network") or {},
        crawlers=[str(name) for name in crawlers] if crawlers is not None else None,
        manual=request.get("manual") or None,
    )
    result["actress"] = list(fetched.get("actress") or [])
    result["source"] = str(fetched.get("source") or "")
    result["source_url"] = str(fetched.get("source_url") or "")
    result["source_version"] = fetched.get("source_version") or {}
    result["attempts"] = list(fetched.get("attempts") or [])
    result["ok"] = True
except Exception as exc:
    result["error"] = str(exc) or type(exc).__name__
    result["status"] = str(getattr(exc, "status", "") or "")
    result["error_type"] = type(exc).__name__
    result["attempts"] = list(getattr(exc, "attempts", None) or [])
print(MARKER + json.dumps(result, ensure_ascii=False, default=str))
`

// actorFetched is the actor_fetch.fetch_actors result.
type actorFetched struct {
	Source        string
	SourceURL     string
	SourceVersion map[string]any
	Actress       []string
	Attempts      []map[string]any
}

// actorChainError mirrors actor_fetch.ActorFetchError: a safe user-facing
// message plus the source chain's attempt rows.
type actorChainError struct {
	message  string
	status   string
	attempts []map[string]any
}

func (e *actorChainError) Error() string { return e.message }

// runActorBackfillTask mirrors the #215 smart-scrape child: fetch actress names
// for one otherwise complete film whose NFO has no <actor> tag, then write only
// the actor metadata. It never rescrapes other fields, renames/moves files or
// queues unrelated tasks. Registered as the "actor_backfill" Manager handler.
func (s *Service) runActorBackfillTask(ctx context.Context, m *tasks.Manager, task tasks.Task) (retErr error) {
	taskID := task.ID()
	logs := tasks.ToStrings(task["log_tail"])
	event := func(stage string, payload *pyjson.OrderedMap) {
		entry := pyjson.NewOrderedMap().Set("stage", stage)
		for _, key := range payload.Keys() {
			if value, ok := payload.Get(key); ok {
				entry.Set(key, value)
			}
		}
		logs = appendProgressEvent(logs, entry)
	}
	if deleted, cancelled := s.taskGone(ctx, taskID); deleted || cancelled {
		if cancelled {
			task["status"] = tasks.TaskCancelled
			task["error"] = nil
			task["finished_at"] = tasks.NowISO()
		}
		return nil
	}
	task["status"] = tasks.TaskRunning
	task["started_at"] = tasks.NowISO()
	if err := s.persistHandlerTask(ctx, task); err != nil {
		return err
	}
	// 257: run the missing preview as this task's internal parallel step and
	// join it before persisting the terminal status.
	var previewStep *taskPreviewStep
	if task.Bool("preview_gap") {
		previewStep = s.startTaskPreviewStep(task)
	}
	enabled, timeout := s.taskNetworkOptions(task)
	manual, scopeRegistered := s.manualBrowserCapability(m, task, taskID, enabled, timeout)
	defer func() {
		if scopeRegistered && s.deps.ManualScopes != nil {
			_ = s.deps.ManualScopes.CloseScope(taskID)
		}
		logs = s.joinTaskPreviewStep(task, previewStep, logs)
		if err := s.finishHandlerTask(ctx, m, task, logs); err != nil && retErr == nil {
			retErr = err
		}
		if task.Status() == tasks.TaskSucceeded {
			s.notifyFnos(task)
		}
	}()

	recordOutcome := func(status, reason, source string, count, updated int) {
		out := map[string]any{"status": status}
		if reason != "" {
			out["reason"] = reason
		}
		if source != "" {
			out["source"] = source
		}
		if status == "filled" {
			out["actress_count"] = count
			out["records_updated"] = updated
		}
		task["actor_backfill"] = out
	}
	skipped := func(reason string) error {
		event("actor_backfill", pyjson.NewOrderedMap().Set("status", "skipped").Set("reason", reason))
		logs = append(logs, reason)
		recordOutcome("skipped", reason, "", 0, 0)
		task["status"] = tasks.TaskSucceeded
		task["error"] = nil
		task["finished_at"] = tasks.NowISO()
		return nil
	}
	failed := func(message string, attempts []map[string]any) error {
		event("actor_backfill", pyjson.NewOrderedMap().
			Set("status", "failed").Set("error", message).Set("attempts", attemptRowsPayload(attempts)))
		logs = appendCopyAttemptLogs(logs, attempts)
		logs = append(logs, message)
		recordOutcome("failed", message, "", 0, 0)
		task["status"] = tasks.TaskFailed
		task["error"] = message
		task["finished_at"] = tasks.NowISO()
		return nil
	}
	cancelled := func() error {
		task["status"] = tasks.TaskCancelled
		task["error"] = nil
		task["finished_at"] = tasks.NowISO()
		return nil
	}

	fileName := strings.TrimSpace(task.String("file_name"))
	paths := tasks.ToStrings(task["input_files"])
	if len(paths) == 0 {
		if dir := strings.TrimSpace(task.String("input_directory")); dir != "" {
			paths = []string{dir}
		}
	}
	if fileName == "" && len(paths) > 0 {
		fileName = filepath.Base(filepath.Clean(paths[0]))
	}
	video := ""
	if len(paths) > 0 {
		video = paths[0]
	}
	code := tasks.CopyCodeFor(task.String("dvdid"), fileName)
	if code == "" {
		code = strings.TrimSpace(task.String("dvdid"))
	}
	nfoPath := strings.TrimSpace(task.String("nfo_file"))
	if code == "" || nfoPath == "" {
		return failed("任务缺少影片标识或 NFO 路径，未补录演员", nil)
	}
	// Write-time identity re-check: the NFO must still carry this film's own
	// identifier. A missing, unparsable or conflicting NFO is never overwritten.
	if _, statErr := os.Stat(nfoPath); statErr != nil {
		return failed("NFO 已不存在，未补录演员", nil)
	}
	actors, matched := tasks.NFOActorsFor(nfoPath, code)
	if !matched {
		return failed("NFO 与任务影片标识不一致或无法解析，未补录演员", nil)
	}
	if len(actors) > 0 {
		return skipped("NFO 已有演员，跳过补录")
	}
	// Manual override (including a deliberate clear) on any record of this film
	// is never overwritten. For "already has actors" the check follows the same
	// target record the film detail actually shows: the task's library_id
	// record when it exists, otherwise the library display representative of
	// the matched records. Other matched records (old task rows, auxiliary
	// backfill/copy rows, stale duplicates) must not block the backfill, and a
	// blank/whitespace-only actress list is not "actors".
	records, recErr := s.store.CatalogRecordsForVideo(ctx, video, task.String("library_id"))
	if recErr != nil {
		return failed("读取影片记录失败，未补录演员", nil)
	}
	for _, record := range records {
		if override := tasks.MapValue(record["metadata_override"]); override != nil {
			if _, ok := override["actress"]; ok {
				return skipped("人工演员覆盖已保护（含主动清空），未补录")
			}
		}
	}
	if target := actorBackfillTargetRecord(records, task.String("library_id")); target != nil {
		if progress := tasks.MapValue(target["progress"]); progress != nil {
			if metadata := tasks.MapValue(progress["metadata"]); metadata != nil {
				if len(tasks.CleanActorNames(metadata["actress"])) > 0 {
					return skipped("影片资料已有演员，跳过补录")
				}
			}
		}
	}
	if s.handlerCancelled(ctx, taskID) {
		return cancelled()
	}

	fetched, fetchErr := s.fetchTaskActors(ctx, m, task, code, manual, enabled, timeout)
	if s.handlerCancelled(ctx, taskID) {
		return cancelled()
	}
	if fetchErr != nil {
		var chainErr *actorChainError
		if errors.As(fetchErr, &chainErr) {
			return failed(chainErr.message, chainErr.attempts)
		}
		logs = append(logs, "补录演员失败，请查看服务日志："+fetchErr.Error())
		return failed("补录演员失败，请查看服务日志", nil)
	}
	logs = appendCopyAttemptLogs(logs, fetched.Attempts)
	names := tasks.CleanActorNames(tasks.ActorNamesAny(fetched.Actress))
	if len(names) == 0 {
		return failed("来源返回的详情没有演员，未补录演员", fetched.Attempts)
	}
	// Pre-write re-check: a concurrent edit between fetch and write wins. The
	// NFO is re-read so a manual edit or another task's write is never clobbered.
	currentActors, stillMatched := tasks.NFOActorsFor(nfoPath, code)
	if !stillMatched {
		return failed("NFO 在补录期间发生变化，未写入演员", fetched.Attempts)
	}
	if len(currentActors) > 0 {
		return skipped("NFO 已有演员（并发写入），跳过补录")
	}
	actorsAny := make([]any, len(names))
	for i, name := range names {
		actorsAny[i] = name
	}
	writeNfoPath, nfoError := s.artwork.WriteTaskActorsNFO(map[string]any(task), actorsAny)
	if nfoError != "" {
		return failed("演员已获取，但 NFO 写入失败："+nfoError, fetched.Attempts)
	}
	ids := make([]string, 0, len(records)+1)
	if libraryID := strings.TrimSpace(task.String("library_id")); libraryID != "" {
		ids = append(ids, libraryID)
	}
	for _, record := range records {
		if id := record.ID(); id != "" {
			ids = append(ids, id)
		}
	}
	updated, patchErr := s.store.PatchFilmActors(ctx, tasks.UniqueStrings(ids), names)
	if patchErr != nil {
		logs = append(logs, "演员已写入 NFO，但影片库记录更新失败")
	} else if len(updated) == 0 {
		logs = append(logs, "演员已写入 NFO，未找到可更新的影片库记录")
	}
	source := fetched.Source
	if source == "" {
		source = "actor"
	}
	title := strings.TrimSpace(task.String("title"))
	event("metadata", pyjson.NewOrderedMap().
		Set("dvdid", code).Set("title", title).Set("actress", actorsAny))
	event("actor_backfill", pyjson.NewOrderedMap().
		Set("status", "filled").Set("source", source).
		Set("source_url", fetched.SourceURL).
		Set("actress_count", len(names)).
		Set("source_version", valueOrEmptyMap(fetched.SourceVersion)).
		Set("attempts", attemptRowsPayload(fetched.Attempts)))
	logs = append(logs, "已补录 "+source+" 演员 "+strconv.Itoa(len(names))+" 位并写入 NFO："+writeNfoPath)
	recordOutcome("filled", "", source, len(names), len(updated))
	task["status"] = tasks.TaskSucceeded
	task["error"] = nil
	task["finished_at"] = tasks.NowISO()
	task["nfo_path"] = writeNfoPath
	return nil
}

// actorDisplayAuxiliaryTypes mirrors httpsrv.auxiliaryTaskTypes: auxiliary
// child tasks are never the film card's display record while a film record
// exists.
var actorDisplayAuxiliaryTypes = map[string]bool{
	"copy": true, "preview": true, "artwork_repair": true, "actor_backfill": true,
}

// actorBackfillTargetRecord picks the record whose metadata the film detail
// actually shows: the gap plan's library_id record when present, otherwise the
// record that library grouping (localCollection) selects as the film card
// representative (non-auxiliary, non-indexed, succeeded, newest created_at,
// then id). Older matched task rows and auxiliary task rows are not the target
// and must not decide the "already has actors" skip.
func actorBackfillTargetRecord(records []tasks.Task, libraryID string) tasks.Task {
	libraryID = strings.TrimSpace(libraryID)
	if libraryID != "" {
		for _, record := range records {
			if record != nil && record.ID() == libraryID {
				return record
			}
		}
	}
	var best tasks.Task
	for _, record := range records {
		if record == nil {
			continue
		}
		if best == nil || actorDisplayRecordOutranks(record, best) {
			best = record
		}
	}
	return best
}

func actorDisplayRecordOutranks(candidate, current tasks.Task) bool {
	candidateAux := !actorDisplayAuxiliaryTypes[candidate.String("task_type")]
	currentAux := !actorDisplayAuxiliaryTypes[current.String("task_type")]
	if candidateAux != currentAux {
		return candidateAux
	}
	candidateIndexed := !strings.HasPrefix(candidate.ID(), "indexed-")
	currentIndexed := !strings.HasPrefix(current.ID(), "indexed-")
	if candidateIndexed != currentIndexed {
		return candidateIndexed
	}
	candidateSucceeded := candidate.Status() == tasks.TaskSucceeded
	currentSucceeded := current.Status() == tasks.TaskSucceeded
	if candidateSucceeded != currentSucceeded {
		return candidateSucceeded
	}
	candidateCreated := candidate.String("created_at")
	currentCreated := current.String("created_at")
	if candidateCreated != currentCreated {
		return candidateCreated > currentCreated
	}
	return candidate.ID() > current.ID()
}

// fetchTaskActors runs the one-shot Python actor sidecar and decodes its result.
func (s *Service) fetchTaskActors(ctx context.Context, m *tasks.Manager, task tasks.Task, code string,
	manual map[string]string, enabled bool, timeout int) (actorFetched, error) {
	presetID := strings.TrimSpace(task.String("preset_id"))
	if presetID == "" {
		presetID = "default"
	}
	network := tasks.MapValue(task["network"])
	if network == nil {
		network = map[string]any{}
	}
	var manualValue any
	if manual != nil {
		manualValue = manual
	}
	var crawlersValue any
	if raw, ok := task["actor_crawlers"]; ok && raw != nil {
		names := tasks.ToStrings(raw)
		list := make([]any, len(names))
		for i, name := range names {
			list[i] = name
		}
		crawlersValue = list
	}
	request := pyjson.NewOrderedMap().
		Set("code", code).
		Set("preset_id", presetID).
		Set("network", network).
		Set("crawlers", crawlersValue).
		Set("manual", manualValue)
	encoded, err := tasks.DumpJSON(request)
	if err != nil {
		return actorFetched{}, &actorChainError{message: err.Error()}
	}
	runCtx, cancel := context.WithTimeout(ctx, copySidecarTimeout(network, enabled, timeout))
	defer cancel()
	output, runErr := s.actorSidecar(runCtx, encoded, s.handlerEnv(m, task))
	output = strings.ToValidUTF8(output, "\uFFFD")
	if runCtx.Err() == context.DeadlineExceeded {
		return actorFetched{}, &actorChainError{message: "补录演员超时，未写入演员"}
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			return actorFetched{}, &actorChainError{message: "补录演员失败，请查看服务日志"}
		}
	}
	resultLine := ""
	for _, line := range reverseLines(output) {
		if strings.HasPrefix(line, actorSidecarMarker) {
			resultLine = line
			break
		}
	}
	if resultLine == "" {
		return actorFetched{}, &actorChainError{message: "补录演员未返回结果，未写入演员"}
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(resultLine, actorSidecarMarker)), &parsed); err != nil {
		return actorFetched{}, &actorChainError{message: "补录演员返回结果无法解析，未写入演员"}
	}
	attempts := toAttemptRows(parsed["attempts"])
	if ok, _ := parsed["ok"].(bool); !ok {
		message := strings.TrimSpace(textOf(parsed["error"]))
		if message == "" {
			message = "补录演员失败，未写入演员"
		}
		status := strings.TrimSpace(textOf(parsed["status"]))
		return actorFetched{}, &actorChainError{message: message, status: status, attempts: attempts}
	}
	return actorFetched{
		Source:        strings.TrimSpace(textOf(parsed["source"])),
		SourceURL:     strings.TrimSpace(textOf(parsed["source_url"])),
		SourceVersion: tasks.MapValue(parsed["source_version"]),
		Actress:       tasks.ToStrings(parsed["actress"]),
		Attempts:      attempts,
	}, nil
}

// actorSidecarRunner runs the one-shot Python actor sidecar and returns its
// combined output. New installs execActorSidecar; tests replace it to drive the
// handler without a Python interpreter.
type actorSidecarRunner func(ctx context.Context, payload string, env []string) (string, error)

// execActorSidecar runs python -c <actorSidecarScript> in the vendor directory
// with the worker environment (same shape as the copy sidecar). The request
// payload is passed on stdin, never in argv.
func (s *Service) execActorSidecar(ctx context.Context, payload string, env []string) (string, error) {
	cmd := sidecarCommand(ctx, s.pythonBin, actorSidecarScript, payload, env)
	cmd.Dir = s.deps.VendorDir
	outputBytes, err := cmd.CombinedOutput()
	return string(outputBytes), err
}
