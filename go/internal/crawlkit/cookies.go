package crawlkit

import (
	"encoding/json"
	"os"
	"sort"
	"strings"
	"sync"

	"net/url"

	"javsp-go/internal/sidecar"
)

// CookieStore reads the per-task CookieCloud snapshot file
// (JAVSP_COOKIECLOUD_FILE) with mtime caching, mirroring cookiecloud.py.
type CookieStore struct {
	mu      sync.Mutex
	path    string
	mtimeNs int64
	cookies sidecar.Cookies
}

// NewCookieStore creates a store for path ("" yields an empty store).
func NewCookieStore(path string) *CookieStore {
	return &CookieStore{path: path, cookies: sidecar.Cookies{}}
}

// SetPath updates the snapshot file path.
func (s *CookieStore) SetPath(path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.path != path {
		s.path = path
		s.mtimeNs = 0
		s.cookies = sidecar.Cookies{}
	}
}

// SetCookies injects cookies directly (tests / in-memory callers).
func (s *CookieStore) SetCookies(cookies sidecar.Cookies) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if cookies == nil {
		cookies = sidecar.Cookies{}
	}
	s.cookies = cookies
}

func normalizeSnapshot(payload any) sidecar.Cookies {
	// Snapshot written by sidecar.WriteCookieCloudSnapshot and raw CookieCloud
	// payloads share the same domain -> name -> entry shape handled by the shared
	// sidecar cookiecloud normalizer.
	return sidecar.NormalizeCookiePairs(payload)
}

// Load returns the normalized cookies for the snapshot file; missing/invalid
// files behave like Python ({}), valid snapshots are cached by mtime.
func (s *CookieStore) Load() sidecar.Cookies {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.TrimSpace(s.path) == "" {
		return sidecar.Cookies{}
	}
	info, err := os.Stat(s.path)
	if err != nil {
		return sidecar.Cookies{}
	}
	if s.cookies != nil && info.ModTime().UnixNano() == s.mtimeNs {
		return s.cookies
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return sidecar.Cookies{}
	}
	var payload any
	if err := json.Unmarshal(data, &payload); err != nil {
		payload = nil
	}
	s.cookies = normalizeSnapshot(payload)
	s.mtimeNs = info.ModTime().UnixNano()
	return s.cookies
}

// DomainMatches mirrors cookiecloud.py host == domain or endswith("." + domain).
func DomainMatches(host, domain string) bool {
	host = strings.ToLower(strings.TrimSpace(host))
	domain = strings.ToLower(strings.TrimSpace(domain))
	if host == "" || domain == "" {
		return false
	}
	return host == domain || strings.HasSuffix(host, "."+domain)
}

// CookieEntriesForURL returns metadata entries whose domain matches rawurl.
// Longer (more specific) domains overwrite shorter ones, like Python's
// sorted(matches, key=len) loop.
func CookieEntriesForURL(cookies sidecar.Cookies, rawurl string) map[string]sidecar.CookieEntry {
	result := map[string]sidecar.CookieEntry{}
	parsed, err := url.Parse(rawurl)
	if err != nil || parsed.Hostname() == "" {
		return result
	}
	host := strings.ToLower(parsed.Hostname())
	matches := make([]string, 0)
	for domain := range cookies {
		if DomainMatches(host, strings.TrimLeft(strings.ToLower(domain), ".")) {
			matches = append(matches, domain)
		}
	}
	sort.SliceStable(matches, func(i, j int) bool { return len(matches[i]) < len(matches[j]) })
	for _, domain := range matches {
		for name, entry := range cookies[domain] {
			result[name] = entry
		}
	}
	return result
}

// CookiesForURL returns flat name->value cookies for rawurl.
func CookiesForURL(cookies sidecar.Cookies, rawurl string) map[string]string {
	entries := CookieEntriesForURL(cookies, rawurl)
	result := make(map[string]string, len(entries))
	for name, entry := range entries {
		result[name] = entry.Value
	}
	return result
}

