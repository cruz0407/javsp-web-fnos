package taskscan

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/contracts/pyjson"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// updater.py parity: persisted update preferences and verified in-container
// application updates.
const (
	updateRepository = "apecme/javsp-web"
	updatesSubdir    = "updates"
)

var updateActiveStates = map[string]bool{"scheduled": true, "downloading": true, "restarting": true}

var (
	bataLabelRe          = regexp.MustCompile(`^bata\.\d{14}$`)
	versionTpl           = regexp.MustCompile(`^[vV]*(\d+)\.(\d+)\.(\d+)$`)
	digestSHA256         = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	manifestAcceptHeader = "application/vnd.oci.image.index.v1+json, application/vnd.docker.distribution.manifest.list.v2+json, application/vnd.oci.image.manifest.v1+json, application/vnd.docker.distribution.manifest.v2+json"
)

func newSHA256() hash.Hash { return sha256.New() }

// updateError mirrors updater.UpdateError (HTTP 409 on apply).
type updateError struct{ msg string }

func (e *updateError) Error() string { return e.msg }

// jsonDecode decodes JSON from a reader (numbers kept as json.Number).
func jsonDecode(r interface{ Read([]byte) (int, error) }, out any) error {
	decoder := json.NewDecoder(r)
	decoder.UseNumber()
	return decoder.Decode(out)
}

// ---------------------------------------------------------------------------
// state files (data/updates/<name>.json, data/update-settings.json)
// ---------------------------------------------------------------------------

func (s *Service) ensureUpdatesFolder() string {
	folder := filepath.Join(s.deps.DataDir, updatesSubdir)
	_ = os.MkdirAll(folder, 0o700)
	return folder
}

// readOrderedJSON parses a data/ JSON file keeping Python dict key order.
func (s *Service) readOrderedJSON(relPath string) *httpsrv.OrderedMap {
	raw, err := s.data.ReadBytes(relPath)
	if err != nil || len(raw) == 0 {
		return httpsrv.NewOrderedMap()
	}
	parsed, err := pyjson.ParseJSON(raw)
	if err != nil {
		return httpsrv.NewOrderedMap()
	}
	if obj, ok := parsed.(*httpsrv.OrderedMap); ok {
		return obj
	}
	return httpsrv.NewOrderedMap()
}

// readUpdateState mirrors updater.read_state.
func (s *Service) readUpdateState(name string) *httpsrv.OrderedMap {
	return s.readOrderedJSON(filepath.Join(updatesSubdir, name+".json"))
}

// writeUpdateState mirrors updater.write_state.
func (s *Service) writeUpdateState(name string, value any) error {
	s.ensureUpdatesFolder()
	return s.data.WriteJSON(filepath.Join(updatesSubdir, name+".json"), value)
}

// utcNowISO mirrors updater.now: datetime.now(timezone.utc).isoformat().
func (s *Service) utcNowISO() string {
	return tasks.FormatISO(s.now().UTC())
}

// releaseLabel resolves the effective release label (env > options > version).
func (s *Service) releaseLabel() string {
	if value := strings.TrimSpace(s.env("JAVSP_WEB_RELEASE_LABEL")); value != "" {
		return value
	}
	if value := strings.TrimSpace(s.deps.ReleaseLabel); value != "" {
		return value
	}
	return s.deps.Version
}

// currentVersion mirrors updater.current_version.
func (s *Service) currentVersion() string {
	return strings.TrimLeft(s.releaseLabel(), "vV")
}

// updateChannel mirrors updater.channel.
func (s *Service) updateChannel() string {
	if pyTruthy(mustGet(s.getUpdateSettings(), "experience_program")) {
		return "bata"
	}
	return "stable"
}

// mustGet returns the map value (nil when absent) for truthiness checks.
func mustGet(m *httpsrv.OrderedMap, key string) any {
	value, _ := m.Get(key)
	return value
}

// ---------------------------------------------------------------------------
// OrderedMap value accessors
// ---------------------------------------------------------------------------

