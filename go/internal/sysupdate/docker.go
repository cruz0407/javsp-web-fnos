package sysupdate

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"
)

// Docker socket mode constants. The JavSP container only ever needs the
// standard Docker socket mount; JAVSP_DOCKER_SOCKET is an optional host/ops
// override (for example a test socket) and never required in Compose.
const (
	EnvDockerSocket     = "JAVSP_DOCKER_SOCKET"
	DefaultDockerSocket = "/var/run/docker.sock"

	ModeDocker     = "docker"
	ModeWatchtower = "watchtower"

	// DockerSocketHint is the complete one-time instruction shown when the
	// socket is not mounted. It deliberately mentions no script, sidecar,
	// override file or environment variable.
	DockerSocketHint = "给 javsp-web-fnos 的 Compose volumes 加一行 /var/run/docker.sock:/var/run/docker.sock 后重启一次；以后无需命令"
	// DockerUnavailableHint is used when the socket file exists but the
	// daemon cannot be reached or the current container cannot be identified.
	DockerUnavailableHint = "Docker socket 不可用或无法识别当前 JavSP 容器；请确认 Compose 已挂载 /var/run/docker.sock 并允许容器访问后重启一次"

	helperNamePrefix = "javsp-self-updater-"
	helperScriptPath = "/app/scripts/docker_self_update.py"
	helperSocketDest = "/var/run/docker.sock"

	// Bounded runtime Docker re-probe policy. Startup still probes once; while
	// running, Status and update entry points retry only after the failure
	// backoff, and cache a healthy snapshot for the success TTL.
	dockerProbeTimeout        = 3 * time.Second
	dockerProbeSuccessTTL     = 30 * time.Second
	dockerProbeFailureBackoff = 3 * time.Second
)

var (
	// Probe failure classifications used only for choosing a fixed hint and a
	// safe log label; underlying daemon errors are never exposed to browsers.
	errDockerSocketMissing     = errors.New("docker socket missing")
	errDockerDaemonUnavailable = errors.New("docker daemon unavailable")
	errDockerSelfUnresolved    = errors.New("docker self container unresolved")
)

var (
	repoPattern       = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,199}(:[0-9]{1,5})?(/[a-z0-9][a-z0-9._-]{0,199})*$`)
	containerRefValid = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	dockerAuthValue   = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=-]{4,}`)
	dockerCredential  = regexp.MustCompile(`(?i)\b(authorization|access[_ ]?token|token|password|passwd|secret)\b\s*[:=]\s*[^\s,;]+`)
)

// DockerRunResult is the safe browser-visible outcome of a Docker-mode run.
type DockerRunResult struct {
	AlreadyLatest bool
	Accepted      bool
	TargetImage   string
	ImageRepo     string
	ImageTag      string
	ImageID       string
	TargetNote    string
	Detail        string
}

// DockerClient is a minimal Docker Engine API client over a Unix socket using
// only the Go standard library. It never accepts an arbitrary endpoint or
// repository from a browser request.
type DockerClient struct {
	socketPath string
	client     *http.Client
}

// newDockerClient builds a client dialing the Unix socket. transport is an
// optional test seam; production always passes nil and uses a unix dialer.
func newDockerClient(socketPath string, timeout time.Duration, transport http.RoundTripper) *DockerClient {
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	if transport == nil {
		path := socketPath
		transport = &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var dialer net.Dialer
				return dialer.DialContext(ctx, "unix", path)
			},
			DisableCompression: true,
		}
	}
	return &DockerClient{
		socketPath: socketPath,
		client: &http.Client{
			Transport: transport,
			Timeout:   timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func (c *DockerClient) do(ctx context.Context, method, path string, body []byte) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+path, reader)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	return resp.StatusCode, data, readErr
}

func (c *DockerClient) ping(ctx context.Context) error {
	status, _, err := c.do(ctx, http.MethodGet, "/_ping", nil)
	if err != nil {
		return err
	}
	if status != http.StatusOK {
		return fmt.Errorf("docker ping HTTP %d", status)
	}
	return nil
}

func (c *DockerClient) inspectContainer(ctx context.Context, ref string) (dockerContainer, int, error) {
	status, data, err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(ref)+"/json", nil)
	if err != nil {
		return dockerContainer{}, 0, err
	}
	if status != http.StatusOK {
		return dockerContainer{}, status, nil
	}
	var ctr dockerContainer
	if err := json.Unmarshal(data, &ctr); err != nil {
		return dockerContainer{}, status, err
	}
	return ctr, status, nil
}

