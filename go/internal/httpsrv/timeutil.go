package httpsrv

import (
	"os"
	"strings"
	"time"
)

// DefaultTimezone matches timeutils.DEFAULT_TIMEZONE.
const DefaultTimezone = "Asia/Shanghai"

// TimezoneName mirrors timeutils.timezone_name.
func TimezoneName() string {
	value := strings.TrimSpace(os.Getenv("JAVSP_WEB_TIMEZONE"))
	if value == "" {
		return DefaultTimezone
	}
	return value
}

func loadTimezone(name string) *time.Location {
	if name == "" {
		name = DefaultTimezone
	}
	if loc, err := time.LoadLocation(name); err == nil {
		return loc
	}
	// The service default is Asia/Shanghai (UTC+8, no DST). Fall back to a
	// fixed zone so timestamps keep the expected offset on hosts without tzdata.
	if name == DefaultTimezone {
		return time.FixedZone("CST", 8*60*60)
	}
	return time.UTC
}

// nowSeconds is a monotonic-friendly wall clock in float seconds.
func nowSeconds() float64 {
	return float64(time.Now().UnixNano()) / 1e9
}

// NowISO appends a local ISO-8601 timestamp mirroring timeutils.now_iso
// (datetime.now(zone).isoformat()). Python emits six fractional digits when
// microseconds are non-zero and omits them on the rare exact second.
func NowISO() string {
	now := time.Now().In(loadTimezone(TimezoneName()))
	if now.Nanosecond()/1000 == 0 {
		return now.Format("2006-01-02T15:04:05-07:00")
	}
	return now.Format("2006-01-02T15:04:05.000000-07:00")
}

// parsePythonTimestamp mirrors timeutils.timestamp: parse an ISO timestamp
// (fromisoformat with Z normalised to +00:00), treat naive values as UTC and
// return (epoch seconds, ok). Invalid or empty values return ok=false.
func parsePythonTimestamp(value any) (float64, bool) {
	text := strings.TrimSpace(toString(value))
	if text == "" {
		return 0, false
	}
	text = strings.Replace(text, "Z", "+00:00", 1)
	layouts := []string{
		"2006-01-02T15:04:05.999999999-07:00",
		"2006-01-02T15:04:05.999999999-0700",
		"2006-01-02T15:04:05.999999999",
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
		"2006-01-02",
	}
	for _, layout := range layouts {
		if parsed, err := time.Parse(layout, text); err == nil {
			if parsed.Location() == time.UTC && !strings.ContainsAny(text, "Zz+-") {
				// naive timestamps are treated as UTC by timeutils.timestamp
			}
			return float64(parsed.UnixNano()) / 1e9, true
		}
	}
	return 0, false
}

// toString mirrors Python str(value or "") for scalar JSON values.
func toString(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case jsonNumber:
		return string(v)
	case bool:
		if v {
			return "true"
		}
		return "false"
	default:
		return ""
	}
}

// stripLeadingVs mirrors re.sub(r"^[vV]+", "", str(value)).
func stripLeadingVs(value string) string {
	return strings.TrimLeft(value, "vV")
}

// appVersion mirrors server._app_version.
func appVersion(display, version string) string {
	if isNumericVersion(display) {
		return display
	}
	return stripLeadingVs(version)
}

func isNumericVersion(value string) bool {
	// ^\d+\.\d+\.\d+(?:[-+].*)?$
	parts := strings.SplitN(value, ".", 3)
	if len(parts) != 3 {
		return false
	}
	if !allDigits(parts[0]) || !allDigits(parts[1]) {
		return false
	}
	last := parts[2]
	if idx := strings.IndexAny(last, "-+"); idx >= 0 {
		return idx > 0 && allDigits(last[:idx])
	}
	return last != "" && allDigits(last)
}

func allDigits(value string) bool {
	if value == "" {
		return false
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}
