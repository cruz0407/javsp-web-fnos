package crawlerconfig

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
)

// maxBodyBytes matches the frozen JSON request reader limit (32 MiB).
const maxBodyBytes = 32 << 20

// writeJSON serialises with the Python-compatible encoder.
func writeJSON(w http.ResponseWriter, status int, payload any) {
	httpsrv.WriteJSON(w, status, payload)
}

// writeDetail writes FastAPI's {"detail": "..."} error shape.
func writeDetail(w http.ResponseWriter, status int, detail string) {
	httpsrv.WriteHTTPError(w, httpsrv.ErrHTTP(status, detail))
}

// decodeBodyMap mirrors httpsrv.jsonBody: read a JSON object body and convert
// it to a Go map (numbers stay pyjson.Number literals).
func decodeBodyMap(r *http.Request) (map[string]any, error) {
	data, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBodyBytes {
		return nil, errors.New("body too large")
	}
	value, err := pyjson.ParseJSON(data)
	if err != nil {
		return nil, err
	}
	obj, ok := value.(*pyjson.OrderedMap)
	if !ok {
		return nil, errors.New("body is not a JSON object")
	}
	return orderedToMap(obj), nil
}

func orderedToMap(obj *pyjson.OrderedMap) map[string]any {
	out := map[string]any{}
	for _, key := range obj.Keys() {
		value, _ := obj.Get(key)
		out[key] = orderedValue(value)
	}
	return out
}

func orderedValue(value any) any {
	switch item := value.(type) {
	case *pyjson.OrderedMap:
		return orderedToMap(item)
	case []any:
		out := make([]any, len(item))
		for i, entry := range item {
			out[i] = orderedValue(entry)
		}
		return out
	case pyjson.Number:
		return string(item)
	default:
		return value
	}
}

// crawlerConfigHandler mirrors get_crawler_config / get_crawler_config_names.
func (s *Service) crawlerConfigHandler(w http.ResponseWriter, r *http.Request) {
	ctx := s.context()
	payload := httpsrv.NewOrderedMap().
		Set("crawlers", s.store.Catalog(ctx)).
		Set("disabled_built_ins", disabledList(ctx.Disabled)).
		Set("retired_crawlers", retiredList())
	writeJSON(w, http.StatusOK, payload)
}

// copyCrawlersHandler mirrors get_copy_crawlers.
func (s *Service) copyCrawlersHandler(w http.ResponseWriter, r *http.Request) {
	ctx := s.context()
	sources := ListCopySources(ctx.BuiltIns, ctx.Custom, ctx.Disabled, ctx.Decisions)
	defaults := make([]any, 0, len(DefaultCopyCrawlers))
	for _, name := range DefaultCopyCrawlers {
		defaults = append(defaults, name)
	}
	payload := httpsrv.NewOrderedMap().Set("sources", sources).Set("defaults", defaults)
	writeJSON(w, http.StatusOK, payload)
}

// crawlerSourceHandler mirrors get_crawler_source.
func (s *Service) crawlerSourceHandler(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	ctx := s.context()
	detail := s.store.SourceDetail(name, ctx)
	if detail == nil {
		writeDetail(w, http.StatusNotFound, "爬虫不存在或已移除")
		return
	}
	writeJSON(w, http.StatusOK, detail)
}

