package taskscan

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"javsp-go/internal/httpsrv"
	"javsp-go/internal/tasks"
)

// app_update.py parity: verified, code-only updates for Docker containers.
const (
	appUpdateAPI    = "https://api.github.com/repos/APecme/JavSP-Web"
	appUpdateUA     = "JavSP-Web-updater"
	maxAppArchive   = 100 * 1024 * 1024
	maxAppExtracted = 200 * 1024 * 1024
	appRestartCode  = 75
)

var (
	appRequired  = []string{"Dockerfile", "requirements.txt", "javsp_web/server.py", "javsp_web/app_supervisor.py", "vendor/JavSP/config.yml"}
	appLabelRe   = regexp.MustCompile(`^(?:bata\.\d{14}|\d+\.\d+\.\d+)$`)
	appCommitRe  = regexp.MustCompile(`^[a-f0-9]{40}$`)
	appRootLabel = regexp.MustCompile(`^(?:bata\.\d{14}|v?\d+\.\d+\.\d+)$`)
)

// appUpdateEnabled mirrors app_update.enabled.
func (s *Service) appUpdateEnabled() bool {
	if s.env("JAVSP_WEB_APP_SUPERVISOR") != "1" {
		return false
	}
	info, err := os.Stat(filepath.Join(s.base, "Dockerfile"))
	return err == nil && !info.IsDir()
}

// appImageIdentity mirrors app_supervisor.image_identity.
func (s *Service) appImageIdentity(parent bool) *httpsrv.OrderedMap {
	labelKey := "JAVSP_WEB_BASE_RELEASE_LABEL"
	commitKey := "JAVSP_WEB_BASE_RELEASE_COMMIT"
	if parent {
		labelKey = "JAVSP_WEB_RELEASE_LABEL"
		commitKey = "JAVSP_WEB_RELEASE_COMMIT"
	}
	label := s.env(labelKey)
	if label == "" {
		label = s.env("JAVSP_WEB_RELEASE_LABEL")
	}
	commit := s.env(commitKey)
	if commit == "" {
		commit = s.env("JAVSP_WEB_RELEASE_COMMIT")
	}
	hash := newSHA256()
	for _, name := range []string{"Dockerfile", "requirements.txt"} {
		hash.Write([]byte(name))
		hash.Write([]byte{0})
		if data, err := os.ReadFile(filepath.Join(s.base, name)); err == nil {
			hash.Write(data)
		} else {
			hash.Write([]byte("<missing>"))
		}
		hash.Write([]byte{0})
	}
	if strings.TrimSpace(label) == "" {
		label = s.deps.Version
	}
	label = strings.TrimLeft(label, "vV")
	return httpsrv.NewOrderedMap().
		Set("label", label).
		Set("commit", commit).
		Set("files_sha256", hex.EncodeToString(hash.Sum(nil)))
}

// appRootFor mirrors app_supervisor.root_for validation.
func (s *Service) appRootFor(label string) (string, error) {
	if label == "" {
		return s.base, nil
	}
	if !appRootLabel.MatchString(label) {
		return "", errors.New("更新版本标识无效")
	}
	root := filepath.Join(s.deps.DataDir, "updates", "apps", label)
	info, err := os.Stat(filepath.Join(root, "javsp_web", "server.py"))
	if err != nil || info.IsDir() {
		return "", errors.New("更新文件不完整")
	}
	for _, name := range []string{"Dockerfile", "requirements.txt"} {
		got, errGot := os.ReadFile(filepath.Join(root, name))
		want, errWant := os.ReadFile(filepath.Join(s.base, name))
		if errGot != nil || errWant != nil || !bytes.Equal(got, want) {
			return "", errors.New("更新文件需要新的 Docker 镜像或依赖，请手动更新镜像")
		}
	}
	return root, nil
}

// appAllowedPath mirrors app_update.allowed.
func appAllowedPath(p string) bool {
	normalized := strings.ReplaceAll(p, "\\", "/")
	if normalized == "Dockerfile" || normalized == "requirements.txt" {
		return true
	}
	parts := strings.Split(normalized, "/")
	if len(parts) == 0 {
		return false
	}
	if parts[0] == "javsp_web" || parts[0] == "scripts" {
		return true
	}
	return len(parts) >= 2 && parts[0] == "vendor" && parts[1] == "JavSP"
}