func omString(m *httpsrv.OrderedMap, key string) string {
	value, ok := m.Get(key)
	if !ok || value == nil {
		return ""
	}
	switch v := value.(type) {
	case string:
		return v
	case pyjson.Number:
		return string(v)
	case json.Number:
		return string(v)
	default:
		return fmt.Sprint(v)
	}
}

func omFuncValue(m *httpsrv.OrderedMap, key string) any {
	value, _ := m.Get(key)
	return value
}

// ---------------------------------------------------------------------------
// update settings (storage.get_update_settings / save_update_settings)
// ---------------------------------------------------------------------------

func clampInt(value, lo, hi int) int {
	if value < lo {
		return lo
	}
	if value > hi {
		return hi
	}
	return value
}

func anyFloat(v any) (float64, bool) {
	switch t := v.(type) {
	case bool:
		if t {
			return 1, true
		}
		return 0, true
	case float64:
		return t, true
	case float32:
		return float64(t), true
	case int:
		return float64(t), true
	case int64:
		return float64(t), true
	case json.Number:
		f, err := strconv.ParseFloat(string(t), 64)
		return f, err == nil
	case pyjson.Number:
		f, err := strconv.ParseFloat(string(t), 64)
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		return f, err == nil
	}
	return 0, false
}

func anyIntStrict(v any) (int, bool) {
	f, ok := anyFloat(v)
	if !ok {
		return 0, false
	}
	if f != float64(int64(f)) {
		return 0, false
	}
	return int(int64(f)), true
}

// getUpdateSettings mirrors storage.get_update_settings.
func (s *Service) getUpdateSettings() *httpsrv.OrderedMap {
	saved := s.readOrderedJSON(tasks.FileUpdateSettings)
	interval := 24
	if raw, ok := saved.Get("check_interval_hours"); ok && raw != nil {
		if value, valid := anyIntStrict(raw); valid {
			interval = clampInt(value, 1, 168)
		}
	}
	checkEnabled := true
	if raw, ok := saved.Get("check_enabled"); ok && raw != nil {
		checkEnabled = pyTruthy(raw)
	}
	autoUpdate := false
	if raw, ok := saved.Get("auto_update"); ok && raw != nil {
		autoUpdate = pyTruthy(raw)
	}
	experienceDefault := strings.HasPrefix(strings.TrimLeft(s.env("JAVSP_WEB_RELEASE_LABEL"), "vV"), "bata.")
	experience := experienceDefault
	if raw, ok := saved.Get("experience_program"); ok && raw != nil {
		experience = pyTruthy(raw)
	}
	lastCheckAt := ""
	if raw, ok := saved.Get("last_check_at"); ok && raw != nil {
		lastCheckAt = omValueString(raw)
	}
	lastResult := map[string]any{}
	if raw, ok := saved.Get("last_result"); ok && raw != nil {
		if m := tasks.MapValue(raw); m != nil {
			lastResult = m
		}
	}
	return httpsrv.NewOrderedMap().
		Set("check_enabled", checkEnabled).
		Set("auto_update", autoUpdate).
		Set("experience_program", experience).
		Set("check_interval_hours", interval).
		Set("last_check_at", lastCheckAt).
		Set("last_result", lastResult)
}

func omValueString(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case pyjson.Number:
		return string(v)
	case json.Number:
		return string(v)
	default:
		return fmt.Sprint(v)
	}
}

// saveUpdateSettings mirrors storage.save_update_settings.
func (s *Service) saveUpdateSettings(settings map[string]any) *httpsrv.OrderedMap {
	current := s.getUpdateSettings()
	for _, key := range []string{"check_enabled", "auto_update", "experience_program"} {
		if raw, ok := settings[key]; ok {
			current.Set(key, pyTruthy(raw))
		}
	}
	interval := omIntValue(current, "check_interval_hours", 24)
	if raw, ok := settings["check_interval_hours"]; ok {
		if value, valid := anyIntStrict(raw); valid {
			interval = clampInt(value, 1, 168)
		}
	}
	current.Set("check_interval_hours", interval)
	if pyTruthy(omFuncValue(current, "auto_update")) {
		current.Set("check_enabled", true)
	}
	if raw, ok := settings["last_check_at"]; ok {
		current.Set("last_check_at", omValueString(raw))
	}
	if raw, ok := settings["last_result"]; ok {
		if m := tasks.MapValue(raw); m != nil {
			current.Set("last_result", m)
		}
	}
	s.ensureUpdatesFolder()
	_ = s.data.WriteJSON(tasks.FileUpdateSettings, current)
	return current
}

