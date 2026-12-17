package provider

import (
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"javsp-go/internal/crawlkit"
)

// ActorAlias mirrors one actressAliasMap entry (fixed name + aliases).
// Order matters for resolve_alias; callers inject it read-only from
// data/actress_alias.json via runtime deps.
type ActorAlias struct {
	Fixed   string
	Aliases []string
}

// AggregateConfig mirrors the config.crawler/summarizer inputs to info_summary.
type AggregateConfig struct {
	RemoveTrailingActorName bool
	RequiredKeys            []string
	RespectSiteAvid         bool
	UseJavDBCover           string // yes / no / fallback (default fallback)
	NormalizeActressName    bool
	HardSub                 bool // movie.hard_sub
	Uncensored              bool // movie.uncensored
	ActressAliases          []ActorAlias
}

// SourceInfo pairs a configured source name with its parsed MovieInfo.
type SourceInfo struct {
	Source string
	Info   *MovieInfo
}

// ArtworkResolver mirrors the optional AVMOO/sakura artwork fallback parameter
// of info_summary (kinds: "cover", "stills").
type ArtworkResolver interface {
	URLs(kind string) []string
}

var aggregateAttrs = func() []string {
	attrs := append([]string(nil), MovieInfoFieldOrder...)
	sort.Strings(attrs)
	return attrs
}()

var requiredFieldLabels = map[string]string{
	"dvdid":         "番号",
	"cid":           "CID",
	"url":           "URL",
	"plot":          "剧情",
	"cover":         "封面",
	"big_cover":     "高清封面",
	"genre":         "类型",
	"score":         "评分",
	"title":         "标题",
	"ori_title":     "原始标题",
	"magnet":        "下载链接",
	"serial":        "系列",
	"actress":       "演员",
	"director":      "导演",
	"duration":      "时长",
	"producer":      "制作商",
	"publisher":     "发行商",
	"publish_date":  "发行日期",
	"preview_pics":  "剧照",
	"preview_video": "预告片",
}

func rawFieldValue(mi *MovieInfo, attr string) any {
	if mi == nil {
		return nil
	}
	switch attr {
	case "dvdid":
		return nullableString(mi.DVDID)
	case "cid":
		return nullableString(mi.CID)
	case "url":
		return nullableString(mi.URL)
	case "plot":
		return nullableString(mi.Plot)
	case "cover":
		return nullableString(mi.Cover)
	case "big_cover":
		return nullableString(mi.BigCover)
	case "genre":
		if mi.Genre == nil {
			return nil
		}
		return mi.Genre
	case "genre_id":
		if mi.GenreID == nil {
			return nil
		}
		return mi.GenreID
	case "genre_norm":
		if mi.GenreNorm == nil {
			return nil
		}
		return mi.GenreNorm
	case "score":
		return nullableString(mi.Score)
	case "title":
		return nullableString(mi.Title)
	case "ori_title":
		return nullableString(mi.OriTitle)
	case "magnet":
		if mi.Magnet == nil {
			return nil
		}
		return mi.Magnet
	case "serial":
		return nullableString(mi.Serial)
	case "actress":
		if mi.Actress == nil {
			return nil
		}
		return mi.Actress
	case "actress_pics":
		if mi.ActressPics == nil {
			return nil
		}
		return mi.ActressPics
	case "director":
		return nullableString(mi.Director)
	case "duration":
		return nullableString(mi.Duration)
	case "producer":
		return nullableString(mi.Producer)
	case "publisher":
		return nullableString(mi.Publisher)
	case "uncensored":
		if mi.Uncensored == nil {
			return nil
		}
		return *mi.Uncensored
	case "publish_date":
		return nullableString(mi.PublishDate)
	case "preview_pics":
		if mi.PreviewPics == nil {
			return nil
		}
		return mi.PreviewPics
	case "preview_pic_groups":
		if mi.PreviewPicGroups == nil {
			return nil
		}
		return mi.PreviewPicGroups
	case "preview_video":
		return nullableString(mi.PreviewVideo)
	}
	return nil
}

