package taskscan

import (
	"context"
	"encoding/json"
	"errors"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/artwork"
	"javsp-go/internal/contracts"
	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/tasks"
)

// copySidecarMarker is the frozen marker prefix of the one-shot copy sidecar.
const copySidecarMarker = "JAVSP_WEB_COPY_TASK "

// copySidecarScript mirrors the two Python calls _run_copy_task makes in
// process: movie_copy.fetch_copy (the DMM/FANZA + jav321 + copy-crawler chain)
// and copy_translate.translate_values_with_engines. The Go port does not
// re-implement the crawler registry or the DMM GraphQL reader, so the handler
// runs them in the shipped Python sidecar exactly like the scrape worker runs
// the vendor crawlers. The JSON request is passed on stdin (never argv, so
// network proxy credentials and translation keys stay out of process listings);
// the script prints one marker line with the JSON result.
const copySidecarScript = `
import json
import sys

if hasattr(sys.stdout, "reconfigure"):
    sys.stdout.reconfigure(encoding="utf-8", errors="replace")

MARKER = "JAVSP_WEB_COPY_TASK "
request = json.loads(sys.stdin.buffer.read().decode("utf-8"))
result = {
    "ok": False, "error": "", "error_kind": "", "error_type": "", "attempts": [],
    "source": "", "source_url": "", "source_version": {}, "plot": "",
    "translated_plot": "", "translation_error": "", "translation_engine": "",
}
try:
    from javsp_web import copy_translate, movie_copy
    code = str(request.get("code") or "")
    crawlers = request.get("crawlers")
    fetched = movie_copy.fetch_copy(
        code,
        preset_id=str(request.get("preset_id") or "default"),
        network=request.get("network") or {},
        crawlers=[str(name) for name in crawlers] if crawlers is not None else None,
        manual=request.get("manual") or None,
    )
    result["attempts"] = list(getattr(fetched, "attempts", None) or [])
    original = fetched.get("original") if isinstance(fetched, dict) else None
    original = original if isinstance(original, dict) else {}
    result["source"] = str(fetched.get("source") or "dmm")
    result["source_url"] = str(fetched.get("source_url") or "")
    result["source_version"] = fetched.get("source_version") or {}
    result["plot"] = str(original.get("plot") or "")
    result["ok"] = True
    if request.get("translate"):
        translated, error, used = copy_translate.translate_values_with_engines(
            code, [], {"plot": result["plot"].strip()}, request.get("engines") or [])
        result["translation_error"] = str(error or "")
        result["translation_engine"] = str(used or "")
        if isinstance(translated, dict) and translated.get("plot"):
            result["translated_plot"] = str(translated["plot"])
except Exception as exc:
    result["error"] = str(exc) or type(exc).__name__
    result["attempts"] = list(getattr(exc, "attempts", None) or [])
    result["error_type"] = type(exc).__name__
    result["error_kind"] = "copy" if type(exc).__name__ == "CopyError" else "unexpected"
print(MARKER + json.dumps(result, ensure_ascii=False, default=str))
`

// copyFetched is the movie_copy.fetch_copy result plus the optional
// translation outcome.
type copyFetched struct {
	Source            string
	SourceURL         string
	SourceVersion     map[string]any
	OriginalPlot      string
	Attempts          []map[string]any
	TranslatedPlot    string
	TranslationError  string
	TranslationEngine string
}

// copyChainError mirrors movie_copy.CopyError: a safe user-facing message plus
// the copy chain's attempt rows.
type copyChainError struct {
	message  string
	attempts []map[string]any
}

func (e *copyChainError) Error() string { return e.message }

// copyGenericError mirrors any non-CopyError exception: the handler reports
// the frozen generic message and logs the Python type name.
type copyGenericError struct {
	message  string
	typeName string
}

func (e *copyGenericError) Error() string { return e.message }

