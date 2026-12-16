package httpsrv

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

// Listener environment variable names (frozen from entry_tls.py).
const (
	CERT_ENV     = "JAVSP_WEB_TLS_CERTFILE"
	KEY_ENV      = "JAVSP_WEB_TLS_KEYFILE"
	TLS_PORT_ENV = "JAVSP_WEB_TLS_PORT"
	HOST_ENV     = "JAVSP_WEB_HOST"
	PORT_ENV     = "JAVSP_WEB_PORT"
	DEFAULT_PORT = 8090
)

// ListenerPlan mirrors entry_tls.ListenerPlan. TLSPort is 0 when there is no
// second TLS listener; CertFile/KeyFile are empty for plain HTTP.
type ListenerPlan struct {
	Host     string
	HTTPPort int
	TLSPort  int
	CertFile string
	KeyFile  string
}

// DualTLS reports whether a second HTTPS listener shares the same process.
func (p ListenerPlan) DualTLS() bool { return p.TLSPort != 0 }

// TLSOptions returns the uvicorn-equivalent mapping for compatibility tests.
func (p ListenerPlan) TLSOptions() map[string]string {
	if p.CertFile == "" || p.KeyFile == "" {
		return map[string]string{}
	}
	return map[string]string{"ssl_certfile": p.CertFile, "ssl_keyfile": p.KeyFile}
}

func parsePort(label, raw string) (int, error) {
	text := strings.TrimSpace(raw)
	port, err := strconv.Atoi(text)
	if err != nil || port < 1 || port > 65535 {
		shown := text
		if shown == "" {
			shown = "''"
		}
		return 0, fmt.Errorf("%s 必须是 1-65535 的整数：%s", label, shown)
	}
	return port, nil
}

// PlanListenersFrom resolves and validates every listener before serving
// (mirrors entry_tls.plan_listeners + tls_options error messages).
func PlanListenersFrom(getenv func(string) string) (ListenerPlan, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	cert := strings.TrimSpace(getenv(CERT_ENV))
	key := strings.TrimSpace(getenv(KEY_ENV))
	hasTLS := cert != "" && key != ""
	if !hasTLS {
		if cert != "" || key != "" {
			return ListenerPlan{}, fmt.Errorf("%s 与 %s 必须同时设置", CERT_ENV, KEY_ENV)
		}
	}
	if hasTLS {
		for _, item := range []struct{ label, value string }{{CERT_ENV, cert}, {KEY_ENV, key}} {
			info, err := os.Stat(item.value)
			if err != nil || info.IsDir() {
				return ListenerPlan{}, fmt.Errorf("%s 指向的文件不存在：%s", item.label, item.value)
			}
		}
	}
	rawTLSPort := strings.TrimSpace(getenv(TLS_PORT_ENV))
	if rawTLSPort != "" && !hasTLS {
		return ListenerPlan{}, fmt.Errorf("设置 %s 时必须同时设置 %s 与 %s", TLS_PORT_ENV, CERT_ENV, KEY_ENV)
	}
	rawPort := strings.TrimSpace(getenv(PORT_ENV))
	if rawPort == "" {
		rawPort = strconv.Itoa(DEFAULT_PORT)
	}
	httpPort, err := parsePort(PORT_ENV, rawPort)
	if err != nil {
		return ListenerPlan{}, err
	}
	tlsPort := 0
	if rawTLSPort != "" {
		tlsPort, err = parsePort(TLS_PORT_ENV, rawTLSPort)
		if err != nil {
			return ListenerPlan{}, err
		}
	}
	if tlsPort != 0 && tlsPort == httpPort {
		return ListenerPlan{}, fmt.Errorf("%s 不能与 %s 相同（%d）", TLS_PORT_ENV, PORT_ENV, httpPort)
	}
	host := strings.TrimSpace(getenv(HOST_ENV))
	if host == "" {
		host = "127.0.0.1"
	}
	plan := ListenerPlan{Host: host, HTTPPort: httpPort, TLSPort: tlsPort}
	if hasTLS {
		plan.CertFile, plan.KeyFile = cert, key
	}
	return plan, nil
}

// PlanListenersFromMap is a map-based helper for tests.
func PlanListenersFromMap(environ map[string]string) (ListenerPlan, error) {
	return PlanListenersFrom(func(key string) string { return environ[key] })
}

// PlanListeners reads the process environment.
func PlanListeners() (ListenerPlan, error) { return PlanListenersFrom(os.Getenv) }

