// Package sysupdate implements the personal one-click system update: a tiny
// admin-only API that asks the fixed Watchtower sidecar to pull the fixed
// JavSP image and recreate the JavSP container.
//
// Security boundary: the browser never sends a URL, command, image or token.
// The Watchtower base URL, bearer token and image repository come from the
// process environment only (JAVSP_UPDATE_URL / JAVSP_UPDATE_TOKEN /
// JAVSP_UPDATE_IMAGE), are validated once at startup, and the token is never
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

	Now     func() time.Time
	Client  *http.Client
	Timeout time.Duration
	Logf    func(format string, args ...any)
}

// Service holds the validated configuration and the in-memory request state.
type Service struct {
	url    string
	token  string
	image  string
	reason string // why the service is unconfigured (never contains the token)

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
		s.reason = urlReason
	case tokenReason != "":
		s.reason = tokenReason
	case imageReason != "":
		s.reason = imageReason
	default:
		s.url = base
		s.token = token
		s.image = image
	}
	return s
}

// NewFromEnv builds the service from the process environment, the reported
// application version and the release revision.
func NewFromEnv(version, revision string) *Service {
	return New(Options{
		URL:      os.Getenv(EnvURL),
		Token:    os.Getenv(EnvToken),
		Image:    os.Getenv(EnvImage),
		Version:  version,
		Revision: revision,
		Logf:     defaultLogf,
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

// Configured reports whether the fixed Watchtower configuration is valid.
func (s *Service) Configured() bool {
	return s != nil && s.url != "" && s.token != "" && s.image != ""
}

// Status is the browser-visible snapshot. It never contains the token or the
// Watchtower URL.
type Status struct {
	Configured    bool   `json:"configured"`
	Version       string `json:"version"`
	Revision      string `json:"revision"`
	StartedAt     string `json:"started_at"`
	Image         string `json:"image,omitempty"`
	Upgrading     bool   `json:"upgrading"`
	State         string `json:"state"`
	Detail        string `json:"detail,omitempty"`
	LastRequestAt string `json:"last_request_at,omitempty"`
	Hint          string `json:"hint,omitempty"`
}

// Status returns the current status snapshot.
func (s *Service) Status() Status {
	if s == nil {
		return Status{Configured: false, State: StateIdle, Hint: "升级服务未初始化"}
	}
	s.mu.Lock()
	upgrading := s.busy
	state := s.state
	detail := s.detail
	at := s.at
	s.mu.Unlock()
	if state == "" {
		state = StateIdle
	}
	out := Status{
		Configured: s.Configured(),
		Version:    s.version,
		Revision:   s.revision,
		StartedAt:  s.startedAt.UTC().Format(time.RFC3339Nano),
		Upgrading:  upgrading,
		State:      state,
		Detail:     detail,
	}
	if s.Configured() {
		out.Image = s.image
	} else {
		out.Hint = s.reason
		if out.Hint == "" {
			out.Hint = "未配置一键升级"
		}
	}
	if !at.IsZero() {
		out.LastRequestAt = at.UTC().Format(time.RFC3339Nano)
	}
	return out
}

// Begin records a new upgrade request and returns the trigger that performs
// the background Watchtower call. The caller must invoke trigger exactly once
// after the HTTP response has been written.
func (s *Service) Begin() (func(), error) {
	if !s.Configured() {
		reason := s.reason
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
