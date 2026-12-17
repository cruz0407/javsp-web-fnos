package tasks

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"javsp-go/internal/contracts/pyjson"
)

// This file ports javsp_web/task_logs.py: readable_error, the build_log_entries
// state machine (structured JAVSP_PROGRESS events plus plain log lines) and
// log_text. The task detail endpoint renders these entries in Python's dict
// insertion order (group, message, level, detail), so entries are ordered maps.

// policyLabels mirrors task_logs.POLICY_LABELS.
var policyLabels = map[string]string{
	"never":  "不覆盖",
	"always": "总是覆盖",
	"larger": "仅覆盖较大文件",
	"newer":  "仅覆盖较新文件",
}

var (
	urlInTextRe       = regexp.MustCompile(`https?://\S+`)
	whitespaceRe      = regexp.MustCompile(`\s+`)
	separatorLineRe   = regexp.MustCompile(`^[=\-~^\s]+$`)
	errorLineRe       = regexp.MustCompile(`^\w*(Error|Exception):`)
	skipLineRe        = regexp.MustCompile(`^(File "|\w*(Error|Exception):|list index out of range)`)
	retainedLineRe    = regexp.MustCompile(`^保留已有(影片|资料与图片)，跳过本次整理（(\w+)）`)
	structuredLineRe  = regexp.MustCompile(`^(开始扫描|扫描影片文件|扫描完成|开始刮削|已取得影片信息|开始汇总|影片数据汇总|开始下载|封面下载完成|剧照下载进度|已下载剧照|影片刮削完成|影片刮削失败|全部任务完成|JavSP 执行完成|\d+ 部影片刮削失败|抓取器均未获取到影片信息)`)
	structuredCrawlRe = regexp.MustCompile(`^(?:javsp\.web\.)?[\w]+:\s*(?:开始抓取|抓取完成|抓取失败|网络异常|未找到影片)`)
)

// ReadableError mirrors task_logs.readable_error.
func ReadableError(value any) string {
	text := strings.TrimSpace(pyStrDefault(value, "未知错误"))
	switch {
	case strings.Contains(text, "CERTIFICATE_VERIFY_FAILED") || strings.Contains(text, "certificate verify failed"):
		return "HTTPS 证书验证失败，请检查系统 CA、代理证书及站点证书链"
	case strings.Contains(text, "403") || strings.Contains(text, "Forbidden"):
		return "站点拒绝访问（403），请检查代理出口及该域名的 CookieCloud 登录状态"
	case strings.Contains(text, "401"):
		return "站点要求登录，请检查该域名的 CookieCloud 登录状态"
	case strings.Contains(text, "429"):
		return "请求过于频繁，请稍后重试"
	case strings.Contains(text, "WinError 183") || strings.Contains(text, "FileExistsError") || strings.Contains(text, "File exists"):
		return "整理目标中的文件或目录已存在，请检查“整理输出目录”中已有的影片、封面或剧照后重试"
	case strings.Contains(text, "list index out of range") || strings.Contains(text, "IndexError"):
		return "页面缺少预期字段，可能是页面结构变化或返回了验证页"
	case strings.Contains(text, "未找到影片"):
		return "未找到匹配影片"
	case strings.Contains(text, "个抓取器均未获取到影片信息") || text == "抓取器均未获取到影片信息":
		return "所有数据源均未取得影片信息，请查看站点结果"
	case strings.Contains(strings.ToLower(text), "timed out") || strings.Contains(text, "Timeout"):
		return "连接或读取超时，请检查网络后重试"
	}
	text = urlInTextRe.ReplaceAllString(text, "[站点地址]")
	text = whitespaceRe.ReplaceAllString(text, " ")
	runes := []rune(text)
	if len(runes) > 260 {
		text = string(runes[:260])
	}
	return text
}

// pyStrDefault mirrors Python's `str(value or default)` for JSON-ish scalars.
func pyStrDefault(value any, fallback string) string {
	if !pyjson.Truthy(value) {
		return fallback
	}
	return pyStr(value)
}

