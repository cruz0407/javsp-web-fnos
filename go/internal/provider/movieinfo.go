// Package provider owns the pure-Go crawler contracts: MovieInfo, the error
// model, explicit provider registration, selection resolution and the
// info_summary aggregation port.
//
// Parity source: vendor/JavSP/javsp/datatype.py (MovieInfo field order and JSON
// keys), vendor/JavSP/javsp/web/exceptions.py and __main__.py:info_summary.
package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// StrPtr is a convenience helper for nullable MovieInfo string fields.
func StrPtr(value string) *string { return &value }

// BoolPtr is a convenience helper for the tri-state uncensored field.
func BoolPtr(value bool) *bool { return &value }

// PreviewPicGroup mirrors preview_pic_groups entries created by info_summary.
type PreviewPicGroup struct {
	Source string   `json:"source"`
	URLs   []string `json:"urls"`
}

// MovieInfo mirrors vendor/JavSP/javsp/datatype.py MovieInfo. Nullable Python
// None values are pointers so null and "" stay distinguishable across JSON
// round-trips; score/duration remain strings exactly like Python.
//
// Dynamic keys set by __main__.py (covers, big_covers, field_sources) are
// explicit fields too. The unexported presence map preserves keys loaded from
// Python JSON even when their value is null or an empty list/map.
type MovieInfo struct {
	DVDID            *string           `json:"dvdid"`
	CID              *string           `json:"cid"`
	URL              *string           `json:"url"`
	Plot             *string           `json:"plot"`
	Cover            *string           `json:"cover"`
	BigCover         *string           `json:"big_cover"`
	Genre            []string          `json:"genre"`
	GenreID          []string          `json:"genre_id"`
	GenreNorm        []string          `json:"genre_norm"`
	Score            *string           `json:"score"`
	Title            *string           `json:"title"`
	OriTitle         *string           `json:"ori_title"`
	Magnet           []string          `json:"magnet"`
	Serial           *string           `json:"serial"`
	Actress          []string          `json:"actress"`
	ActressPics      map[string]string `json:"actress_pics"`
	Director         *string           `json:"director"`
	Duration         *string           `json:"duration"`
	Producer         *string           `json:"producer"`
	Publisher        *string           `json:"publisher"`
	Uncensored       *bool             `json:"uncensored"`
	PublishDate      *string           `json:"publish_date"`
	PreviewPics      []string          `json:"preview_pics"`
	PreviewPicGroups []PreviewPicGroup `json:"preview_pic_groups"`
	PreviewVideo     *string           `json:"preview_video"`

	// Explicit dynamic keys (not present on a raw crawler MovieInfo in Python;
	// set by info_summary and preserved here for the task record).
	Covers       []string            `json:"covers,omitempty"`
	BigCovers    []string            `json:"big_covers,omitempty"`
	FieldSources map[string][]string `json:"field_sources,omitempty"`

	dynamic map[string]bool
}

// MovieInfoFieldOrder is MovieInfo.__init__ assignment order (Python vars()).
var MovieInfoFieldOrder = []string{
	"dvdid", "cid", "url", "plot", "cover", "big_cover", "genre", "genre_id",
	"genre_norm", "score", "title", "ori_title", "magnet", "serial", "actress",
	"actress_pics", "director", "duration", "producer", "publisher", "uncensored",
	"publish_date", "preview_pics", "preview_pic_groups", "preview_video",
}

// MovieInfoDynamicKeys are the explicit runtime-created keys.
var MovieInfoDynamicKeys = []string{"covers", "big_covers", "field_sources"}

// NewMovieInfo mirrors MovieInfo(dvdid) / MovieInfo(cid=...).
func NewMovieInfo(dvdid string) *MovieInfo {
	mi := &MovieInfo{dynamic: map[string]bool{}}
	if dvdid != "" {
		mi.DVDID = StrPtr(dvdid)
	}
	return mi
}

// NewMovieInfoByCID mirrors MovieInfo(cid=...).
func NewMovieInfoByCID(cid string) *MovieInfo {
	mi := &MovieInfo{dynamic: map[string]bool{}}
	if cid != "" {
		mi.CID = StrPtr(cid)
	}
	return mi
}

// ensureDynamic lazily initializes presence tracking.
func (m *MovieInfo) ensureDynamic() {
	if m.dynamic == nil {
		m.dynamic = map[string]bool{}
	}
}

// MarkDynamic records that key is present in Python vars() (including null).
func (m *MovieInfo) MarkDynamic(key string) {
	m.ensureDynamic()
	m.dynamic[key] = true
}

