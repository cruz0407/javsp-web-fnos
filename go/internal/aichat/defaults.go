package aichat

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/crawlerconfig"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/sidecar"
	"javsp-go/internal/tasks"
)

func (s *Service) presetsListRaw() []any {
	raw, err := s.data.ReadJSON(tasks.FilePresets)
	if err != nil {
		return nil
	}
	list, _ := raw.([]any)
	return list
}

func (s *Service) findRawPreset(presetID string) map[string]any {
	for _, entry := range s.presetsListRaw() {
		item := mapValue(entry)
		if item != nil && stringValue(item["id"]) == presetID {
			return item
		}
	}
	return nil
}

// publicPresetForTool mirrors server._public_preset for the subset the AI
// tools read (id, name, form_values, task_concurrency).
func (s *Service) publicPresetForTool(preset map[string]any) map[string]any {
	formValues := map[string]any{}
	if preset != nil {
		base := tasks.LoadBaseConfig(s.deps.DataDir, s.deps.VendorDir)
		parsed := map[string]any{}
		if stringValue(preset["mode"]) == "yaml" {
			if value, err := tasks.ParseYAMLConfig(stringValue(preset["content"])); err == nil {
				if m, ok := value.(map[string]any); ok {
					parsed = m
				}
			}
		} else if form := mapValue(preset["form"]); form != nil {
			parsed = form
		}
		parsed = tasks.MigrateTranslationEngines(parsed)
		merged := tasks.MergeConfig(base, parsed)
		effective, _ := tasks.EffectiveCrawlerSelection(merged, s.deps.DataDir, s.deps.VendorDir)
		formValues = effective
	}
	return map[string]any{
		"id":               preset["id"],
		"name":             preset["name"],
		"form_values":      formValues,
		"task_concurrency": presetConcurrency(preset),
	}
}

func (s *Service) defaultGetPreset(presetID string) map[string]any {
	preset := s.findRawPreset(presetID)
	if preset == nil {
		return nil
	}
	return s.publicPresetForTool(preset)
}

func (s *Service) getPresetForTool(ctx context.Context, presetID string) (map[string]any, error) {
	if hook := s.deps.Tools.GetPreset; hook != nil {
		return hook(ctx, presetID)
	}
	return s.defaultGetPreset(presetID), nil
}

func (s *Service) listPresetsForTool(ctx context.Context) (any, error) {
	if hook := s.deps.Tools.ListPresets; hook != nil {
		return hook(ctx)
	}
	list := s.presetsListRaw()
	out := make([]map[string]any, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		item := mapValue(list[i])
		if item == nil {
			continue
		}
		out = append(out, map[string]any{"id": item["id"], "name": item["name"]})
	}
	return out, nil
}

func (s *Service) defaultPreparePreset(form map[string]any) error {
	if form == nil {
		return &httpsrv.HTTPError{Status: 400, Detail: "请按“配置项: 内容”的形式填写此组设置"}
	}
	parsed, err := pyjson.ParseJSON([]byte(marshalJSONPython(form)))
	if err != nil {
		return &httpsrv.HTTPError{Status: 400, Detail: "配置格式无效"}
	}
	obj, ok := parsed.(*httpsrv.OrderedMap)
	if !ok {
		return &httpsrv.HTTPError{Status: 400, Detail: "配置文件最外层应按“配置项: 内容”填写，不能是列表或一段普通文字"}
	}
	if err := httpsrv.ValidateConfigData(obj); err != nil {
		return &httpsrv.HTTPError{Status: 400, Detail: err.Error()}
	}
	return nil
}

func (s *Service) defaultUpdatePreset(presetID string, payload map[string]any) (map[string]any, error) {
	list := s.presetsListRaw()
	updated := false
	for _, entry := range list {
		item := mapValue(entry)
		if item == nil || stringValue(item["id"]) != presetID {
			continue
		}
		item["name"] = payload["name"]
		item["mode"] = payload["mode"]
		item["content"] = stringValue(payload["content"])
		item["form"] = jsonPlain(payload["form"])
		if value, ok := toIntStrict(payload["task_concurrency"]); ok {
			item["task_concurrency"] = value
		}
		item["updated_at"] = httpsrv.NowISO()
		updated = true
		break
	}
	if !updated {
		return nil, &httpsrv.HTTPError{Status: 404, Detail: "预设不存在"}
	}
	if err := s.data.WriteJSON(tasks.FilePresets, list); err != nil {
		return nil, err
	}
	return map[string]any{"id": presetID, "name": payload["name"]}, nil
}

