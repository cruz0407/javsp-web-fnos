// Package discovery owns ranking/subscription/health HTTP reads and the
// ranking cache. Anti-bot browser handling stays in Python; Go only passes
// timeouts/budgets/cookies through without changing their semantics.
package discovery

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Frozen source constants (discovery.py).
const (
	JavDB       = "https://javdb.com"
	FC2         = "https://adult.contents.fc2.com"
	JavDatabase = "https://www.javdatabase.com"
	MissAV      = "https://missav.live"
	JavLibrary  = "https://www.f101w.com"
)

var (
	Periods              = []string{"daily", "weekly", "monthly"}
	JavLibraryPeriods    = []string{"monthly", "all"}
	MissAVHot            = map[string]string{"daily": "today-hot", "weekly": "weekly-hot", "monthly": "monthly-hot"}
	JavLibraryBoards     = map[string]string{"javlibrary_top": "vl_bestrated.php", "javlibrary_wanted": "vl_mostwanted.php"}
	JavLibraryModes      = map[string]int{"monthly": 1, "all": 2}
	RankingSourcePeriods = map[string][]string{
		"javdb":             Periods,
		"fc2":               Periods,
		"more_hot":          Periods,
		"javlibrary_top":    JavLibraryPeriods,
		"javlibrary_wanted": JavLibraryPeriods,
	}
	RankingPageSize = map[string]int{"more_hot": 12, "javlibrary_top": 25, "javlibrary_wanted": 25}
	RankingMaxPages = map[string]int{"more_hot": 9, "javlibrary_top": 25, "javlibrary_wanted": 25}
	RankingMaxItems = map[string]int{"more_hot": 100}
	PagedSources    = map[string]bool{"more_hot": true, "javlibrary_top": true, "javlibrary_wanted": true}
	JavLibraryHosts = []string{"f101w.com", "javlibrary.com"}

	RankingBudgetSeconds = 25.0
	RankingTTLSeconds    = 3600.0

	SourceInfos = []map[string]any{
		{"id": "javdb", "name": "JavDB · 有码", "periods": Periods, "default_period": "daily"},
		{"id": "fc2", "name": "FC2 内容市场", "periods": Periods, "default_period": "daily"},
		{"id": "more_hot", "name": "MissAV · 热门", "periods": Periods, "default_period": "daily"},
		{"id": "javlibrary_top", "name": "JavLibrary · 高评价", "periods": JavLibraryPeriods, "default_period": "monthly"},
		{"id": "javlibrary_wanted", "name": "JavLibrary · 最想要", "periods": JavLibraryPeriods, "default_period": "monthly"},
	}
)

var actorIDRE = regexp.MustCompile(`^[A-Za-z0-9]{2,32}$`)

// missAVMirrorPrefixRE mirrors discovery.verified_url_matches's /dm\d+ prefix
// tolerance: MissAV serves /cn/weekly-hot as /dm170/cn/weekly-hot.
var missAVMirrorPrefixRE = regexp.MustCompile(`^/dm\d+(/.+)$`)

// SourceError mirrors discovery.SourceError with status and stable error code.
type SourceError struct {
	Message string
	Status  int
	Code    string
}

func (e *SourceError) Error() string { return e.Message }

func NewSourceError(message string, status int, code string) *SourceError {
	return &SourceError{Message: message, Status: status, Code: code}
}

// RankingSelectionError mirrors discovery.RankingSelectionError (422 class).
type RankingSelectionError struct{ Message string }

func (e *RankingSelectionError) Error() string { return e.Message }

func selectionErr(message string) *RankingSelectionError {
	return &RankingSelectionError{Message: message}
}

// IsSelectionError reports whether err is a ranking selection error.
func IsSelectionError(err error) bool {
	var target *RankingSelectionError
	return errors.As(err, &target)
}

// IsSourceError reports whether err is a SourceError.
func IsSourceError(err error) bool {
	var target *SourceError
	return errors.As(err, &target)
}