// runCopyTask mirrors tasks._run_copy_task: fetch and write only the plot for
// an existing NFO. Registered as the "copy" Manager handler.
func (s *Service) runCopyTask(ctx context.Context, m *tasks.Manager, task tasks.Task) (retErr error) {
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

	// tasks._cancelled_tasks / _deleted_tasks gate: these branches return
	// before the try/finally, so no preview queue, progress or persist runs.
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

	// 257: the missing preview is an internal step of this copy task, started
	// only now that this film's task is actually running (queued films never
	// pre-extract) and joined before the terminal status is persisted.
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

	fileName := strings.TrimSpace(task.String("file_name"))
	if fileName == "" {
		paths := tasks.ToStrings(task["input_files"])
		if len(paths) == 0 {
			paths = []string{task.String("input_directory")}
		}
		fileName = filepath.Base(filepath.Clean(paths[0]))
	}
	// failChain / failUnexpected mirror the two except branches: they append
	// to the captured log slice, so the deferred finally writes them.
	failChain := func(err *copyChainError) error {
		logs = appendCopyAttemptLogs(logs, err.attempts)
		summary := artwork.SummarizeCopyAttempts(err.attempts)
		event("copy", pyjson.NewOrderedMap().
			Set("status", "failed").
			Set("error", err.Error()).
			Set("attempts", attemptRowsPayload(err.attempts)).
			Set("attempt_summary", summary))
		logs = append(logs, "补抓简介失败："+err.Error())
		task["status"] = tasks.TaskFailed
		task["error"] = err.Error()
		task["finished_at"] = tasks.NowISO()
		task["copy_attempt_summary"] = orderedToPlain(summary)
		return nil
	}
	failUnexpected := func(typeName string) error {
		message := "补抓简介失败，请查看服务日志"
		event("copy", pyjson.NewOrderedMap().Set("status", "failed").Set("error", message))
		logs = append(logs, message+"："+typeName)
		task["status"] = tasks.TaskFailed
		task["error"] = message
		task["finished_at"] = tasks.NowISO()
		return nil
	}
	code := tasks.CopyCodeFor(task.String("dvdid"), fileName)
	if code == "" {
		return failUnexpected("ValueError")
	}
	storedCode := strings.TrimSpace(task.String("dvdid"))
	manualEntry := s.artwork.ManualCopyEntry(code)
	if len(manualEntry) == 0 && storedCode != "" && storedCode != code {
		manualEntry = s.artwork.ManualCopyEntry(storedCode)
	}
	if strings.TrimSpace(textOf(manualEntry["plot"])) != "" {
		event("copy", pyjson.NewOrderedMap().Set("status", "skipped").Set("error", "人工简介已保护，未覆盖。"))
		logs = append(logs, "人工简介已保护，未补抓简介")
		task["status"] = tasks.TaskSucceeded
		task["error"] = nil
		task["finished_at"] = tasks.NowISO()
		return nil
	}

	fetched, fetchErr := s.fetchTaskCopy(ctx, m, task, code, manual)
	if s.handlerCancelled(ctx, taskID) {
		task["status"] = tasks.TaskCancelled
		task["error"] = nil
		task["finished_at"] = tasks.NowISO()
		return nil
	}
	if fetchErr != nil {
		var chainErr *copyChainError
		if errors.As(fetchErr, &chainErr) {
			return failChain(chainErr)
		}
		typeName := "Exception"
		var genericErr *copyGenericError
		if errors.As(fetchErr, &genericErr) && genericErr.typeName != "" {
			typeName = genericErr.typeName
		}
		return failUnexpected(typeName)
	}
	logs = appendCopyAttemptLogs(logs, fetched.Attempts)
	original := strings.TrimSpace(fetched.OriginalPlot)
	if original == "" {
		// raise movie_copy.CopyError(movie_copy.MISSING_PLOT): the bare error
		// carries no attempt rows, so the failed branch summarises none.
		return failChain(&copyChainError{message: copyMissingPlotText})
	}
	plot, copyStatus, copyError, used := original, "success", "", ""
	if task.Bool("copywriting_translate") {
		if strings.TrimSpace(fetched.TranslatedPlot) != "" {
			plot, copyStatus = strings.TrimSpace(fetched.TranslatedPlot), "translated"
			copyError, used = fetched.TranslationError, fetched.TranslationEngine
		} else {
			copyStatus = "translation_failed"
			copyError, used = fetched.TranslationError, fetched.TranslationEngine
		}
	}
	nfoPath, nfoError := s.artwork.WriteTaskCopyNFO(map[string]any(task), map[string]string{"plot": plot, "originalplot": original}, code)
	if nfoError != "" {
		message := "简介已抓取，但 NFO 写入失败：" + nfoError
		event("copy", pyjson.NewOrderedMap().Set("status", "failed").Set("error", message))
		logs = append(logs, message)
		task["status"] = tasks.TaskFailed
		task["error"] = message
		task["finished_at"] = tasks.NowISO()
		return nil
	}
	source := fetched.Source
	if source == "" {
		source = "dmm"
	}
	sourceVersion := fetched.SourceVersion
	if sourceVersion == nil {
		sourceVersion = map[string]any{}
	}
	summary := artwork.SummarizeCopyAttempts(fetched.Attempts)
	event("copy", pyjson.NewOrderedMap().
		Set("status", copyStatus).
		Set("source", source).
		Set("source_url", fetched.SourceURL).
		Set("plot", original).
		Set("translated", copyStatus == "translated").
		Set("error", copyError).
		Set("translation_engine", used).
		Set("source_version", sourceVersion).
		Set("attempts", attemptRowsPayload(fetched.Attempts)).
		Set("attempt_summary", summary))

	title := task.String("title")
	if text, ok := artwork.NFOTitle(nfoPath); ok {
		if text == "" {
			text = title
		}
		title = strings.TrimSpace(text)
	}
	event("metadata", pyjson.NewOrderedMap().Set("dvdid", code).Set("title", title).Set("plot", plot))
	// Write the plot to the surviving film record: the gap plan's
	// library_id may be a stale DiscoveryID (indexed- duplicate removed by
	// library repair or never written), so resolve the existing film record
	// by library_id then unique video path/NFO/code match.
	targetID := strings.TrimSpace(task.String("library_id"))
	if s.store != nil {
		if linked, _ := s.store.ResolveLinkedFilm(ctx, map[string]any(task)); linked != nil && linked.ID != "" {
			targetID = linked.ID
			if linked.ID != strings.TrimSpace(task.String("library_id")) {
				if err := s.store.BackfillTaskLibraryID(ctx, task.ID(), linked.ID); err == nil {
					task["library_id"] = linked.ID
				}
			}
		}
	}
	if targetID != "" {
		if err := s.artwork.UpdateCatalogCopy(ctx, targetID, map[string]string{"plot": plot}); err != nil {
			logs = append(logs, "简介已写入 NFO，但影片库记录更新失败")
		}
	}
	logs = append(logs, "已补抓 "+artwork.CopySourceLabel(source)+" 简介并写入 NFO："+nfoPath)
	if copyStatus == "translation_failed" {
		reason := copyError
		if reason == "" {
			reason = "翻译失败"
		}
		logs = append(logs, "简介翻译失败，已保留日文原文："+reason)
	}
	task["status"] = tasks.TaskSucceeded
	task["error"] = nil
	task["finished_at"] = tasks.NowISO()
	task["nfo_path"] = nfoPath
	return nil
}