func (c *DockerClient) inspectImage(ctx context.Context, ref string) (dockerImage, int, error) {
	// Repository names contain slashes and the tag contains a colon; Docker's
	// image inspect route accepts them literally in the path wildcard.
	status, data, err := c.do(ctx, http.MethodGet, "/images/"+ref+"/json", nil)
	if err != nil {
		return dockerImage{}, 0, err
	}
	if status != http.StatusOK {
		return dockerImage{}, status, nil
	}
	var img dockerImage
	if err := json.Unmarshal(data, &img); err != nil {
		return dockerImage{}, status, err
	}
	return img, status, nil
}

// pullImage pulls the fixed repository/tag and detects pull-stream errors
// Docker reports inside an HTTP 200 JSON event stream.
func (c *DockerClient) pullImage(ctx context.Context, repo, tag string) error {
	query := url.Values{}
	query.Set("fromImage", repo)
	query.Set("tag", tag)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker/images/create?"+query.Encode(), nil)
	if err != nil {
		return errors.New("无法构造镜像拉取请求")
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return errors.New("无法连接 Docker 守护进程拉取镜像")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
		return fmt.Errorf("拉取镜像失败（Docker HTTP %d%s）", resp.StatusCode, dockerMessageSuffix(data))
	}
	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 64*1024), 1<<20)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var event struct {
			Error       string `json:"error"`
			ErrorDetail struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		if err := json.Unmarshal(line, &event); err != nil {
			continue
		}
		message := strings.TrimSpace(event.Error)
		if message == "" {
			message = strings.TrimSpace(event.ErrorDetail.Message)
		}
		if message != "" {
			return fmt.Errorf("拉取镜像失败：%s", sanitizeDetail(message))
		}
	}
	if err := scanner.Err(); err != nil {
		return errors.New("拉取镜像流中断")
	}
	return nil
}

func (c *DockerClient) createContainer(ctx context.Context, name string, payload any) (string, int, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return "", 0, err
	}
	status, data, err := c.do(ctx, http.MethodPost, "/containers/create?name="+url.QueryEscape(name), body)
	if err != nil {
		return "", 0, err
	}
	if status != http.StatusCreated {
		return "", status, nil
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(data, &created); err != nil {
		return "", status, err
	}
	return created.ID, status, nil
}

func (c *DockerClient) startContainer(ctx context.Context, id string) error {
	status, data, err := c.do(ctx, http.MethodPost, "/containers/"+url.PathEscape(id)+"/start", nil)
	if err != nil {
		return err
	}
	if status == http.StatusNoContent || status == http.StatusNotModified || (status >= 200 && status < 300) {
		return nil
	}
	return fmt.Errorf("启动 helper 失败（Docker HTTP %d%s）", status, dockerMessageSuffix(data))
}

func (c *DockerClient) removeContainer(ctx context.Context, id string, force bool) error {
	value := "0"
	if force {
		value = "1"
	}
	status, _, err := c.do(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id)+"?force="+value, nil)
	if err != nil {
		return err
	}
	if status == http.StatusNoContent || status == http.StatusNotFound || (status >= 200 && status < 300) {
		return nil
	}
	return fmt.Errorf("移除 helper 失败（Docker HTTP %d）", status)
}

