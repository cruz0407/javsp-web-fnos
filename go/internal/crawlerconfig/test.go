package crawlerconfig

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/contracts"
	"javsp-go/internal/sidecar"
	"javsp-go/internal/tasks"
)

// crawlerTestMarker mirrors server._CRAWLER_TEST_MARKER.
const crawlerTestMarker = "JAVSP_WEB_CRAWLER_TEST "

// crawlerTestScript mirrors server._CRAWLER_TEST_SCRIPT verbatim: the
// single-source test runs one crawler against an explicit ID inside the Python
// crawler sidecar and prints every MovieInfo field as one marker line.
const crawlerTestScript = `
import json
import logging
import sys

MARKER = "JAVSP_WEB_CRAWLER_TEST "
logging.basicConfig(stream=sys.stdout, level=logging.INFO, format="%(levelname)s %(name)s: %(message)s")
name, input_value = sys.argv[-2:]
result = {"crawler": name, "input_value": input_value, "data": {}, "error": ""}
try:
    from javsp.datatype import MovieInfo
    from javsp.crawler_sources import custom_directory, custom_paths, load_crawler
    parse_data = load_crawler(name, custom_paths(custom_directory()).get(name)).parse_data
    movie = MovieInfo(input_value)
    from javsp.network_budget import network_deadline
    from javsp.flaresolverr import manual_budget
    from javsp.config import Cfg
    network = Cfg().network
    budget = 80
    if getattr(network, 'flaresolverr_enabled', False) is True:
        budget += 2 * (network.flaresolverr_timeout + 15)
    with network_deadline(manual_budget(network, budget)):
        parse_data(movie)
    result["data"] = vars(movie)
except Exception as exc:
    result["error"] = str(exc) or exc.__class__.__name__
print(MARKER + json.dumps(result, ensure_ascii=False, default=str))
`

// CrawlerTestRequest is the validated POST /api/crawler-config/test body.
type CrawlerTestRequest struct {
	Name       string
	InputValue string
	PresetID   string
	PresetName string
	TaskID     string
}

// CrawlerTestEnv carries the optional collaborators of the single-source test.
// Everything except PythonPath/VendorDir/DataDir is optional: missing pieces
// degrade exactly like the Python code without that subsystem (no manual
// browser scope, no CookieCloud snapshot, no task record).
type CrawlerTestEnv struct {
	PythonPath  string
	VendorDir   string
	DataDir     string
	Scopes      *sidecar.ScopeManager
	CookieStore *sidecar.CookieCloudStore
	CookieSync  *sidecar.CookieCloudSync
	TaskStore   *tasks.TaskStore
	Store       *Store
	Now         func() time.Time
}

// CrawlerTestResult is the frozen response object of the single-source test.
// Field order matches the Python dict (crawler, input_value, task_id, data,
// error, output) — the crawler script result is merged first, then task_id and
// output are attached, matching result["task_id"] = ...; result["output"] = ...
type CrawlerTestResult struct {
	Crawler    string         `json:"crawler"`
	InputValue string         `json:"input_value"`
	Data       map[string]any `json:"data"`
	Error      string         `json:"error"`
	TaskID     string         `json:"task_id"`
	Output     string         `json:"output"`
	Raw        map[string]any `json:"-"`
	// failureShape marks the branches where Python returns a literal dict
	// (crawler, input_value, task_id, data, error, output) instead of mutating
	// the script result dict.
	failureShape bool `json:"-"`
}

// FailureShape reports whether the payload uses the literal failure dict order.
func (r CrawlerTestResult) FailureShape() bool { return r.failureShape }

// crawlerTestFailurePayload is the literal dict order of server.test_crawler's
// timeout/no-marker/exception branches.
type crawlerTestFailurePayload struct {
	Crawler    string         `json:"crawler"`
	InputValue string         `json:"input_value"`
	TaskID     string         `json:"task_id"`
	Data       map[string]any `json:"data"`
	Error      string         `json:"error"`
	Output     string         `json:"output"`
}

