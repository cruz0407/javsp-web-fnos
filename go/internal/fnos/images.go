package fnos

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// avatarUserAgent is the exact UA the Python image fetcher sends (images.py).
const avatarUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/122.0 Safari/537.36"

var safeKeyRe = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// buildHTTPClient builds a client honouring the fnOS proxy setting. HTTP(S)
// proxies use net/http's transport; a SOCKS5 proxy is not silently ignored -
// it returns an error so callers can log it rather than leak a direct request.
func buildHTTPClient(proxy string, timeoutSeconds int) (*http.Client, error) {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	if proxy != "" {
		parsed, err := url.Parse(proxy)
		if err != nil {
			return nil, fmt.Errorf("代理地址无效：%w", err)
		}
		transport.Proxy = http.ProxyURL(parsed)
	} else {
		transport.Proxy = nil
	}
	if timeoutSeconds <= 0 {
		timeoutSeconds = 25
	}
	return &http.Client{Timeout: time.Duration(timeoutSeconds) * time.Second, Transport: transport}, nil
}

// DownloadImage mirrors images.download: GET with the Chrome/122 UA, require
// HTTP 200 with a non-empty body, and reject anything above maxBytes.
func DownloadImage(rawURL, proxy string, timeoutSeconds int, maxBytes int64) []byte {
	if rawURL == "" {
		return nil
	}
	client, err := buildHTTPClient(proxy, timeoutSeconds)
	if err != nil {
		return nil
	}
	if maxBytes <= 0 {
		maxBytes = 8 * 1024 * 1024
	}
	request, err := http.NewRequest(http.MethodGet, rawURL, nil)
	if err != nil {
		return nil
	}
	request.Header.Set("User-Agent", avatarUserAgent)
	response, err := client.Do(request)
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil
	}
	// Read at most maxBytes+1 so an oversized body is detected without
	// buffering the whole response.
	data, err := io.ReadAll(io.LimitReader(response.Body, maxBytes+1))
	if err != nil || len(data) == 0 {
		return nil
	}
	if int64(len(data)) > maxBytes {
		return nil
	}
	return data
}

// StoreImage mirrors images.store: write the bytes under
// <img_root>/<2>/<2>/<prefix>-<key>.webp and return the relative path
// (/9b/3c/act-xxx.webp). fnOS picks files by extension and does not validate
// the container, so JPEG bytes are stored with the .webp suffix too.
func StoreImage(content []byte, imgRoot, key, prefix string) string {
	if len(content) == 0 {
		return ""
	}
	if prefix == "" {
		prefix = "act"
	}
	clean := safeKeyRe.ReplaceAllString(key, "")
	if len(clean) < 4 {
		return ""
	}
	subA, subB := clean[0:2], clean[2:4]
	filename := prefix + "-" + clean + ".webp"
	targetDir := filepath.Join(imgRoot, subA, subB)
	target := filepath.Join(targetDir, filename)
	if err := os.MkdirAll(targetDir, 0o755); err != nil {
		return ""
	}
	if err := os.WriteFile(target, content, 0o644); err != nil {
		return ""
	}
	_ = os.Chmod(target, 0o644)
	return "/" + subA + "/" + subB + "/" + filename
}

// FetchAndStore mirrors images.fetch_and_store.
func FetchAndStore(rawURL, imgRoot, key, proxy string, timeoutSeconds int, maxBytes int64) string {
	content := DownloadImage(rawURL, proxy, timeoutSeconds, maxBytes)
	if len(content) == 0 {
		return ""
	}
	return StoreImage(content, imgRoot, key, "act")
}

// TargetPath mirrors _target_path / _artwork_target: join img_root with the
// relative path (leading slash stripped).
func TargetPath(imgRoot, relative string) string {
	trimmed := strings.TrimLeft(relative, "/\\")
	return filepath.Join(imgRoot, filepath.FromSlash(trimmed))
}