// HasDynamic reports whether a dynamic key should be emitted.
func (m *MovieInfo) HasDynamic(key string) bool {
	if m == nil {
		return false
	}
	if m.dynamic != nil && m.dynamic[key] {
		return true
	}
	switch key {
	case "covers":
		return m.Covers != nil
	case "big_covers":
		return m.BigCovers != nil
	case "field_sources":
		return m.FieldSources != nil
	}
	return false
}

// GetDVDID returns "" for nil.
func (m *MovieInfo) GetDVDID() string {
	if m == nil || m.DVDID == nil {
		return ""
	}
	return *m.DVDID
}

// GetCID returns "" for nil.
func (m *MovieInfo) GetCID() string {
	if m == nil || m.CID == nil {
		return ""
	}
	return *m.CID
}

// GetTitle returns "" for nil.
func (m *MovieInfo) GetTitle() string {
	if m == nil || m.Title == nil {
		return ""
	}
	return *m.Title
}

// EffectiveID mirrors `info.dvdid or info.cid`.
func (m *MovieInfo) EffectiveID() string {
	if m == nil {
		return ""
	}
	if m.GetDVDID() != "" {
		return m.GetDVDID()
	}
	return m.GetCID()
}

// Order returns the Python vars() key order for the present fields.
func (m *MovieInfo) Order() []string {
	keys := append([]string(nil), MovieInfoFieldOrder...)
	for _, key := range MovieInfoDynamicKeys {
		if m.HasDynamic(key) {
			keys = append(keys, key)
		}
	}
	return keys
}

// ToMap converts MovieInfo to a plain map with Python JSON key names. Dynamic
// keys are included when explicitly present (or non-nil).
func (m *MovieInfo) ToMap() map[string]any {
	out := map[string]any{}
	if m == nil {
		return out
	}
	out["dvdid"] = nullableString(m.DVDID)
	out["cid"] = nullableString(m.CID)
	out["url"] = nullableString(m.URL)
	out["plot"] = nullableString(m.Plot)
	out["cover"] = nullableString(m.Cover)
	out["big_cover"] = nullableString(m.BigCover)
	out["genre"] = stringSliceAny(m.Genre)
	out["genre_id"] = stringSliceAny(m.GenreID)
	out["genre_norm"] = stringSliceAny(m.GenreNorm)
	out["score"] = nullableString(m.Score)
	out["title"] = nullableString(m.Title)
	out["ori_title"] = nullableString(m.OriTitle)
	out["magnet"] = stringSliceAny(m.Magnet)
	out["serial"] = nullableString(m.Serial)
	out["actress"] = stringSliceAny(m.Actress)
	out["actress_pics"] = stringMapAny(m.ActressPics)
	out["director"] = nullableString(m.Director)
	out["duration"] = nullableString(m.Duration)
	out["producer"] = nullableString(m.Producer)
	out["publisher"] = nullableString(m.Publisher)
	if m.Uncensored == nil {
		out["uncensored"] = nil
	} else {
		out["uncensored"] = *m.Uncensored
	}
	out["publish_date"] = nullableString(m.PublishDate)
	out["preview_pics"] = stringSliceAny(m.PreviewPics)
	if m.PreviewPicGroups == nil {
		out["preview_pic_groups"] = nil
	} else {
		groups := make([]any, 0, len(m.PreviewPicGroups))
		for _, group := range m.PreviewPicGroups {
			groups = append(groups, map[string]any{
				"source": group.Source,
				"urls":   stringSliceAny(group.URLs),
			})
		}
		out["preview_pic_groups"] = groups
	}
	out["preview_video"] = nullableString(m.PreviewVideo)
	if m.HasDynamic("covers") {
		out["covers"] = stringSliceAny(m.Covers)
	}
	if m.HasDynamic("big_covers") {
		out["big_covers"] = stringSliceAny(m.BigCovers)
	}
	if m.HasDynamic("field_sources") {
		if m.FieldSources == nil {
			out["field_sources"] = nil
		} else {
			sources := make(map[string]any, len(m.FieldSources))
			for field, values := range m.FieldSources {
				sources[field] = stringSliceAny(values)
			}
			out["field_sources"] = sources
		}
	}
	return out
}

func nullableString(value *string) any {
	if value == nil {
		return nil
	}
	return *value
}

