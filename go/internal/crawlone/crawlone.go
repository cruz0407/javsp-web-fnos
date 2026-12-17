// Package crawlone implements the read-only `javsp-go crawl-one --crawler X
// --dvdid Y` debug command plus the `javsp-go provider-run` scrape sidecar
// (JAVSP_PROVIDER_ENGINE=go|shadow). crawl-one never writes task records,
// NFOs, artwork or skip files; it only runs one provider parse and prints
// MovieInfo JSON.
package crawlone

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"javsp-go/internal/crawlkit"
	"javsp-go/internal/crawler/sites"
	"javsp-go/internal/provider"
)

// Exit codes: 0 success, 1 parse/runtime failure, 2 usage/unknown provider.
const (
	ExitOK             = 0
	ExitFailure        = 1
	ExitUsage          = 2
	ExitProviderAbsent = 2
)

// Options overrides dependencies (tests / future sites wiring).
type Options struct {
	Registry *provider.Registry
	Deps     provider.Deps
}

// defaultRegistry builds the crawl-one registry with the P1 + P2 Go providers
// explicitly registered (sites.RegisterAll, 16 sites; no init() side effects).
func defaultRegistry() (*provider.Registry, error) {
	return sites.NewRegistry()
}

// Run executes crawl-one with the P1 + P2 sites registry wired in.
func Run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	registry, err := defaultRegistry()
	if err != nil {
		fmt.Fprintf(stderr, "crawl-one: 注册 Go providers 失败: %v\n", err)
		return ExitFailure
	}
	return RunWithOptions(ctx, args, stdout, stderr, Options{Registry: registry})
}

// RunWithOptions executes crawl-one against a supplied registry.
func RunWithOptions(ctx context.Context, args []string, stdout, stderr io.Writer, opts Options) int {
	fs := flag.NewFlagSet("crawl-one", flag.ContinueOnError)
	fs.SetOutput(stderr)
	crawler := fs.String("crawler", "", "crawler name, e.g. jav321fix")
	dvdid := fs.String("dvdid", "", "DVD id / 番号, e.g. ABC-001")
	timeout := fs.Float64("timeout", 10, "per-request timeout seconds")
	retry := fs.Int("retry", 3, "retry attempts")
	pretty := fs.Bool("pretty", true, "indent MovieInfo JSON")
	if err := fs.Parse(args); err != nil {
		return ExitUsage
	}
	if *crawler == "" || *dvdid == "" {
		fmt.Fprintln(stderr, "用法: javsp-go crawl-one --crawler <name> --dvdid <id>")
		return ExitUsage
	}
	if err := provider.ValidateProviderName(*crawler); err != nil {
		fmt.Fprintf(stderr, "crawl-one: %v\n", err)
		return ExitUsage
	}
	registry := opts.Registry
	if registry == nil {
		registry = provider.NewRegistry()
	}
	deps := opts.Deps
	if deps.HTTP == nil {
		factory, err := crawlkit.NewClientFactory(crawlkit.ClientConfig{
			Timeout: time.Duration(*timeout * float64(time.Second)),
			Retry:   *retry,
		})
		if err != nil {
			fmt.Fprintf(stderr, "crawl-one: 初始化 HTTP 客户端失败: %v\n", err)
			return ExitFailure
		}
		deps.HTTP = factory
	}
	if deps.Cookies == nil {
		deps.Cookies = crawlkit.NewCookieStore(os.Getenv("JAVSP_COOKIECLOUD_FILE"))
	}
	registry.SetDeps(deps)
	built, err := registry.Get(*crawler)
	if err != nil {
		fmt.Fprintf(stderr, "crawl-one: Go provider 尚未实现或未注册: %s (%v)\n", *crawler, err)
		return ExitProviderAbsent
	}
	parser, ok := built.(provider.MovieParser)
	if !ok {
		fmt.Fprintf(stderr, "crawl-one: provider %s 不支持 Parse\n", *crawler)
		return ExitProviderAbsent
	}
	movie := provider.NewMovieInfo(*dvdid)
	if err := parser.Parse(ctx, movie); err != nil {
		var crawlErr *provider.CrawlError
		if errors.As(err, &crawlErr) {
			fmt.Fprintf(stderr, "crawl-one: %s: kind=%s health=%s reason=%s\n",
				*crawler, crawlErr.Kind, crawlErr.HealthStatus(), crawlErr.Reason)
		} else {
			fmt.Fprintf(stderr, "crawl-one: %s: %v\n", *crawler, err)
		}
		return ExitFailure
	}
	var payload []byte
	if *pretty {
		payload, err = movie.MarshalOrderedJSON()
	} else {
		payload, err = json.Marshal(movie)
	}
	if err != nil {
		fmt.Fprintf(stderr, "crawl-one: 序列化失败: %v\n", err)
		return ExitFailure
	}
	_, _ = stdout.Write(append(payload, '\n'))
	return ExitOK
}