func omIntValue(m *httpsrv.OrderedMap, key string, fallback int) int {
	value, ok := m.Get(key)
	if !ok {
		return fallback
	}
	if n, valid := anyIntStrict(value); valid {
		return n
	}
	return fallback
}

// ---------------------------------------------------------------------------
// capabilities + job state
// ---------------------------------------------------------------------------

// updateCapability mirrors updater.capability.
func (s *Service) updateCapability() *httpsrv.OrderedMap {
	if s.appUpdateEnabled() {
		return httpsrv.NewOrderedMap().Set("supported", true).Set("mode", "app")
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return httpsrv.NewOrderedMap().Set("supported", false).
			Set("reason", "当前镜像尚不支持网页安装更新；请先手动更新一次 Docker 镜像。")
	}
	return httpsrv.NewOrderedMap().Set("supported", false).
		Set("reason", "当前安装方式只能检查更新。请下载新版程序并替换现有程序，保留 data 文件夹。")
}

// updateJob mirrors updater.job.
func (s *Service) updateJob() *httpsrv.OrderedMap {
	return s.readUpdateState("job")
}

// updateBusy mirrors updater.busy.
func (s *Service) updateBusy() bool {
	return updateActiveStates[omString(s.updateJob(), "status")]
}

// activeTaskRecords mirrors updater.active_tasks (task_store.recoverable truthy).
func (s *Service) activeTaskRecords(ctx context.Context) (bool, error) {
	if s.store == nil {
		return false, nil
	}
	records, err := s.store.Recoverable(ctx)
	if err != nil {
		return false, err
	}
	return len(records) > 0, nil
}

// ---------------------------------------------------------------------------
// network: Docker registry + GitHub
// ---------------------------------------------------------------------------

func (s *Service) registryGetJSON(ctx context.Context, rawURL string, headers map[string]string, out any) (http.Header, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return resp.Header, fmt.Errorf("更新源返回 HTTP %d", resp.StatusCode)
	}
	if err := jsonDecode(resp.Body, out); err != nil {
		return resp.Header, err
	}
	return resp.Header, nil
}

// registryTarget mirrors updater.registry_target.
func (s *Service) registryTarget(ctx context.Context, tag, architecture, variant string) (*httpsrv.OrderedMap, error) {
	var tokenResp map[string]any
	query := url.Values{}
	query.Set("service", "registry.docker.io")
	query.Set("scope", "repository:"+updateRepository+":pull")
	if _, err := s.registryGetJSON(ctx, s.authURL+"/token?"+query.Encode(), map[string]string{}, &tokenResp); err != nil {
		return nil, err
	}
	token := rawString(tokenResp, "token")
	base := s.regURL + "/v2/" + updateRepository
	headers := map[string]string{"Authorization": "Bearer " + token, "Accept": manifestAcceptHeader}
	var manifest map[string]any
	header, err := s.registryGetJSON(ctx, base+"/manifests/"+tag, headers, &manifest)
	if err != nil {
		return nil, err
	}
	digest := header.Get("Docker-Content-Digest")
	if architecture == "" {
		architecture = appArchitecture()
	}
	if rawManifests, ok := manifest["manifests"].([]any); ok {
		matched := ""
		for _, entry := range rawManifests {
			item := tasks.MapValue(entry)
			platform := tasks.MapValue(item["platform"])
			if platform == nil {
				continue
			}
			if rawString(platform, "os") != "linux" || rawString(platform, "architecture") != architecture {
				continue
			}
			if variant != "" && rawString(platform, "variant") != variant {
				continue
			}
			matched = rawString(item, "digest")
			break
		}
		if matched == "" {
			return nil, &updateError{"该版本尚未发布适合当前 CPU 架构的 Docker 镜像"}
		}
		digest = matched
		manifest = nil
		if _, err := s.registryGetJSON(ctx, base+"/manifests/"+digest, headers, &manifest); err != nil {
			return nil, err
		}
	}
	if !digestSHA256.MatchString(digest) {
		return nil, &updateError{"更新源未返回有效镜像摘要"}
	}
	configMap := tasks.MapValue(manifest["config"])
	configID := rawString(configMap, "digest")
	var configBlob map[string]any
	if _, err := s.registryGetJSON(ctx, base+"/blobs/"+configID, headers, &configBlob); err != nil {
		return nil, err
	}
	env := map[string]string{}
	containerConfig := tasks.MapValue(configBlob["config"])
	if rawEnv, ok := containerConfig["Env"].([]any); ok {
		for _, entry := range rawEnv {
			text, ok := entry.(string)
			if !ok {
				continue
			}
			if index := strings.Index(text, "="); index >= 0 {
				env[text[:index]] = text[index+1:]
			}
		}
	}
	version := strings.TrimLeft(env["JAVSP_WEB_RELEASE_LABEL"], "vV")
	if version == "" {
		return nil, &updateError{"更新镜像缺少版本标识，已停止自动安装"}
	}
	return httpsrv.NewOrderedMap().
		Set("target", version).
		Set("image", updateRepository+"@"+digest).
		Set("image_id", configID).
		Set("tag", tag).
		Set("commit", env["JAVSP_WEB_RELEASE_COMMIT"]), nil
}