// copyMissingPlotText mirrors movie_copy.MISSING_PLOT.
const copyMissingPlotText = "DMM/FANZA 返回的详情缺少简介，未生成预览。"

// appendCopyAttemptLogs mirrors tasks._log_copy_attempts.
func appendCopyAttemptLogs(logs []string, attempts []map[string]any) []string {
	for _, attempt := range attempts {
		label := textOf(attempt["label"])
		if label == "" {
			label = textOf(attempt["source"])
		}
		if textOf(attempt["status"]) == "success" {
			logs = append(logs, "文案来源已采用："+label)
			continue
		}
		outcome := artwork.CopyAttemptStatusLabel(attemptResultText(attempt))
		reason := textOf(attempt["reason"])
		if reason == "" {
			reason = "未命中"
		}
		logs = append(logs, "文案来源已跳过："+label+"："+outcome+"（"+reason+"）")
	}
	return logs
}

// attemptResultText mirrors copy_crawlers.attempt_result.
func attemptResultText(attempt map[string]any) string {
	if value := strings.TrimSpace(textOf(attempt["result"])); value != "" {
		return value
	}
	if status := strings.TrimSpace(textOf(attempt["status"])); status != "" {
		return status
	}
	return "skipped"
}

// attemptRowsPayload renders the attempt rows as the JSON array the event and
// task record carry (nil -> []).
func attemptRowsPayload(attempts []map[string]any) []any {
	out := make([]any, 0, len(attempts))
	for _, attempt := range attempts {
		out = append(out, attempt)
	}
	return out
}

