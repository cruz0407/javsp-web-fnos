package wire

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"

	"javsp-go/internal/httpsrv"
)

// Serve binds the frozen listener plan (plain HTTP, single TLS on the main
// port, or dual HTTP + second TLS port) and serves App.Handler, i.e. the wire
// routes mounted in front of httpsrv.
//
// httpsrv.Server.Serve serves httpsrv's own mux, which would bypass every
// route wire mounts (crawlerconfig, verif, channel health, cookiecloud, ...), so
// the assembled app serves its outer handler here with the same listener plan,
// TLS rules, Chinese error messages and graceful shutdown as httpsrv.Serve.
func (a *App) Serve(ctx context.Context) error {
	plan, err := a.Listeners()
	if err != nil {
		return err
	}
	return a.ServePlan(ctx, plan)
}

// ServePlan is Serve with an explicit listener plan (tests, custom plans).
func (a *App) ServePlan(ctx context.Context, plan httpsrv.ListenerPlan) error {
	if ctx == nil {
		ctx = context.Background()
	}
	handler := a.Handler
	if handler == nil {
		handler = a.Server.Handler()
	}
	var tlsConfig *tls.Config
	if plan.CertFile != "" || plan.KeyFile != "" {
		cert, err := tls.LoadX509KeyPair(plan.CertFile, plan.KeyFile)
		if err != nil {
			return fmt.Errorf("HTTPS 证书或私钥无效：%v", err)
		}
		tlsConfig = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	}
	httpListener, err := bindPlanListener(plan.Host, plan.HTTPPort, "HTTP")
	if err != nil {
		return err
	}
	var tlsListener net.Listener
	if plan.DualTLS() {
		raw, err := bindPlanListener(plan.Host, plan.TLSPort, "HTTPS")
		if err != nil {
			_ = httpListener.Close()
			return err
		}
		if tlsConfig == nil {
			_ = raw.Close()
			_ = httpListener.Close()
			return errors.New("设置 JAVSP_WEB_TLS_PORT 时必须同时设置 JAVSP_WEB_TLS_CERTFILE 与 JAVSP_WEB_TLS_KEYFILE")
		}
		tlsListener = tls.NewListener(raw, tlsConfig)
	} else if tlsConfig != nil {
		// Single TLS mode: the main port itself speaks HTTPS.
		httpListener = tls.NewListener(httpListener, tlsConfig)
	}

	servers := []*http.Server{{Handler: handler}}
	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	serveOn := func(server *http.Server, listener net.Listener) {
		defer wg.Done()
		if serveErr := server.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
			errCh <- serveErr
		}
	}
	wg.Add(1)
	go serveOn(servers[0], httpListener)
	// 194: warm the overview collection cache in the background once the
	// listener is bound. The first overview request after a restart then
	// finds the catalog/availability snapshots ready; the warmup never delays
	// HTTP readiness and never blocks a request (the first request shares the
	// single-flight build if it arrives before the warmup finishes).
	go func() {
		select {
		case <-ctx.Done():
			return
		default:
		}
		a.Server.WarmOverview()
	}()
	// 198: warm the scan pipeline's first-hit state (media_index.db schema +
	// default preset snapshot) once the listener is bound. Scan speed comes
	// from bounded concurrency and deduplicated stats; this only removes the
	// cold schema/YAML cost from the first plan/scan without blocking a request.
	if a.TaskScan != nil {
		go func() {
			select {
			case <-ctx.Done():
				return
			default:
			}
			a.TaskScan.WarmScanCache()
		}()
	}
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
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for _, server := range servers {
		_ = server.Shutdown(shutdownCtx)
	}
	wg.Wait()
	return serveErr
}

// bindPlanListener mirrors httpsrv's bindListener error text.
func bindPlanListener(host string, port int, label string) (net.Listener, error) {
	address := net.JoinHostPort(host, strconv.Itoa(port))
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("%s 无法监听 %s:%d：%v", label, host, port, err)
	}
	return listener, nil
}