func (s *Service) defaultCreatePreset(payload map[string]any) (map[string]any, error) {
	list := s.presetsListRaw()
	presetID := randomHexN(5) // uuid4().hex[:10]
	now := httpsrv.NowISO()
	item := map[string]any{
		"id":               presetID,
		"name":             payload["name"],
		"mode":             payload["mode"],
		"content":          stringValue(payload["content"]),
		"form":             jsonPlain(payload["form"]),
		"task_concurrency": payload["task_concurrency"],
		"created_at":       now,
		"updated_at":       now,
	}
	list = append(list, item)
	if err := s.data.WriteJSON(tasks.FilePresets, list); err != nil {
		return nil, err
	}
	return map[string]any{"id": presetID, "name": payload["name"]}, nil
}

func (s *Service) listCrawlersForTool(ctx context.Context) (any, error) {
	if hook := s.deps.Tools.ListCrawlers; hook != nil {
		return hook(ctx)
	}
	store := crawlerconfig.NewStore(s.deps.DataDir, s.data)
	cctx := store.LoadContext(s.deps.VendorDir, nil)
	disabled := make([]string, 0, len(cctx.Disabled))
	for name := range cctx.Disabled {
		if _, retired := crawlerconfig.RetiredCrawlers[name]; retired {
			continue
		}
		disabled = append(disabled, name)
	}
	sort.Strings(disabled)
	retired := make([]string, 0, len(crawlerconfig.RetiredCrawlers))
	for name := range crawlerconfig.RetiredCrawlers {
		retired = append(retired, name)
	}
	sort.Strings(retired)
	return map[string]any{
		"crawlers":           jsonPlain(store.Catalog(cctx)),
		"disabled_built_ins": disabled,
		"retired_crawlers":   retired,
	}, nil
}

func (s *Service) getCrawlerForTool(ctx context.Context, name string) (any, error) {
	if hook := s.deps.Tools.GetCrawler; hook != nil {
		return hook(ctx, name)
	}
	store := crawlerconfig.NewStore(s.deps.DataDir, s.data)
	cctx := store.LoadContext(s.deps.VendorDir, nil)
	detail := store.SourceDetail(name, cctx)
	if detail == nil {
		return nil, &httpsrv.HTTPError{Status: 404, Detail: "爬虫不存在或已移除"}
	}
	return jsonPlain(jsonSafeValue(detail)), nil
}

func jsonSafeValue(v any) any {
	parsed, err := pyjson.ParseJSON([]byte(marshalJSONPython(v)))
	if err != nil {
		return v
	}
	return parsed
}

