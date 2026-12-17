// Command javsp-go is the Go web/orchestration layer (plan §4): A1 httpsrv
// wired to A2 tasks/storage/scheduler, A3 fnos/imaging and A4
// sidecar/discovery through package wire.
//
// Wiring matrix, remaining 501 stub inventory and the combined verification
// output live in internal/wire/REPORT.md.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"javsp-go/internal/crawlone"
	"javsp-go/internal/httpsrv"
	"javsp-go/internal/wire"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "crawl-one" {
		os.Exit(crawlone.Run(context.Background(), os.Args[2:], os.Stdout, os.Stderr))
	}
	// provider-run is the self-exec scrape sidecar for the
	// JAVSP_PROVIDER_ENGINE=go|shadow gray release (wire.providerCommand).
	if len(os.Args) > 1 && os.Args[1] == "provider-run" {
		os.Exit(crawlone.RunProvider(context.Background(), os.Args[2:], os.Stdout, os.Stderr))
	}
	var (
		dataDir      = flag.String("data-dir", "", "data directory (default $JAVSP_WEB_DATA_DIR or data)")
		webDir       = flag.String("web-dir", "", "static frontend directory (default javsp_web/web)")
		vendorDir    = flag.String("vendor-dir", "", "vendored JavSP checkout (default vendor/JavSP)")
		novncDir     = flag.String("novnc-dir", "", "noVNC static directory (default /usr/share/novnc)")
		python       = flag.String("python", "", "Python interpreter for the scraper sidecar (default $JAVSP_PYTHON or python)")
		workers      = flag.Int("workers", 0, "task worker pool size (default $JAVSP_WEB_TASK_WORKERS)")
		version      = flag.String("version", "", "reported version (default VERSION file or "+httpsrv.DefaultVersion+")")
		releaseLabel = flag.String("release-label", "", "release label for /api/public-info (default $JAVSP_WEB_RELEASE_LABEL)")
		deployment   = flag.String("deployment", "", "runtime.deployment override (docker/exe; default docker when containerized else exe)")
		noScheduler  = flag.Bool("no-scheduler", false, "disable background scheduler ticks")
		noManager    = flag.Bool("no-task-workers", false, "do not start the task worker pool")
	)
	flag.Parse()

	opts := wire.Options{
		DataDir:          strings.TrimSpace(*dataDir),
		WebDir:           strings.TrimSpace(*webDir),
		VendorDir:        strings.TrimSpace(*vendorDir),
		NoVncDir:         strings.TrimSpace(*novncDir),
		Version:          strings.TrimSpace(*version),
		ReleaseLabel:     strings.TrimSpace(*releaseLabel),
		Deployment:       strings.TrimSpace(*deployment),
		PythonPath:       strings.TrimSpace(*python),
		Workers:          *workers,
		DisableScheduler: *noScheduler,
		DisableManager:   *noManager,
	}
	if opts.Version == "" {
		opts.Version = readVersionFile("VERSION")
	}

	app, err := wire.New(opts)
	if err != nil {
		log.Fatalf("javsp-go: 初始化失败: %v", err)
	}
	defer app.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	plan, err := app.Listeners()
	if err != nil {
		// Listener configuration errors (bad TLS pair, bad ports) are user
		// facing Chinese messages from httpsrv.PlanListeners.
		log.Fatalf("javsp-go: %v", err)
	}
	log.Printf("javsp-go: 启动监听 %s", describePlan(plan))
	// ServePlan serves App.Handler (the wire routes mounted in front of
	// httpsrv's mux); httpsrv.Server.Serve would only serve its own mux.
	if err := app.ServePlan(ctx, plan); err != nil {
		log.Fatalf("javsp-go: 服务异常退出: %v", err)
	}
}

// readVersionFile returns the trimmed VERSION file content, or "" when absent.
func readVersionFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// describePlan renders the listener plan for the startup log line.
func describePlan(plan httpsrv.ListenerPlan) string {
	host := plan.Host
	if host == "" {
		host = "0.0.0.0"
	}
	parts := []string{fmt.Sprintf("http://%s:%d", host, plan.HTTPPort)}
	if plan.DualTLS() {
		parts = append(parts, fmt.Sprintf("https://%s:%d", host, plan.TLSPort))
	} else if plan.CertFile != "" && plan.KeyFile != "" {
		parts = []string{fmt.Sprintf("https://%s:%d", host, plan.HTTPPort)}
	}
	return strings.Join(parts, ", ") + fmt.Sprintf(" (%s)", plan.TLSOptions())
}