// containerHasFile asks Docker for a file from the (not yet started) helper
// container archive. It is how the running image is checked for the helper
// script before any container is stopped.
func (c *DockerClient) containerHasFile(ctx context.Context, id, path string) (bool, error) {
	status, data, err := c.do(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/archive?path="+url.QueryEscape(path), nil)
	if err != nil {
		return false, err
	}
	if status == http.StatusOK {
		return true, nil
	}
	if status == http.StatusNotFound {
		return false, nil
	}
	return false, fmt.Errorf("检查升级助手脚本失败（Docker HTTP %d%s）", status, dockerMessageSuffix(data))
}

// --- minimal inspect/status DTOs (only non-sensitive fields) ---

type dockerContainer struct {
	ID     string `json:"Id"`
	Name   string `json:"Name"`
	Image  string `json:"Image"`
	Config struct {
		Hostname string `json:"Hostname"`
		Image    string `json:"Image"`
	} `json:"Config"`
	State struct {
		Running bool   `json:"Running"`
		Status  string `json:"Status"`
	} `json:"State"`
}

type dockerImage struct {
	ID          string   `json:"Id"`
	RepoDigests []string `json:"RepoDigests"`
}

type dockerListEntry struct {
	ID    string   `json:"Id"`
	Names []string `json:"Names"`
	State string   `json:"State"`
}

// resolveSelf identifies the container running this process. Docker defaults
// the container hostname to the container's short ID, so the hostname is tried
// first as a container reference; if it was customized, all containers are
// inspected for a matching Config.Hostname (preferring a running one).
func (c *DockerClient) resolveSelf(ctx context.Context, hostname string) (dockerContainer, error) {
	hostname = strings.TrimSpace(hostname)
	if hostname == "" {
		return dockerContainer{}, errors.New("无法识别当前容器（主机名为空）")
	}
	if containerRefValid.MatchString(hostname) {
		ctr, status, err := c.inspectContainer(ctx, hostname)
		if err == nil && status == http.StatusOK && ctr.ID != "" {
			if strings.HasPrefix(ctr.ID, hostname) || ctr.Config.Hostname == hostname || strings.TrimPrefix(ctr.Name, "/") == hostname {
				if ctr.State.Running || ctr.State.Status == "" || ctr.State.Status == "running" {
					return ctr, nil
				}
			}
		}
	}
	status, data, err := c.do(ctx, http.MethodGet, "/containers/json?all=1", nil)
	if err != nil {
		return dockerContainer{}, errors.New("无法连接 Docker 守护进程")
	}
	if status != http.StatusOK {
		return dockerContainer{}, fmt.Errorf("Docker 容器列表返回 HTTP %d", status)
	}
	var entries []dockerListEntry
	if err := json.Unmarshal(data, &entries); err != nil {
		return dockerContainer{}, errors.New("无法解析 Docker 容器列表")
	}
	var fallback *dockerContainer
	for i, entry := range entries {
		if i >= 200 || entry.ID == "" {
			break
		}
		ctr, st, err := c.inspectContainer(ctx, entry.ID)
		if err != nil || st != http.StatusOK || ctr.ID == "" {
			continue
		}
		match := ctr.Config.Hostname == hostname
		if !match {
			for _, name := range entry.Names {
				if strings.TrimPrefix(name, "/") == hostname {
					match = true
					break
				}
			}
		}
		if !match {
			continue
		}
		if ctr.State.Running || ctr.State.Status == "running" {
			return ctr, nil
		}
		if fallback == nil {
			copy := ctr
			fallback = &copy
		}
	}
	if fallback != nil {
		return *fallback, nil
	}
	return dockerContainer{}, errors.New("无法识别当前 JavSP 容器")
}

// splitImageRepo derives the repository from the container's Config.Image,
// stripping any tag or digest. No value comes from a request.
func splitImageRepo(ref string) (repo, tag string, digest bool) {
	ref = strings.TrimSpace(ref)
	if i := strings.Index(ref, "@"); i >= 0 {
		repo = ref[:i]
		return repo, "", true
	}
	slash := strings.LastIndex(ref, "/")
	if colon := strings.LastIndex(ref, ":"); colon > slash {
		repo = ref[:colon]
		tag = ref[colon+1:]
		return repo, tag, false
	}
	return ref, "", false
}

func validRepo(repo string) bool {
	return repo != "" && repoPattern.MatchString(repo) && !strings.Contains(repo, "..") &&
		!strings.Contains(repo, "//") && !strings.HasSuffix(repo, "/")
}

// repoHasRegistryHost reports whether the repository's first path component is
// an explicit registry host (a dot, a port, or localhost). A single-segment
// name such as "javsp-local", an image ID repo "sha256", or "local/..." would
// otherwise be resolved against Docker Hub and pull the wrong repository.
func repoHasRegistryHost(repo string) bool {
	slash := strings.Index(repo, "/")
	if slash <= 0 {
		return false
	}
	host := repo[:slash]
	return host == "localhost" || strings.ContainsAny(host, ".:")
}

func sanitizeDetail(text string) string {
	text = strings.TrimSpace(text)
	var b strings.Builder
	for _, r := range text {
		if unicode.IsControl(r) {
			b.WriteRune(' ')
			continue
		}
		b.WriteRune(r)
	}
	out := strings.Join(strings.Fields(b.String()), " ")
	runes := []rune(out)
	if len(runes) > 240 {
		out = string(runes[:240]) + "…"
	}
	return out
}

// redactDetail removes common credential shapes (Authorization/Bearer values,
// token/password assignments) from Docker daemon error text before it reaches
// the browser or logs.
func redactDetail(text string) string {
	text = dockerAuthValue.ReplaceAllStringFunc(text, func(match string) string {
		parts := strings.Fields(match)
		if len(parts) != 2 || len(parts[1]) < 8 || !strings.ContainsAny(parts[1], "0123456789._~+/=-") {
			return match
		}
		return parts[0] + " ***"
	})
	text = dockerCredential.ReplaceAllString(text, "$1=***")
	return text
}

func dockerMessageSuffix(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	var payload struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(data, &payload) == nil && strings.TrimSpace(payload.Message) != "" {
		return "：" + sanitizeDetail(redactDetail(payload.Message))
	}
	return ""
}

func randomHelperSuffix() string {
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())[:12]
	}
	return hex.EncodeToString(buf[:])
}

