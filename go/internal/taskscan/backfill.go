package taskscan

import (
	"regexp"
	"strings"
)

// BackfillMetadata parity (javsp_web/extension_api.py): extra='forbid',
// str_strip_whitespace=True, dvdid validated as a 番号, cover restricted to the
// JavDB image hosts. Pydantic failures surface as HTTP 422.

var (
	backfillFC2Re       = regexp.MustCompile(`^FC2[-_ ]*(?:PPV[-_ ]*)?(\d+)$`)
	backfillIdentifier  = regexp.MustCompile(`^(?:[A-Z0-9]+[-_])+[A-Z0-9]*\d[A-Z0-9]*$`)
	backfillCoverRe     = regexp.MustCompile(`^https://c0[12]\.javdb\.com/[A-Za-z0-9/_.-]+$`)
	backfillAllowedKeys = map[string]bool{"dvdid": true, "title": true, "actress": true, "genre": true, "cover": true}
)

// normalizeIdentifier mirrors extension_api.normalize_identifier.
func normalizeIdentifier(value string) string {
	code := strings.ToUpper(strings.TrimSpace(value))
	if match := backfillFC2Re.FindStringSubmatch(code); match != nil {
		return "FC2-" + match[1]
	}
	return code
}

// validateIdentifier mirrors extension_api.validate_identifier.
func validateIdentifier(value string) (string, bool) {
	code := normalizeIdentifier(value)
	if !backfillIdentifier.MatchString(code) {
		return "", false
	}
	return code, true
}

func parseLabelList(value any) ([]any, bool) {
	list, isList := value.([]any)
	if !isList || len(list) > 100 {
		return nil, false
	}
	out := make([]any, 0, len(list))
	for _, item := range list {
		text, isStr := item.(string)
		if !isStr {
			return nil, false
		}
		trimmed := strings.TrimSpace(text)
		if runeLen(trimmed) < 1 || runeLen(trimmed) > 120 {
			return nil, false
		}
		out = append(out, trimmed)
	}
	return out, true
}

// parseBackfillMetadata validates a BackfillMetadata request body. ok=false
// means the Pydantic model rejected it (HTTP 422).
func parseBackfillMetadata(raw any) (map[string]any, bool) {
	body, isMap := raw.(map[string]any)
	if !isMap {
		return nil, false
	}
	for key := range body {
		if !backfillAllowedKeys[key] {
			return nil, false
		}
	}
	rawDVDID, exists := body["dvdid"]
	if !exists {
		return nil, false
	}
	dvdidText, isStr := rawDVDID.(string)
	if !isStr {
		return nil, false
	}
	dvdidText = strings.TrimSpace(dvdidText)
	if runeLen(dvdidText) > 80 {
		return nil, false
	}
	dvdid, valid := validateIdentifier(dvdidText)
	if !valid {
		return nil, false
	}
	out := map[string]any{"dvdid": dvdid, "title": "", "actress": []any{}, "genre": []any{}, "cover": ""}
	if rawTitle, ok := body["title"]; ok {
		text, isStr := rawTitle.(string)
		if !isStr {
			return nil, false
		}
		text = strings.TrimSpace(text)
		if runeLen(text) > 1000 {
			return nil, false
		}
		out["title"] = text
	}
	if rawActress, ok := body["actress"]; ok {
		labels, isValid := parseLabelList(rawActress)
		if !isValid {
			return nil, false
		}
		out["actress"] = labels
	}
	if rawGenre, ok := body["genre"]; ok {
		labels, isValid := parseLabelList(rawGenre)
		if !isValid {
			return nil, false
		}
		out["genre"] = labels
	}
	if rawCover, ok := body["cover"]; ok {
		text, isStr := rawCover.(string)
		if !isStr {
			return nil, false
		}
		text = strings.TrimSpace(text)
		if runeLen(text) > 512 {
			return nil, false
		}
		if text != "" && !backfillCoverRe.MatchString(text) {
			return nil, false
		}
		out["cover"] = text
	}
	return out, true
}
