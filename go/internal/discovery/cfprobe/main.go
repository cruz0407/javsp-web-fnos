// Command cfprobe exercises the production discovery Cloudflare-compatible
// transport that MissAV direct reads use (uTLS ClientHello fingerprint,
// HTTP/1.1 ALPN, requests headers). It exists so scripts/missav_probe.py's
// go-utls variant and CI can verify the fingerprint and the live fast path
// without starting the web server.
//
// Usage:
//
//	javsp-go-cfprobe -fingerprint            # deterministic fingerprint, no network
//	javsp-go-cfprobe -url https://missav.live/cn/weekly-hot
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"javsp-go/internal/discovery"
)

func titleOf(body []byte) string {
	text := string(body)
	lower := strings.ToLower(text)
	index := strings.Index(lower, "<title")
	if index < 0 {
		return ""
	}
	end := strings.Index(text[index:], "</title>")
	title := text[index:]
	if end >= 0 {
		title = text[index : index+end+len("</title>")]
	}
	if len(title) > 160 {
		title = title[:160]
	}
	return title
}

func hopReport(url string, status int, header http.Header, body []byte) map[string]any {
	return map[string]any{
		"url":          url,
		"status":       status,
		"cf_ray":       header.Get("Cf-Ray"),
		"cf_mitigated": header.Get("Cf-Mitigated"),
		"server":       header.Get("Server"),
		"content_type": header.Get("Content-Type"),
		"encoding":     header.Get("Content-Encoding"),
		"bytes":        len(body),
		"title":        titleOf(body),
	}
}

func emit(report map[string]any) {
	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, "cfprobe: encode report:", err)
		os.Exit(2)
	}
	fmt.Println(string(encoded))
}

func main() {
	rawURL := flag.String("url", discovery.MissAV+"/cn/weekly-hot", "MissAV ranking URL to read")
	fingerprint := flag.Bool("fingerprint", false, "print the ClientHello fingerprint and exit (no network)")
	host := flag.String("host", "missav.live", "SNI host used by -fingerprint")
	flag.Parse()

	if *fingerprint {
		report, err := discovery.CFClientHelloReport(*host)
		if err != nil {
			emit(map[string]any{"variant": "go-utls-fingerprint", "ok": false, "error": err.Error()})
			os.Exit(1)
		}
		emit(map[string]any{
			"variant": "go-utls-fingerprint", "ok": true,
			"time": time.Now().UTC().Format("2006-01-02T15:04:05Z"),
			"tls":  report,
		})
		return
	}

	client := discovery.NewClient(discovery.ClientConfig{TrustEnv: true})
	hops := []map[string]any{}
	client.HopObserver = func(url string, status int, header http.Header, body []byte) {
		hops = append(hops, hopReport(url, status, header, body))
	}
	start := time.Now()
	body, err := client.FetchMoreHTML(*rawURL)
	report := map[string]any{
		"variant":   "go-utls",
		"time":      time.Now().UTC().Format("2006-01-02T15:04:05Z"),
		"url":       *rawURL,
		"elapsed_s": time.Since(start).Seconds(),
		"hops":      hops,
	}
	if err != nil {
		status, code := discovery.SourceErrorDetails(err)
		report["ok"] = false
		report["error"] = err.Error()
		report["error_status"] = status
		report["error_code"] = code
	} else {
		report["ok"] = true
		report["bytes"] = len(body)
		report["challenge_marker"] = discovery.IsChallengePage(body)
		report["title"] = titleOf([]byte(body))
	}
	emit(report)
}