// orderedToPlain converts an ordered summary to the plain map the task record
// and its JSON store round-trip.
func orderedToPlain(m *pyjson.OrderedMap) map[string]any {
	out := map[string]any{}
	if m == nil {
		return out
	}
	for _, key := range m.Keys() {
		if value, ok := m.Get(key); ok {
			out[key] = value
		}
	}
	return out
}

// manualBrowserCapability resolves the copy task's manual-browser capability
// (browser_manager.register_scope): the coordinator's EnvBuilder already
// registered one for this task id, so it is reused from the worker env; when
// the env has none and ManualScopes is wired, a scope is registered here.
// closeScope mirrors the Python finally's browser_manager.close_scope(task_id):
// it runs whenever the manual capability was enabled for this copy task.
func (s *Service) manualBrowserCapability(m *tasks.Manager, task tasks.Task, taskID string, enabled bool, timeout int) (map[string]string, bool) {
	if !enabled {
		return nil, false
	}
	closeScope := s.deps.ManualScopes != nil
	env := s.handlerEnv(m, task)
	token := envValue(env, contracts.EnvManualBrowserTok)
	url := envValue(env, contracts.EnvManualBrowserURL)
	if token != "" && url != "" {
		return map[string]string{contracts.EnvManualBrowserTok: token, contracts.EnvManualBrowserURL: url}, closeScope
	}
	if s.deps.ManualScopes == nil {
		return nil, false
	}
	registered := s.deps.ManualScopes.RegisterScope(taskID, timeout)
	if registered == nil {
		return nil, true
	}
	return map[string]string{
		contracts.EnvManualBrowserTok: registered[contracts.EnvManualBrowserTok],
		contracts.EnvManualBrowserURL: registered[contracts.EnvManualBrowserURL],
	}, true
}

// fetchTaskCopy runs the one-shot Python copy sidecar and decodes its result.
func (s *Service) fetchTaskCopy(ctx context.Context, m *tasks.Manager, task tasks.Task, code string, manual map[string]string) (copyFetched, error) {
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
	if raw, ok := task["copy_crawlers"]; ok && raw != nil {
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
		Set("manual", manualValue).
		Set("translate", task.Bool("copywriting_translate")).
		Set("engines", task["translation_engines"])
	encoded, err := tasks.DumpJSON(request)
	if err != nil {
		return copyFetched{}, &copyGenericError{message: err.Error(), typeName: "TypeError"}
	}
	enabled, timeout := s.taskNetworkOptions(task)
	runCtx, cancel := context.WithTimeout(tasks.CopyFetchContext(ctx), copySidecarTimeout(network, enabled, timeout))
	defer cancel()
	output, runErr := s.copySidecar(runCtx, encoded, s.handlerEnv(m, task))
	output = strings.ToValidUTF8(output, "\uFFFD")
	if runCtx.Err() == context.DeadlineExceeded {
		return copyFetched{}, &copyChainError{message: "DMM/FANZA 请求超时，请检查网络或代理后重试。"}
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			return copyFetched{}, &copyGenericError{message: runErr.Error(), typeName: "OSError"}
		}
	}
	resultLine := ""
	for _, line := range reverseLines(output) {
		if strings.HasPrefix(line, copySidecarMarker) {
			resultLine = line
			break
		}
	}
	if resultLine == "" {
		return copyFetched{}, &copyGenericError{message: "文案抓取未返回结果", typeName: "RuntimeError"}
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(resultLine, copySidecarMarker)), &parsed); err != nil {
		return copyFetched{}, &copyGenericError{message: err.Error(), typeName: "RuntimeError"}
	}
	attempts := toAttemptRows(parsed["attempts"])
	for _, row := range attempts {
		tasks.CountCopyAttempt(ctx, attemptResultText(row))
	}
	errorText := textOf(parsed["error"])
	switch textOf(parsed["error_kind"]) {
	case "copy":
		return copyFetched{}, &copyChainError{message: errorText, attempts: attempts}
	case "unexpected":
		return copyFetched{}, &copyGenericError{message: errorText, typeName: textOf(parsed["error_type"])}
	}
	fetched := copyFetched{
		Source:            textOf(parsed["source"]),
		SourceURL:         textOf(parsed["source_url"]),
		OriginalPlot:      textOf(parsed["plot"]),
		Attempts:          attempts,
		TranslatedPlot:    textOf(parsed["translated_plot"]),
		TranslationError:  textOf(parsed["translation_error"]),
		TranslationEngine: textOf(parsed["translation_engine"]),
	}
	if version, ok := parsed["source_version"].(map[string]any); ok {
		fetched.SourceVersion = version
	}
	if !boolValue(parsed["ok"]) && errorText != "" {
		return copyFetched{}, &copyChainError{message: errorText, attempts: attempts}
	}
	return fetched, nil
}