func setFieldValue(mi *MovieInfo, attr string, value any) {
	switch attr {
	case "dvdid":
		mi.DVDID = stringFromAny(value)
	case "cid":
		mi.CID = stringFromAny(value)
	case "url":
		mi.URL = stringFromAny(value)
	case "plot":
		mi.Plot = stringFromAny(value)
	case "cover":
		mi.Cover = stringFromAny(value)
	case "big_cover":
		mi.BigCover = stringFromAny(value)
	case "genre":
		mi.Genre = copyStringSliceAny(value)
	case "genre_id":
		mi.GenreID = copyStringSliceAny(value)
	case "genre_norm":
		mi.GenreNorm = copyStringSliceAny(value)
	case "score":
		mi.Score = stringFromAny(value)
	case "title":
		mi.Title = stringFromAny(value)
	case "ori_title":
		mi.OriTitle = stringFromAny(value)
	case "magnet":
		mi.Magnet = copyStringSliceAny(value)
	case "serial":
		mi.Serial = stringFromAny(value)
	case "actress":
		mi.Actress = copyStringSliceAny(value)
	case "actress_pics":
		if source, ok := value.(map[string]string); ok {
			mi.ActressPics = make(map[string]string, len(source))
			for k, v := range source {
				mi.ActressPics[k] = v
			}
		}
	case "director":
		mi.Director = stringFromAny(value)
	case "duration":
		mi.Duration = stringFromAny(value)
	case "producer":
		mi.Producer = stringFromAny(value)
	case "publisher":
		mi.Publisher = stringFromAny(value)
	case "uncensored":
		if flag, ok := value.(bool); ok {
			mi.Uncensored = BoolPtr(flag)
		}
	case "publish_date":
		mi.PublishDate = stringFromAny(value)
	case "preview_pics":
		mi.PreviewPics = copyStringSliceAny(value)
	case "preview_pic_groups":
		if groups, ok := value.([]PreviewPicGroup); ok {
			mi.PreviewPicGroups = append([]PreviewPicGroup(nil), groups...)
		}
	case "preview_video":
		mi.PreviewVideo = stringFromAny(value)
	}
}

func stringFromAny(value any) *string {
	if value == nil {
		return nil
	}
	if text, ok := value.(string); ok {
		return StrPtr(text)
	}
	text := fmt.Sprint(value)
	return StrPtr(text)
}

func copyStringSliceAny(value any) []string {
	switch node := value.(type) {
	case nil:
		return nil
	case []string:
		return append([]string(nil), node...)
	case []any:
		out := make([]string, 0, len(node))
		for _, item := range node {
			if item != nil {
				out = append(out, fmt.Sprint(item))
			}
		}
		return out
	}
	return nil
}

// RemoveTrailingActorInTitle mirrors javsp/func.py:remove_trail_actor_in_title.
func RemoveTrailingActorInTitle(title string, actors []string) string {
	if title == "" || len(actors) == 0 {
		return title
	}
	quoted := make([]string, 0, len(actors))
	for _, actor := range actors {
		if actor != "" {
			quoted = append(quoted, regexp.QuoteMeta(actor))
		}
	}
	if len(quoted) == 0 {
		return title
	}
	const delimiters = `-xX &·,;　＆・，；`
	pattern := `^(.*?)(?:[` + delimiters + `]{1,3}(?:` + strings.Join(quoted, "|") + `))+$`
	re, err := regexp.Compile(pattern)
	if err != nil {
		return title
	}
	match := re.FindStringSubmatch(title)
	if match != nil {
		return match[1]
	}
	return title
}

func resolveAlias(name string, aliases []ActorAlias) string {
	matches := make([]string, 0, 1)
	for _, entry := range aliases {
		if name == entry.Fixed {
			matches = append(matches, entry.Fixed)
			continue
		}
		for _, alias := range entry.Aliases {
			if name == alias {
				matches = append(matches, entry.Fixed)
				break
			}
		}
	}
	if len(matches) == 1 {
		return matches[0]
	}
	return name
}