func appArchitecture() string {
	// Python maps platform.machine() x86_64/AMD64 -> amd64, aarch64 -> arm64.
	switch runtime.GOARCH {
	case "amd64":
		return "amd64"
	case "arm64":
		return "arm64"
	default:
		return runtime.GOARCH
	}
}

// versionTuple mirrors updater.version_tuple.
func versionTuple(value string) (int, int, int, bool) {
	match := versionTpl.FindStringSubmatch(value)
	if match == nil {
		return 0, 0, 0, false
	}
	major, _ := strconv.Atoi(match[1])
	minor, _ := strconv.Atoi(match[2])
	patch, _ := strconv.Atoi(match[3])
	return major, minor, patch, true
}

func versionGreater(left [3]int, right [3]int) bool {
	for i := 0; i < 3; i++ {
		if left[i] != right[i] {
			return left[i] > right[i]
		}
	}
	return false
}

// checkUpdate mirrors updater.check.
func (s *Service) checkUpdate(ctx context.Context, force bool) (*httpsrv.OrderedMap, error) {
	s.checkMu.Lock()
	defer s.checkMu.Unlock()
	selected := s.updateChannel()
	current := s.currentVersion()
	cached := s.readUpdateState("check")
	if !force {
		if omString(cached, "channel") == selected && omString(cached, "current") == current {
			epoch, ok := anyFloat(omFuncValue(cached, "checked_epoch"))
			nowF := float64(s.now().UnixNano()) / 1e9
			if ok && nowF-epoch < 60 {
				return cached, nil
			}
		}
	}
	nowF := float64(s.now().UnixNano()) / 1e9
	result := httpsrv.NewOrderedMap().
		Set("channel", selected).
		Set("current", current).
		Set("checked_at", s.utcNowISO()).
		Set("checked_epoch", nowF).
		Set("available", false).
		Set("error", "")
	tag := "latest"
	if selected == "bata" {
		tag = "bata"
	}
	target, targetErr := s.registryTarget(ctx, tag, "", "")
	if targetErr == nil {
		targetVersion := omString(target, "target")
		if selected == "bata" && !bataLabelRe.MatchString(targetVersion) {
			targetErr = &updateError{"体验版镜像的版本信息不完整，请稍后重试或手动更新镜像"}
		} else if selected == "stable" {
			if _, _, _, ok := versionTuple(targetVersion); !ok {
				targetErr = &updateError{"正式版镜像的版本标识无效"}
			}
		}
	}
	if targetErr == nil {
		for _, key := range target.Keys() {
			value, _ := target.Get(key)
			result.Set(key, value)
		}
		targetVersion := omString(target, "target")
		switching := strings.HasPrefix(current, "bata.") != (selected == "bata")
		available := false
		if switching {
			available = true
		} else if selected == "bata" {
			available = targetVersion > current
		} else {
			leftMajor, leftMinor, leftPatch, leftOK := versionTuple(current)
			rightMajor, rightMinor, rightPatch, rightOK := versionTuple(targetVersion)
			available = leftOK && rightOK && versionGreater([3]int{rightMajor, rightMinor, rightPatch}, [3]int{leftMajor, leftMinor, leftPatch})
		}
		result.Set("available", available)
		result.Set("switching_channel", switching)
	} else {
		message := "无法连接更新源，请检查服务器网络后重试"
		var uerr *updateError
		if errors.As(targetErr, &uerr) {
			message = uerr.msg
		}
		result.Set("error", message)
	}
	if err := s.writeUpdateState("check", result); err != nil {
		return nil, err
	}
	return result, nil
}