func socketExists(path string) bool {
	if path == "" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return !info.IsDir()
}

func selfImageRepo(ctr dockerContainer) (repo string) {
	repo, _, _ = splitImageRepo(ctr.Config.Image)
	if !validRepo(repo) || !repoHasRegistryHost(repo) {
		return DefaultImage
	}
	return repo
}

func selfTargetNote(ctr dockerContainer, repo string) string {
	rawRepo, tag, digest := splitImageRepo(ctr.Config.Image)
	if repo == DefaultImage && rawRepo != DefaultImage {
		return "当前镜像为本地 tag 或镜像 ID，将升级到官方仓库 " + DefaultImage + ":latest（无需修改 Compose）"
	}
	if digest {
		return "当前镜像为不可变 digest 引用，将升级到 " + repo + ":latest"
	}
	if tag != "" && tag != "latest" {
		return "当前镜像 tag 为 " + sanitizeDetail(tag) + "，将升级到 " + repo + ":latest"
	}
	return ""
}

func dockerProbeHint(err error) string {
	if errors.Is(err, errDockerSocketMissing) {
		return DockerSocketHint
	}
	return DockerUnavailableHint
}

func dockerProbeKind(err error) string {
	switch {
	case errors.Is(err, errDockerSocketMissing):
		return "socket missing"
	case errors.Is(err, errDockerDaemonUnavailable):
		return "daemon unavailable"
	case errors.Is(err, errDockerSelfUnresolved):
		return "self container unresolved"
	default:
		return "unknown"
	}
}

func (s *Service) probeDocker(hostname string) (dockerContainer, error) {
	if s.dockerClient == nil {
		return dockerContainer{}, errDockerSocketMissing
	}
	if !s.dockerTransport && !socketExists(s.dockerSocket) {
		return dockerContainer{}, errDockerSocketMissing
	}
	ctx, cancel := context.WithTimeout(context.Background(), dockerProbeTimeout)
	defer cancel()
	if err := s.dockerClient.ping(ctx); err != nil {
		if !s.dockerTransport && !socketExists(s.dockerSocket) {
			return dockerContainer{}, errDockerSocketMissing
		}
		return dockerContainer{}, fmt.Errorf("%w: %v", errDockerDaemonUnavailable, err)
	}
	ctr, err := s.dockerClient.resolveSelf(ctx, hostname)
	if err != nil {
		return dockerContainer{}, fmt.Errorf("%w: %v", errDockerSelfUnresolved, err)
	}
	return ctr, nil
}

