// Package sysupdate implements the personal one-click system update: a tiny
// admin-only API that upgrades the running JavSP container.
//
// Default mode uses the mounted Docker socket (/var/run/docker.sock, optional
// host override JAVSP_DOCKER_SOCKET): the process identifies its own container,
// pulls the current image repository's fixed latest tag over the Docker Engine
// API, and starts a one-shot helper container that recreates this container.
//
// The legacy Watchtower configuration (JAVSP_UPDATE_URL / JAVSP_UPDATE_TOKEN /
// JAVSP_UPDATE_IMAGE) is retained for compatibility but is never required and
// is not shown by the settings page.
//
// Security boundary: the browser never sends a URL, command, image or token.
// The repository is derived from the current container's Config.Image (default
// ghcr.io/cruz0407/javsp-web-fnos), the tag is always latest, and no request
// value reaches Docker or the helper. Tokens and configuration are never
// returned by the API or written to logs.
package sysupdate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"runtime/debug"
	"strings"
	"sync"
	"time"
)

// Environment variables read once when the service is built.
const (
	EnvURL   = "JAVSP_UPDATE_URL"
	EnvToken = "JAVSP_UPDATE_TOKEN"
	EnvImage = "JAVSP_UPDATE_IMAGE"

	// EnvRevision is the release commit stamped into the container image by
	// the fnOS workflow (ARG JAVSP_WEB_RELEASE_COMMIT).
	EnvRevision = "JAVSP_WEB_RELEASE_COMMIT"
)

// DefaultImage is the fixed GHCR repository published from main. The
// Watchtower ?image= selector takes the repository without the :latest tag.
const DefaultImage = "ghcr.io/cruz0407/javsp-web-fnos"

// DefaultTimeout bounds the background Watchtower request. Watchtower may
// answer only after it finished pulling and recreating the container, so the
// old process is normally killed long before this fires; a timeout is treated
// as "the update was probably triggered" rather than a hard failure.
const DefaultTimeout = 60 * time.Second

// Request states reported to the browser (in-memory only; the container
// restart naturally resets them).
const (
	StateIdle      = "idle"
	StateRequested = "requested"
	StateAccepted  = "accepted"
	StateFailed    = "failed"
)