func stringSliceAny(values []string) any {
	if values == nil {
		return nil
	}
	out := make([]any, len(values))
	for i, value := range values {
		out[i] = value
	}
	return out
}

func stringMapAny(values map[string]string) any {
	if values == nil {
		return nil
	}
	out := make(map[string]any, len(values))
	for key, value := range values {
		out[key] = value
	}
	return out
}

// FromMap loads a Python MovieInfo JSON object into a fresh Go MovieInfo. Base
// fields and the explicit dynamic keys are all restored; null vs empty is kept.
func FromMap(raw map[string]any) (*MovieInfo, error) {
	mi := &MovieInfo{dynamic: map[string]bool{}}
	for key := range raw {
		if key == "covers" || key == "big_covers" || key == "field_sources" {
			mi.MarkDynamic(key)
		}
	}
	stringField := func(key string) (*string, error) {
		value, ok := raw[key]
		if !ok || value == nil {
			return nil, nil
		}
		text, ok := value.(string)
		if !ok {
			return nil, fmt.Errorf("字段 %s 应为字符串或 null", key)
		}
		return &text, nil
	}
	var err error
	for key, target := range map[string]**string{
		"dvdid": &mi.DVDID, "cid": &mi.CID, "url": &mi.URL, "plot": &mi.Plot,
		"cover": &mi.Cover, "big_cover": &mi.BigCover, "score": &mi.Score,
		"title": &mi.Title, "ori_title": &mi.OriTitle, "serial": &mi.Serial,
		"director": &mi.Director, "duration": &mi.Duration, "producer": &mi.Producer,
		"publisher": &mi.Publisher, "publish_date": &mi.PublishDate,
		"preview_video": &mi.PreviewVideo,
	} {
		if *target, err = stringField(key); err != nil {
			return nil, err
		}
	}
	sliceField := func(key string) ([]string, error) {
		value, ok := raw[key]
		if !ok || value == nil {
			return nil, nil
		}
		if text, ok := value.(string); ok {
			// Legacy fixtures may store an empty string for an empty list; keep
			// loading tolerant (Python MovieInfo.load accepts any JSON type).
			if strings.TrimSpace(text) == "" {
				return nil, nil
			}
			return []string{text}, nil
		}
		items, ok := value.([]any)
		if !ok {
			if typed, ok := value.([]string); ok {
				return append([]string(nil), typed...), nil
			}
			return nil, fmt.Errorf("字段 %s 应为字符串数组或 null", key)
		}
		out := make([]string, 0, len(items))
		for _, item := range items {
			text, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("字段 %s 含非字符串元素", key)
			}
			out = append(out, text)
		}
		return out, nil
	}
	for key, target := range map[string]*[]string{
		"genre": &mi.Genre, "genre_id": &mi.GenreID, "genre_norm": &mi.GenreNorm,
		"magnet": &mi.Magnet, "actress": &mi.Actress, "preview_pics": &mi.PreviewPics,
		"covers": &mi.Covers, "big_covers": &mi.BigCovers,
	} {
		if *target, err = sliceField(key); err != nil {
			return nil, err
		}
	}
	if value, ok := raw["uncensored"]; ok && value != nil {
		flag, ok := value.(bool)
		if !ok {
			return nil, fmt.Errorf("字段 uncensored 应为布尔值或 null")
		}
		mi.Uncensored = &flag
	}
	if value, ok := raw["actress_pics"]; ok && value != nil {
		entries, ok := value.(map[string]any)
		if !ok {
			if typed, ok := value.(map[string]string); ok {
				mi.ActressPics = map[string]string{}
				for k, v := range typed {
					mi.ActressPics[k] = v
				}
			} else {
				return nil, fmt.Errorf("字段 actress_pics 应为对象或 null")
			}
		} else {
			mi.ActressPics = map[string]string{}
			for name, rawURL := range entries {
				text, ok := rawURL.(string)
				if !ok {
					return nil, fmt.Errorf("字段 actress_pics.%s 应为字符串", name)
				}
				mi.ActressPics[name] = text
			}
		}
	}
	if value, ok := raw["preview_pic_groups"]; ok && value != nil {
		items, ok := value.([]any)
		if !ok {
			if typed, ok := value.([]PreviewPicGroup); ok {
				mi.PreviewPicGroups = append([]PreviewPicGroup(nil), typed...)
				items = nil
			} else {
				return nil, fmt.Errorf("字段 preview_pic_groups 应为数组或 null")
			}
		}
		if items != nil {
			mi.PreviewPicGroups = make([]PreviewPicGroup, 0, len(items))
			for _, item := range items {
				entry, ok := item.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("preview_pic_groups 元素应为对象")
				}
				group := PreviewPicGroup{}
				if source, ok := entry["source"]; ok && source != nil {
					group.Source = fmt.Sprint(source)
				}
				if rawURLs, ok := entry["urls"]; ok && rawURLs != nil {
					list, ok := rawURLs.([]any)
					if !ok {
						return nil, fmt.Errorf("preview_pic_groups.urls 应为数组")
					}
					for _, rawURL := range list {
						text, ok := rawURL.(string)
						if !ok {
							return nil, fmt.Errorf("preview_pic_groups.urls 含非字符串")
						}
						group.URLs = append(group.URLs, text)
					}
				}
				mi.PreviewPicGroups = append(mi.PreviewPicGroups, group)
			}
		}
	}
	if value, ok := raw["field_sources"]; ok && value != nil {
		entries, ok := value.(map[string]any)
		if !ok {
			if typed, ok := value.(map[string][]string); ok {
				mi.FieldSources = map[string][]string{}
				for field, sources := range typed {
					mi.FieldSources[field] = append([]string(nil), sources...)
				}
			} else {
				return nil, fmt.Errorf("字段 field_sources 应为对象或 null")
			}
		} else {
			mi.FieldSources = map[string][]string{}
			for field, rawSources := range entries {
				if rawSources == nil {
					mi.FieldSources[field] = nil
					continue
				}
				list, ok := rawSources.([]any)
				if !ok {
					if typed, ok := rawSources.([]string); ok {
						mi.FieldSources[field] = append([]string(nil), typed...)
						continue
					}
					return nil, fmt.Errorf("field_sources.%s 应为字符串数组", field)
				}
				values := make([]string, 0, len(list))
				for _, item := range list {
					text, ok := item.(string)
					if !ok {
						return nil, fmt.Errorf("field_sources.%s 含非字符串", field)
					}
					values = append(values, text)
				}
				mi.FieldSources[field] = values
			}
		}
	}
	return mi, nil
}