// refreshDockerIfNeeded re-probes Docker on a bounded cadence so a daemon that
// was briefly unavailable during startup recovers at runtime without a JavSP
// restart. Concurrent callers share one probe via probeMu; within the success
// TTL (or failure backoff) no Docker request is made. Time comes from s.now so
// tests can advance it deterministically.
func (s *Service) refreshDockerIfNeeded() {
	if s == nil {
		return
	}
	s.probeMu.Lock()
	defer s.probeMu.Unlock()

	s.dockerMu.RLock()
	client := s.dockerClient
	mode := s.mode
	next := s.dockerNextProbe
	s.dockerMu.RUnlock()
	// A missing socket needs a Compose change, and Watchtower fallback is
	// already configured; neither should dial Docker repeatedly.
	if client == nil || mode == ModeWatchtower {
		return
	}
	if !next.IsZero() && s.now().Before(next) {
		return
	}

	ctr, err := s.probeDocker(s.hostname)
	finished := s.now()
	s.dockerMu.Lock()
	if err == nil {
		s.mode = ModeDocker
		s.modeReason = ""
		s.dockerSelf = ctr
		s.dockerRepo = selfImageRepo(ctr)
		s.dockerNote = selfTargetNote(ctr, s.dockerRepo)
		s.dockerNextProbe = finished.Add(dockerProbeSuccessTTL)
	} else {
		if s.mode == ModeDocker {
			s.dockerSelf = dockerContainer{}
			s.dockerRepo = ""
			s.dockerNote = ""
			if s.watchtowerConfigured() {
				s.mode = ModeWatchtower
			} else {
				s.mode = ""
			}
		}
		s.modeReason = dockerProbeHint(err)
		s.dockerNextProbe = finished.Add(dockerProbeFailureBackoff)
		s.logf("docker probe failed: %s", dockerProbeKind(err))
	}
	s.dockerMu.Unlock()
}

// probeDocker is used at startup and by refreshDockerIfNeeded; the snapshot
// is only for status. Run always re-identifies the container and re-inspects
// before doing anything.
func (s *Service) refreshDockerSelf() (dockerContainer, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := s.dockerClient.ping(ctx); err != nil {
		return dockerContainer{}, errors.New("无法连接 Docker 守护进程")
	}
	return s.dockerClient.resolveSelf(ctx, s.hostname)
}

func (s *Service) dockerTarget(ctr dockerContainer) (repo, target string, note string) {
	repo = selfImageRepo(ctr)
	return repo, repo + ":latest", selfTargetNote(ctr, repo)
}

func (s *Service) isDockerMode() bool {
	if s == nil {
		return false
	}
	s.dockerMu.RLock()
	defer s.dockerMu.RUnlock()
	return s.mode == ModeDocker
}

// Mode reports the active mode ("docker" by default when available, or
// "watchtower" for the retained legacy configuration).
func (s *Service) Mode() string {
	if s == nil {
		return ""
	}
	s.dockerMu.RLock()
	defer s.dockerMu.RUnlock()
	return s.mode
}

