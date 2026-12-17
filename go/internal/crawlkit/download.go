package crawlkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"javsp-go/internal/imaging"
)

// Download limits mirror javsp/web/base.py.
const (
	MaxImageBytes    = 32 * 1024 * 1024
	MaxDownloadBytes = 512 * 1024 * 1024
	DownloadDeadline = 120 * time.Second
	MaxImagePixels   = 64_000_000
)

// ImageSuffixes is javsp/web/base.py:_IMAGE_SUFFIXES.
var ImageSuffixes = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".webp": true, ".gif": true,
	".bmp": true, ".avif": true, ".tif": true, ".tiff": true,
}

var placeholderPathRE = regexp.MustCompile(`(?:^|/)(?:now[_-]?printing|no[_-]?image|image[_-]not[_-]found)(?:[./_-]|$)`)

// IsPlaceholderURL mirrors artwork_validation._placeholder_url.
func IsPlaceholderURL(rawurl string) bool {
	parsed, err := url.Parse(strings.TrimSpace(rawurl))
	if err != nil {
		return placeholderPathRE.MatchString(strings.ToLower(rawurl))
	}
	path := strings.ToLower(parsed.Path)
	if decoded, err := url.PathUnescape(path); err == nil {
		path = decoded
	}
	return placeholderPathRE.MatchString(path)
}

// CandidateURL mirrors artwork_validation.candidate_url: trims, resolves,
// rejects DMM placeholder URLs, normalizes DMM https + repeated path slashes
// and drops fragments. Local mirror paths are kept as-is.
func CandidateURL(rawurl, baseURL string) (string, bool) {
	trimmed := strings.TrimSpace(rawurl)
	if trimmed == "" {
		return "", false
	}
	if baseURL != "" {
		if joined, err := URLJoin(baseURL, trimmed); err == nil {
			trimmed = joined
		}
	}
	if IsPlaceholderURL(trimmed) {
		return "", false
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return trimmed, true
	}
	if parsed.Scheme == "http" || parsed.Scheme == "https" {
		scheme := parsed.Scheme
		host := strings.ToLower(parsed.Hostname())
		if host == "pics.dmm.co.jp" || host == "pics.dmm.com" {
			scheme = "https"
		}
		path := parsed.Path
		for strings.Contains(path, "//") {
			path = strings.ReplaceAll(path, "//", "/")
		}
		normalized := url.URL{Scheme: scheme, Host: parsed.Host, Path: path, RawQuery: parsed.RawQuery}
		return normalized.String(), true
	}
	return trimmed, true
}

// NormalizeURLs mirrors stills_select.normalize_urls: candidate filter +
// order-preserving dedupe.
func NormalizeURLs(values []string) []string {
	urls := make([]string, 0, len(values))
	seen := map[string]bool{}
	for _, value := range values {
		candidate, ok := CandidateURL(value, "")
		if ok && candidate != "" && !seen[candidate] {
			seen[candidate] = true
			urls = append(urls, candidate)
		}
	}
	return urls
}

// ValidateImageBytes checks dimensions, pixel cap and full decodability
// (artwork_validation.validate_image min_side contract).
func ValidateImageBytes(data []byte, minSide int) error {
	if minSide <= 0 {
		minSide = 1
	}
	cfg, _, err := imaging.DecodeConfigBytes(data)
	if err != nil {
		return err
	}
	if cfg.Width*cfg.Height > MaxImagePixels {
		return errors.New("图片超过 6400 万像素")
	}
	if cfg.Width < minSide || cfg.Height < minSide {
		return errors.New("图片尺寸过小")
	}
	if _, err := imaging.DecodeBytes(data); err != nil {
		return err
	}
	return nil
}

// ValidateImageFile reads and validates an image file.
func ValidateImageFile(path string, minSide int) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return ValidateImageBytes(data, minSide)
}

// CheckResponseArtwork mirrors artwork_validation.check_response_artwork for
// downloaded image responses (placeholder URL or non-image content type).
func CheckResponseArtwork(finalURL string, headers http.Header) error {
	if IsPlaceholderURL(finalURL) {
		return errors.New("图片源返回占位图（NOW PRINTING / 无图片），未保存")
	}
	contentType := ""
	if headers != nil {
		contentType = headers.Get("Content-Type")
	}
	if contentType != "" {
		kind := strings.ToLower(strings.TrimSpace(strings.SplitN(contentType, ";", 2)[0]))
		if kind != "" && kind != "application/octet-stream" && !strings.HasPrefix(kind, "image/") {
			return errors.New("图片地址返回了非图片内容")
		}
	}
	return nil
}

// DownloadOptions controls Download.
type DownloadOptions struct {
	Referer      string
	Headers      map[string]string
	Deadline     time.Duration
	Timeout      time.Duration
	MaxBytes     int64
	MinImageSide int
	Client       *http.Client
}

// DownloadResult mirrors the dict returned by base.download.
type DownloadResult struct {
	Path    string
	Total   int64
	Elapsed time.Duration
	Rate    float64
}

func downloadLimit(destination string) int64 {
	if ImageSuffixes[strings.ToLower(filepath.Ext(destination))] {
		return MaxImageBytes
	}
	return MaxDownloadBytes
}

func validateDownloadedFile(path, destination string, minSide int) error {
	if ImageSuffixes[strings.ToLower(filepath.Ext(destination))] {
		return ValidateImageFile(path, minSide)
	}
	return nil
}