// pyStr mirrors Python str() for the scalar JSON types task events contain.
func pyStr(value any) string {
	switch typed := value.(type) {
	case nil:
		return "None"
	case string:
		return typed
	case bool:
		if typed {
			return "True"
		}
		return "False"
	case json.Number:
		return string(typed)
	case float64:
		text := strconv.FormatFloat(typed, 'g', -1, 64)
		if !strings.ContainsAny(text, ".eE") {
			text += ".0"
		}
		return text
	case float32:
		return pyStr(float64(typed))
	case int:
		return strconv.Itoa(typed)
	case int64:
		return strconv.FormatInt(typed, 10)
	default:
		return fmt.Sprint(value)
	}
}

// pyIntLike mirrors int(value or 0) for the event scalars we read.
func pyIntLike(value any) int {
	if !pyjson.Truthy(value) {
		return 0
	}
	switch typed := value.(type) {
	case bool:
		if typed {
			return 1
		}
		return 0
	case json.Number:
		if n, err := typed.Int64(); err == nil {
			return int(n)
		}
		if f, err := typed.Float64(); err == nil {
			return int(f)
		}
	case float64:
		return int(typed)
	case int:
		return typed
	case int64:
		return int(typed)
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(typed), 64); err == nil {
			return int(f)
		}
	}
	return 0
}

type logEntryBuilder struct {
	entries      *pyjson.OrderedMap
	scope        string
	failures     map[int]bool
	structured   bool
	traceback    bool
	outcomes     *pyjson.OrderedMap
	movieScopes  map[string]bool
	failedScopes map[string]bool
	movieTotal   int
	status       string
	errorText    string
	organizer    map[string]any
}

func (b *logEntryBuilder) put(key, group, message, level, detail string) {
	if level == "" {
		level = "info"
	}
	b.entries.Set(b.scope+":"+key, pyjson.NewOrderedMap().
		Set("group", group).Set("message", message).Set("level", level).Set("detail", detail))
}

func (b *logEntryBuilder) filmScope() string {
	if idx := strings.Index(b.scope, ":"); idx >= 0 {
		return b.scope[:idx]
	}
	return b.scope
}

func (b *logEntryBuilder) remember(kind string, policy, reason any) {
	b.outcomes.Set(b.filmScope(), map[string]any{"kind": kind, "policy": policy, "reason": reason})
}

func organizationResult(outcome map[string]any) (string, string) {
	policy := outcome["policy"]
	label := ""
	if text, ok := policy.(string); ok {
		if mapped, exists := policyLabels[text]; exists {
			label = mapped
		} else {
			label = text
		}
	}
	suffix := ""
	if label != "" {
		suffix = "（" + ReadableError(label) + "）"
	}
	if outcome["kind"] == "skipped" {
		subjects := map[string]string{"existing_assets": "资料与图片", "existing_video": "影片"}
		subject := ""
		if reason, ok := outcome["reason"].(string); ok {
			subject = subjects[reason]
		}
		return "已跳过整理 · 保留已有" + subject + suffix, "info"
	}
	return "已覆盖已有影片" + suffix, "success"
}

func (b *logEntryBuilder) taskOutcome(defaultMessage string) (string, string, string) {
	count := b.movieTotal
	if len(b.movieScopes) > count {
		count = len(b.movieScopes)
	}
	if len(b.outcomes.Keys()) > count {
		count = len(b.outcomes.Keys())
	}
	if len(b.outcomes.Keys()) == 0 {
		if b.status == "succeeded" && count <= 1 && len(b.failedScopes) == 0 && b.organizer != nil {
			if replaced, ok := b.organizer["replaced_existing"].(bool); ok && replaced {
				return "已覆盖已有影片", "success", ""
			}
		}
		return defaultMessage, "success", ""
	}
	if count <= 1 {
		firstKey := b.outcomes.Keys()[0]
		value, _ := b.outcomes.Get(firstKey)
		outcome, _ := value.(map[string]any)
		message, level := organizationResult(outcome)
		return message, level, ""
	}
	skipped, replaced := 0, 0
	for _, key := range b.outcomes.Keys() {
		value, _ := b.outcomes.Get(key)
		if outcome, ok := value.(map[string]any); ok {
			switch outcome["kind"] {
			case "skipped":
				skipped++
			case "replaced":
				replaced++
			}
		}
	}
	return defaultMessage, "success", fmt.Sprintf("跳过 %d 部 · 覆盖 %d 部", skipped, replaced)
}