// BrowserPayload mirrors base._browser_cookies: CookieCloud metadata entries
// plus explicit flat extras (extras overwrite / append as flat strings).
func BrowserPayload(cookies sidecar.Cookies, rawurl string, extra map[string]string) map[string]any {
	entries := CookieEntriesForURL(cookies, rawurl)
	result := make(map[string]any, len(entries)+len(extra))
	for name, entry := range entries {
		result[name] = map[string]any{
			"value": entry.Value, "domain": entry.Domain, "path": entry.Path,
			"expires": entry.Expires, "secure": entry.Secure,
			"httpOnly": entry.HTTPOnly, "sameSite": entry.SameSite,
		}
	}
	for name, value := range extra {
		result[name] = value
	}
	return result
}

// FlatForURL is the CookieStore convenience form of CookiesForURL.
func (s *CookieStore) FlatForURL(rawurl string) map[string]string {
	return CookiesForURL(s.Load(), rawurl)
}

// EntriesForURL is the CookieStore convenience form of CookieEntriesForURL.
func (s *CookieStore) EntriesForURL(rawurl string) map[string]sidecar.CookieEntry {
	return CookieEntriesForURL(s.Load(), rawurl)
}

// PoolEntry is one browser cookie pool entry (profile + site + flat cookies).
type PoolEntry struct {
	Profile string
	Site    string
	Cookies map[string]string
}

// SitePool is the cookie rotation pool used by sites that cycle browser
// credentials (jabusfix/javdbfix). Python uses list.pop() (last entry first).
type SitePool struct {
	mu      sync.Mutex
	entries []PoolEntry
}

// NewSitePool builds a pool from optional initial entries.
func NewSitePool(entries ...PoolEntry) *SitePool {
	pool := &SitePool{}
	for _, entry := range entries {
		pool.Add(entry)
	}
	return pool
}

// Add appends an entry (ignoring entries without cookies).
func (p *SitePool) Add(entry PoolEntry) {
	if len(entry.Cookies) == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.entries = append(p.entries, entry)
}

// Len returns the number of remaining entries.
func (p *SitePool) Len() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.entries)
}

// Pop removes and returns the last entry (Python cookies_pool.pop()).
func (p *SitePool) Pop() (PoolEntry, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.entries) == 0 {
		return PoolEntry{}, false
	}
	last := len(p.entries) - 1
	entry := p.entries[last]
	p.entries = p.entries[:last]
	return entry, true
}

// HostFromSite mirrors jabusfix.get_site_host: accepts a domain or full URL.
func HostFromSite(site string) string {
	value := strings.TrimLeft(strings.TrimSpace(site), ".")
	if value == "" {
		return ""
	}
	if !strings.Contains(value, "://") && !strings.HasPrefix(value, "//") {
		value = "https://" + value
	}
	parsed, err := url.Parse(value)
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

// NextForHosts pops the last entry whose site host matches any allowed host
// (host equal or subdomain), mirroring jabusfix.get_javbus_cookies_pool order.
func (p *SitePool) NextForHosts(allowedHosts ...string) (PoolEntry, bool) {
	hosts := make([]string, 0, len(allowedHosts))
	for _, host := range allowedHosts {
		host = strings.ToLower(strings.TrimLeft(strings.TrimSpace(host), "."))
		if host != "" {
			hosts = append(hosts, host)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for index := len(p.entries) - 1; index >= 0; index-- {
		entry := p.entries[index]
		siteHost := HostFromSite(entry.Site)
		if siteHost == "" {
			continue
		}
		matches := false
		for _, allowed := range hosts {
			if DomainMatches(siteHost, allowed) {
				matches = true
				break
			}
		}
		if !matches {
			continue
		}
		p.entries = append(p.entries[:index], p.entries[index+1:]...)
		return entry, true
	}
	return PoolEntry{}, false
}

// Snapshot returns a copy of remaining entries in insertion order.
func (p *SitePool) Snapshot() []PoolEntry {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]PoolEntry(nil), p.entries...)
}
