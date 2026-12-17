package browserspike

import (
	"regexp"
	"strings"
)

// challengeMarkersRE mirrors go/internal/discovery/challenge.go (itself a copy
// of javsp_web discovery.CHALLENGE_MARKERS). Cloudflare injects
// cdn-cgi/challenge-platform on normal pages, so only an actual challenge
// document may match.
var challengeMarkersRE = regexp.MustCompile(`(?i)<title[^>]*>\s*(?:just a moment|checking your browser|verifying you are human)|\b_?cf_chl_opt\b|cf-chl-(?:browser|verify|running)|enable javascript and cookies to continue`)

// IsChallengePage reports whether content is a Cloudflare challenge document.
func IsChallengePage(content string) bool {
	sample := content
	if len(sample) > 256_000 {
		sample = sample[:256_000]
	}
	return challengeMarkersRE.MatchString(sample)
}

// TitleRE extracts the document title for evidence logging.
var TitleRE = regexp.MustCompile(`(?is)<title[^>]*>(.*?)</title>`)

// ExtractTitle returns a whitespace-normalised <title> or "".
func ExtractTitle(html string) string {
	m := TitleRE.FindStringSubmatch(html)
	if len(m) < 2 {
		return ""
	}
	return strings.Join(strings.Fields(m[1]), " ")
}

// SiteSpec describes one target board and its *parsed* success predicate.
// Success is never inferred from the driver's self-reported URL/title alone:
// the HTML must yield the same structural markers the production parsers rely
// on (see javsp_web/discovery.py parse_javlibrary / parse_javdb).
type SiteSpec struct {
	ID        string
	URL       string
	Verify    func(html string) (bool, map[string]int)
	RowsField string
}

var (
	// class="... video ..." token; \b keeps videothumblist from matching.
	videoCardRE     = regexp.MustCompile(`class="[^"]*\bvideo\b[^"]*"`)
	videoThumbRE    = regexp.MustCompile(`class="[^"]*\bvideothumblist\b[^"]*"`)
	videoTitleRE    = regexp.MustCompile(`class="[^"]*\bvideo-title\b[^"]*"`)
	javdbMainTitleR = regexp.MustCompile(`class="[^"]*\bmain-title\b[^"]*"`)
	javdbMovieListR = regexp.MustCompile(`class="[^"]*\bmovie-list\b[^"]*"`)
)

// verifyJavlibrary mirrors discovery.parse_javlibrary: cards are
// `.videos .video` rows (or `//*[videothumblist]//*[video]`) whose `.id`
// normalises to a code. For a spike we count the structural markers.
func verifyJavlibrary(html string) (bool, map[string]int) {
	counts := map[string]int{
		"videothumblist": len(videoThumbRE.FindAllString(html, -1)),
		"video_cards":    len(videoCardRE.FindAllString(html, -1)),
		"class_id":       strings.Count(html, `class="id"`),
	}
	ok := counts["video_cards"] >= 5 && counts["class_id"] >= 5
	return ok, counts
}

// verifyJavdb mirrors discovery.parse_javdb: ranked page needs an h3.main-title
// and movie-list items with video-title codes.
func verifyJavdb(html string) (bool, map[string]int) {
	counts := map[string]int{
		"main_title":  len(javdbMainTitleR.FindAllString(html, -1)),
		"movie_list":  len(javdbMovieListR.FindAllString(html, -1)),
		"video_title": len(videoTitleRE.FindAllString(html, -1)),
	}
	ok := counts["main_title"] >= 1 && counts["video_title"] >= 5
	return ok, counts
}

// DefaultSites returns the three §5.2 targets: f101w (JavLibrary mirror),
// javlibrary.com and javdb (control, must stay 200).
func DefaultSites() []SiteSpec {
	return []SiteSpec{
		{
			ID:     "f101w",
			URL:    "https://www.f101w.com/cn/vl_bestrated.php?&mode=1&page=1",
			Verify: verifyJavlibrary,
		},
		{
			ID:     "javlibrary",
			URL:    "https://www.javlibrary.com/cn/vl_bestrated.php?&mode=1&page=1",
			Verify: verifyJavlibrary,
		},
		{
			ID:     "javdb",
			URL:    "https://javdb.com/rankings/movies?p=daily&t=censored&locale=en",
			Verify: verifyJavdb,
		},
	}
}

// SitesByID filters DefaultSites by the ids given on the command line.
func SitesByID(ids []string) []SiteSpec {
	if len(ids) == 0 {
		return DefaultSites()
	}
	wanted := map[string]bool{}
	for _, id := range ids {
		wanted[strings.TrimSpace(id)] = true
	}
	var out []SiteSpec
	for _, s := range DefaultSites() {
		if wanted[s.ID] {
			out = append(out, s)
		}
	}
	return out
}
