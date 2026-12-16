package artwork

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const fetchMaxBytes = 32 * 1024 * 1024

type parsedURLInfo struct {
	scheme string
	host   string
	path   string
}

func urlParts(raw string) (parsedURLInfo, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return parsedURLInfo{}, err
	}
	return parsedURLInfo{scheme: u.Scheme, host: strings.ToLower(u.Hostname()), path: u.Path}, nil
}

// defaultImageFetcher mirrors tasks._request_public_image: validate every
// redirect target against the SSRF guard, send the browser-like headers and
// refuse more than five redirects.
type defaultImageFetcher struct{}

func (defaultImageFetcher) Fetch(ctx context.Context, rawURL, referer string) ([]byte, string, error) {
	client := &http.Client{
		Timeout: 30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	current := rawURL
	for i := 0; i < 5; i++ {
		if !isPublicImageURL(ctx, current) {
			return nil, "", fmt.Errorf("图片地址不是可公开访问的地址")
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, current, nil)
		if err != nil {
			return nil, "", err
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (compatible; JavSP-WEB/1.0)")
		req.Header.Set("Accept", "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8")
		if strings.HasPrefix(referer, "http://") || strings.HasPrefix(referer, "https://") {
			req.Header.Set("Referer", referer)
		} else {
			req.Header.Set("Referer", "https://www.google.com/")
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, "", err
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			location := resp.Header.Get("Location")
			_ = resp.Body.Close()
			if location == "" {
				return nil, "", fmt.Errorf("图片重定向地址无效")
			}
			base, err := url.Parse(current)
			if err != nil {
				return nil, "", fmt.Errorf("图片重定向地址无效")
			}
			rel, err := url.Parse(location)
			if err != nil {
				return nil, "", fmt.Errorf("图片重定向地址无效")
			}
			current = base.ResolveReference(rel).String()
			continue
		}
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, fetchMaxBytes+1))
		_ = resp.Body.Close()
		if readErr != nil {
			return nil, "", readErr
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, "", fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		if len(body) > fetchMaxBytes {
			return nil, "", fmt.Errorf("图片文件超过 32 MiB")
		}
		return body, resp.Header.Get("Content-Type"), nil
	}
	return nil, "", fmt.Errorf("图片重定向次数过多")
}

// isPublicImageURL mirrors tasks._is_public_image_url (public addresses plus
// Clash Fake-IP 198.18.0.0/15).
func isPublicImageURL(ctx context.Context, rawURL string) bool {
	parsed, err := url.Parse(rawURL)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" {
		return false
	}
	host := parsed.Hostname()
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = append(ips, ip)
	} else {
		resolver := net.Resolver{}
		addrs, err := resolver.LookupIPAddr(ctx, host)
		if err != nil || len(addrs) == 0 {
			return false
		}
		for _, addr := range addrs {
			ips = append(ips, addr.IP)
		}
	}
	if len(ips) == 0 {
		return false
	}
	for _, ip := range ips {
		if ip == nil {
			return false
		}
		if !isGlobalIP(ip) && !isClashFakeIP(ip) {
			return false
		}
	}
	return true
}

func isClashFakeIP(ip net.IP) bool {
	ip4 := ip.To4()
	if ip4 == nil {
		return false
	}
	return ip4[0] == 198 && (ip4[1] == 18 || ip4[1] == 19)
}

func isGlobalIP(ip net.IP) bool {
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsUnspecified() || ip.IsMulticast() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil {
		// 0.0.0.0/8, 100.64.0.0/10 (CGNAT), 192.0.0.0/24, 192.0.2.0/24,
		// 198.51.100.0/24, 203.0.113.0/24, 240.0.0.0/4 are non-global.
		if ip4[0] == 0 || ip4[0] >= 240 {
			return false
		}
		if ip4[0] == 100 && ip4[1] >= 64 && ip4[1] <= 127 {
			return false
		}
		if ip4[0] == 192 && ip4[1] == 0 && ip4[2] == 0 {
			return false
		}
		if ip4[0] == 192 && ip4[1] == 0 && ip4[2] == 2 {
			return false
		}
		if ip4[0] == 198 && ip4[1] == 51 && ip4[2] == 100 {
			return false
		}
		if ip4[0] == 203 && ip4[1] == 0 && ip4[2] == 113 {
			return false
		}
		return true
	}
	// IPv6: allow global unicast outside reserved documentation range.
	if ip[0] == 0x20 && ip[1] == 0x01 && ip[2] == 0x0d && ip[3] == 0xb8 {
		return false
	}
	return ip.IsGlobalUnicast()
}

func (s *Service) fetchPublicImage(ctx context.Context, rawURL, referer string) ([]byte, string, error) {
	fetcher := s.deps.Fetcher
	if fetcher == nil {
		fetcher = defaultImageFetcher{}
	}
	return fetcher.Fetch(ctx, rawURL, referer)
}