// CrawlerTestTimeout computes the frozen test timeout:
// 90 + 2*(flaresolverr_timeout+15) when FlareSolverr is enabled plus
// 2*(manual_browser_timeout+5) when the manual browser is enabled.
func CrawlerTestTimeout(config map[string]any) int {
	network := mapValue(mapValue(config)["network"])
	if network == nil {
		return 90
	}
	total := 90
	if flag, _ := network["flaresolverr_enabled"].(bool); flag {
		timeout := 60
		if value, ok := intValue(network["flaresolverr_timeout"]); ok {
			timeout = value
		}
		total += 2 * (timeout + 15)
	}
	if flag, _ := network["manual_browser_enabled"].(bool); flag {
		timeout := 180
		if value, ok := intValue(network["manual_browser_timeout"]); ok {
			timeout = value
		}
		total += 2 * (timeout + 5)
	}
	return total
}

func mapValue(value any) map[string]any {
	if m, ok := value.(map[string]any); ok {
		return m
	}
	return nil
}

func intValue(value any) (int, bool) {
	switch v := value.(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case float64:
		return int(v), true
	case json.Number:
		n, err := strconv.Atoi(v.String())
		return n, err == nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		return n, err == nil
	}
	return 0, false
}

// ChoiceEnv mirrors tasks._crawler_choice_env: resolve same-name versions once
// for the worker process. Names come from copy_crawlers, every selection group
// and the extra names; retired names are mapped to their replacement first.
func (s *Store) ChoiceEnv(vendorDir string, config map[string]any, extra []string) map[string]string {
	ctx := s.LoadContext(vendorDir, nil)
	return s.ChoiceEnvWithContext(ctx, config, extra)
}

// ChoiceEnvWithContext is ChoiceEnv using an already-loaded decision context.
func (s *Store) ChoiceEnvWithContext(ctx Context, config map[string]any, extra []string) map[string]string {
	names := make([]string, 0, 16)
	if copywriting := mapValue(mapValue(config)["copywriting"]); copywriting != nil {
		names = append(names, ResolveCopyCrawlers(copywriting["copy_crawlers"])...)
	}
	if crawler := mapValue(mapValue(config)["crawler"]); crawler != nil {
		if selection, ok := crawler["selection"].(map[string]any); ok {
			keys := make([]string, 0, len(selection))
			for key := range selection {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				for _, name := range toStringList(selection[key]) {
					names = append(names, trimSpace(name))
				}
			}
		}
	}
	for _, name := range extra {
		names = append(names, trimSpace(name))
	}
	migrated := make([]string, 0, len(names))
	for _, name := range names {
		if name == "" {
			continue
		}
		if replacement := RetiredCrawlers[name]; replacement != "" {
			name = replacement
		}
		migrated = append(migrated, name)
	}
	return SourceChoiceMap(migrated, ctx.BuiltIns, ctx.Custom, ctx.Disabled, ctx.Decisions)
}