// updateStatus mirrors updater.status.
func (s *Service) updateStatus(includeCapability bool) *httpsrv.OrderedMap {
	selected := s.updateChannel()
	result := s.readUpdateState("check")
	if omString(result, "channel") != selected || omString(result, "current") != s.currentVersion() {
		result = httpsrv.NewOrderedMap()
	}
	response := httpsrv.NewOrderedMap().
		Set("settings", s.getUpdateSettings()).
		Set("result", result).
		Set("job", s.updateJob()).
		Set("current", s.currentVersion()).
		Set("channel", selected)
	if includeCapability {
		response.Set("capability", s.updateCapability())
	}
	return response
}

// applyUpdate mirrors updater.apply.
func (s *Service) applyUpdate(ctx context.Context, automatic bool) (*httpsrv.OrderedMap, error) {
	s.updateMu.Lock()
	defer s.updateMu.Unlock()
	if updateActiveStates[omString(s.updateJob(), "status")] {
		return nil, &updateError{"已有更新正在执行"}
	}
	if automatic && !pyTruthy(mustGet(s.getUpdateSettings(), "auto_update")) {
		return nil, &updateError{"自动更新已关闭"}
	}
	active, err := s.activeTaskRecords(ctx)
	if err != nil {
		return nil, err
	}
	if active {
		return nil, &updateError{"当前还有刮削、排队或图片任务，请等待任务结束后更新"}
	}
	support := s.updateCapability()
	if !pyTruthy(mustGet(support, "supported")) {
		return nil, &updateError{msg: omString(support, "reason")}
	}
	info, err := s.checkUpdate(ctx, true)
	if err != nil {
		return nil, err
	}
	if message := omString(info, "error"); message != "" {
		return nil, &updateError{message}
	}
	if !pyTruthy(mustGet(info, "available")) {
		out := httpsrv.NewOrderedMap().Set("status", "current")
		for _, key := range info.Keys() {
			value, _ := info.Get(key)
			out.Set(key, value)
		}
		return out, nil
	}
	previous := s.updateJob()
	if automatic {
		prevStatus := omString(previous, "status")
		if omString(previous, "image") == omString(info, "image") &&
			(prevStatus == "failed" || prevStatus == "rolled_back" || prevStatus == "interrupted") {
			return nil, &updateError{"该镜像上次更新失败，已暂停自动重试；请检查后手动重试"}
		}
	}
	record := httpsrv.NewOrderedMap().
		Set("id", randomHex(32)).
		Set("mode", "app").
		Set("status", "scheduled").
		Set("message", "应用更新已排队").
		Set("image", omString(info, "image")).
		Set("target", omString(info, "target")).
		Set("channel", omString(info, "channel")).
		Set("automatic", automatic).
		Set("started_at", s.utcNowISO())
	if err := s.writeUpdateState("job", record); err != nil {
		return nil, err
	}
	s.scheduleAppUpdate(info, record)
	return record, nil
}