var (
	// ErrNotConfigured is returned by Begin when the fixed Watchtower
	// URL/token/image configuration is absent or invalid.
	ErrNotConfigured = errors.New("系统一键升级未配置")
	// ErrBusy is returned when another upgrade request is still in flight.
	ErrBusy = errors.New("升级请求已在进行中")

	imagePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._/-]{0,199}(:[A-Za-z0-9][A-Za-z0-9._-]{0,127})?$`)
)

// Options carries the resolved environment plus injectable test seams. URL,
// Token and Image are plain environment values; the rest are optional.
type Options struct {
	URL      string
	Token    string
	Image    string
	Version  string
	Revision string

	// Now is the injectable clock used for request timestamps and for the
	// Docker runtime re-probe TTL/backoff scheduling.
	Now     func() time.Time
	Client  *http.Client
	Timeout time.Duration
	Logf    func(format string, args ...any)

	// Direct Docker socket mode. DockerSocket empty means the default path is
	// checked; Hostname defaults to os.Hostname(); DockerTransport and
	// DockerTimeout are optional test/operation seams.
	DockerSocket    string
	Hostname        string
	DockerTransport http.RoundTripper
	DockerTimeout   time.Duration
}

// Service holds the validated configuration and the in-memory request state.
type Service struct {
	url   string
	token string
	image string

	// validationReason is why legacy Watchtower env configuration is invalid
	// (never contains the token). noLegacyEnv reports a clean environment so
	// the personal default shows only the one-line Compose socket hint.
	validationReason string
	noLegacyEnv      bool

	// Docker mode state is guarded by dockerMu because runtime re-probes can
	// update it while handlers read Status.
	dockerMu        sync.RWMutex
	mode            string
	modeReason      string
	dockerClient    *DockerClient
	dockerSocket    string
	dockerTransport bool
	hostname        string
	dockerTimeout   time.Duration
	dockerSelf      dockerContainer
	dockerRepo      string
	dockerNote      string
	dockerNextProbe time.Time

	// probeMu singleflights runtime Docker probes so concurrent Status calls
	// share one bounded probe instead of each dialing the daemon.
	probeMu sync.Mutex

	version   string
	revision  string
	startedAt time.Time

	now     func() time.Time
	client  *http.Client
	timeout time.Duration
	logf    func(format string, args ...any)

	mu     sync.Mutex
	busy   bool
	state  string
	detail string
	at     time.Time
}

// New validates the supplied configuration and builds the service. It never
// fails: an invalid configuration keeps the service unconfigured and Status()
// reports a safe hint.
func New(opts Options) *Service {
	s := &Service{
		version:   strings.TrimSpace(opts.Version),
		revision:  strings.TrimSpace(opts.Revision),
		now:       opts.Now,
		client:    opts.Client,
		timeout:   opts.Timeout,
		logf:      opts.Logf,
		state:     StateIdle,
		startedAt: time.Now(),
	}
	if s.now == nil {
		s.now = time.Now
	}
	s.startedAt = s.now()
	if s.logf == nil {
		s.logf = func(string, ...any) {}
	}
	if s.timeout <= 0 {
		s.timeout = DefaultTimeout
	}
	if s.client == nil {
		// Redirects are not followed: the bearer token must only ever reach
		// the configured Watchtower origin.
		s.client = &http.Client{
			Timeout: s.timeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
	}

	base, urlReason := validateBaseURL(opts.URL)
	token, tokenReason := validateToken(opts.Token)
	image := strings.TrimSpace(opts.Image)
	if image == "" {
		image = DefaultImage
	}
	imageReason := ""
	if !imagePattern.MatchString(image) || strings.Contains(image, "..") {
		imageReason = EnvImage + " 无效（必须是合法的镜像仓库名）"
		image = ""
	}
	switch {
	case urlReason != "":
		s.validationReason = urlReason
	case tokenReason != "":
		s.validationReason = tokenReason
	case imageReason != "":
		s.validationReason = imageReason
	default:
		s.url = base
		s.token = token
		s.image = image
	}
	// The personal default no longer asks for Watchtower env vars; show only
	// the one-line Compose socket mount instruction from a clean environment.
	// Partially supplied legacy env keeps its validation hint.
	s.noLegacyEnv = strings.TrimSpace(opts.URL) == "" && strings.TrimSpace(opts.Token) == "" && strings.TrimSpace(opts.Image) == ""

	s.hostname = strings.TrimSpace(opts.Hostname)
	if s.hostname == "" {
		s.hostname, _ = os.Hostname()
	}
	s.dockerTimeout = opts.DockerTimeout
	socketPath := strings.TrimSpace(opts.DockerSocket)
	if opts.DockerTransport != nil && socketPath == "" {
		socketPath = DefaultDockerSocket
	}
	if socketPath != "" {
		s.dockerSocket = socketPath
		s.dockerTransport = opts.DockerTransport != nil
		if !socketExists(socketPath) && !s.dockerTransport {
			s.modeReason = DockerSocketHint
		} else {
			s.dockerClient = newDockerClient(socketPath, 10*time.Minute, opts.DockerTransport)
			if ctr, err := s.probeDocker(s.hostname); err == nil {
				s.mode = ModeDocker
				s.dockerSelf = ctr
				s.dockerRepo = selfImageRepo(ctr)
				s.dockerNote = selfTargetNote(ctr, s.dockerRepo)
				s.dockerNextProbe = s.now().Add(dockerProbeSuccessTTL)
			} else {
				// A daemon that is briefly unavailable at container startup
				// (for example while the host is still booting) is retried at
				// runtime; a missing socket still requires a Compose change.
				s.modeReason = dockerProbeHint(err)
				s.dockerNextProbe = s.now().Add(dockerProbeFailureBackoff)
				s.logf("docker probe at startup failed: %s", dockerProbeKind(err))
			}
		}
	}
	if s.mode == "" && s.watchtowerConfigured() {
		s.mode = ModeWatchtower
	}
	return s
}

func (s *Service) watchtowerConfigured() bool {
	return s.url != "" && s.token != "" && s.image != ""
}

// NewFromEnv builds the service from the process environment, the reported
// application version and the release revision.
func NewFromEnv(version, revision string) *Service {
	socket := strings.TrimSpace(os.Getenv(EnvDockerSocket))
	if socket == "" {
		socket = DefaultDockerSocket
	}
	return New(Options{
		URL:          os.Getenv(EnvURL),
		Token:        os.Getenv(EnvToken),
		Image:        os.Getenv(EnvImage),
		Version:      version,
		Revision:     revision,
		Logf:         defaultLogf,
		DockerSocket: socket,
	})
}

func defaultLogf(format string, args ...any) {
	// Messages are fixed strings (or safe HTTP status codes) and never carry
	// the token, Authorization header or request URL.
	log.Printf("javsp system-update: "+format, args...)
}

// RevisionFromEnv returns the release commit stamped into the image, falling
// back to the Go build info (empty for -buildvcs=false builds).
func RevisionFromEnv() string {
	if value := strings.TrimSpace(os.Getenv(EnvRevision)); value != "" {
		return value
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" && strings.TrimSpace(setting.Value) != "" {
				return strings.TrimSpace(setting.Value)
			}
		}
	}
	return ""
}

func validateBaseURL(raw string) (string, string) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", EnvURL + " 未设置"
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", EnvURL + " 无效（必须是 http(s) 地址）"
	}
	if parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" {
		return "", EnvURL + " 无效（不能包含凭据、查询参数或片段）"
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	return parsed.String(), ""
}

func validateToken(raw string) (string, string) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", EnvToken + " 未设置"
	}
	if len(value) > 512 || strings.ContainsAny(value, "\r\n\t ") {
		return "", EnvToken + " 无效（包含不允许的空白或控制字符）"
	}
	return value, ""
}

// Configured reports whether either the direct Docker socket mode or the
// retained legacy Watchtower configuration is valid.
func (s *Service) Configured() bool {
	if s == nil {
		return false
	}
	s.dockerMu.RLock()
	defer s.dockerMu.RUnlock()
	return s.configuredLocked()
}

func (s *Service) configuredLocked() bool {
	return s.mode == ModeDocker || s.mode == ModeWatchtower
}

// reasonLocked returns the safe hint for the current unconfigured state.
// Docker probe failures take precedence, then legacy validation hints, and a
// clean environment falls back to the one-line Compose socket instruction.
func (s *Service) reasonLocked() string {
	if s.modeReason != "" {
		return s.modeReason
	}
	if !s.noLegacyEnv && s.validationReason != "" {
		return s.validationReason
	}
	return DockerSocketHint
}

// currentReason returns the safe unconfigured hint under the Docker lock.
func (s *Service) currentReason() string {
	if s == nil {
		return DockerSocketHint
	}
	s.dockerMu.RLock()
	defer s.dockerMu.RUnlock()
	return s.reasonLocked()
}

type dockerStatusSnapshot struct {
	mode   string
	reason string
	self   dockerContainer
	repo   string
	note   string
}

func (s *Service) dockerSnapshot() dockerStatusSnapshot {
	s.dockerMu.RLock()
	defer s.dockerMu.RUnlock()
	return dockerStatusSnapshot{
		mode:   s.mode,
		reason: s.reasonLocked(),
		self:   s.dockerSelf,
		repo:   s.dockerRepo,
		note:   s.dockerNote,
	}
}

// Status is the browser-visible snapshot. It never contains the token or the
// Watchtower URL.
type Status struct {
	Configured      bool   `json:"configured"`
	Mode            string `json:"mode,omitempty"`
	DockerAvailable bool   `json:"docker_available"`
	Version         string `json:"version"`
	Revision        string `json:"revision"`
	StartedAt       string `json:"started_at"`
	Image           string `json:"image,omitempty"`
	ImageTag        string `json:"image_tag,omitempty"`
	TargetImage     string `json:"target_image,omitempty"`
	ImageID         string `json:"image_id,omitempty"`
	TargetNote      string `json:"target_note,omitempty"`
	Upgrading       bool   `json:"upgrading"`
	State           string `json:"state"`
	Detail          string `json:"detail,omitempty"`
	LastRequestAt   string `json:"last_request_at,omitempty"`
	Hint            string `json:"hint,omitempty"`
}

// Status returns the current status snapshot. Reading Status retries a
// previously failed Docker startup probe once its bounded backoff has elapsed,
// so a daemon that was briefly unavailable during boot recovers without
// restarting JavSP.
func (s *Service) Status() Status {
	if s == nil {
		return Status{Configured: false, State: StateIdle, Hint: "升级服务未初始化"}
	}
	s.refreshDockerIfNeeded()
	s.mu.Lock()
	upgrading := s.busy
	state := s.state
	detail := s.detail
	at := s.at
	s.mu.Unlock()
	if state == "" {
		state = StateIdle
	}
	snap := s.dockerSnapshot()
	out := Status{
		Configured:      snap.mode == ModeDocker || snap.mode == ModeWatchtower,
		Mode:            snap.mode,
		DockerAvailable: snap.mode == ModeDocker,
		Version:         s.version,
		Revision:        s.revision,
		StartedAt:       s.startedAt.UTC().Format(time.RFC3339Nano),
		Upgrading:       upgrading,
		State:           state,
		Detail:          detail,
	}
	switch snap.mode {
	case ModeDocker:
		repo := snap.repo
		if repo == "" {
			repo = DefaultImage
		}
		out.Image = repo
		out.ImageTag = "latest"
		out.TargetImage = repo + ":latest"
		out.ImageID = snap.self.Image
		out.TargetNote = snap.note
	case ModeWatchtower:
		out.Image = s.image
	default:
		out.Hint = snap.reason
		if out.Hint == "" {
			out.Hint = DockerSocketHint
		}
	}
	if !at.IsZero() {
		out.LastRequestAt = at.UTC().Format(time.RFC3339Nano)
	}
	return out
}

// Begin records a new legacy Watchtower upgrade request and returns the
// trigger that performs the background Watchtower call. The caller must invoke
// trigger exactly once after the HTTP response has been written.
func (s *Service) Begin() (func(), error) {
	if !s.Configured() {
		reason := s.currentReason()
		if reason == "" {
			reason = "缺少升级组件配置"
		}
		return nil, fmt.Errorf("%w：%s", ErrNotConfigured, reason)
	}
	s.mu.Lock()
	if s.busy {
		s.mu.Unlock()
		return nil, ErrBusy
	}
	s.busy = true
	s.state = StateRequested
	s.detail = "升级请求已发送，正在等待升级组件处理"
	s.at = s.now()
	s.mu.Unlock()
	return s.callWatchtower, nil
}

// callWatchtower performs the single fixed Watchtower API call. It never
// accepts caller-supplied parameters and always releases the busy flag.
func (s *Service) callWatchtower() {
	state, detail := s.requestUpdate()
	s.mu.Lock()
	s.busy = false
	s.state = state
	s.detail = detail
	s.at = s.now()
	s.mu.Unlock()
	if state == StateFailed {
		s.logf("watchtower update request failed: %s", detail)
	}
}

func (s *Service) requestUpdate() (string, string) {
	// Only the fixed path and the fixed repository configured from the
	// environment are used; nothing from the HTTP request reaches this URL.
	endpoint := s.url + "/v1/update?image=" + url.QueryEscape(s.image)
	ctx, cancel := context.WithTimeout(context.Background(), s.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return StateFailed, "无法构造升级组件请求"
	}
	req.Header.Set("Authorization", "Bearer "+s.token)
	req.Header.Set("Accept", "application/json")
	resp, err := s.client.Do(req)
	if err != nil {
		return classifyTransportError(err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		return StateAccepted, "升级组件已接受请求，容器即将重启"
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return StateFailed, fmt.Sprintf("升级组件拒绝重定向（HTTP %d）", resp.StatusCode)
	default:
		return StateFailed, fmt.Sprintf("升级组件返回 HTTP %d", resp.StatusCode)
	}
}

// classifyTransportError separates "connection cut because Watchtower already
// restarted the container / is pulling" from "Watchtower is unreachable".
func classifyTransportError(err error) (string, string) {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return StateAccepted, "升级组件未在超时前响应，容器可能正在重启"
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return StateAccepted, "升级组件未在超时前响应，容器可能正在重启"
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return StateAccepted, "升级组件连接中断，容器可能正在重启"
	}
	text := err.Error()
	if strings.Contains(text, "connection reset") || strings.Contains(text, "broken pipe") ||
		strings.Contains(text, "EOF") || strings.Contains(text, "wsarecv") {
		return StateAccepted, "升级组件连接中断，容器可能正在重启"
	}
	return StateFailed, "无法连接升级组件（请检查 Watchtower 容器是否运行）"
}