// RunCrawlerTest mirrors server.test_crawler's subprocess execution: it writes
// the effective preset config to a temp YAML file, registers a manual-browser
// scope when enabled, snapshots CookieCloud cookies, creates the short-lived
// crawler_test task record, runs `python -c <script> -c <cfg> <name> <value>`
// with cwd=VendorDir and returns the marker line result.
func RunCrawlerTest(ctx context.Context, env CrawlerTestEnv, req CrawlerTestRequest, config map[string]any) (CrawlerTestResult, error) {
	if strings.TrimSpace(env.PythonPath) == "" {
		return CrawlerTestResult{}, errors.New("单源测试未装配 Python 解释器")
	}
	now := time.Now
	if env.Now != nil {
		now = env.Now
	}
	network := mapValue(mapValue(config)["network"])
	manualEnabled := false
	if network != nil {
		manualEnabled, _ = network["manual_browser_enabled"].(bool)
	}
	timeoutSeconds := CrawlerTestTimeout(config)
	taskID := req.TaskID
	if taskID == "" {
		taskID = "crawler-test-" + randomHex(12)
	}
	configPath, err := writeCrawlerTestConfig(config)
	if err != nil {
		return emptyCrawlerTestResult(req, taskID, err.Error()), nil
	}
	defer func() { _ = os.Remove(configPath) }()
	cookiePath := ""
	defer func() {
		if cookiePath != "" {
			_ = os.Remove(cookiePath)
		}
	}()
	// One session-scoped task record: the inspector can open it by id while
	// this request waits, and its scope is exactly this task.
	if env.TaskStore != nil {
		if existing, err := env.TaskStore.Record(ctx, taskID, false); err == nil && len(existing) > 0 {
			return emptyCrawlerTestResult(req, taskID, "测试任务编号已被占用"), nil
		}
		record := tasks.Task{}
		created := now().UTC().Format("2006-01-02T15:04:05Z")
		manual := map[string]any{}
		if network != nil {
			manual = network
		}
		presetName := req.PresetName
		if presetName == "" {
			presetName = req.PresetID
		}
		record["id"] = taskID
		record["task_type"] = "crawler_test"
		record["name"] = "单源测试：" + req.Name
		record["file_name"] = strings.TrimSpace(req.InputValue)
		record["input_directory"] = ""
		record["size_bytes"] = 0
		record["status"] = "running"
		record["created_at"] = created
		record["started_at"] = created
		record["finished_at"] = nil
		record["error"] = nil
		record["source"] = "crawler_test"
		record["preset_id"] = req.PresetID
		record["preset_name"] = presetName
		record["config_path"] = configPath
		record["network"] = manual
		record["log_tail"] = []any{"单源测试已开始：" + req.Name + " 测试 " + strings.TrimSpace(req.InputValue)}
		record["crawler_test"] = map[string]any{
			"crawler": req.Name, "input_value": strings.TrimSpace(req.InputValue), "preset_id": req.PresetID,
		}
		_ = env.TaskStore.Upsert(ctx, record)
		defer func() {
			if _, err := env.TaskStore.Delete(ctx, taskID); err != nil {
				_ = err
			}
		}()
	}
	environ := append([]string{}, os.Environ()...)
	if manualEnabled && env.Scopes != nil {
		manualTimeout := 180
		if value, ok := intValue(network["manual_browser_timeout"]); ok {
			manualTimeout = value
		}
		for key, value := range env.Scopes.RegisterScope(taskID, manualTimeout) {
			environ = setEnv(environ, key, value)
		}
	}
	customDir := filepath.Join(env.DataDir, tasks.DirCrawlers)
	pythonPath := customDir + string(os.PathListSeparator) + env.VendorDir + string(os.PathListSeparator) + os.Getenv("PYTHONPATH")
	environ = setEnv(environ, "PYTHONPATH", pythonPath)
	environ = setEnv(environ, contracts.EnvCustomCrawlers, customDir)
	absData, err := filepath.Abs(env.DataDir)
	if err != nil {
		absData = env.DataDir
	}
	environ = setEnv(environ, contracts.EnvDataDir, absData)
	// server.test_crawler passes every disabled built-in name (sorted JSON).
	encodedDisabled, _ := json.Marshal(sortedBoolKeys(disabledBuiltIns(env)))
	environ = setEnv(environ, "JAVSP_WEB_DISABLED_BUILT_INS", string(encodedDisabled))
	choices := map[string]string{}
	if env.Store != nil {
		choices = env.Store.ChoiceEnv(env.VendorDir, config, []string{req.Name})
	}
	encodedChoices, _ := json.Marshal(choices)
	environ = setEnv(environ, "JAVSP_WEB_SOURCE_CHOICES", string(encodedChoices))
	cookieWarning := ""
	if env.CookieStore != nil && env.CookieSync != nil {
		settings := env.CookieStore.Settings(true)
		if settings.Enabled {
			cookies, err := env.CookieSync.SyncedCookies(settings, false, 10*time.Second)
			if err != nil {
				cookieWarning = "CookieCloud 同步失败，测试将不携带登录 Cookie：" + err.Error()
			} else {
				if path, err := writeCookieSnapshot(cookies); err == nil {
					cookiePath = path
					environ = setEnv(environ, contracts.EnvCookieCloudFile, path)
				}
			}
		}
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSeconds)*time.Second)
	defer cancel()
	cmd := exec.CommandContext(runCtx, env.PythonPath, "-c", crawlerTestScript, "-c", configPath, req.Name, strings.TrimSpace(req.InputValue))
	cmd.Env = environ
	cmd.Dir = env.VendorDir
	outputBytes, runErr := cmd.CombinedOutput()
	output := string(outputBytes)
	if runCtx.Err() == context.DeadlineExceeded {
		result := emptyCrawlerTestResult(req, taskID, "爬虫测试超时（"+strconv.Itoa(timeoutSeconds)+" 秒）")
		return result, nil
	}
	if runErr != nil {
		var exitErr *exec.ExitError
		if !errors.As(runErr, &exitErr) {
			return emptyCrawlerTestResult(req, taskID, runErr.Error()), nil
		}
	}
	resultLine := ""
	for _, line := range reverseLines(output) {
		if strings.HasPrefix(line, crawlerTestMarker) {
			resultLine = line
			break
		}
	}
	if resultLine == "" {
		return CrawlerTestResult{
			Crawler: req.Name, InputValue: strings.TrimSpace(req.InputValue), TaskID: taskID,
			Data: map[string]any{}, Error: "爬虫测试未返回结果", Output: tailRunes(output, 40000),
			failureShape: true,
		}, nil
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(strings.TrimPrefix(resultLine, crawlerTestMarker)), &parsed); err != nil {
		return emptyCrawlerTestResult(req, taskID, err.Error()), nil
	}
	result := crawlerTestResultFromMap(req, taskID, parsed)
	result.Output = tailRunes(strings.TrimSpace(strings.Replace(output, resultLine, "", 1)), 40000)
	if cookieWarning != "" {
		result.Output = strings.TrimSpace(cookieWarning + "\n" + result.Output)
	}
	return result, nil
}