// RunDocker performs the fixed direct-socket upgrade: identify the current
// container, pull the current image repository's latest tag, compare image
// IDs, and start a one-shot helper container to recreate this container.
func (s *Service) RunDocker() (DockerRunResult, error) {
	// Retry a failed startup probe before refusing; the same bounded cadence as
	// Status applies, so this does not add per-request Docker traffic.
	s.refreshDockerIfNeeded()
	if !s.isDockerMode() {
		reason := s.currentReason()
		if reason == "" {
			reason = DockerSocketHint
		}
		return DockerRunResult{}, fmt.Errorf("%w：%s", ErrNotConfigured, reason)
	}
	s.mu.Lock()
	if s.busy {
		s.mu.Unlock()
		return DockerRunResult{}, ErrBusy
	}
	s.busy = true
	s.state = StateRequested
	s.detail = "正在检查并拉取最新镜像"
	s.at = s.now()
	s.mu.Unlock()

	fail := func(markupState string, err error) (DockerRunResult, error) {
		detail := sanitizeDetail(err.Error())
		if detail == "" {
			detail = "Docker 升级失败"
		}
		s.mu.Lock()
		s.busy = false
		s.state = StateFailed
		s.detail = detail
		s.at = s.now()
		s.mu.Unlock()
		s.logf("docker update failed: %s", detail)
		return DockerRunResult{}, errors.New(detail)
	}

	ctr, err := s.refreshDockerSelf()
	if err != nil {
		return fail(StateFailed, err)
	}
	repo, target, note := s.dockerTarget(ctr)
	timeout := s.dockerTimeout
	if timeout <= 0 {
		timeout = 8 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	if err := s.dockerClient.pullImage(ctx, repo, "latest"); err != nil {
		return fail(StateFailed, err)
	}
	img, status, err := s.dockerClient.inspectImage(ctx, target)
	if err != nil {
		return fail(StateFailed, errors.New("拉取后无法检查最新镜像"))
	}
	if status != http.StatusOK || img.ID == "" {
		return fail(StateFailed, fmt.Errorf("拉取后无法检查最新镜像（Docker HTTP %d）", status))
	}
	s.mu.Lock()
	s.detail = "正在创建升级助手容器"
	s.at = s.now()
	s.mu.Unlock()
	if img.ID == ctr.Image {
		s.mu.Lock()
		s.busy = false
		s.state = StateIdle
		s.detail = "已是最新版本"
		s.at = s.now()
		s.mu.Unlock()
		return DockerRunResult{
			AlreadyLatest: true,
			TargetImage:   target,
			ImageRepo:     repo,
			ImageTag:      "latest",
			ImageID:       img.ID,
			TargetNote:    note,
			Detail:        "已是最新版本",
		}, nil
	}

	// Prefer the freshly pulled image for the helper: it carries the latest
	// helper script (including image Env merging) instead of the container's
	// old image logic. Fall back to the current image only when the new image
	// predates or lacks the helper script.
	helperID, helperName, err := s.createHelper(ctx, img.ID, ctr, img.ID, target)
	if err != nil {
		return fail(StateFailed, err)
	}
	if helperID == "" {
		helperID, helperName, err = s.createHelper(ctx, ctr.Image, ctr, img.ID, target)
		if err != nil {
			return fail(StateFailed, err)
		}
	}
	if helperID == "" {
		return fail(StateFailed, errors.New("升级助手脚本缺失，当前镜像与最新镜像都不包含 "+helperScriptPath+"；现有容器未改动"))
	}
	if err := s.dockerClient.startContainer(ctx, helperID); err != nil {
		_ = s.dockerClient.removeContainer(context.Background(), helperID, true)
		return fail(StateFailed, fmt.Errorf("无法启动升级助手：%s", sanitizeDetail(err.Error())))
	}
	_ = helperName
	detail := "已开始拉取最新镜像并重建容器，容器将短暂重启"
	s.mu.Lock()
	s.busy = true
	s.state = StateAccepted
	s.detail = detail
	s.at = s.now()
	s.mu.Unlock()
	return DockerRunResult{
		Accepted:    true,
		TargetImage: target,
		ImageRepo:   repo,
		ImageTag:    "latest",
		ImageID:     img.ID,
		TargetNote:  note,
		Detail:      detail,
	}, nil
}

// createHelper creates one candidate helper container from candidateImage and
// verifies the helper script exists in that image before returning. A missing
// script returns ("", "", nil) so the caller can try the new image.
func (s *Service) createHelper(ctx context.Context, candidateImage string, ctr dockerContainer, newImageID, target string) (string, string, error) {
	hostSocketPath := s.dockerSocket
	if hostSocketPath == "" {
		hostSocketPath = DefaultDockerSocket
	}
	oldName := strings.TrimPrefix(ctr.Name, "/")
	if oldName == "" {
		oldName = ctr.ID
	}
	payload := map[string]any{
		"Image":      candidateImage,
		"Entrypoint": []string{"python3"},
		"Cmd": []string{
			helperScriptPath,
			"--socket", helperSocketDest,
			"--old-id", ctr.ID,
			"--old-name", oldName,
			"--new-image", newImageID,
			"--new-image-ref", target,
		},
		"HostConfig": map[string]any{
			"AutoRemove":  true,
			"NetworkMode": "none",
			"Binds":       []string{hostSocketPath + ":" + helperSocketDest},
		},
	}
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		name := helperNamePrefix + randomHelperSuffix()
		id, status, err := s.dockerClient.createContainer(ctx, name, payload)
		if err != nil {
			return "", "", errors.New("无法创建升级助手容器")
		}
		if status == http.StatusConflict {
			lastErr = errors.New("升级助手名称冲突")
			continue
		}
		if status != http.StatusCreated || id == "" {
			_ = lastErr
			return "", "", fmt.Errorf("无法创建升级助手容器（Docker HTTP %d）", status)
		}
		exists, err := s.dockerClient.containerHasFile(ctx, id, helperScriptPath)
		if err != nil {
			_ = s.dockerClient.removeContainer(context.Background(), id, true)
			return "", "", err
		}
		if !exists {
			_ = s.dockerClient.removeContainer(context.Background(), id, true)
			return "", "", nil
		}
		return id, name, nil
	}
	if lastErr != nil {
		return "", "", lastErr
	}
	return "", "", errors.New("无法创建升级助手容器")
}