// TLSEnabled mirrors entry_tls.tls_enabled.
func TLSEnabledFrom(getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	return strings.TrimSpace(getenv(CERT_ENV)) != "" && strings.TrimSpace(getenv(KEY_ENV)) != ""
}

// TLSEnabled reads the process environment.
func TLSEnabled() bool { return TLSEnabledFrom(os.Getenv) }

// DualTLSEnabled mirrors entry_tls.dual_tls_enabled.
func DualTLSEnabledFrom(getenv func(string) string) bool {
	if getenv == nil {
		getenv = os.Getenv
	}
	return TLSEnabledFrom(getenv) && strings.TrimSpace(getenv(TLS_PORT_ENV)) != ""
}

// DualTLSEnabled reads the process environment.
func DualTLSEnabled() bool { return DualTLSEnabledFrom(os.Getenv) }

// InternalSchemeFrom mirrors entry_tls.internal_scheme: loopback self-calls
// use the main HTTP port in dual mode and HTTPS only for single TLS mode.
func InternalSchemeFrom(getenv func(string) string) string {
	if getenv == nil {
		getenv = os.Getenv
	}
	if TLSEnabledFrom(getenv) && !DualTLSEnabledFrom(getenv) {
		return "https"
	}
	return "http"
}

// InternalScheme reads the process environment.
func InternalScheme() string { return InternalSchemeFrom(os.Getenv) }

func bindListener(host string, port int, label string) (net.Listener, error) {
	address := net.JoinHostPort(host, strconv.Itoa(port))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("%s 无法监听 %s:%d：%v", label, host, port, err)
	}
	return listener, nil
}

// Serve starts the listeners described by plan and blocks until ctx is
// cancelled or a listener fails. Both listeners use the same Server handler
// (and therefore the same in-memory SessionStore) with proxy headers disabled:
// forwarded headers are only honoured for explicitly configured trusted peers.
func (s *Server) Serve(ctx context.Context, plan ListenerPlan) error {
	if ctx == nil {
		ctx = context.Background()
	}
	handler := s.Handler()
	var tlsConfig *tls.Config
	if plan.CertFile != "" || plan.KeyFile != "" {
		cert, err := tls.LoadX509KeyPair(plan.CertFile, plan.KeyFile)
		if err != nil {
			return fmt.Errorf("HTTPS 证书或私钥无效：%v", err)
		}
		tlsConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	httpListener, err := bindListener(plan.Host, plan.HTTPPort, "HTTP")
	if err != nil {
		return err
	}
	var tlsListener net.Listener
	if plan.DualTLS() {
		raw, err := bindListener(plan.Host, plan.TLSPort, "HTTPS")
		if err != nil {
			_ = httpListener.Close()
			return err
		}
		if tlsConfig == nil {
			_ = raw.Close()
			_ = httpListener.Close()
			return fmt.Errorf("设置 %s 时必须同时设置 %s 与 %s", TLS_PORT_ENV, CERT_ENV, KEY_ENV)
		}
		tlsListener = tls.NewListener(raw, tlsConfig)
	} else if tlsConfig != nil {
		// Single TLS mode: the main port itself speaks HTTPS.
		httpListener = tls.NewListener(httpListener, tlsConfig)
	}

	servers := []*http.Server{
		{Handler: handler},
	}
	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	serveOn := func(server *http.Server, listener net.Listener) {
		defer wg.Done()
		err := server.Serve(listener)
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}
	wg.Add(1)
	go serveOn(servers[0], httpListener)
	if tlsListener != nil {
		servers = append(servers, &http.Server{Handler: handler})
		wg.Add(1)
		go serveOn(servers[1], tlsListener)
	}
	var serveErr error
	select {
	case <-ctx.Done():
	case serveErr = <-errCh:
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30_000_000_000)
	defer cancel()
	for _, server := range servers {
		_ = server.Shutdown(shutdownCtx)
	}
	wg.Wait()
	return serveErr
}

// ServeBlocking is Serve with a background context (signals handled by caller).
func (s *Server) ServeBlocking(plan ListenerPlan) error {
	return s.Serve(context.Background(), plan)
}

// BindAddress formats host:port for diagnostics.
func (p ListenerPlan) BindAddress(port int) string {
	return filepath.ToSlash(strings.TrimSpace(net.JoinHostPort(p.Host, strconv.Itoa(port))))
}