func writeAtomicDownload(destination string, write func(stream *os.File) error, validate func(tempPath string) error) error {
	directory := filepath.Dir(destination)
	temporary, err := os.CreateTemp(directory, ".javsp-download-*.part")
	if err != nil {
		return err
	}
	tempPath := temporary.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tempPath)
		}
	}()
	if err := write(temporary); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if validate != nil {
		if err := validate(tempPath); err != nil {
			return err
		}
	}
	if err := os.Rename(tempPath, destination); err != nil {
		return err
	}
	cleanup = false
	return nil
}

// Download mirrors javsp/web/base.py:download/urlretrieve: local mirror copy or
// remote download with Referer, size limits, deadline, Content-Length check,
// image validation and atomic replace.
func Download(ctx context.Context, rawurl, outputPath string, opts DownloadOptions) (*DownloadResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	deadline := opts.Deadline
	if deadline <= 0 {
		deadline = DownloadDeadline
	}
	deadlineCtx, cancel := context.WithTimeout(ctx, deadline)
	defer cancel()
	minSide := opts.MinImageSide
	if minSide <= 0 {
		minSide = 8
	}
	limit := opts.MaxBytes
	if limit <= 0 {
		limit = downloadLimit(outputPath)
	}
	start := time.Now()
	if !strings.HasPrefix(rawurl, "http://") && !strings.HasPrefix(rawurl, "https://") {
		// Local fc2fan mirror file copy branch.
		source, err := os.Open(rawurl)
		if err != nil {
			return nil, err
		}
		defer source.Close()
		var total int64
		err = writeAtomicDownload(outputPath, func(stream *os.File) error {
			buffer := make([]byte, 64*1024)
			for {
				if err := deadlineCtx.Err(); err != nil {
					return ErrNetworkDeadline
				}
				n, readErr := source.Read(buffer)
				if n > 0 {
					total += int64(n)
					if total > limit {
						return errors.New("Download exceeds maximum allowed size")
					}
					if _, err := stream.Write(buffer[:n]); err != nil {
						return err
					}
				}
				if readErr == io.EOF {
					break
				}
				if readErr != nil {
					return readErr
				}
			}
			return nil
		}, func(tempPath string) error {
			return validateDownloadedFile(tempPath, outputPath, minSide)
		})
		if err != nil {
			return nil, err
		}
		elapsed := time.Since(start)
		if elapsed <= 0 {
			elapsed = time.Nanosecond
		}
		return &DownloadResult{
			Path: outputPath, Total: total, Elapsed: elapsed,
			Rate: float64(total) / elapsed.Seconds(),
		}, nil
	}

	referer := opts.Referer
	if referer == "" {
		if parsed, err := url.Parse(rawurl); err == nil {
			referer = (&url.URL{Scheme: parsed.Scheme, Host: parsed.Host, Path: "/"}).String()
		}
	}
	if strings.Contains(rawurl, "arzon") {
		referer = "https://www.arzon.jp/"
	}
	headers := map[string]string{}
	for key, value := range opts.Headers {
		headers[key] = value
	}
	headers["referer"] = referer
	req, err := http.NewRequestWithContext(deadlineCtx, http.MethodGet, rawurl, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	for key, value := range headers {
		req.Header.Set(key, value)
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{Transport: &http.Transport{Proxy: nil}}
	}
	if opts.Timeout > 0 {
		client.Timeout = opts.Timeout
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	finalURL := rawurl
	if resp.Request != nil && resp.Request.URL != nil {
		finalURL = resp.Request.URL.String()
	}
	if resp.StatusCode >= 400 {
		body, _ := ReadLimited(resp.Body, 1<<20)
		return nil, &HTTPStatusError{
			StatusCode: resp.StatusCode, URL: finalURL,
			Headers: resp.Header.Clone(), Body: body,
		}
	}
	isImage := ImageSuffixes[strings.ToLower(filepath.Ext(outputPath))]
	if isImage {
		if err := CheckResponseArtwork(finalURL, resp.Header); err != nil {
			return nil, err
		}
	}
	size := int64(-1)
	if rawSize := strings.TrimSpace(resp.Header.Get("Content-Length")); rawSize != "" {
		var parsed int64
		if _, err := fmt.Sscanf(rawSize, "%d", &parsed); err == nil {
			size = parsed
		}
	}
	if size > limit {
		return nil, errors.New("Download exceeds maximum allowed size")
	}
	var total int64
	err = writeAtomicDownload(outputPath, func(stream *os.File) error {
		buffer := make([]byte, 64*1024)
		for {
			if err := deadlineCtx.Err(); err != nil {
				return ErrNetworkDeadline
			}
			n, readErr := resp.Body.Read(buffer)
			if n > 0 {
				total += int64(n)
				if total > limit {
					return errors.New("Download exceeds maximum allowed size")
				}
				if _, err := stream.Write(buffer[:n]); err != nil {
					return err
				}
			}
			if readErr == io.EOF {
				break
			}
			if readErr != nil {
				return readErr
			}
		}
		if size >= 0 && resp.Header.Get("Content-Encoding") == "" && total != size {
			return errors.New("Incomplete download")
		}
		return nil
	}, func(tempPath string) error {
		if err := deadlineCtx.Err(); err != nil {
			return ErrNetworkDeadline
		}
		return validateDownloadedFile(tempPath, outputPath, minSide)
	})
	if err != nil {
		return nil, err
	}
	elapsed := time.Since(start)
	if elapsed <= 0 {
		elapsed = time.Nanosecond
	}
	return &DownloadResult{
		Path: outputPath, Total: total, Elapsed: elapsed,
		Rate: float64(total) / elapsed.Seconds(),
	}, nil
}