func (s *Service) listTasksForTool(ctx context.Context, query string, limit int) (any, error) {
	if s.deps.Tasks == nil {
		return map[string]any{"items": []any{}, "total": 0}, nil
	}
	result, err := s.deps.Tasks.Page(ctx, tasks.TaskFilters{Query: query, Limit: limit, Offset: 0})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (s *Service) getTaskForTool(ctx context.Context, taskID string) (map[string]any, error) {
	if hook := s.deps.Tools.GetTask; hook != nil {
		return hook(ctx, taskID)
	}
	if s.deps.Tasks == nil {
		return nil, nil
	}
	record, err := s.deps.Tasks.Record(ctx, taskID, true)
	if err != nil {
		return nil, err
	}
	if record == nil {
		return nil, nil
	}
	return map[string]any(record), nil
}

func (s *Service) listSchedulesForTool(ctx context.Context) (any, error) {
	if hook := s.deps.Tools.ListSchedules; hook != nil {
		return hook(ctx)
	}
	schedules, err := s.data.ListAutoScrapeSchedules()
	if err != nil {
		return nil, err
	}
	out := make([]map[string]any, 0, len(schedules))
	for _, item := range schedules {
		if item == nil {
			continue
		}
		out = append(out, map[string]any{
			"id": item.ID, "name": item.Name, "enabled": item.Enabled, "cron": item.Cron,
			"input_directory": item.InputDirectory, "preset_id": item.PresetID, "last_result": item.LastResult,
		})
	}
	return out, nil
}

func (s *Service) defaultSaveCrawler(body map[string]any) (map[string]any, error) {
	name := stringValue(body["name"])
	source := stringValue(body["source"])
	original := stringValue(body["original_name"])
	if !crawlerNamePattern.MatchString(name) {
		return nil, &httpsrv.HTTPError{Status: 400, Detail: "爬虫名称无效"}
	}
	if _, retired := crawlerconfig.RetiredCrawlers[name]; retired {
		return nil, &httpsrv.HTTPError{Status: 409, Detail: "该名称已退役，请使用其他名称"}
	}
	dir := filepath.Join(s.deps.DataDir, tasks.DirCrawlers)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	target := filepath.Join(dir, name+".py")
	if original != "" && original != name {
		old := filepath.Join(dir, original+".py")
		if _, err := os.Stat(old); err != nil {
			return nil, &httpsrv.HTTPError{Status: 404, Detail: "原自定义爬虫不存在，无法重命名"}
		}
		if err := os.Remove(old); err != nil {
			return nil, err
		}
	} else if _, err := os.Stat(target); err == nil && original != name {
		return nil, &httpsrv.HTTPError{Status: 409, Detail: "爬虫名称已存在，请使用其他名称"}
	}
	if err := sidecar.WriteFileAtomic(target, []byte(source), 0o644); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true, "name": name}, nil
}

func (s *Service) defaultCreateSchedule(body map[string]any) (map[string]any, error) {
	cron := strings.TrimSpace(stringValue(body["cron"]))
	inputDirectory := strings.TrimSpace(stringValue(body["input_directory"]))
	presetID := strings.TrimSpace(stringValue(body["preset_id"]))
	if presetID == "" {
		presetID = "default"
	}
	if err := tasks.ValidateAutoScrapeCron(cron); err != nil {
		return nil, &httpsrv.HTTPError{Status: 400, Detail: tasks.AutoScrapeCronMessage}
	}
	path := tasks.AbsPath(inputDirectory)
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return nil, &httpsrv.HTTPError{Status: 400, Detail: "自动刮削目录不存在或不是文件夹"}
	}
	if s.findRawPreset(presetID) == nil {
		if !(presetID == "default" && len(s.presetsListRaw()) == 0) {
			return nil, &httpsrv.HTTPError{Status: 400, Detail: "指定的刮削预设不存在"}
		}
	}
	schedules, err := s.data.ListAutoScrapeSchedules()
	if err != nil {
		return nil, err
	}
	name := strings.TrimSpace(stringValue(body["name"]))
	if name == "" {
		name = filepath.Base(path)
	}
	if name == "" || name == "." || name == string(filepath.Separator) {
		name = "自动刮削规则"
	}
	now := httpsrv.NowISO()
	enabled := true
	if flag, ok := body["enabled"].(bool); ok {
		enabled = flag
	}
	schedule := &tasks.AutoScrapeSchedule{
		ID: randomHexN(6), Name: name, Enabled: enabled, Cron: cron,
		InputDirectory: path, PresetID: presetID, CreatedAt: now, UpdatedAt: now,
		LastResult: "尚未执行", Runs: []tasks.AutoScrapeRun{},
	}
	schedules = append(schedules, schedule)
	if err := s.data.SaveAutoScrapeSchedules(schedules); err != nil {
		return nil, err
	}
	return map[string]any{
		"id": schedule.ID, "name": schedule.Name, "enabled": schedule.Enabled,
		"cron": schedule.Cron, "input_directory": schedule.InputDirectory,
		"preset_id": schedule.PresetID, "created_at": now, "updated_at": now,
		"last_run_key": "", "last_run_at": "", "last_result": "尚未执行",
	}, nil
}

// defaultLookup leaves ai_scrape.lookup to the coordinator's Lookup hook: the
// full verified extraction depends on LLM JSON-schema validation plus search
// page collection, which is outside this route package's ported slice.
func (s *Service) defaultLookup(ctx context.Context, identifier string) (map[string]any, error) {
	return nil, &sidecar.AIError{Message: "AI 刮削未找到可核实的影片页面，未生成资料"}
}
