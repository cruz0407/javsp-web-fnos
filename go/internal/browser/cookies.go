package browser

import (
	"crypto/sha256"
	"encoding/json"
	"math"
	"sort"
	"strconv"
	"strings"

	"javsp-go/internal/discovery"
)

// cookieValue mirrors _cookie_value: dict entries carry 'value'; None -> ''.
func cookieValue(entry any) string {
	if m, ok := entry.(map[string]any); ok {
		return pyStr(m["value"])
	}
	return pyStr(entry)
}

// pyStr renders a decoded JSON scalar with Python str() semantics for the
// cases that reach cookie values/metadata (bool True/False, integral floats
// keep a .0 suffix).
func pyStr(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "True"
		}
		return "False"
	case float64:
		return pyFloatStr(x)
	case int:
		return strconv.Itoa(x)
	case int64:
		return strconv.FormatInt(x, 10)
	case json.Number:
		return x.String()
	default:
		return ""
	}
}

func pyFloatStr(x float64) string {
	if math.IsInf(x, 1) {
		return "inf"
	}
	if math.IsInf(x, -1) {
		return "-inf"
	}
	if math.IsNaN(x) {
		return "nan"
	}
	s := strconv.FormatFloat(x, 'g', -1, 64)
	if !strings.ContainsAny(s, ".eE") {
		s += ".0"
	}
	return s
}

// truthy mirrors Python bool() for decoded JSON values.
func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case int:
		return x != 0
	case int64:
		return x != 0
	case json.Number:
		f, err := x.Float64()
		return err == nil && f != 0
	case []any:
		return len(x) > 0
	case map[string]any:
		return len(x) > 0
	default:
		return true
	}
}

// toFloat mirrors float(value) for expires parsing: numbers and numeric
// strings convert; anything else fails (TypeError/ValueError -> skip).
func toFloat(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

// CookieKey mirrors _cookie_key: identify an authorization context without
// keeping the secret values (sha256 over sorted name/value/metadata triples).
// The digest is only compared inside this process (owner identity), so Go's
// JSON encoding of metadata stands in for json.dumps(sort_keys=True).
func CookieKey(cookies map[string]any) []byte {
	digest := sha256.New()
	names := make([]string, 0, len(cookies))
	for name := range cookies {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		entry := cookies[name]
		digest.Write([]byte(name))
		digest.Write([]byte{0})
		digest.Write([]byte(cookieValue(entry)))
		digest.Write([]byte{0})
		if m, ok := entry.(map[string]any); ok {
			metadata := make(map[string]any, len(m))
			for key, value := range m {
				if key != "value" {
					metadata[key] = value
				}
			}
			data, err := json.Marshal(metadata)
			if err != nil {
				data = []byte("{}")
			}
			digest.Write(data)
			digest.Write([]byte{0})
		}
	}
	return digest.Sum(nil)
}

// CookieAllowed mirrors _browser_cookie_allowed: in-progress challenge state
// (_cfuvid/__cf_chl*) always drops; cf_clearance/__cf_bm only pass when the
// env passthrough is on AND the entry is CookieCloud metadata (a dict), never
// a plain caller value.
func CookieAllowed(name string, entry any) bool {
	lowered := strings.ToLower(name)
	if lowered == "_cfuvid" || strings.HasPrefix(lowered, "__cf_chl") {
		return false
	}
	if lowered == "cf_clearance" || lowered == "__cf_bm" {
		_, isMeta := entry.(map[string]any)
		return discovery.CFCookiePassthroughEnabled() && isMeta
	}
	return true
}

// cdpSameSite mirrors _cdp_same_site.
func cdpSameSite(value any) string {
	lowered := strings.ToLower(strings.TrimSpace(pyStr(value)))
	switch lowered {
	case "strict":
		return "Strict"
	case "lax":
		return "Lax"
	case "none", "no_restriction":
		return "None"
	}
	return ""
}

// CDPCookieParams mirrors _cdp_cookie_params: domain must bind to the request
// host (same or parent domain) else fall back to host; path must start with
// '/'; secure/httpOnly/expires/sameSite preserved with Python truthiness.
func CDPCookieParams(name string, entry any, host string) CookieParam {
	target := strings.ToLower(host)
	m, isMeta := entry.(map[string]any)
	if !isMeta {
		return CookieParam{Name: name, Value: cookieValue(entry), Domain: host, Path: "/"}
	}
	value := cookieValue(m)
	domain := host
	if raw := m["domain"]; truthy(raw) {
		domain = strings.ToLower(strings.TrimSpace(pyStr(raw)))
	}
	if domain == "" {
		domain = host
	}
	bare := strings.TrimLeft(domain, ".")
	if !(target == bare || strings.HasSuffix(target, "."+bare)) {
		domain = host
	}
	path := "/"
	if raw := m["path"]; truthy(raw) {
		path = strings.TrimSpace(pyStr(raw))
	}
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/"
	}
	params := CookieParam{
		Name:     name,
		Value:    value,
		Domain:   domain,
		Path:     path,
		Secure:   truthy(m["secure"]),
		HTTPOnly: truthy(m["httpOnly"]),
	}
	rawExpires := m["expires"]
	if rawExpires == nil {
		rawExpires = m["expirationDate"]
	}
	if rawExpires != nil {
		if _, isBool := rawExpires.(bool); !isBool {
			if expires, ok := toFloat(rawExpires); ok && expires > 0 {
				params.Expires = &expires
			}
		}
	}
	if sameSite := cdpSameSite(m["sameSite"]); sameSite != "" {
		params.SameSite = sameSite
	}
	return params
}

// AllowedCookieParams filters and converts the caller cookie map in stable
// (name-sorted) order for injection before the first navigation.
func AllowedCookieParams(cookies map[string]any, host string) []CookieParam {
	names := make([]string, 0, len(cookies))
	for name := range cookies {
		if CookieAllowed(name, cookies[name]) {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	params := make([]CookieParam, 0, len(names))
	for _, name := range names {
		params = append(params, CDPCookieParams(name, cookies[name], host))
	}
	return params
}