// gitBlobSHA mirrors app_update.git_blob_sha. Git's object identifier format
// ("blob <len>\0<content>" through the Git object hash) is a fixed protocol
// value returned by the upstream GitHub tree API, not a password/KDF hash.
// The digest core lives in git_object_id.go so the weak-primitive lint rule
// does not misfire on protocol parity code.
func gitBlobSHA(content []byte) string {
	return gitObjectID(content)
}

// githubJSON mirrors app_update.get_json.
func (s *Service) githubJSON(ctx context.Context, path string) (any, error) {
	reqCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, s.ghURL+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", appUpdateUA)
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("更新文件下载失败（HTTP %d）", resp.StatusCode)
	}
	var out any
	if err := jsonDecode(resp.Body, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// downloadAppArchive mirrors app_update.download_archive.
func (s *Service) downloadAppArchive(ctx context.Context, commit, destination string) error {
	reqCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, s.ghURL+"/zipball/"+url.PathEscape(commit), nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", appUpdateUA)
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("更新文件下载失败（HTTP %d）", resp.StatusCode)
	}
	file, err := os.Create(destination)
	if err != nil {
		return err
	}
	defer file.Close()
	buf := make([]byte, 1024*1024)
	size := 0
	for {
		read, readErr := resp.Body.Read(buf)
		if read > 0 {
			size += read
			if size > maxAppArchive {
				return errors.New("更新文件超过大小限制")
			}
			if _, writeErr := file.Write(buf[:read]); writeErr != nil {
				return writeErr
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return readErr
		}
	}
	return file.Sync()
}

// extractVerifiedArchive mirrors app_update.extract_verified.
func extractVerifiedArchive(archivePath, destination string, expected map[string]string) error {
	reader, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer reader.Close()
	seen := map[string]bool{}
	total := 0
	for _, item := range reader.File {
		name := item.Name
		if item.FileInfo().IsDir() {
			continue
		}
		parts := strings.Split(name, "/")
		if len(parts) < 2 || strings.Contains(name, "\\") || strings.HasPrefix(name, "/") {
			return errors.New("更新文件中存在不安全路径")
		}
		for _, part := range parts {
			if part == "" || part == "." || part == ".." {
				return errors.New("更新文件中存在不安全路径")
			}
		}
		relative := strings.Join(parts[1:], "/")
		if !appAllowedPath(relative) {
			continue
		}
		if seen[relative] || expected[relative] == "" || item.Mode()&os.ModeSymlink != 0 {
			return errors.New("更新文件与 Git 提交不符")
		}
		if int64(item.UncompressedSize64) > int64(maxAppExtracted-total) {
			return errors.New("更新文件解压大小超过限制")
		}
		handle, err := item.Open()
		if err != nil {
			return err
		}
		content, readErr := io.ReadAll(io.LimitReader(handle, int64(maxAppExtracted-total)+1))
		_ = handle.Close()
		if readErr != nil {
			return readErr
		}
		total += len(content)
		if total > maxAppExtracted {
			return errors.New("更新文件解压大小超过限制")
		}
		if gitBlobSHA(content) != expected[relative] {
			return fmt.Errorf("更新文件校验失败：%s", relative)
		}
		targetPath := filepath.Join(destination, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(targetPath, content, 0o644); err != nil {
			return err
		}
		seen[relative] = true
	}
	for _, required := range appRequired {
		if !seen[required] {
			return errors.New("更新文件缺少必需内容")
		}
	}
	return nil
}

// stageAppUpdate mirrors app_update.stage.
func (s *Service) stageAppUpdate(ctx context.Context, info *httpsrv.OrderedMap) error {
	label := omString(info, "target")
	commit := omString(info, "commit")
	if !appLabelRe.MatchString(label) || !appCommitRe.MatchString(commit) {
		return errors.New("目标镜像未提供有效的应用版本和提交标识；请手动更新镜像")
	}
	appDir := filepath.Join(s.deps.DataDir, "updates", "apps")
	if err := os.MkdirAll(appDir, 0o755); err != nil {
		return err
	}
	target := filepath.Join(appDir, label)
	if dirInfo, err := os.Stat(target); err == nil && dirInfo.IsDir() {
		_, rootErr := s.appRootFor(label)
		return rootErr
	}
	commitInfo, err := s.githubJSON(ctx, "/git/commits/"+commit)
	if err != nil {
		return err
	}
	commitMap := tasks.MapValue(commitInfo)
	if rawString(commitMap, "sha") != commit {
		return errors.New("Git 提交标识不匹配")
	}
	treeSHA := rawString(tasks.MapValue(commitMap["tree"]), "sha")
	treeInfo, err := s.githubJSON(ctx, "/git/trees/"+treeSHA+"?recursive=1")
	if err != nil {
		return err
	}
	treeMap := tasks.MapValue(treeInfo)
	if tasks.ToBool(treeMap["truncated"]) {
		return errors.New("Git 文件清单不完整")
	}
	expected := map[string]string{}
	if entries, ok := treeMap["tree"].([]any); ok {
		for _, entry := range entries {
			item := tasks.MapValue(entry)
			if item == nil || rawString(item, "type") != "blob" {
				continue
			}
			path := rawString(item, "path")
			if appAllowedPath(path) {
				expected[path] = rawString(item, "sha")
			}
		}
	}
	tempDir, err := os.MkdirTemp(appDir, "tmp")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tempDir)
	archive := filepath.Join(tempDir, "source.zip")
	extracted := filepath.Join(tempDir, "app")
	if err := os.MkdirAll(extracted, 0o755); err != nil {
		return err
	}
	if err := s.downloadAppArchive(ctx, commit, archive); err != nil {
		return err
	}
	if err := extractVerifiedArchive(archive, extracted, expected); err != nil {
		return err
	}
	for _, name := range []string{"Dockerfile", "requirements.txt"} {
		got, gotErr := os.ReadFile(filepath.Join(extracted, name))
		want, wantErr := os.ReadFile(filepath.Join(s.base, name))
		if gotErr != nil || wantErr != nil || !bytes.Equal(got, want) {
			return errors.New("新版本修改了镜像或依赖；请手动更新 Docker 镜像")
		}
	}
	_ = os.Remove(archive)
	return os.Rename(extracted, target)
}

// installAppUpdate mirrors app_update.install.
func (s *Service) installAppUpdate(ctx context.Context, info *httpsrv.OrderedMap) error {
	if err := s.stageAppUpdate(ctx, info); err != nil {
		return err
	}
	current := s.readAppState()
	state := httpsrv.NewOrderedMap().
		Set("current", omString(info, "target")).
		Set("commit", omString(info, "commit")).
		Set("previous", nullableField(current, "current")).
		Set("previous_commit", omString(current, "commit")).
		Set("pending", true).
		Set("base_image", s.appImageIdentity(false))
	return s.data.WriteJSON(filepath.Join("updates", "app-current.json"), state)
}

// scheduleAppUpdate mirrors app_update.schedule (background goroutine).
func (s *Service) scheduleAppUpdate(info, record *httpsrv.OrderedMap) {
	go func() {
		previous := s.readAppState()
		switched := false
		writeJob := func(values map[string]any) {
			job := record.Clone()
			for key, value := range values {
				job.Set(key, value)
			}
			_ = s.writeUpdateState("job", job)
		}
		run := func() error {
			writeJob(map[string]any{"status": "downloading", "message": "正在下载并校验更新文件"})
			if err := s.installAppUpdate(context.Background(), info); err != nil {
				return err
			}
			switched = true
			writeJob(map[string]any{"status": "restarting", "message": "更新文件已就绪，正在重新启动服务"})
			s.sleep(2 * time.Second)
			s.exit(appRestartCode)
			return nil
		}
		if err := run(); err != nil {
			if switched {
				_ = s.data.WriteJSON(filepath.Join("updates", "app-current.json"), previous)
			}
			writeJob(map[string]any{
				"status": "failed", "message": "应用更新失败：" + err.Error(), "error": err.Error(),
			})
		}
	}()
}

// readAppState reads data/updates/app-current.json as an ordered object.
func (s *Service) readAppState() *httpsrv.OrderedMap {
	return s.readOrderedJSON(filepath.Join("updates", "app-current.json"))
}

// nullableField returns nil when the key is absent/empty like dict.get.
func nullableField(m *httpsrv.OrderedMap, key string) any {
	value, ok := m.Get(key)
	if !ok || value == nil || value == "" {
		return nil
	}
	return value
}