// BuildLogEntries mirrors task_logs.build_log_entries.
func BuildLogEntries(lines []string, status, errorText string, imageRetryRunning bool, organizer map[string]any) []*pyjson.OrderedMap {
	b := &logEntryBuilder{
		entries:      pyjson.NewOrderedMap(),
		scope:        "0",
		failures:     map[int]bool{},
		outcomes:     pyjson.NewOrderedMap(),
		movieScopes:  map[string]bool{},
		failedScopes: map[string]bool{},
		status:       status,
		errorText:    errorText,
		organizer:    organizer,
	}
	for _, line := range lines {
		if strings.Contains(line, "JAVSP_PROGRESS ") {
			b.structured = true
			break
		}
	}
	for _, raw := range lines {
		b.consumeLine(raw)
	}
	if b.status == "succeeded" || b.status == "failed" || b.status == "cancelled" {
		b.finish(imageRetryRunning)
	}
	out := make([]*pyjson.OrderedMap, 0, b.entries.Len())
	for _, key := range b.entries.Keys() {
		value, _ := b.entries.Get(key)
		if entry, ok := value.(*pyjson.OrderedMap); ok {
			out = append(out, entry)
		}
	}
	return out
}

func (b *logEntryBuilder) finish(imageRetryRunning bool) {
	movieCount := 0
	for _, key := range b.entries.Keys() {
		if strings.HasSuffix(key, ":movie") {
			movieCount++
		}
	}
	if b.status == "succeeded" && len(b.outcomes.Keys()) > 0 {
		if b.movieTotal > movieCount {
			movieCount = b.movieTotal
		}
		if len(b.movieScopes) > movieCount {
			movieCount = len(b.movieScopes)
		}
		if len(b.outcomes.Keys()) > movieCount {
			movieCount = len(b.outcomes.Keys())
		}
	}
	for _, key := range append([]string(nil), b.entries.Keys()...) {
		value, _ := b.entries.Get(key)
		entry, _ := value.(*pyjson.OrderedMap)
		if entry == nil {
			continue
		}
		prefix := key
		if idx := strings.Index(key, ":"); idx >= 0 {
			prefix = key[:idx]
		}
		_, inOutcomes := b.outcomes.Get(prefix)
		keepOrganization := b.status == "succeeded" && movieCount > 1 && inOutcomes
		if strings.HasSuffix(key, ":task-result") {
			b.entries.Delete(key)
			continue
		}
		if strings.HasSuffix(key, ":movie-result") && (movieCount <= 1 || entry.String("level") == "success") && !keepOrganization {
			b.entries.Delete(key)
		}
	}
	message, level, detail := "", "", ""
	switch b.status {
	case "succeeded":
		message, level = "任务完成", "success"
	case "failed":
		message, level = "任务失败", "error"
		if b.errorText != "" {
			detail = ReadableError(b.errorText)
		}
	case "cancelled":
		message, level = "任务已停止", "muted"
	}
	if b.status == "succeeded" {
		message, level, detail = b.taskOutcome(message)
	}
	b.put("task-result", "result", message, level, detail)
	for _, key := range b.entries.Keys() {
		value, _ := b.entries.Get(key)
		entry, _ := value.(*pyjson.OrderedMap)
		if entry == nil || entry.String("level") != "running" {
			continue
		}
		if imageRetryRunning && entry.String("group") == "images" {
			continue
		}
		entry.Set("level", "muted")
		entry.Set("detail", "任务已结束，未收到此步骤的完成结果")
	}
}

func (b *logEntryBuilder) consumeLine(raw string) {
	line := strings.TrimSpace(raw)
	if marker := strings.Index(line, "JAVSP_PROGRESS "); marker >= 0 {
		b.traceback = false
		decoder := json.NewDecoder(bytes.NewReader([]byte(line[marker+len("JAVSP_PROGRESS "):])))
		decoder.UseNumber()
		var event map[string]any
		if err := decoder.Decode(&event); err != nil || event == nil {
			return
		}
		b.consumeEvent(event)
		return
	}
	if line == "" || separatorLineRe.MatchString(line) || strings.HasPrefix(line, "# Jav Scraper Package") {
		return
	}
	if strings.HasPrefix(line, "Traceback (most recent call last)") || strings.HasPrefix(line, `File "`) {
		b.traceback = true
		return
	}
	if b.traceback {
		if errorLineRe.MatchString(line) {
			b.traceback = false
		}
		return
	}
	if skipLineRe.MatchString(line) {
		return
	}
	if b.structured && (structuredLineRe.MatchString(line) || structuredCrawlRe.MatchString(line)) {
		return
	}
	if match := retainedLineRe.FindStringSubmatch(line); match != nil {
		reason := "existing_video"
		if match[1] == "资料与图片" {
			reason = "existing_assets"
		}
		b.remember("skipped", match[2], reason)
	}
	level := "info"
	for _, word := range []string{"失败", "无法", "异常", "错误"} {
		if strings.Contains(line, word) {
			level = "warning"
			break
		}
	}
	b.put("text:"+line, "notes", ReadableError(line), level, "")
}