// UnmarshalJSON lets encoding/json preserve explicit dynamic keys/null values.
func (m *MovieInfo) UnmarshalJSON(data []byte) error {
	parsed, err := FromJSON(data)
	if err != nil {
		return err
	}
	*m = *parsed
	return nil
}

// FromJSON decodes Python str(MovieInfo) JSON into MovieInfo.
func FromJSON(data []byte) (*MovieInfo, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var raw map[string]any
	if err := decoder.Decode(&raw); err != nil {
		return nil, err
	}
	return FromMap(raw)
}

// DeepCopy returns a detached copy; slices, maps and pointers are cloned.
func (m *MovieInfo) DeepCopy() *MovieInfo {
	if m == nil {
		return nil
	}
	out := *m
	out.dynamic = map[string]bool{}
	for key, present := range m.dynamic {
		out.dynamic[key] = present
	}
	copyStringPtr := func(source *string) *string {
		if source == nil {
			return nil
		}
		value := *source
		return &value
	}
	out.DVDID = copyStringPtr(m.DVDID)
	out.CID = copyStringPtr(m.CID)
	out.URL = copyStringPtr(m.URL)
	out.Plot = copyStringPtr(m.Plot)
	out.Cover = copyStringPtr(m.Cover)
	out.BigCover = copyStringPtr(m.BigCover)
	out.Score = copyStringPtr(m.Score)
	out.Title = copyStringPtr(m.Title)
	out.OriTitle = copyStringPtr(m.OriTitle)
	out.Serial = copyStringPtr(m.Serial)
	out.Director = copyStringPtr(m.Director)
	out.Duration = copyStringPtr(m.Duration)
	out.Producer = copyStringPtr(m.Producer)
	out.Publisher = copyStringPtr(m.Publisher)
	out.PublishDate = copyStringPtr(m.PublishDate)
	out.PreviewVideo = copyStringPtr(m.PreviewVideo)
	if m.Uncensored != nil {
		flag := *m.Uncensored
		out.Uncensored = &flag
	}
	copySlice := func(values []string) []string {
		if values == nil {
			return nil
		}
		return append([]string(nil), values...)
	}
	out.Genre = copySlice(m.Genre)
	out.GenreID = copySlice(m.GenreID)
	out.GenreNorm = copySlice(m.GenreNorm)
	out.Magnet = copySlice(m.Magnet)
	out.Actress = copySlice(m.Actress)
	out.PreviewPics = copySlice(m.PreviewPics)
	out.Covers = copySlice(m.Covers)
	out.BigCovers = copySlice(m.BigCovers)
	if m.ActressPics != nil {
		out.ActressPics = make(map[string]string, len(m.ActressPics))
		for k, v := range m.ActressPics {
			out.ActressPics[k] = v
		}
	}
	if m.PreviewPicGroups != nil {
		out.PreviewPicGroups = make([]PreviewPicGroup, len(m.PreviewPicGroups))
		for i, group := range m.PreviewPicGroups {
			out.PreviewPicGroups[i] = PreviewPicGroup{Source: group.Source, URLs: copySlice(group.URLs)}
		}
	}
	if m.FieldSources != nil {
		out.FieldSources = make(map[string][]string, len(m.FieldSources))
		for field, sources := range m.FieldSources {
			out.FieldSources[field] = copySlice(sources)
		}
	}
	return &out
}