// sourceErrorOf extracts a *SourceError if present.
func sourceErrorOf(err error) *SourceError {
	var target *SourceError
	if errors.As(err, &target) {
		return target
	}
	return nil
}

// SourceErrorDetails exposes a *SourceError's status and stable code to probe
// tools (scripts/missav_probe.py's go-utls variant); other errors return zero
// values.
func SourceErrorDetails(err error) (status int, code string) {
	if src := sourceErrorOf(err); src != nil {
		return src.Status, src.Code
	}
	return 0, ""
}

// nfkc implements the subset of unicode.normalize('NFKC') needed for
// full-width ASCII digits/letters/punctuation and ideographic space.
func nfkc(value string) string {
	var b strings.Builder
	for _, r := range value {
		switch {
		case r == 0x3000:
			b.WriteRune(' ')
		case r >= 0xFF01 && r <= 0xFF5E:
			b.WriteRune(r - 0xFEE0)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// NormalizeActorName mirrors discovery.normalize_actor_name.
func NormalizeActorName(value any) string {
	s, ok := value.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(nfkc(s))
}

var (
	fc2CodeRE       = regexp.MustCompile(`(?i)^FC2[-_ ]*(?:PPV[-_ ]*)?(\d{5,8})$`)
	shortCodeRE     = regexp.MustCompile(`^(?:[NK]\d{4}|RED[01]\d{2}|SKY[0-3]\d{2}|EX00[01]\d)$`)
	mainCodeRE      = regexp.MustCompile(`^(?:([A-Z][A-Z0-9]{1,19}|\d{1,4}[A-Z]{2,12}|\d{6}|HEYDOUGA[-_ ]\d{4})[-_ ](\d{1,8}|S\d{2,3}|\d{2,5}Z)|([A-Z]{2,20})(\d{1,8}))$`)
	actorIDPattern  = actorIDRE
	urlSchemeHTTPRE = regexp.MustCompile(`^https?$`)
)

// NormalizeCode mirrors discovery.normalize_code. Returns (code, ok).
func NormalizeCode(value any) (string, bool) {
	s, ok := value.(string)
	if !ok {
		return "", false
	}
	code := strings.ToUpper(strings.TrimSpace(nfkc(s)))
	if m := fc2CodeRE.FindStringSubmatch(code); m != nil {
		return "FC2-" + m[1], true
	}
	if strings.HasPrefix(code, "FC2") {
		return "", false
	}
	if shortCodeRE.MatchString(code) {
		return code, true
	}
	if m := mainCodeRE.FindStringSubmatch(code); m != nil {
		first, second := m[1], m[2]
		if first == "" {
			first, second = m[3], m[4]
		}
		first = strings.ReplaceAll(strings.ReplaceAll(first, "_", "-"), " ", "-")
		return first + "-" + second, true
	}
	return "", false
}

// IsJavLibraryHost mirrors _is_javlibrary.
func IsJavLibraryHost(hostname string) bool {
	for _, domain := range JavLibraryHosts {
		if hostname == domain || strings.HasSuffix(hostname, "."+domain) {
			return true
		}
	}
	return false
}

// RankingPageURL mirrors discovery.ranking_page_url.
func RankingPageURL(source, period string, page int) string {
	if page < 1 {
		page = 1
	}
	switch source {
	case "javdb":
		return fmt.Sprintf("%s/rankings/movies?p=%s&t=censored&locale=en", JavDB, period)
	case "fc2":
		return fmt.Sprintf("%s/ranking/article/%s", FC2, period)
	case "more_hot":
		slug, ok := MissAVHot[period]
		if !ok {
			return ""
		}
		suffix := ""
		if page > 1 {
			suffix = fmt.Sprintf("?page=%d", page)
		}
		// MissAV's Chinese locale is its default; the old en path was
		// challenged more often from the NAS egress (owner direction).
		return fmt.Sprintf("%s/cn/%s%s", MissAV, slug, suffix)
	default:
		board, ok := JavLibraryBoards[source]
		mode, modeOK := JavLibraryModes[period]
		if !ok || !modeOK {
			return ""
		}
		return fmt.Sprintf("%s/cn/%s?&mode=%d&page=%d", JavLibrary, board, mode, page)
	}
}

// VerifiedURLMatches mirrors discovery.verified_url_matches: only the
// requested source/period/page may feed a verified cache write.
func VerifiedURLMatches(source, period string, page int, rawURL string) bool {
	expectedRaw := RankingPageURL(source, period, page)
	if expectedRaw == "" {
		return false
	}
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme == "" || (parsed.Scheme != "http" && parsed.Scheme != "https") ||
		parsed.User != nil || parsed.Hostname() == "" {
		return false
	}
	expected, _ := url.Parse(expectedRaw)
	if !strings.EqualFold(parsed.Hostname(), expected.Hostname()) {
		return false
	}
	actualPath := strings.TrimRight(parsed.Path, "/")
	if source == "more_hot" {
		// MissAV serves the board under a per-session mirror prefix
		// (/dm170/cn/weekly-hot); that is the same page as /cn/weekly-hot.
		if m := missAVMirrorPrefixRE.FindStringSubmatch(actualPath); m != nil {
			actualPath = strings.TrimRight(m[1], "/")
		}
	}
	if actualPath != strings.TrimRight(expected.Path, "/") {
		return false
	}
	query := parsed.Query()
	switch source {
	case "javdb":
		return query.Get("p") == period
	case "fc2":
		return true
	case "more_hot":
		values, has := query["page"]
		if page == 1 {
			return !has || len(values) == 0 || values[0] == "" || values[0] == "1"
		}
		return len(values) == 1 && values[0] == fmt.Sprintf("%d", page)
	default:
		if _, ok := JavLibraryBoards[source]; ok {
			return query.Get("mode") == fmt.Sprintf("%d", JavLibraryModes[period]) &&
				query.Get("page") == fmt.Sprintf("%d", page)
		}
	}
	return false
}

// SourceName returns the Chinese display name for a source id.
func SourceName(source string) string {
	for _, info := range SourceInfos {
		if info["id"] == source {
			return info["name"].(string)
		}
	}
	return source
}

// SourcePeriods returns valid periods for a source.
func SourcePeriods(source string) []string {
	if periods, ok := RankingSourcePeriods[source]; ok {
		return periods
	}
	return nil
}

func containsString(items []string, target string) bool {
	for _, item := range items {
		if item == target {
			return true
		}
	}
	return false
}

// UtcTime mirrors discovery.utc_time (ISO8601 seconds in UTC).
func UtcTime(timestamp float64) string {
	return time.Unix(int64(timestamp), 0).UTC().Format("2006-01-02T15:04:05+00:00")
}

// SafeURL mirrors _safe_url: only https, no credentials, host must match one
// of the allowed domains (exact or suffix).
func SafeURL(base, value string, domains []string) string {
	if value == "" {
		return ""
	}
	baseURL, err := url.Parse(base)
	if err != nil {
		return ""
	}
	ref, err := url.Parse(value)
	if err != nil {
		return ""
	}
	resolved := baseURL.ResolveReference(ref)
	if resolved.Scheme != "https" || resolved.User != nil {
		return ""
	}
	host := resolved.Hostname()
	for _, domain := range domains {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return resolved.String()
		}
	}
	return ""
}

// ValidSourcePeriod validates a source/period pair.
func ValidSourcePeriod(source, period string) bool {
	return containsString(SourcePeriods(source), period)
}

// SortRowsDesc mirrors subscriptions ordering by (released_at, code) descending.
func SortRowsDesc(rows []map[string]any) {
	sort.SliceStable(rows, func(i, j int) bool {
		ri, _ := rows[i]["released_at"].(string)
		rj, _ := rows[j]["released_at"].(string)
		if ri != rj {
			return ri > rj
		}
		ci, _ := rows[i]["code"].(string)
		cj, _ := rows[j]["code"].(string)
		return ci > cj
	})
}

var _ = unicode.IsLetter
var _ = actorIDPattern
var _ = urlSchemeHTTPRE