func (b *logEntryBuilder) consumeEvent(event map[string]any) {
	stage, _ := event["stage"].(string)
	state, _ := event["status"].(string)
	if stage == "movie" || stage == "task" {
		if number, ok := event["total"].(json.Number); ok {
			if value, err := number.Int64(); err == nil && int(value) > b.movieTotal {
				b.movieTotal = int(value)
			}
		}
	}
	switch stage {
	case "notice":
		b.put("notice:"+pyStr(event["message"]), "notes", ReadableError(event["message"]), "info", "")
	case "movie":
		switch state {
		case "running":
			index, hasIndex := event["index"]
			if !hasIndex {
				index = b.entries.Len()
			}
			b.scope = pyStr(index)
			b.movieScopes[b.filmScope()] = true
			b.outcomes.Delete(b.filmScope())
			delete(b.failedScopes, b.filmScope())
			b.failures = map[int]bool{}
			indexValue := any(1)
			if v, ok := event["index"]; ok {
				indexValue = v
			}
			totalValue := any(1)
			if v, ok := event["total"]; ok {
				totalValue = v
			}
			b.put("movie", "process", fmt.Sprintf("刮削影片 %s/%s", pyStr(indexValue), pyStr(totalValue)), "info", "")
		case "failed":
			b.outcomes.Delete(b.filmScope())
			b.failedScopes[b.filmScope()] = true
			b.put("movie-result", "result", "影片刮削失败", "error", ReadableError(event["error"]))
		case "completed":
			_, hasOutcome := b.outcomes.Get(b.filmScope())
			if pyjson.Truthy(event["retained_existing"]) && !hasOutcome {
				b.remember("skipped", event["policy"], event["reason"])
			}
			message, level := "影片刮削完成", "success"
			if value, ok := b.outcomes.Get(b.filmScope()); ok {
				if outcome, ok := value.(map[string]any); ok {
					message, level = organizationResult(outcome)
				}
			}
			b.put("movie-result", "result", message, level, "")
		}
	case "scan":
		if state == "running" {
			b.put("scan", "process", "正在扫描影片", "running", "")
		} else {
			b.put("scan", "process", fmt.Sprintf("扫描完成 · %s 部影片", pyStr(event["total"])), "success", "")
		}
	case "metadata":
		title := event["title"]
		dvdid := event["dvdid"]
		prefix := "影片"
		if pyjson.Truthy(dvdid) {
			prefix = pyStr(dvdid)
		}
		suffix := " · 已识别番号"
		level := "info"
		if pyjson.Truthy(title) {
			suffix = " · " + pyStr(title)
			level = "success"
		}
		b.put("metadata", "process", prefix+suffix, level, "")
	case "crawler":
		name := strings.TrimPrefix(pyStrDefault(event["name"], ""), "javsp.web.")
		labels := map[string]string{"running": "抓取中", "success": "已取得资料", "failed": "失败", "timeout": "抓取超时", "not_found": "未找到", "duplicate": "存在多个匹配结果", "retrying": "正在重试", "skipped": "已跳过"}
		levels := map[string]string{"running": "running", "retrying": "running", "success": "success", "failed": "warning", "timeout": "warning", "not_found": "muted", "duplicate": "warning", "skipped": "muted"}
		label := labels[state]
		if label == "" {
			label = "抓取中"
		}
		level := levels[state]
		if level == "" {
			level = "info"
		}
		detail := ""
		if pyjson.Truthy(event["reason"]) && state != "not_found" {
			detail = ReadableError(event["reason"])
		}
		if state == "retrying" {
			attempt := any(1)
			if v, ok := event["attempt"]; ok {
				attempt = v
			}
			detail = fmt.Sprintf("第 %s 次重试 · %s", pyStr(attempt), detail)
		}
		b.put("crawler:"+name, "sources", name+" · "+label, level, detail)
	case "summary":
		if pyjson.Truthy(event["done"]) {
			b.put("summary", "process", "资料汇总完成", "success", "")
		} else {
			b.put("summary", "process", "正在汇总资料", "running", "")
		}
	case "copy":
		labels := map[string]string{"running": "正在抓取影片简介", "success": "已写入 DMM/FANZA 日文简介",
			"translated": "已写入中文简介并保留日文原文", "translation_failed": "简介翻译失败，保留日文原文",
			"failed": "简介抓取失败，已保留原有资料", "skipped": "没有可写入的日文简介"}
		levels := map[string]string{"running": "running", "success": "success", "translated": "success",
			"translation_failed": "warning", "failed": "warning", "skipped": "muted"}
		label := labels[state]
		if label == "" {
			label = "处理中"
		}
		level := levels[state]
		if level == "" {
			level = "info"
		}
		detail := ""
		if pyjson.Truthy(event["error"]) {
			detail = ReadableError(event["error"])
		}
		b.put("copy", "process", "影片简介 · "+label, level, detail)
	case "images":
		kind, _ := event["kind"].(string)
		done := pyIntLike(event["done"])
		total := pyIntLike(event["total"])
		switch kind {
		case "cover":
			message, level, detail := "正在下载封面", "running", ""
			switch state {
			case "failed":
				message, level = "封面下载失败", "warning"
				detail = ReadableError(event["error"])
			case "completed":
				if done > 0 {
					message, level = "封面已下载", "success"
				}
			default:
				if done > 0 {
					message, level = "封面已下载", "success"
				}
			}
			b.put("cover", "images", message, level, detail)
		case "fanart":
			current := pyIntLike(event["current"])
			switch state {
			case "failed":
				b.failures[current] = true
				b.put(fmt.Sprintf("fanart-error:%d", current), "images", fmt.Sprintf("第 %d 张剧照下载失败", current), "warning", ReadableError(event["error"]))
			case "completed":
				delete(b.failures, current)
				b.entries.Delete(fmt.Sprintf("%s:fanart-error:%d", b.scope, current))
			}
			notDownloaded := 0
			for index := range b.failures {
				if index <= done {
					notDownloaded++
				}
			}
			downloaded := done - notDownloaded
			if downloaded < 0 {
				downloaded = 0
			}
			message := fmt.Sprintf("剧照 · 已下载 %d/%d", downloaded, total)
			if len(b.failures) > 0 {
				message += fmt.Sprintf(" · %d 张失败", len(b.failures))
			}
			level := "running"
			if len(b.failures) > 0 {
				level = "warning"
			} else if done == total {
				level = "success"
			}
			b.put("fanart", "images", message, level, "")
		}
	case "image_retry":
		if state == "running" {
			b.scope += ":retry"
			b.failures = map[int]bool{}
		}
		messages := map[string]string{"running": "正在重新下载图片", "completed": "图片重新下载完成", "failed": "图片重新下载失败"}
		message := messages[state]
		if message == "" {
			message = "重新下载图片"
		}
		level := "running"
		if state == "failed" {
			level = "warning"
		} else if state == "completed" {
			level = "success"
		}
		detail := ""
		if pyjson.Truthy(event["error"]) {
			detail = ReadableError(event["error"])
		}
		b.put("image-retry", "images", message, level, detail)
	case "organization":
		if state == "skipped" {
			b.remember("skipped", event["policy"], event["reason"])
		}
	case "file_organizer":
		if pyjson.Truthy(event["replaced_existing"]) {
			b.remember("replaced", event["policy"], nil)
		}
	case "task":
		total := any(0)
		if v, ok := event["total"]; ok {
			total = v
		}
		message, level, detail := b.taskOutcome(fmt.Sprintf("任务完成 · 共处理 %s 部影片", pyStr(total)))
		b.put("task-result", "result", message, level, detail)
	}
}

// LogText mirrors task_logs.log_text.
func LogText(entries []*pyjson.OrderedMap) []string {
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry == nil {
			continue
		}
		message := entry.String("message")
		if detail := entry.String("detail"); detail != "" {
			message += "：" + detail
		}
		out = append(out, message)
	}
	return out
}