func emptyCrawlerTestResult(req CrawlerTestRequest, taskID, message string) CrawlerTestResult {
	return CrawlerTestResult{
		Crawler: req.Name, InputValue: strings.TrimSpace(req.InputValue), TaskID: taskID,
		Data: map[string]any{}, Error: message, Output: "", failureShape: true,
	}
}

// crawlerTestResultFromMap folds the script's dict into the frozen response
// shape: crawler, input_value, task_id, data, error, output (unknown script
// keys are kept in Raw only).
func crawlerTestResultFromMap(req CrawlerTestRequest, taskID string, parsed map[string]any) CrawlerTestResult {
	result := CrawlerTestResult{
		Crawler: req.Name, InputValue: strings.TrimSpace(req.InputValue), TaskID: taskID,
		Data: map[string]any{}, Raw: parsed,
	}
	if name, ok := parsed["crawler"].(string); ok && name != "" {
		result.Crawler = name
	}
	if value, ok := parsed["input_value"].(string); ok && value != "" {
		result.InputValue = value
	}
	if data, ok := parsed["data"].(map[string]any); ok {
		result.Data = data
	}
	if message, ok := parsed["error"].(string); ok {
		result.Error = message
	}
	if output, ok := parsed["output"].(string); ok {
		result.Output = output
	}
	return result
}

func disabledBuiltIns(env CrawlerTestEnv) map[string]bool {
	if env.Store == nil {
		return map[string]bool{}
	}
	return env.Store.DisabledBuiltIns()
}

func writeCrawlerTestConfig(config map[string]any) (string, error) {
	text, err := tasks.DumpYAML(config)
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp("", "javsp-crawler-test-*.yml")
	if err != nil {
		return "", err
	}
	path := file.Name()
	if _, err := file.WriteString(text); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func writeCookieSnapshot(cookies sidecar.Cookies) (string, error) {
	data, err := json.Marshal(cookies)
	if err != nil {
		return "", err
	}
	file, err := os.CreateTemp("", "javsp-crawler-test-cookie-*.json")
	if err != nil {
		return "", err
	}
	path := file.Name()
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return "", err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func setEnv(environ []string, key, value string) []string {
	prefix := key + "="
	for i, entry := range environ {
		if strings.HasPrefix(entry, prefix) {
			environ[i] = prefix + value
			return environ
		}
	}
	return append(environ, prefix+value)
}

func reverseLines(text string) []string {
	lines := strings.Split(text, "\n")
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	return lines
}

func tailRunes(text string, limit int) string {
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[len(runes)-limit:])
}

func randomHex(nbytes int) string {
	buf := make([]byte, nbytes)
	if _, err := rand.Read(buf); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(buf)
}