// copySidecarTimeout bounds the copy chain: the baseline covers the DMM/jav321
// requests, the manual-verification budget adds one wait per attempt, and an
// enabled FlareSolverr adds its own solve budget (mirrors CrawlerTestTimeout).
func copySidecarTimeout(network map[string]any, manualEnabled bool, manualTimeout int) time.Duration {
	total := 180
	if manualEnabled {
		total += 2 * (manualTimeout + 5)
	}
	if network != nil {
		if enabled, _ := network["flaresolverr_enabled"].(bool); enabled {
			seconds := 60
			if value, ok := tasks.ToInt(network["flaresolverr_timeout"]); ok {
				seconds = value
			}
			total += 2 * (seconds + 15)
		}
	}
	return time.Duration(total) * time.Second
}

// copySidecarRunner runs the one-shot Python copy sidecar and returns its
// combined output. New installs execCopySidecar; tests replace it to drive the
// handler without a Python interpreter.
type copySidecarRunner func(ctx context.Context, payload string, env []string) (string, error)

// sidecarCommand builds the Python sidecar invocation with the secret-bearing
// request on stdin so it never appears in argv / process listings.
func sidecarCommand(ctx context.Context, pythonBin, script, payload string, env []string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, pythonBin, "-c", script)
	cmd.Env = env
	cmd.Stdin = strings.NewReader(payload)
	return cmd
}

// execCopySidecar runs python -c <copySidecarScript> in the vendor directory
// with the worker environment (same shape as the crawler test). The request
// payload is passed on stdin, never in argv.
func (s *Service) execCopySidecar(ctx context.Context, payload string, env []string) (string, error) {
	cmd := sidecarCommand(ctx, s.pythonBin, copySidecarScript, payload, env)
	cmd.Dir = s.deps.VendorDir
	outputBytes, err := cmd.CombinedOutput()
	return string(outputBytes), err
}

// toAttemptRows decodes the JSON attempt array into plain rows.
func toAttemptRows(value any) []map[string]any {
	list, ok := value.([]any)
	if !ok || len(list) == 0 {
		return nil
	}
	out := make([]map[string]any, 0, len(list))
	for _, raw := range list {
		if row, ok := raw.(map[string]any); ok {
			out = append(out, row)
		}
	}
	return out
}

// boolValue reads a JSON boolean-ish value.
func boolValue(value any) bool {
	switch v := value.(type) {
	case bool:
		return v
	case string:
		parsed, err := strconv.ParseBool(strings.TrimSpace(v))
		return err == nil && parsed
	}
	return false
}

// reverseLines walks the sidecar output from the last line backwards.
func reverseLines(output string) []string {
	lines := strings.Split(output, "\n")
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	return lines
}