// switchCrawlerVersionHandler mirrors switch_crawler_version.
func (s *Service) switchCrawlerVersionHandler(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	body, err := decodeBodyMap(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	rawChoice, present := body["choice"]
	choiceText, isString := rawChoice.(string)
	if !present || !isString {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	if RetiredCrawlers[name] != "" || !ValidCrawlerName(name) {
		writeDetail(w, http.StatusBadRequest, "爬虫名称无效")
		return
	}
	builtIns := BuiltInPaths(filepath.Join(s.VendorDir, "javsp", "web"))
	custom := CustomPaths(s.store.CustomCrawlersDir())
	_, inBuilt := builtIns[name]
	_, inCustom := custom[name]
	if !inBuilt && !inCustom {
		writeDetail(w, http.StatusNotFound, "爬虫不存在")
		return
	}
	choice := strings.TrimSpace(choiceText)
	switch choice {
	case "auto":
		if err := s.store.SaveSameNameChoice(name, nil); err != nil {
			writeDetail(w, http.StatusInternalServerError, "保存爬虫版本选择失败："+err.Error())
			return
		}
	case ChoiceBuiltIn, ChoiceCustom:
		path := custom[name]
		if choice == ChoiceBuiltIn {
			path = builtIns[name]
		}
		if path == "" || !regularFile(path) {
			writeDetail(w, http.StatusConflict, "所选版本的文件不存在")
			return
		}
		if choice == ChoiceBuiltIn && s.store.DisabledBuiltIns()[name] {
			writeDetail(w, http.StatusConflict, "所选内置版本已停用，请先恢复内置爬虫")
			return
		}
		decision := map[string]any{
			"choice": choice, "explicit": true, "origin": "explicit",
			"built_in_sha256":  FileSHA256(builtIns[name]),
			"custom_sha256":    FileSHA256(custom[name]),
			"effective_sha256": FileSHA256(path),
			"warning":          "",
		}
		if err := s.store.SaveSameNameChoice(name, decision); err != nil {
			writeDetail(w, http.StatusInternalServerError, "保存爬虫版本选择失败："+err.Error())
			return
		}
	default:
		writeDetail(w, http.StatusBadRequest, "请选择内置、自定义或自动解析")
		return
	}
	// Switching a crawler version resets its breaker; health state must never
	// block a successful version switch.
	resetSourceBreaker(s.ResetBreaker, name)
	writeJSON(w, http.StatusOK, mergeOK(s.store.SourceDetail(name, s.context()), name))
}

// saveCustomCrawlerHandler mirrors save_custom_crawler.
func (s *Service) saveCustomCrawlerHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyMap(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	name, ok := body["name"].(string)
	if !ok || len([]rune(name)) < 1 || len([]rune(name)) > 64 || !ValidCrawlerName(name) {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	source, ok := body["source"].(string)
	if !ok || len(source) < 1 || len([]rune(source)) > 200000 {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	originalName := ""
	if raw, present := body["original_name"]; present && raw != nil {
		text, isString := raw.(string)
		if !isString || len([]rune(text)) > 64 || !ValidCrawlerName(text) {
			writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
			return
		}
		originalName = text
	}
	if !strings.Contains(source, "def parse_data") {
		writeDetail(w, http.StatusBadRequest, "爬虫代码必须定义 parse_data(movie) 函数")
		return
	}
	// compile() parity: exact CPython message when an interpreter is wired,
	// otherwise the mini-lexer proves unterminated literals/brackets.
	if message, line, bad := s.compileProblem(name, source); bad {
		writeDetail(w, http.StatusBadRequest, "Python 语法错误: "+message+"（第 "+itoa(line)+" 行）")
		return
	}
	root := s.store.CustomCrawlersDir()
	if err := os.MkdirAll(root, 0o755); err != nil {
		writeDetail(w, http.StatusInternalServerError, "自定义爬虫目录不可写："+err.Error())
		return
	}
	resolvedRoot := canonicalDir(root)
	path := canonicalPath(filepath.Join(root, name+".py"))
	if filepath.Dir(path) != resolvedRoot {
		writeDetail(w, http.StatusBadRequest, "爬虫名称无效")
		return
	}
	if RetiredCrawlers[name] != "" {
		writeDetail(w, http.StatusConflict, "该名称已退役，请使用其他名称")
		return
	}
	builtIns := BuiltInPaths(filepath.Join(s.VendorDir, "javsp", "web"))
	if _, inBuilt := builtIns[name]; inBuilt && originalName != name {
		writeDetail(w, http.StatusConflict, "爬虫名称已被内置爬虫使用，请使用其他名称")
		return
	}
	if regularFile(path) && originalName != name {
		writeDetail(w, http.StatusConflict, "爬虫名称已存在，请使用其他名称")
		return
	}
	oldPath := ""
	if originalName != "" && originalName != name {
		candidate := canonicalPath(filepath.Join(root, originalName+".py"))
		if filepath.Dir(candidate) != resolvedRoot || !regularFile(candidate) {
			writeDetail(w, http.StatusNotFound, "原自定义爬虫不存在，无法重命名")
			return
		}
		oldPath = candidate
	}
	if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
		writeDetail(w, http.StatusInternalServerError, "自定义爬虫写入失败："+err.Error())
		return
	}
	if oldPath != "" {
		if err := os.Remove(oldPath); err != nil {
			writeDetail(w, http.StatusInternalServerError, "原自定义爬虫删除失败："+err.Error())
			return
		}
	}
	if builtPath, inBuilt := builtIns[name]; inBuilt {
		decision := map[string]any{
			"choice": ChoiceCustom, "explicit": true, "origin": "explicit",
			"built_in_sha256":  FileSHA256(builtPath),
			"custom_sha256":    FileSHA256(path),
			"effective_sha256": FileSHA256(path),
			"warning":          "",
		}
		if err := s.store.SaveSameNameChoice(name, decision); err != nil {
			writeDetail(w, http.StatusInternalServerError, "保存爬虫版本选择失败："+err.Error())
			return
		}
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true).Set("name", name))
}

// deleteCustomCrawlerHandler mirrors delete_custom_crawler.
func (s *Service) deleteCustomCrawlerHandler(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !ValidCrawlerName(name) {
		writeDetail(w, http.StatusBadRequest, "爬虫名称无效")
		return
	}
	root := s.store.CustomCrawlersDir()
	resolvedRoot := canonicalDir(root)
	path := canonicalPath(filepath.Join(root, name+".py"))
	if filepath.Dir(path) != resolvedRoot || !regularFile(path) {
		writeDetail(w, http.StatusNotFound, "自定义爬虫不存在")
		return
	}
	if err := os.Remove(path); err != nil {
		writeDetail(w, http.StatusInternalServerError, "自定义爬虫删除失败："+err.Error())
		return
	}
	builtIns := BuiltInPaths(filepath.Join(s.VendorDir, "javsp", "web"))
	if _, inBuilt := builtIns[name]; inBuilt {
		_ = s.store.SaveSameNameChoice(name, nil)
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true))
}

// disableBuiltInCrawlerHandler mirrors disable_built_in_crawler.
func (s *Service) disableBuiltInCrawlerHandler(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	builtIns := BuiltInPaths(filepath.Join(s.VendorDir, "javsp", "web"))
	if _, inBuilt := builtIns[name]; !inBuilt {
		writeDetail(w, http.StatusNotFound, "内置爬虫不存在")
		return
	}
	disabled := s.store.DisabledBuiltIns()
	disabled[name] = true
	if err := s.store.SaveDisabledBuiltIns(disabled); err != nil {
		writeDetail(w, http.StatusInternalServerError, "保存停用爬虫失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true).Set("name", name))
}

// restoreBuiltInCrawlerHandler mirrors restore_built_in_crawler.
func (s *Service) restoreBuiltInCrawlerHandler(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	builtIns := BuiltInPaths(filepath.Join(s.VendorDir, "javsp", "web"))
	if _, inBuilt := builtIns[name]; !inBuilt {
		writeDetail(w, http.StatusNotFound, "内置爬虫不存在")
		return
	}
	disabled := s.store.DisabledBuiltIns()
	delete(disabled, name)
	if err := s.store.SaveDisabledBuiltIns(disabled); err != nil {
		writeDetail(w, http.StatusInternalServerError, "保存停用爬虫失败："+err.Error())
		return
	}
	writeJSON(w, http.StatusOK, httpsrv.NewOrderedMap().Set("ok", true).Set("name", name))
}

// testCrawlerHandler mirrors test_crawler's validation and response writing.
func (s *Service) testCrawlerHandler(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyMap(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	request, ok := parseCrawlerTestBody(body)
	if !ok {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	ctx := s.context()
	if !s.store.AvailableNames(ctx)[request.Name] {
		writeDetail(w, http.StatusNotFound, "爬虫不存在")
		return
	}
	value := strings.TrimSpace(request.InputValue)
	if value == "" {
		writeDetail(w, http.StatusBadRequest, "请输入要测试的番号")
		return
	}
	request.InputValue = value
	snapshot, exists, err := s.loadTestPreset(request.PresetID)
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "测试预设读取失败："+err.Error())
		return
	}
	if !exists {
		writeDetail(w, http.StatusNotFound, "测试预设不存在")
		return
	}
	if snapshot.Preset != nil {
		if name, _ := snapshot.Preset["name"].(string); strings.TrimSpace(name) != "" {
			request.PresetName = name
		}
	}
	config := snapshot.Config
	if config == nil {
		config = map[string]any{}
	}
	if request.TaskID != "" && s.TaskStore != nil {
		if existing, err := s.TaskStore.Record(r.Context(), request.TaskID, false); err == nil && len(existing) > 0 {
			writeDetail(w, http.StatusConflict, "测试任务编号已被占用")
			return
		}
	}
	runCtx := context.Background()
	if r.Context() != nil {
		runCtx = r.Context()
	}
	var result CrawlerTestResult
	if s.TestRunner != nil {
		result, err = s.TestRunner(runCtx, request, config)
	} else {
		result, err = RunCrawlerTest(runCtx, s.crawlerTestEnv(), request, config)
	}
	if err != nil {
		result = emptyCrawlerTestResult(request, taskIDOr(request, result), err.Error())
	}
	if result.Crawler == "" {
		result.Crawler = request.Name
	}
	if result.InputValue == "" {
		result.InputValue = value
	}
	if result.Data == nil {
		result.Data = map[string]any{}
	}
	if result.FailureShape() {
		writeJSON(w, http.StatusOK, crawlerTestFailurePayload{
			Crawler: result.Crawler, InputValue: result.InputValue, TaskID: result.TaskID,
			Data: result.Data, Error: result.Error, Output: result.Output,
		})
		return
	}
	writeJSON(w, http.StatusOK, result)
}

func taskIDOr(request CrawlerTestRequest, result CrawlerTestResult) string {
	if result.TaskID != "" {
		return result.TaskID
	}
	if request.TaskID != "" {
		return request.TaskID
	}
	return "crawler-test-" + randomHex(12)
}

// parseCrawlerTestBody mirrors the CrawlerTestBody pydantic model.
func parseCrawlerTestBody(body map[string]any) (CrawlerTestRequest, bool) {
	request := CrawlerTestRequest{PresetID: "default"}
	name, ok := body["name"].(string)
	if !ok || len([]rune(name)) < 1 || len([]rune(name)) > 64 || !ValidCrawlerName(name) {
		return request, false
	}
	request.Name = name
	value, ok := body["input_value"].(string)
	if !ok || len([]rune(value)) < 1 || len([]rune(value)) > 256 {
		return request, false
	}
	request.InputValue = value
	if raw, present := body["preset_id"]; present && raw != nil {
		presetID, isString := raw.(string)
		if !isString || len([]rune(presetID)) < 1 || len([]rune(presetID)) > 80 {
			return request, false
		}
		request.PresetID = presetID
	}
	if raw, present := body["task_id"]; present && raw != nil {
		taskID, isString := raw.(string)
		if !isString || len([]rune(taskID)) < 1 || len([]rune(taskID)) > 64 || !validTaskID(taskID) {
			return request, false
		}
		request.TaskID = taskID
	}
	return request, true
}

func validTaskID(value string) bool {
	for _, r := range value {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '_', r == '-':
		default:
			return false
		}
	}
	return true
}

// disabledList mirrors sorted(get_disabled_built_in_crawlers() - RETIRED_CRAWLERS.keys()).
func disabledList(disabled map[string]bool) []any {
	names := make([]string, 0, len(disabled))
	for name, on := range disabled {
		if on && RetiredCrawlers[name] == "" {
			names = append(names, name)
		}
	}
	sortStrings(names)
	out := make([]any, 0, len(names))
	for _, name := range names {
		out = append(out, name)
	}
	return out
}

// retiredList mirrors list(RETIRED_CRAWLERS).
func retiredList() []any {
	out := make([]any, 0, len(RetiredCrawlerOrder))
	for _, name := range RetiredCrawlerOrder {
		out = append(out, name)
	}
	return out
}

// mergeOK renders {"ok": true, **detail} for switch_crawler_version.
func mergeOK(detail any, name string) *httpsrv.OrderedMap {
	payload := httpsrv.NewOrderedMap().Set("ok", true)
	switch value := detail.(type) {
	case CrawlerSource:
		payload.Set("name", value.Name).Set("kind", value.Kind).Set("source", value.Source).
			Set("effective", value.Effective).Set("explicit", value.Explicit).
			Set("versions", value.Versions).Set("available", value.Available).
			Set("reason", value.Reason).Set("warning", value.Warning)
	case UnavailableSource:
		payload.Set("name", value.Name).Set("kind", value.Kind).Set("source", value.Source).
			Set("effective", value.Effective).Set("versions", value.Versions).
			Set("available", value.Available).Set("reason", value.Reason).
			Set("warning", value.Warning)
	default:
		payload.Set("name", name)
	}
	return payload
}

func regularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	negative := n < 0
	if negative {
		n = -n
	}
	digits := make([]byte, 0, 12)
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	if negative {
		return "-" + string(digits)
	}
	return string(digits)
}

func sortStrings(items []string) {
	for i := 1; i < len(items); i++ {
		for j := i; j > 0 && items[j-1] > items[j]; j-- {
			items[j-1], items[j] = items[j], items[j-1]
		}
	}
}