// orderedJSON renders an object preserving Python's key insertion order with
// ensure_ascii=False-style output (no HTML escaping).
func orderedJSON(pairs [][2]any, indent string) ([]byte, error) {
	var buf bytes.Buffer
	if indent == "" {
		buf.WriteByte('{')
		for i, pair := range pairs {
			if i > 0 {
				buf.WriteByte(',')
			}
			key, err := marshalNoEscape(pair[0])
			if err != nil {
				return nil, err
			}
			value, err := marshalNoEscape(pair[1])
			if err != nil {
				return nil, err
			}
			buf.Write(key)
			buf.WriteByte(':')
			buf.Write(value)
		}
		buf.WriteByte('}')
		return buf.Bytes(), nil
	}
	buf.WriteString("{\n")
	for i, pair := range pairs {
		if i > 0 {
			buf.WriteString(",\n")
		}
		buf.WriteString(indent)
		key, err := marshalNoEscape(pair[0])
		if err != nil {
			return nil, err
		}
		value, err := marshalIndentedValue(pair[1], indent)
		if err != nil {
			return nil, err
		}
		buf.Write(key)
		buf.WriteString(": ")
		buf.Write(value)
	}
	buf.WriteString("\n}")
	return buf.Bytes(), nil
}

func marshalIndentedValue(value any, indent string) ([]byte, error) {
	raw, err := marshalNoEscape(value)
	if err != nil {
		return nil, err
	}
	var compacted bytes.Buffer
	if err := json.Indent(&compacted, raw, indent, "  "); err != nil {
		return nil, err
	}
	return compacted.Bytes(), nil
}

func marshalNoEscape(value any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// MarshalOrderedJSON mirrors Python str(MovieInfo) (indent=2, ensure_ascii=False)
// for the known base fields and explicit dynamic keys, preserving field order.
func (m *MovieInfo) MarshalOrderedJSON() ([]byte, error) {
	values := m.ToMap()
	pairs := make([][2]any, 0, len(MovieInfoFieldOrder)+len(MovieInfoDynamicKeys))
	for _, key := range MovieInfoFieldOrder {
		pairs = append(pairs, [2]any{key, values[key]})
	}
	for _, key := range MovieInfoDynamicKeys {
		if m.HasDynamic(key) {
			pairs = append(pairs, [2]any{key, values[key]})
		}
	}
	return orderedJSON(pairs, "  ")
}

// MarshalJSON keeps Python key order and omits absent dynamic keys.
func (m *MovieInfo) MarshalJSON() ([]byte, error) {
	raw, err := m.MarshalOrderedJSON()
	if err != nil {
		return nil, err
	}
	var compacted bytes.Buffer
	if err := json.Compact(&compacted, raw); err != nil {
		return nil, err
	}
	return compacted.Bytes(), nil
}

// SortedKeys returns ToMap keys sorted alphabetically (test helper).
func (m *MovieInfo) SortedKeys() []string {
	keys := make([]string, 0, len(m.ToMap()))
	for key := range m.ToMap() {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// PythonTruthy reports Python bool(value) semantics for aggregation.
func PythonTruthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case []string:
		return len(v) > 0
	case []any:
		return len(v) > 0
	case map[string]string:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	case []PreviewPicGroup:
		return len(v) > 0
	case int:
		return v != 0
	case int64:
		return v != 0
	case float64:
		return v != 0
	case json.Number:
		f, err := v.Float64()
		return err != nil || f != 0
	default:
		return strings.TrimSpace(fmt.Sprint(value)) != ""
	}
}