// UpdaterTick mirrors updater.scheduler_tick (60s worker loop body).
func (s *Service) UpdaterTick(ctx context.Context) error {
	settings := s.getUpdateSettings()
	if !pyTruthy(mustGet(settings, "check_enabled")) || s.updateBusy() {
		return nil
	}
	last := s.readUpdateState("check")
	interval := omIntValue(settings, "check_interval_hours", 24)
	epoch, _ := anyFloat(omFuncValue(last, "checked_epoch"))
	nowF := float64(s.now().UnixNano()) / 1e9
	due := omString(last, "channel") != s.updateChannel() ||
		omString(last, "current") != s.currentVersion() ||
		nowF-epoch >= float64(interval*3600)
	result := last
	if due {
		checked, err := s.checkUpdate(ctx, false)
		if err != nil {
			return err
		}
		result = checked
	}
	if pyTruthy(mustGet(settings, "auto_update")) && pyTruthy(mustGet(result, "available")) &&
		omString(result, "error") == "" && s.appUpdateEnabled() {
		if active, err := s.activeTaskRecords(ctx); err == nil && !active {
			// Failed images are not retried automatically on every tick; the
			// error is surfaced through the persisted job state.
			_, _ = s.applyUpdate(ctx, true)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// route handlers
// ---------------------------------------------------------------------------

// updateSettingsBody mirrors server.UpdateSettingsBody.
type updateSettingsBody struct {
	CheckEnabled       bool
	AutoUpdate         bool
	ExperienceProgram  bool
	CheckIntervalHours int
}

func parseUpdateSettingsBody(body map[string]any) (updateSettingsBody, bool) {
	out := updateSettingsBody{CheckEnabled: true, AutoUpdate: false, ExperienceProgram: false, CheckIntervalHours: 24}
	for _, item := range []struct {
		key string
		dst *bool
	}{{"check_enabled", &out.CheckEnabled}, {"auto_update", &out.AutoUpdate}, {"experience_program", &out.ExperienceProgram}} {
		raw, ok := body[item.key]
		if !ok {
			continue
		}
		value, valid := pydanticBool(raw)
		if !valid {
			return out, false
		}
		*item.dst = value
	}
	if raw, ok := body["check_interval_hours"]; ok {
		value, valid := anyIntStrict(raw)
		if !valid || value < 1 || value > 168 {
			return out, false
		}
		out.CheckIntervalHours = value
	}
	return out, true
}

func (s *Service) handleUpdateStatus(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, s.updateStatus(true))
}

func (s *Service) handleUpdateCheck(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := readCtx()
	defer cancel()
	result, err := s.checkUpdate(ctx, true)
	if err != nil {
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}

func (s *Service) handleUpdateApply(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := readCtx()
	defer cancel()
	result, err := s.applyUpdate(ctx, false)
	if err != nil {
		var uerr *updateError
		if errors.As(err, &uerr) {
			writeDetail(w, http.StatusConflict, uerr.msg)
			return
		}
		writeDetail(w, http.StatusInternalServerError, "Internal Server Error")
		return
	}
	s.writeJSON(w, http.StatusOK, result)
}

func (s *Service) handleUpdateSettings(w http.ResponseWriter, r *http.Request) {
	body, err := decodeBodyObject(r)
	if err != nil {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	parsed, valid := parseUpdateSettingsBody(body)
	if !valid {
		writeDetail(w, http.StatusUnprocessableEntity, "请求内容格式无效")
		return
	}
	switching := parsed.ExperienceProgram != (s.updateChannel() == "bata")
	s.saveUpdateSettings(map[string]any{
		"check_enabled":        parsed.CheckEnabled,
		"auto_update":          parsed.AutoUpdate,
		"experience_program":   parsed.ExperienceProgram,
		"check_interval_hours": parsed.CheckIntervalHours,
	})
	response := s.updateStatus(true)
	if switching {
		ctx, cancel := readCtx()
		defer cancel()
		activation, applyErr := s.applyUpdate(ctx, false)
		if applyErr != nil {
			var uerr *updateError
			if errors.As(applyErr, &uerr) {
				response.Set("activation_error", uerr.msg)
			} else {
				response.Set("activation_error", applyErr.Error())
			}
		} else {
			response.Set("activation", activation)
		}
		latest := s.updateStatus(true)
		for _, key := range latest.Keys() {
			value, _ := latest.Get(key)
			response.Set(key, value)
		}
	}
	s.writeJSON(w, http.StatusOK, response)
}