// Aggregate mirrors __main__.py:info_summary (the pure aggregation pass),
// returning the final MovieInfo with covers/big_covers/field_sources set. The
// required_keys failure returns the exact Chinese ValueError message.
func Aggregate(base *MovieInfo, sources []SourceInfo, cfg AggregateConfig, artwork ArtworkResolver) (*MovieInfo, error) {
	finalInfo := &MovieInfo{dynamic: map[string]bool{}}
	if base != nil {
		finalInfo.DVDID = base.DVDID
		finalInfo.CID = base.CID
	}
	fieldSources := map[string][]string{}

	// genre fixed priority: javdbfix.
	var javdb *MovieInfo
	for _, source := range sources {
		if source.Source == "javdbfix" {
			javdb = source.Info
			break
		}
	}
	if javdb != nil && len(javdb.Genre) > 0 {
		finalInfo.Genre = append([]string(nil), javdb.Genre...)
		fieldSources["genre"] = []string{"javdbfix"}
	}

	if cfg.RemoveTrailingActorName {
		for _, source := range sources {
			if source.Info == nil {
				continue
			}
			if source.Info.Title != nil {
				trimmed := RemoveTrailingActorInTitle(*source.Info.Title, source.Info.Actress)
				source.Info.Title = StrPtr(trimmed)
			}
		}
	}

	covers := []string{}
	bigCovers := []string{}
	previewPics := []string{}
	previewPicGroups := []PreviewPicGroup{}

	appendUniqueURLs := func(target *[]string, incoming []string) {
		for _, value := range incoming {
			url, ok := crawlkit.CandidateURL(value, "")
			if ok && url != "" {
				found := false
				for _, existing := range *target {
					if existing == url {
						found = true
						break
					}
				}
				if !found {
					*target = append(*target, url)
				}
			}
		}
	}

	for _, source := range sources {
		name := source.Source
		data := source.Info
		if data == nil {
			continue
		}
		absorbed := []string{}
		for _, attr := range aggregateAttrs {
			incoming := rawFieldValue(data, attr)
			current := rawFieldValue(finalInfo, attr)
			switch attr {
			case "cover":
				if text, ok := incoming.(string); ok && text != "" {
					if !containsString(covers, text) {
						covers = append(covers, text)
						absorbed = append(absorbed, attr)
					}
				}
			case "big_cover":
				if text, ok := incoming.(string); ok && text != "" {
					if !containsString(bigCovers, text) {
						bigCovers = append(bigCovers, text)
						absorbed = append(absorbed, attr)
					}
				}
			case "preview_pics":
				values := copyStringSliceAny(incoming)
				before := len(previewPics)
				appendUniqueURLs(&previewPics, values)
				if len(previewPics) > before {
					absorbed = append(absorbed, attr)
				}
				groupURLs := crawlkit.NormalizeURLs(values)
				if len(groupURLs) > 0 {
					previewPicGroups = append(previewPicGroups, PreviewPicGroup{Source: name, URLs: groupURLs})
				}
			case "uncensored":
				if current == nil && incoming != nil {
					setFieldValue(finalInfo, attr, incoming)
					absorbed = append(absorbed, attr)
				}
			default:
				if !PythonTruthy(current) && PythonTruthy(incoming) {
					setFieldValue(finalInfo, attr, incoming)
					absorbed = append(absorbed, attr)
				}
			}
		}
		for _, field := range absorbed {
			fieldSources[field] = append(fieldSources[field], name)
		}
	}

	// respect_site_avid: majority vote among sources that produced a title.
	if cfg.RespectSiteAvid {
		type weight struct {
			key   *string
			names []string
		}
		weights := []weight{}
		indexByKey := map[string]int{}
		keyOf := func(value *string) (string, *string) {
			if value == nil {
				return "\x00nil", nil
			}
			copied := *value
			return "s:" + copied, &copied
		}
		for _, source := range sources {
			data := source.Info
			if data == nil || data.Title == nil || *data.Title == "" {
				continue
			}
			var value *string
			field := "cid"
			if base != nil && base.DVDID != nil && *base.DVDID != "" {
				value = data.DVDID
				field = "dvdid"
			} else {
				value = data.CID
			}
			key, copied := keyOf(value)
			idx, seen := indexByKey[key]
			if !seen {
				idx = len(weights)
				indexByKey[key] = idx
				weights = append(weights, weight{key: copied, names: []string{source.Source}})
			} else {
				weights[idx].names = append(weights[idx].names, source.Source)
			}
			_ = field
		}
		if len(weights) > 0 {
			sort.SliceStable(weights, func(i, j int) bool {
				return len(weights[i].names) > len(weights[j].names)
			})
			finalID := weights[0].key
			field := "cid"
			if base != nil && base.DVDID != nil && *base.DVDID != "" {
				field = "dvdid"
			}
			fieldSources[field] = append([]string(nil), weights[0].names...)
			if field == "dvdid" {
				finalInfo.DVDID = finalID
			} else {
				finalInfo.CID = finalID
			}
		}
	}

	// use_javdb_cover policy.
	if javdb != nil && javdb.Cover != nil && *javdb.Cover != "" {
		javdbCover := *javdb.Cover
		if containsString(covers, javdbCover) {
			if cfg.UseJavDBCover == "fallback" || cfg.UseJavDBCover == "no" {
				filtered := covers[:0]
				for _, item := range covers {
					if item != javdbCover {
						filtered = append(filtered, item)
					}
				}
				covers = filtered
				if cfg.UseJavDBCover == "fallback" {
					covers = append(covers, javdbCover)
				}
			}
		}
	}

	finalInfo.Covers = covers
	finalInfo.BigCovers = bigCovers
	finalInfo.PreviewPics = previewPics
	finalInfo.PreviewPicGroups = previewPicGroups
	finalInfo.MarkDynamic("covers")
	finalInfo.MarkDynamic("big_covers")
	if len(covers) > 0 {
		finalInfo.Cover = StrPtr(covers[0])
	}
	if len(bigCovers) > 0 {
		finalInfo.BigCover = StrPtr(bigCovers[0])
	}

	if finalInfo.Genre == nil {
		finalInfo.Genre = []string{}
	}
	if cfg.HardSub {
		finalInfo.Genre = append(finalInfo.Genre, "内嵌字幕")
	}
	if cfg.Uncensored {
		finalInfo.Genre = append(finalInfo.Genre, "无码流出/破解")
	}

	if cfg.NormalizeActressName {
		if len(finalInfo.Actress) > 0 {
			seen := map[string]bool{}
			normalized := make([]string, 0, len(finalInfo.Actress))
			for _, name := range finalInfo.Actress {
				canonical := resolveAlias(name, cfg.ActressAliases)
				if !seen[canonical] {
					seen[canonical] = true
					normalized = append(normalized, canonical)
				}
			}
			finalInfo.Actress = normalized
		}
		if len(finalInfo.ActressPics) > 0 {
			names := make([]string, 0, len(finalInfo.ActressPics))
			for name := range finalInfo.ActressPics {
				names = append(names, name)
			}
			sort.Strings(names)
			pictures := map[string]string{}
			for _, name := range names {
				url := finalInfo.ActressPics[name]
				canonical := resolveAlias(name, cfg.ActressAliases)
				if url != "" && pictures[canonical] == "" {
					pictures[canonical] = url
				}
			}
			finalInfo.ActressPics = pictures
		}
	}

	if artwork != nil {
		required := stringSet(cfg.RequiredKeys)
		needsCover := required["cover"] && !PythonTruthy(nullableString(finalInfo.Cover))
		needsBig := required["big_cover"] && !PythonTruthy(nullableString(finalInfo.BigCover))
		if needsCover || needsBig {
			var candidate string
			for _, value := range artwork.URLs("cover") {
				candidate = value
				break
			}
			if candidate != "" {
				if !PythonTruthy(nullableString(finalInfo.Cover)) {
					finalInfo.Cover = StrPtr(candidate)
					fieldSources["cover"] = []string{"AVMOO"}
				}
				if !PythonTruthy(nullableString(finalInfo.BigCover)) {
					finalInfo.BigCover = StrPtr(candidate)
					fieldSources["big_cover"] = []string{"AVMOO"}
				}
			}
		}
		if required["preview_pics"] && !PythonTruthy(copyStringSliceAny(finalInfo.PreviewPics)) {
			stills := append([]string(nil), artwork.URLs("stills")...)
			finalInfo.PreviewPics = stills
			if len(stills) > 0 {
				fieldSources["preview_pics"] = []string{"AVMOO"}
			}
		}
	}

	missing := make([]string, 0)
	for _, key := range cfg.RequiredKeys {
		value := rawFieldValue(finalInfo, key)
		if !PythonTruthy(value) {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		labels := make([]string, 0, len(missing))
		for _, key := range missing {
			if label, ok := requiredFieldLabels[key]; ok {
				labels = append(labels, label)
			} else {
				labels = append(labels, key)
			}
		}
		return nil, errors.New("资料汇总失败：所有数据源均未取得必需字段：" +
			strings.Join(labels, "、") + "。请检查数据源及预设中的“抓取成功必需字段”")
	}
	finalInfo.FieldSources = fieldSources
	finalInfo.MarkDynamic("field_sources")
	return finalInfo, nil
}

func containsString(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func stringSet(values []string) map[string]bool {
	set := map[string]bool{}
	for _, value := range values {
		set[value] = true
	}
	return set
}
