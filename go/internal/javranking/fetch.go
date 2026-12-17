package javranking

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"javsp-go/internal/discovery"
)

const (
	markdownAccept = "text/markdown"
	htmlAccept     = "text/html"
	// connectTimeout / readTimeout mirror requests.get(timeout=(4, 10)).
	connectTimeout = 4 * time.Second
	readTimeout    = 10 * time.Second
)

var (
	defaultHTTPOnce sync.Once
	defaultHTTP     *http.Client
)

// rankingHTTPClient is the requests-equivalent client: no redirects, trust_env
// proxy handling and the (4s, 10s) connect/read budget.
func rankingHTTPClient() *http.Client {
	defaultHTTPOnce.Do(func() {
		client := discovery.NewClient(discovery.ClientConfig{
			TrustEnv:       true,
			ConnectTimeout: connectTimeout,
			ReadTimeout:    readTimeout,
		})
		defaultHTTP = client.HTTP
	})
	return defaultHTTP
}

// FetchMarkdown mirrors javranking.fetch_markdown.
func FetchMarkdown(rawURL string) (string, error) {
	return readText(rankingHTTPClient(), rawURL, markdownAccept)
}

// FetchHTML mirrors javranking.fetch_html.
func FetchHTML(rawURL string) (string, error) {
	return readText(rankingHTTPClient(), rawURL, htmlAccept)
}

// readText mirrors javranking._read_text: status/type/size checks and
// utf-8-sig decoding. Protocol failures are *Error values (JavRankingError);
// an invalid UTF-8 payload returns a plain decode error like Python's
// UnicodeDecodeError, which the provider does not wrap into SourceError.
func readText(client *http.Client, rawURL, accept string) (string, error) {
	host := requestHost(rawURL)
	request, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return "", javError(fmt.Sprintf("无法读取 %s（InvalidURL）", host))
	}
	request.Header.Set("Accept", accept)
	request.Header.Set("User-Agent", UserAgent)
	response, err := client.Do(request)
	if err != nil {
		return "", javError(fmt.Sprintf("无法读取 %s（%s）", host, requestExceptionName(err)))
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", javError(fmt.Sprintf("JavRanking 返回 HTTP %d", response.StatusCode))
	}
	contentType := strings.ToLower(response.Header.Get("Content-Type"))
	if accept == markdownAccept && !strings.Contains(contentType, "markdown") && !strings.Contains(contentType, "text/plain") {
		return "", javError("JavRanking 未返回 Markdown 页面")
	}
	if accept == htmlAccept && !strings.Contains(contentType, "text/html") {
		return "", javError("JavRanking 未返回影片详情页面")
	}
	var content bytes.Buffer
	chunk := make([]byte, 65536)
	for {
		n, readErr := response.Body.Read(chunk)
		if n > 0 {
			content.Write(chunk[:n])
			if content.Len() > LimitBytes {
				return "", javError("JavRanking 响应超出限制")
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return "", javError(fmt.Sprintf("无法读取 %s（%s）", host, requestExceptionName(readErr)))
		}
	}
	data := content.Bytes()
	// content.decode('utf-8-sig') drops a leading BOM.
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	if !utf8.Valid(data) {
		return "", errors.New("'utf-8' codec can't decode bytes: invalid UTF-8")
	}
	return string(data), nil
}

// requestHost mirrors `urlsplit(url).netloc or 'JavRanking'` (netloc keeps
// any userinfo and port).
func requestHost(rawURL string) string {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" {
		return "JavRanking"
	}
	host := parsed.Host
	if parsed.User != nil {
		host = parsed.User.String() + "@" + host
	}
	return host
}

// requestExceptionName maps a Go transport error to the closest requests
// exception class name (the Python message embeds type(exc).__name__).
func requestExceptionName(err error) string {
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		if strings.Contains(err.Error(), "dial") {
			return "ConnectTimeout"
		}
		return "ReadTimeout"
	}
	lower := strings.ToLower(err.Error())
	if strings.Contains(lower, "x509") || strings.Contains(lower, "certificate") || strings.Contains(lower, "tls:") {
		return "SSLError"
	}
	return "ConnectionError"
}
