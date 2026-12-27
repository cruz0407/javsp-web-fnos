package tasks

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// Decision is the explainable incremental classification result (JSON map
// compatible with Python incremental.Inspector.classify).
type Decision map[string]any

// Labels mirrors incremental.LABELS (frontend-visible Chinese labels).
var Labels = map[string]string{
	"new": "新影片", "copy": "补简介", "complete": "已完成", "repair": "待补全",
	"preview": "补预览", "actors": "补演员", "review": "待检查", "deferred": "暂缓处理",
}

// GapLabels mirrors incremental.GAP_LABELS.
var GapLabels = map[string]string{"poster": "海报", "fanart": "横图", "stills": "剧照"}

// DecisionState returns decision["state"].
func DecisionState(d Decision) string {
	if d == nil {
		return ""
	}
	if s, ok := d["state"].(string); ok {
		return s
	}
	return rawString(map[string]any(d), "state")
}

// DecisionReason returns decision["reason"].
func DecisionReason(d Decision) string {
	if d == nil {
		return ""
	}
	if s, ok := d["reason"].(string); ok {
		return s
	}
	return rawString(map[string]any(d), "reason")
}

// DecisionLabel returns decision["label"].
func DecisionLabel(d Decision) string {
	if d == nil {
		return ""
	}
	if s, ok := d["label"].(string); ok {
		return s
	}
	return rawString(map[string]any(d), "label")
}

var (
	identityRe   = regexp.MustCompile(`(?i)(?:FC2[-_ ]*(?:PPV[-_ ]*)?\d{5,}|(?:\d{1,4})?[a-z]{2,12}[-_]\d{2,8}|\d{6}[-_]\d{2,4})`)
	identityFull = regexp.MustCompile(`(?i)^(?:\d{1,4})?[a-z]{2,12}\d{2,8}$`)
	partRe       = regexp.MustCompile(`(?i)(?:[-_ .]+(?:cd|part|pt|p)?\s*|(?:cd|part|pt|p)\s*)(\d{1,3})(?:(?:[-_ .]+)(?:\d{3,4}p|\d{1,2}k))?$`)
	moviePartRe  = regexp.MustCompile(`(?i)[ ._-]+(?:cd|part|pt|p)[ ._-]*\d+$`)
	fullCodeRe   = regexp.MustCompile(`(?i)((?:\d{1,4})?[A-Z]{2,12})[-_ ]?(\d{2,8})`)
)

// Identity mirrors incremental.identity.
func Identity(value string) string {
	value = fmt.Sprint(value)
	if match := identityRe.FindString(value); match != "" {
		compact := nonAlnumCasefold(match)
		compact = strings.ReplaceAll(compact, "fc2ppv", "fc2")
		return stripMakerPrefix(compact)
	}
	if identityFull.MatchString(strings.TrimSpace(value)) {
		compact := Casefold(strings.TrimSpace(value))
		return stripMakerPrefix(compact)
	}
	return ""
}

// stripMakerPrefix mirrors re.sub(r'^\d{1,4}(?=[a-z]{2})',”,value).
func stripMakerPrefix(s string) string {
	digits := 0
	for digits < len(s) && digits < 4 && s[digits] >= '0' && s[digits] <= '9' {
		digits++
	}
	if digits > 0 && digits+1 < len(s) && s[digits] >= 'a' && s[digits] <= 'z' && s[digits+1] >= 'a' && s[digits+1] <= 'z' {
		return s[digits:]
	}
	return s
}

func nonAlnumCasefold(s string) string {
	var b strings.Builder
	for _, r := range Casefold(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// MovieFileKey mirrors scrape_status.movie_file_key.
func MovieFileKey(filePath string) string {
	stem := strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
	stem = moviePartRe.ReplaceAllString(stem, "")
	return Casefold(stem)
}

// InternalMediaPath mirrors scrape_status.internal_media_path.
func InternalMediaPath(p string) bool {
	normalized := strings.ReplaceAll(p, "\\", "/")
	for _, part := range strings.Split(normalized, "/") {
		if strings.HasPrefix(part, ".javsp-txn-") || strings.HasPrefix(part, ".javsp-backup-") {
			return true
		}
	}
	return false
}

// PartNumber mirrors multipart.part_number's conservative lexical check.
func PartNumber(filePath string) (int, bool) {
	stem := strings.TrimSuffix(filepath.Base(filePath), filepath.Ext(filePath))
	match := partRe.FindStringSubmatchIndex(stem)
	if match == nil {
		return 0, false
	}
	baseStem := stem[:match[0]]
	baseIdentity := Identity(baseStem)
	pathIdentity := Identity(stem)
	if pathIdentity != "" && baseIdentity != pathIdentity {
		return 0, false
	}
	raw := stem[match[2]:match[3]]
	value, err := strconv.Atoi(raw)
	if err != nil {
		return 0, false
	}
	return value, true
}

// ValidateImage mirrors incremental.valid_image: non-empty and decodable image.
func ValidateImage(p string) bool {
	info, err := statPath(p)
	if err != nil || info.IsDir() || info.Size() == 0 {
		return false
	}
	return validateImageOpen(p, nil)
}

// validateImageOpen decodes p. Callers that already hold a non-empty stat for
// p (listing cache, imageOk) skip the duplicate stat probe.
func validateImageOpen(p string, beforeRead func(*os.File)) bool {
	f, err := openPath(p)
	if err != nil {
		return false
	}
	defer f.Close()
	if beforeRead != nil {
		beforeRead(f)
	}
	ext := strings.ToLower(filepath.Ext(p))
	if ext == ".webp" {
		header := make([]byte, 12)
		if _, err := f.Read(header); err != nil {
			return false
		}
		return len(header) >= 12 && string(header[:4]) == "RIFF" && string(header[8:12]) == "WEBP"
	}
	config, _, err := image.DecodeConfig(f)
	if err != nil {
		return false
	}
	if config.Width <= 0 || config.Height <= 0 {
		return false
	}
	if int64(config.Width)*int64(config.Height) > 178956970 {
		return false
	}
	return true
}

// NFO metadata parsing.

type nfoMovie struct {
	XMLName xml.Name `xml:"movie"`
	Title   string   `xml:"title"`
	Num     string   `xml:"num"`
	Unique  []struct {
		Type  string `xml:"type,attr"`
		Value string `xml:",chardata"`
	} `xml:"uniqueid"`
	Set []struct {
		Name  string `xml:"name"`
		Value string `xml:",chardata"`
	} `xml:"set"`
	Plot    string `xml:"plot"`
	Outline string `xml:"outline"`
	Actors  []struct {
		Name string `xml:"name"`
	} `xml:"actor"`
	Studio    string `xml:"studio"`
	Premiered string `xml:"premiered"`
}

type nfoMeta struct {
	Title     string
	Number    string
	Identity  string
	Plot      string
	Series    string
	Actors    []string
	Studio    string
	Premiered string
}

func decodeTextBytes(raw []byte) string {
	if len(raw) >= 2 && ((raw[0] == 0xFF && raw[1] == 0xFE) || (raw[0] == 0xFE && raw[1] == 0xFF)) {
		var u16 []uint16
		if raw[0] == 0xFF {
			for i := 2; i+1 < len(raw); i += 2 {
				u16 = append(u16, uint16(raw[i])|uint16(raw[i+1])<<8)
			}
		} else {
			for i := 2; i+1 < len(raw); i += 2 {
				u16 = append(u16, uint16(raw[i])<<8|uint16(raw[i+1]))
			}
		}
		return string(utf16.Decode(u16))
	}
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		raw = raw[3:]
	}
	return string(raw)
}

func parseNFO(p string) (*nfoMeta, error) {
	info, err := statPath(p)
	if err != nil {
		return nil, errors.New("NFO 文件不存在")
	}
	return parseNFOSized(p, info.Size())
}

// parseNFOSized parses an NFO whose size is already known (directory listing
// stat cache), avoiding a second stat probe on the same file.
func parseNFOSized(p string, size int64) (*nfoMeta, error) {
	if size > 2*1024*1024 {
		return nil, errors.New("NFO 超过 2MiB，未自动处理")
	}
	raw, err := readFileBytes(p)
	if err != nil {
		return nil, err
	}
	text := decodeTextBytes(raw)
	upper := strings.ToUpper(text)
	if strings.Contains(upper, "<!DOCTYPE") || strings.Contains(upper, "<!ENTITY") {
		return nil, errors.New("NFO 含 DTD/实体声明，未自动处理")
	}
	var movie nfoMovie
	decoder := xml.NewDecoder(bytes.NewReader([]byte(text)))
	decoder.CharsetReader = func(charset string, input io.Reader) (io.Reader, error) { return input, nil }
	if err := decoder.Decode(&movie); err != nil {
		return nil, err
	}
	if movie.XMLName.Local != "movie" {
		return nil, errors.New("NFO 不是 movie 资料")
	}
	title := strings.TrimSpace(movie.Title)
	number := ""
	for _, unique := range movie.Unique {
		kind := Casefold(strings.TrimSpace(unique.Type))
		if kind == "num" || kind == "cid" {
			if value := strings.TrimSpace(unique.Value); value != "" {
				number = value
				break
			}
		}
	}
	if number == "" {
		number = strings.TrimSpace(movie.Num)
	}
	if title == "" && number == "" {
		return nil, errors.New("NFO 缺少标题和影片标识")
	}
	series := ""
	for _, set := range movie.Set {
		if value := strings.TrimSpace(set.Name); value != "" {
			series = value
			break
		}
	}
	if series == "" && len(movie.Set) > 0 {
		series = strings.TrimSpace(movie.Set[0].Value)
	}
	plot := strings.TrimSpace(movie.Plot)
	if plot == "" {
		plot = strings.TrimSpace(movie.Outline)
	}
	identityValue := Identity(number)
	if identityValue == "" {
		identityValue = Identity(title)
	}
	actors := make([]string, 0)
	for _, actor := range movie.Actors {
		if name := strings.TrimSpace(actor.Name); name != "" {
			actors = append(actors, name)
		}
	}
	return &nfoMeta{
		Title: title, Number: number, Identity: identityValue, Plot: plot, Series: series,
		Actors: actors, Studio: strings.TrimSpace(movie.Studio), Premiered: strings.TrimSpace(movie.Premiered),
	}, nil
}

// InspectorConfig configures an incremental Inspector.
type InspectorConfig struct {
	Config              map[string]any
	ExcludeActive       bool
	StabilitySeconds    int
	NoStabilityWait     bool
	Media               *MediaIndex
	Tasks               *TaskStore
	MediaRecords        map[string]map[string]any
	LegacyRecords       map[string]map[string]any
	CandidateRecords    map[CandidateKey][]map[string]any
	CandidateIdentities map[string]bool
	Discovered          map[string]map[string]any
	BatchIndex          bool
	FileStates          map[string]FileState
	BatchValidations    bool
	ActivePaths         map[string]bool
	StatCache           map[string]*FileStat
	Now                 func() time.Time
}

// FileStat is a cached stat result.
type FileStat struct {
	Size    int64
	MtimeNS int64
	CtimeNS int64
}

type listingRecord struct {
	folder  string
	name    string
	size    int64
	mtimeNS int64
	ctimeNS int64
	suffix  string
}

// Inspector mirrors incremental.Inspector.
type Inspector struct {
	config              map[string]any
	includeActive       bool
	stabilitySeconds    int
	media               *MediaIndex
	tasks               *TaskStore
	mediaRecords        map[string]map[string]any
	legacyRecords       map[string]map[string]any
	candidateRecords    map[CandidateKey][]map[string]any
	candidateIdentities map[string]bool
	discovered          map[string]map[string]any
	batchIndex          bool
	beforeImageRead     func(*os.File)
	batchValidations    bool
	activePaths         map[string]bool
	activeLoaded        bool
	now                 func() time.Time

	mu                 sync.Mutex
	listings           map[string][]string
	listingRecords     map[string][]listingRecord
	nfos               map[string]*nfoMeta
	imageCache         map[string]bool
	sharedFolders      map[string]bool
	stats              map[string]*FileStat
	writableCache      map[string]bool
	galleries          map[string][]string
	stills             map[string]int
	fileStates         map[string]FileState
	pendingValidations map[string]FileState
	validatedFolders   map[string]bool
	pendingIndex       map[string]map[string]any
}

// NewInspector builds an Inspector; Python defaults include active=include
// and stability_seconds=15.
func NewInspector(cfg InspectorConfig) *Inspector {
	stability := cfg.StabilitySeconds
	if stability == 0 && !cfg.NoStabilityWait {
		stability = DefaultStableS
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	inspector := &Inspector{
		config:              cfg.Config,
		includeActive:       !cfg.ExcludeActive,
		stabilitySeconds:    stability,
		media:               cfg.Media,
		tasks:               cfg.Tasks,
		mediaRecords:        cfg.MediaRecords,
		legacyRecords:       cfg.LegacyRecords,
		candidateRecords:    cfg.CandidateRecords,
		candidateIdentities: cfg.CandidateIdentities,
		discovered:          cfg.Discovered,
		batchIndex:          cfg.BatchIndex,
		batchValidations:    cfg.BatchValidations,
		activePaths:         cfg.ActivePaths,
		activeLoaded:        cfg.ActivePaths != nil,
		now:                 now,
		listings:            map[string][]string{},
		listingRecords:      map[string][]listingRecord{},
		nfos:                map[string]*nfoMeta{},
		imageCache:          map[string]bool{},
		sharedFolders:       map[string]bool{},
		stats:               map[string]*FileStat{},
		writableCache:       map[string]bool{},
		galleries:           map[string][]string{},
		stills:              map[string]int{},
		fileStates:          map[string]FileState{},
		pendingValidations:  map[string]FileState{},
		validatedFolders:    map[string]bool{},
		pendingIndex:        map[string]map[string]any{},
	}
	for k, v := range cfg.StatCache {
		inspector.stats[k] = v
	}
	for k, v := range cfg.FileStates {
		inspector.fileStates[k] = v
	}
	return inspector
}

func (i *Inspector) listing(folder string) ([]string, []listingRecord, error) {
	i.mu.Lock()
	if paths, ok := i.listings[folder]; ok {
		records := i.listingRecords[folder]
		i.mu.Unlock()
		return append([]string(nil), paths...), append([]listingRecord(nil), records...), nil
	}
	i.mu.Unlock()
	entries, err := readDirPath(folder)
	if err != nil {
		return nil, nil, err
	}
	paths := make([]string, 0, len(entries))
	records := make([]listingRecord, 0, len(entries))
	localStats := make(map[string]*FileStat, len(entries))
	for _, entry := range entries {
		// entry.IsDir() comes from the dirent type, no stat involved.
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		full := filepath.Join(folder, name)
		suffix := strings.ToLower(filepath.Ext(name))
		if !SignatureSuffixes[suffix] {
			// Metadata is only ever read for signature suffixes (videos, NFOs,
			// images); other files skip the lstat (subs, txt, nfo backups).
			paths = append(paths, full)
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil {
			continue
		}
		record := listingRecord{
			folder: folder, name: name, size: info.Size(),
			mtimeNS: info.ModTime().UnixNano(), ctimeNS: fileCtimeNs(info), suffix: suffix,
		}
		paths = append(paths, full)
		records = append(records, record)
		localStats[full] = &FileStat{Size: record.size, MtimeNS: record.mtimeNS, CtimeNS: record.ctimeNS}
	}
	i.mu.Lock()
	if cached, ok := i.listings[folder]; ok {
		recordsCached := i.listingRecords[folder]
		i.mu.Unlock()
		return append([]string(nil), cached...), append([]listingRecord(nil), recordsCached...), nil
	}
	i.listings[folder] = paths
	i.listingRecords[folder] = records
	for key, value := range localStats {
		if _, exists := i.stats[key]; !exists {
			i.stats[key] = value
		}
	}
	i.mu.Unlock()
	return append([]string(nil), paths...), append([]listingRecord(nil), records...), nil
}

func (i *Inspector) entries(folder string) []string {
	paths, _, err := i.listing(folder)
	if err != nil {
		return nil
	}
	return paths
}

func (i *Inspector) directorySignature(folder string) ([]any, error) {
	entries := make([]any, 0)
	for _, directory := range []string{folder, filepath.Join(folder, "extrafanart")} {
		_, records, err := i.listing(directory)
		if err != nil {
			if os.IsNotExist(err) && directory != folder {
				continue
			}
			return nil, err
		}
		for _, record := range records {
			if !SignatureSuffixes[record.suffix] {
				continue
			}
			entries = append(entries, []any{record.folder, record.name, record.size, record.mtimeNS, record.ctimeNS})
		}
	}
	sort.Slice(entries, func(a, b int) bool {
		return compareSigEntries(entries[a].([]any), entries[b].([]any)) < 0
	})
	return entries, nil
}

func compareSigEntries(a, b []any) int {
	for idx := 0; idx < len(a) && idx < len(b); idx++ {
		as := fmt.Sprint(a[idx])
		bs := fmt.Sprint(b[idx])
		if as != bs {
			if as < bs {
				return -1
			}
			return 1
		}
	}
	if len(a) < len(b) {
		return -1
	}
	if len(a) > len(b) {
		return 1
	}
	return 0
}

func (i *Inspector) stat(p string) *FileStat {
	i.mu.Lock()
	if value, ok := i.stats[p]; ok {
		i.mu.Unlock()
		if value == nil {
			return nil
		}
		copyValue := *value
		return &copyValue
	}
	i.mu.Unlock()
	info, err := statPath(p)
	var value *FileStat
	if err == nil && !info.IsDir() {
		value = &FileStat{Size: info.Size(), MtimeNS: info.ModTime().UnixNano(), CtimeNS: fileCtimeNs(info)}
	}
	i.mu.Lock()
	i.stats[p] = value
	i.mu.Unlock()
	if value == nil {
		return nil
	}
	copyValue := *value
	return &copyValue
}

func (i *Inspector) recordFor(video string) map[string]any {
	key := PathKey(video)
	if i.mediaRecords != nil {
		return i.mediaRecords[key]
	}
	if i.media == nil {
		return nil
	}
	record, err := i.media.Lookup(context.Background(), video)
	if err != nil {
		return nil
	}
	return record
}

func (i *Inspector) legacyFor(video string) map[string]any {
	key := PathKey(video)
	if i.legacyRecords != nil {
		return i.legacyRecords[key]
	}
	if i.media == nil {
		return nil
	}
	items, err := i.media.LegacyEvidenceFor(context.Background(), []string{video})
	if err != nil {
		return nil
	}
	if item := items[key]; item != nil {
		return MapValue(item["artwork"])
	}
	return nil
}

func (i *Inspector) candidatesFor(size int64, identityValue string) []map[string]any {
	key := CandidateKey{Size: size, Identity: identityValue}
	if i.candidateRecords != nil && i.candidateIdentities[identityValue] {
		return i.candidateRecords[key]
	}
	if i.media == nil {
		return nil
	}
	items, err := i.media.Candidates(context.Background(), size, identityValue)
	if err != nil {
		return nil
	}
	return items
}

func (i *Inspector) nfoFor(video string) string {
	entries := i.entries(filepath.Dir(video))
	nfos := make([]string, 0)
	for _, entry := range entries {
		if strings.ToLower(filepath.Ext(entry)) == ".nfo" {
			nfos = append(nfos, entry)
		}
	}
	stem := strings.TrimSuffix(filepath.Base(video), filepath.Ext(video))
	for _, nfo := range nfos {
		nfoStem := strings.TrimSuffix(filepath.Base(nfo), filepath.Ext(nfo))
		if strings.EqualFold(nfoStem, stem) {
			return nfo
		}
	}
	videos := make([]string, 0)
	for _, entry := range entries {
		if VideoExtensions[strings.ToLower(filepath.Ext(entry))] {
			videos = append(videos, entry)
		}
	}
	keys := map[string]bool{}
	for _, other := range videos {
		keys[MovieFileKey(other)] = true
	}
	if len(keys) != 1 || !keys[MovieFileKey(video)] {
		return ""
	}
	for _, nfo := range nfos {
		if strings.ToLower(filepath.Base(nfo)) == "movie.nfo" {
			return nfo
		}
	}
	if len(nfos) == 1 {
		return nfos[0]
	}
	return ""
}

func (i *Inspector) metadata(nfoPath string) (*nfoMeta, error) {
	return i.metadataWithSize(nfoPath, -1)
}

// metadataWithSize parses/caches an NFO; size >= 0 is a known stat size from
// the directory listing cache (skips the NFO stat probe).
func (i *Inspector) metadataWithSize(nfoPath string, size int64) (*nfoMeta, error) {
	i.mu.Lock()
	if cached, ok := i.nfos[nfoPath]; ok {
		i.mu.Unlock()
		return cached, nil
	}
	i.mu.Unlock()
	var meta *nfoMeta
	var err error
	if size >= 0 {
		meta, err = parseNFOSized(nfoPath, size)
	} else {
		meta, err = parseNFO(nfoPath)
	}
	if err != nil {
		return nil, err
	}
	i.mu.Lock()
	if existing, ok := i.nfos[nfoPath]; ok {
		i.mu.Unlock()
		return existing, nil
	}
	i.nfos[nfoPath] = meta
	i.mu.Unlock()
	return meta, nil
}

func (i *Inspector) loadValidations(folder string) {
	i.mu.Lock()
	if i.validatedFolders[folder] {
		i.mu.Unlock()
		return
	}
	i.mu.Unlock()
	if i.media == nil {
		i.mu.Lock()
		i.validatedFolders[folder] = true
		i.mu.Unlock()
		return
	}
	entries := i.entries(folder)
	images := make([]string, 0)
	for _, entry := range entries {
		if ImageExtensions[strings.ToLower(filepath.Ext(entry))] {
			images = append(images, entry)
		}
	}
	states := map[string]FileState{}
	if len(images) > 0 {
		if loaded, err := i.media.Validations(context.Background(), images); err == nil {
			states = loaded
		}
	}
	i.mu.Lock()
	i.validatedFolders[folder] = true
	for key, state := range states {
		if _, exists := i.fileStates[key]; !exists {
			i.fileStates[key] = state
		}
	}
	i.mu.Unlock()
}

func (i *Inspector) imageOk(p string) bool {
	i.mu.Lock()
	if value, ok := i.imageCache[p]; ok {
		i.mu.Unlock()
		return value
	}
	i.mu.Unlock()
	stat := i.stat(p)
	value := false
	if stat != nil && stat.Size != 0 {
		i.loadValidations(filepath.Dir(p))
		key := PathKey(p)
		i.mu.Lock()
		known, hasKnown := i.fileStates[key]
		i.mu.Unlock()
		if hasKnown && known.Size == stat.Size && known.MtimeNS == stat.MtimeNS && known.CtimeNS == stat.CtimeNS {
			value = known.OK
		} else {
			value = validateImageOpen(p, i.beforeImageRead)
			state := FileState{Size: stat.Size, MtimeNS: stat.MtimeNS, CtimeNS: stat.CtimeNS, OK: value}
			i.mu.Lock()
			i.fileStates[key] = state
			if i.batchValidations {
				i.pendingValidations[key] = state
			}
			i.mu.Unlock()
		}
	}
	i.mu.Lock()
	if existing, ok := i.imageCache[p]; ok {
		i.mu.Unlock()
		return existing
	}
	i.imageCache[p] = value
	i.mu.Unlock()
	return value
}

func (i *Inspector) isWritable(folder string) bool {
	i.mu.Lock()
	if value, ok := i.writableCache[folder]; ok {
		i.mu.Unlock()
		return value
	}
	i.mu.Unlock()
	// A successful listing already proves the folder exists and is a directory
	// (Classify lists it anyway), so unix can probe W_OK without a stat.
	knownDir := false
	if _, _, err := i.listing(folder); err == nil {
		knownDir = true
	}
	value := dirWritable(folder, knownDir)
	i.mu.Lock()
	i.writableCache[folder] = value
	i.mu.Unlock()
	return value
}

func (i *Inspector) sharedFolder(folder string) bool {
	i.mu.Lock()
	if value, ok := i.sharedFolders[folder]; ok {
		i.mu.Unlock()
		return value
	}
	i.mu.Unlock()
	entries := i.entries(folder)
	keys := map[string]bool{}
	for _, entry := range entries {
		if VideoExtensions[strings.ToLower(filepath.Ext(entry))] {
			keys[MovieFileKey(entry)] = true
		}
	}
	value := len(keys) > 1
	i.mu.Lock()
	i.sharedFolders[folder] = value
	i.mu.Unlock()
	return value
}

func (i *Inspector) gallery(folder string) []string {
	i.mu.Lock()
	if cached, ok := i.galleries[folder]; ok {
		i.mu.Unlock()
		return cached
	}
	i.mu.Unlock()
	entries := i.entries(filepath.Join(folder, "extrafanart"))
	images := make([]string, 0, len(entries))
	for _, entry := range entries {
		if ImageExtensions[strings.ToLower(filepath.Ext(entry))] {
			images = append(images, entry)
		}
	}
	sort.Slice(images, func(a, b int) bool {
		an := strings.ToLower(filepath.Base(images[a]))
		bn := strings.ToLower(filepath.Base(images[b]))
		if an != bn {
			return an < bn
		}
		return images[a] < images[b]
	})
	i.mu.Lock()
	i.galleries[folder] = images
	i.mu.Unlock()
	return images
}

func (i *Inspector) stillCount(folder string) int {
	i.mu.Lock()
	if cached, ok := i.stills[folder]; ok {
		i.mu.Unlock()
		return cached
	}
	i.mu.Unlock()
	count := 0
	for _, p := range i.gallery(folder) {
		if i.imageOk(p) {
			count++
		}
	}
	i.mu.Lock()
	i.stills[folder] = count
	i.mu.Unlock()
	return count
}

func extraFanartsEnabled(config map[string]any) bool {
	if config == nil {
		return true
	}
	summarizer := MapValue(config["summarizer"])
	if summarizer == nil {
		return true
	}
	extra := MapValue(summarizer["extra_fanarts"])
	if extra == nil {
		return true
	}
	if value, ok := extra["enabled"]; ok && value != nil {
		return ToBool(value)
	}
	return true
}

type previewGapResult struct {
	Path     string
	Missing  bool
	Shared   bool
	ReadOnly bool
	Reason   string
}

func (i *Inspector) previewGap(video string, shared *bool, writable *bool, present *bool) previewGapResult {
	folder := filepath.Dir(video)
	var isShared bool
	if shared != nil {
		isShared = *shared
	} else {
		isShared = i.sharedFolder(folder)
	}
	var canWrite bool
	if writable != nil {
		canWrite = *writable
	} else {
		canWrite = i.isWritable(folder)
	}
	target := filepath.Join(folder, "preview.jpg")
	var hasPresent bool
	if present != nil {
		hasPresent = *present
	} else {
		hasPresent = false
		if !isShared {
			if st := i.stat(target); st != nil && st.Size != 0 {
				hasPresent = validateImageOpen(target, i.beforeImageRead)
			}
		}
	}
	hasPresent = hasPresent && !isShared
	reason := ""
	switch {
	case hasPresent:
		reason = ""
	case isShared:
		reason = "同目录多片，preview.jpg 不能共用，预览图按任务生成到本地缓存"
	case !canWrite:
		reason = "目录只读，预览图生成到本地缓存"
	default:
		reason = "缺少 preview.jpg"
	}
	return previewGapResult{Path: target, Missing: !hasPresent, Shared: isShared, ReadOnly: !canWrite, Reason: reason}
}

func (i *Inspector) loadActivePaths(ctx context.Context) {
	// Serialised with i.mu so concurrent Classify calls cannot race on
	// activePaths/activeLoaded (the write is once-only, before any reader).
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.activeLoaded {
		return
	}
	i.activePaths = map[string]bool{}
	if i.tasks != nil {
		records, err := i.tasks.ActiveRecords(ctx, nil)
		if err == nil {
			for _, record := range records {
				if rawString(record, "task_type") == "scan" {
					continue
				}
				paths := make([]string, 0)
				if organizer := MapValue(record["file_organizer"]); organizer != nil {
					paths = ToStrings(organizer["organized_files"])
				}
				if len(paths) == 0 {
					paths = ToStrings(record["input_files"])
				}
				if len(paths) == 0 && rawString(record, "input_directory") != "" {
					paths = []string{rawString(record, "input_directory")}
				}
				for _, p := range paths {
					if p != "" {
						i.activePaths[PathKey(p)] = true
					}
				}
			}
		}
	}
	i.activeLoaded = true
}

// Classify mirrors incremental.Inspector.classify.
func (i *Inspector) Classify(ctx context.Context, videoPath string, learn bool) Decision {
	result := Decision{
		"path": videoPath, "name": filepath.Base(videoPath), "state": "new",
		"reason": "没有对应 NFO 或可靠的完整资料", "metadata_valid": false, "nfo": "",
		"missing": []string{}, "missing_kinds": []string{}, "readonly": false, "preview_missing": false,
	}
	finish := func(state, reason string) Decision {
		result["state"] = state
		result["label"] = Labels[state]
		result["reason"] = reason
		result["scraped"] = ToBool(result["metadata_valid"])
		return result
	}
	video := videoPath
	folder := filepath.Dir(video)
	stat := i.stat(video)
	if stat == nil {
		return finish("review", "检查失败，未自动覆盖：视频文件不存在")
	}
	if i.includeActive {
		i.loadActivePaths(ctx)
		if i.activePaths[PathKey(video)] {
			return finish("deferred", "影片正在排队、处理或补图，暂不重复操作")
		}
	}
	if stat.Size == 0 {
		return finish("deferred", "视频为空，可能仍在下载")
	}
	if i.now().UnixNano()-stat.MtimeNS < int64(i.stabilitySeconds)*1_000_000_000 {
		return finish("deferred", "视频在最近 15 秒内有写入，等待稳定后再处理")
	}
	readonly := !i.isWritable(folder)
	shared := i.sharedFolder(folder)
	present := false
	if !shared {
		target := filepath.Join(folder, "preview.jpg")
		if st := i.stat(target); st != nil && st.Size != 0 {
			present = validateImageOpen(target, i.beforeImageRead)
		}
	}
	preview := i.previewGap(video, &shared, boolPtr(!readonly), &present)
	result["readonly"] = readonly
	result["preview_path"] = preview.Path
	result["preview_missing"] = preview.Missing
	result["preview_reason"] = preview.Reason
	result["preview_shared"] = preview.Shared
	nfo := i.nfoFor(video)
	if nfo == "" {
		entries := i.entries(folder)
		otherStems := map[string]bool{}
		for _, entry := range entries {
			if entry != video && VideoExtensions[strings.ToLower(filepath.Ext(entry))] {
				otherStems[strings.ToLower(strings.TrimSuffix(filepath.Base(entry), filepath.Ext(entry)))] = true
			}
		}
		for _, entry := range entries {
			if strings.ToLower(filepath.Ext(entry)) != ".nfo" {
				continue
			}
			stem := strings.ToLower(strings.TrimSuffix(filepath.Base(entry), filepath.Ext(entry)))
			if !otherStems[stem] {
				return finish("review", "目录内 NFO 无法唯一对应此视频，请检查影片与资料匹配")
			}
		}
		result["availability"] = map[string]any{"nfo": false, "preview": !preview.Missing}
		if readonly {
			return finish("review", "目录只读，无法写入缺失的 NFO；请解除只读后重试")
		}
		if record := i.recordFor(video); record != nil {
			return finish("new", "已刮削影片缺少 NFO，准备重新刮削")
		}
		return finish("new", "没有对应 NFO，准备获取影片资料")
	}
	result["nfo"] = nfo
	nfoSize := int64(-1)
	if st := i.stat(nfo); st != nil {
		nfoSize = st.Size
	}
	meta, err := i.metadataWithSize(nfo, nfoSize)
	if err != nil {
		return finish("review", "检查失败，未自动覆盖："+err.Error())
	}
	expected := Identity(strings.TrimSuffix(filepath.Base(video), filepath.Ext(video)))
	if expected != "" && meta.Identity != "" && expected != meta.Identity {
		return finish("review", "NFO 影片标识与视频文件名冲突")
	}
	identityValue := meta.Identity
	if identityValue == "" {
		identityValue = expected
	}
	result["metadata_valid"] = true
	result["identity"] = identityValue
	result["nfo_title"] = meta.Title
	result["nfo_number"] = meta.Number
	result["nfo_plot"] = meta.Plot
	if meta.Title == "" {
		result["metadata_valid"] = false
		result["availability"] = map[string]any{"nfo": true, "title": false, "plot": meta.Plot != "", "preview": !preview.Missing}
		if readonly {
			return finish("review", "目录只读，无法补写 NFO 缺失的标题；请解除只读后重试")
		}
		return finish("new", "NFO 缺少标题，准备重新刮削补齐")
	}
	// The NFO's actor list is what the smart plan checks for the #215 actor
	// gap: an otherwise complete film whose NFO carries no <actor> tag is
	// eligible for an actor-only backfill child (never a full rescrape).
	actors := make([]any, 0, len(meta.Actors))
	for _, name := range meta.Actors {
		actors = append(actors, name)
	}
	result["nfo_actors"] = actors
	result["actors_missing"] = len(meta.Actors) == 0
	record := i.recordFor(video)
	var sample string
	if record != nil {
		recSize, _ := toInt64(record["size"])
		recMtime, _ := toInt64(record["mtime_ns"])
		if recSize != stat.Size || recMtime != stat.MtimeNS {
			fp, fpErr := Fingerprint(video)
			if fpErr != nil {
				return finish("review", "检查失败，未自动覆盖："+fpErr.Error())
			}
			sample = fp
			if recSize != stat.Size || rawString(record, "fingerprint") != sample {
				return finish("review", "视频与处理索引不同，可能已替换版本；不自动套用旧资料")
			}
		}
	}
	if record == nil && identityValue != "" {
		candidates := i.candidatesFor(stat.Size, identityValue)
		if len(candidates) > 0 {
			fp, fpErr := Fingerprint(video)
			if fpErr != nil {
				return finish("review", "检查失败，未自动覆盖："+fpErr.Error())
			}
			sample = fp
			for _, candidate := range candidates {
				if rawString(candidate, "fingerprint") != sample {
					continue
				}
				if PathKey(filepath.Dir(rawString(candidate, "path"))) == PathKey(folder) {
					record = candidate
				} else {
					cloned := map[string]any{}
					for k, v := range candidate {
						cloned[k] = v
					}
					cloned["artwork"] = map[string]any{}
					record = cloned
				}
				result["fingerprint_hint"] = "抽样指纹匹配，已另外校验当前 NFO；不代表精确查重"
				break
			}
		}
	}
	if record == nil {
		if legacyArtwork := i.legacyFor(video); legacyArtwork != nil {
			record = map[string]any{"artwork": legacyArtwork}
		}
	}
	artwork := map[string]any{}
	if record != nil {
		if existing := MapValue(record["artwork"]); existing != nil {
			artwork = existing
		}
	}
	required := make([]string, 0)
	kinds := make([]string, 0)
	fanartFile := rawString(artwork, "fanart_file")
	posterFile := rawString(artwork, "poster_file")
	if fanartFile != "" && posterFile != "" {
		for _, pair := range [][2]string{{"fanart_file", fanartFile}, {"poster_file", posterFile}} {
			target := pair[1]
			targetAbs, _ := filepath.Abs(target)
			videoDirAbs, _ := filepath.Abs(folder)
			if filepath.Dir(targetAbs) != videoDirAbs {
				return finish("review", "历史图片目标不在影片目录内，需人工确认")
			}
			required = append(required, target)
			if pair[0] == "fanart_file" {
				kinds = append(kinds, "fanart")
			} else {
				kinds = append(kinds, "poster")
			}
		}
		if extraFanartsEnabled(i.config) {
			gallery := filepath.Join(folder, "extrafanart")
			hasStills := i.stillCount(folder) > 0
			if !hasStills {
				previewPics := ToStrings(artwork["preview_pics"])
				for index := range previewPics {
					required = append(required, filepath.Join(gallery, fmt.Sprintf("%d.png", index)))
					kinds = append(kinds, "stills")
				}
			}
		}
	} else {
		movieKeys := map[string]bool{}
		for _, entry := range i.entries(folder) {
			if VideoExtensions[strings.ToLower(filepath.Ext(entry))] {
				movieKeys[MovieFileKey(entry)] = true
			}
		}
		isolated := len(movieKeys) == 1
		videoStem := strings.TrimSuffix(filepath.Base(video), filepath.Ext(video))
		for _, basename := range []string{"poster", "fanart"} {
			allowed := map[string]bool{strings.ToLower(videoStem + "-" + basename): true}
			if isolated {
				allowed[basename] = true
			}
			var candidate string
			for _, entry := range i.entries(folder) {
				ext := strings.ToLower(filepath.Ext(entry))
				if !ImageExtensions[ext] {
					continue
				}
				stem := strings.ToLower(strings.TrimSuffix(filepath.Base(entry), filepath.Ext(entry)))
				if allowed[stem] && i.imageOk(entry) {
					candidate = entry
					break
				}
			}
			if candidate == "" {
				name := basename
				if !isolated {
					name = videoStem + "-" + basename
				}
				candidate = filepath.Join(folder, name+".jpg")
			}
			required = append(required, candidate)
			kinds = append(kinds, basename)
		}
	}
	missing := make([]string, 0)
	missingSet := map[string]bool{}
	for _, p := range required {
		if !i.imageOk(p) {
			missing = append(missing, p)
			missingSet[p] = true
		}
	}
	missingKinds := make([]string, 0)
	for idx, kind := range kinds {
		if idx < len(required) && missingSet[required[idx]] {
			found := false
			for _, existing := range missingKinds {
				if existing == kind {
					found = true
					break
				}
			}
			if !found {
				missingKinds = append(missingKinds, kind)
			}
		}
	}
	result["missing"] = missing
	result["missing_kinds"] = missingKinds
	result["artwork"] = artwork
	poster := required[0]
	if fanartFile != "" && posterFile != "" && len(required) > 1 {
		poster = required[1]
	}
	catalogCover := ""
	if poster != "" && i.imageOk(poster) {
		catalogCover = poster
	}
	result["catalog_cover"] = catalogCover
	fanartRequired := required[0]
	if fanartFile != "" && posterFile != "" && len(required) > 1 {
		fanartRequired = required[0]
	} else if len(required) > 1 {
		fanartRequired = required[1]
	}
	result["availability"] = map[string]any{
		"nfo": true, "title": meta.Title != "", "plot": meta.Plot != "",
		"poster": catalogCover != "", "fanart": fanartRequired != "" && i.imageOk(fanartRequired),
		"stills": i.stillCount(folder), "preview": !preview.Missing,
	}
	if len(missing) > 0 {
		if readonly {
			return finish("review", fmt.Sprintf("目录只读，无法写入缺少或损坏的 %d 张图片；请解除只读后重试", len(missing)))
		}
		coverMissing := false
		for _, p := range missing {
			if filepath.Dir(p) == folder {
				coverMissing = true
				break
			}
		}
		coverURLs := ToStrings(artwork["cover_urls"])
		missingOnlyPoster := len(missing) == 1 && posterFile != "" && missing[0] == posterFile
		canCover := !coverMissing || len(coverURLs) > 0 || (fanartFile != "" && i.imageOk(fanartFile) && missingOnlyPoster)
		if len(artwork) > 0 && canCover {
			return finish("repair", fmt.Sprintf("资料有效，缺少或损坏 %d 张图片，仅补图", len(missing)))
		}
		return finish("review", fmt.Sprintf("资料有效，但缺少或损坏 %d 张图片；没有可信图片来源，请检查或强制重刮", len(missing)))
	}
	if learn {
		if sample == "" && record != nil {
			sample = rawString(record, "fingerprint")
		}
		if sample == "" {
			fp, fpErr := Fingerprint(video)
			if fpErr != nil {
				return finish("review", "检查失败，未自动覆盖："+fpErr.Error())
			}
			sample = fp
		}
		if after, err := statPath(video); err != nil || after.Size() != stat.Size || after.ModTime().UnixNano() != stat.MtimeNS {
			return finish("deferred", "文件在检查时发生变化，稍后重新检查")
		}
		if i.media != nil {
			saved := map[string]any{}
			if record != nil {
				for k, v := range record {
					saved[k] = v
				}
			}
			saved["path"] = PathKey(video)
			saved["size"] = stat.Size
			saved["mtime_ns"] = stat.MtimeNS
			saved["identity"] = identityValue
			saved["fingerprint"] = sample
			saved["nfo"] = nfo
			saved["artwork"] = artwork
			if err := i.media.Save(ctx, saved); err != nil {
				return finish("review", "检查失败，未自动覆盖："+err.Error())
			}
		}
	}
	if preview.Missing {
		reason := "NFO 有效且图片完整，缺少 preview.jpg；使用本地 FFmpeg 生成预览（不联网）"
		if preview.Reason != "" {
			reason += "；" + preview.Reason
		}
		return finish("preview", reason)
	}
	return finish("complete", "NFO 有效且对应影片，所需图片完整，跳过")
}

func boolPtr(v bool) *bool { return &v }

// DiscoveryID mirrors Inspector.discovery_id.
func DiscoveryID(video string) string {
	digest := sha256.Sum256([]byte(PathKey(video)))
	return "indexed-" + hex.EncodeToString(digest[:])[:24]
}

func (i *Inspector) indexDiscovery(ctx context.Context, decision map[string]any) error {
	files := ToStrings(decision["files"])
	if len(files) == 0 {
		return nil
	}
	video := files[0]
	nfo := rawString(decision, "nfo")
	meta, err := i.metadata(nfo)
	if err != nil {
		return err
	}
	cover := rawString(decision, "catalog_cover")
	filmID := DiscoveryID(video)
	availability := MapValue(decision["availability"])
	stills := 0
	if availability != nil {
		stills = anyInt(availability["stills"])
	}
	actors := make([]any, 0, len(meta.Actors))
	for _, actor := range meta.Actors {
		actors = append(actors, actor)
	}
	coverList := make([]any, 0)
	coverCount := 0
	if cover != "" {
		coverList = append(coverList, cover)
		coverCount = 1
	}
	item := map[string]any{
		"id": filmID, "status": "succeeded", "input_directory": video, "input_files": interfaceSlice(files),
		"title": meta.Title, "cover_count": coverCount, "fanart_count": stills,
		"artwork_override": map[string]any{"cover": coverList},
		"progress": map[string]any{
			"metadata": map[string]any{
				"dvdid": meta.Number, "title": meta.Title, "actress": actors,
				"producer": meta.Studio, "publish_date": meta.Premiered, "series": meta.Series,
			},
			"output": map[string]any{"save_dir": filepath.Dir(video)},
		},
	}
	if !i.batchIndex {
		if i.tasks != nil {
			_, err := i.tasks.CatalogDiscoveryMany(ctx, []map[string]any{item})
			return err
		}
		return nil
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.discovered != nil {
		if _, exists := i.discovered[filmID]; exists {
			return nil
		}
	}
	i.pendingIndex[filmID] = item
	if i.discovered != nil {
		i.discovered[filmID] = item
	}
	return nil
}

// FlushIndex writes all discovery records collected by batch scans.
func (i *Inspector) FlushIndex(ctx context.Context) (int, error) {
	i.mu.Lock()
	items := make([]map[string]any, 0, len(i.pendingIndex))
	for _, item := range i.pendingIndex {
		items = append(items, item)
	}
	i.pendingIndex = map[string]map[string]any{}
	i.mu.Unlock()
	if len(items) == 0 || i.tasks == nil {
		return 0, nil
	}
	return i.tasks.CatalogDiscoveryMany(ctx, items)
}

// FlushValidations writes cached image validation records in one transaction.
func (i *Inspector) FlushValidations(ctx context.Context) (int, error) {
	if !i.batchValidations || i.media == nil {
		return 0, nil
	}
	i.mu.Lock()
	pending := i.pendingValidations
	i.pendingValidations = map[string]FileState{}
	i.mu.Unlock()
	if len(pending) == 0 {
		return 0, nil
	}
	return i.media.SaveValidations(ctx, pending)
}

// scanCacheSignatureVersion is the directory-signature version mixed into
// media_index.scan_cache rows. Bumped from 4 to 5 for #215: a row cached by an
// earlier build stores a "complete" verdict computed before the inspector knew
// about the <actor> gap, so an unchanged directory would keep skipping the
// actor-only backfill after an upgrade. Old rows simply miss (the signature
// embeds the version) and are recomputed once; the stale-row row is replaced
// under the new signature, no user action or cache clear is needed.
const scanCacheSignatureVersion = 5

// ClassifyGroup mirrors Inspector.classify_group.
func (i *Inspector) ClassifyGroup(ctx context.Context, paths []string, cached, learn bool) (Decision, error) {
	if len(paths) == 0 {
		return Decision{"state": "new", "label": Labels["new"], "reason": "没有对应 NFO 或可靠的完整资料", "files": []string{}}, nil
	}
	folder := filepath.Dir(paths[0])
	scope := ""
	signature := ""
	hasSignature := false
	extra := extraFanartsEnabled(i.config)
	if cached {
		keys := make([]string, len(paths))
		for idx, p := range paths {
			keys[idx] = PathKey(p)
		}
		sort.Strings(keys)
		encodedKeys, _ := DumpJSON(keys)
		scope = encodedKeys
		if entries, err := i.directorySignature(folder); err == nil {
			encoded, _ := DumpJSON([]any{scanCacheSignatureVersion, extra, entries})
			signature = encoded
			hasSignature = true
			if i.media != nil {
				existing, err := i.media.ScanCache(ctx, scope, signature, nil)
				if err == nil && existing != nil {
					if learn {
						filmID := DiscoveryID(paths[0])
						var known map[string]any
						if i.discovered != nil {
							known = i.discovered[filmID]
						} else if i.tasks != nil {
							known, _ = i.tasks.CatalogArtworkRecord(ctx, filmID)
						}
						if known == nil {
							_ = i.indexDiscovery(ctx, existing)
						}
					}
					return Decision(existing), nil
				}
			}
		}
	}
	results := make([]Decision, 0, len(paths))
	for _, p := range paths {
		results = append(results, i.Classify(ctx, p, learn))
	}
	priority := map[string]int{"review": 6, "deferred": 5, "new": 4, "copy": 3, "repair": 3, "actors": 2, "preview": 2, "complete": 1}
	best := results[0]
	bestPriority := priority[DecisionState(best)]
	for _, result := range results[1:] {
		if p := priority[DecisionState(result)]; p > bestPriority {
			best = result
			bestPriority = p
		}
	}
	decision := Decision{}
	for k, v := range best {
		decision[k] = v
	}
	decision["files"] = append([]string(nil), paths...)
	members := make([]any, len(results))
	for idx, result := range results {
		members[idx] = map[string]any(result)
	}
	decision["members"] = members
	decisionMap := map[string]any(decision)
	if cached && learn && ToBool(decision["metadata_valid"]) {
		if err := i.indexDiscovery(ctx, decisionMap); err != nil {
			hasSignature = false
		}
	}
	if hasSignature && DecisionState(decision) == "complete" && learn && i.media != nil {
		if entries, err := i.directorySignature(folder); err == nil {
			encoded, _ := DumpJSON([]any{scanCacheSignatureVersion, extra, entries})
			if encoded == signature {
				_, _ = i.media.ScanCache(ctx, scope, signature, decisionMap)
			}
		}
	}
	return decision, nil
}

// BlockedGroup is one review_guard veto group.
type BlockedGroup struct {
	Paths    []string
	Decision Decision
	Review   bool
}

// ReviewGuardMessage formats the exact Python forced-scan veto error.
func ReviewGuardMessage(blocked []BlockedGroup) string {
	details := make([]string, 0)
	anyReview := false
	for idx, item := range blocked {
		if item.Review {
			anyReview = true
		}
		if idx >= 8 {
			continue
		}
		name := ""
		if len(item.Paths) > 0 {
			name = filepath.Base(item.Paths[0])
		}
		reason := DecisionReason(item.Decision)
		if reason == "" {
			reason = Labels[DecisionState(item.Decision)]
		}
		details = append(details, name+"："+reason)
	}
	more := ""
	if len(blocked) > 8 {
		more = fmt.Sprintf("，另有 %d 组", len(blocked)-8)
	}
	state := "deferred"
	if anyReview {
		state = "review"
	}
	return fmt.Sprintf("强制重刮已终止：%d 组影片需要人工确认（%s）。%s%s。未创建子任务。",
		len(blocked), Labels[state], strings.Join(details, "；"), more)
}

// GuardGroups performs the whole-batch review_guard pre-check before any child
// task/config/queue entry exists (high-risk #14).
func (i *Inspector) GuardGroups(ctx context.Context, groups [][]string) error {
	// Groups are classified on a bounded worker pool; the blocked slice is
	// rebuilt in group order so the veto message is byte-identical to the
	// serial pre-198 scan. Members of one group share a folder and stay serial.
	type guardOutcome struct {
		blocked bool
		group   BlockedGroup
	}
	outcomes := make([]guardOutcome, len(groups))
	runParallel(len(groups), scanWorkerLimit(), func(idx int) {
		group := groups[idx]
		var risky Decision
		review := false
		for _, p := range group {
			result := i.Classify(ctx, p, false)
			state := DecisionState(result)
			if state == "review" || state == "deferred" {
				if state == "review" {
					review = true
				}
				if risky == nil || priorityRank(state) > priorityRank(DecisionState(risky)) {
					risky = result
				}
			}
		}
		if risky != nil {
			outcomes[idx] = guardOutcome{blocked: true, group: BlockedGroup{Paths: group, Decision: risky, Review: review}}
		}
	})
	blocked := make([]BlockedGroup, 0, len(groups))
	for idx := range outcomes {
		if outcomes[idx].blocked {
			blocked = append(blocked, outcomes[idx].group)
		}
	}
	if len(blocked) > 0 {
		return errors.New(ReviewGuardMessage(blocked))
	}
	return nil
}

func priorityRank(state string) int {
	switch state {
	case "review":
		return 6
	case "deferred":
		return 5
	case "new":
		return 4
	case "copy", "repair":
		return 3
	case "preview":
		return 2
	case "complete":
		return 1
	}
	return 0
}

// Smart scan / copy decision helpers.

var copySourceLabels = map[string]string{
	"dmm": "DMM/FANZA", "jav321": "Jav321（内置简介）", "airav": "AirAV",
	"airavfix": "AirAV（修复版）", "avsox": "Avsox", "avwiki": "AVWiki",
	"dl_getchu": "DL Getchu", "fanza": "FANZA", "fc2": "FC2", "fc2fan": "FC2Fan",
	"fc2ppvdb": "FC2PPVDB", "gyutto": "Gyutto", "jabusfix": "JavBus（修复版）",
	"jav321fix": "Jav321（修复版）", "javbus": "JavBus", "javdb": "JavDB",
	"javdbfix": "JavDB（修复版）", "javlib": "JavLibrary", "javlibfix": "JavLibrary（修复版）",
	"javmenu": "JavMenu", "mgstage": "MGStage", "missavfix": "MissAV（修复版）",
	"njav": "NJav", "prestige": "Prestige",
	"arzon": "Arzon", "arzon_iv": "Arzon IV",
}

// copySourceAliases mirrors copy_crawlers.COPY_SOURCE_ALIASES.
var copySourceAliases = map[string]string{"missav": "missavfix"}

// ResolveCopyCrawlers mirrors copy_crawlers.resolve_copy_crawlers.
func ResolveCopyCrawlers(value any) []string {
	if value == nil {
		return []string{"dmm", "jav321"}
	}
	var raw []string
	switch v := value.(type) {
	case string:
		raw = []string{v}
	case []string:
		raw = v
	case []any:
		for _, item := range v {
			if s, ok := item.(string); ok {
				raw = append(raw, s)
			}
		}
	default:
		return []string{"dmm", "jav321"}
	}
	out := make([]string, 0, len(raw))
	seen := map[string]bool{}
	for _, item := range raw {
		name := strings.TrimSpace(item)
		if alias, ok := copySourceAliases[name]; ok {
			name = alias
		}
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// CopyCrawlerNames extracts config.copywriting.copy_crawlers.
func CopyCrawlerNames(config map[string]any) []string {
	if config == nil {
		return ResolveCopyCrawlers(nil)
	}
	copywriting := MapValue(config["copywriting"])
	if copywriting == nil {
		return ResolveCopyCrawlers(nil)
	}
	if value, ok := copywriting["copy_crawlers"]; ok {
		return ResolveCopyCrawlers(value)
	}
	return ResolveCopyCrawlers(nil)
}

// CopySourceSummary mirrors tasks._copy_source_summary.
func CopySourceSummary(config map[string]any) string {
	names := CopyCrawlerNames(config)
	labels := make([]string, 0, len(names))
	for _, name := range names {
		if label := copySourceLabels[name]; label != "" {
			labels = append(labels, label)
		} else {
			labels = append(labels, name)
		}
	}
	return strings.Join(labels, " → ")
}

// ActorSourceNames extracts the preset's configured metadata sources for an
// actor-only backfill: crawler.selection flattened in a deterministic order
// (the fallback "normal" group first, then the remaining groups sorted by id),
// deduped. An empty result means the preset cannot supply actors at all, so
// untouched films stay skipped instead of creating pointless network tasks.
func ActorSourceNames(config map[string]any) []string {
	if config == nil {
		return nil
	}
	crawler := MapValue(config["crawler"])
	if crawler == nil {
		return nil
	}
	selection := MapValue(crawler["selection"])
	if selection == nil {
		return nil
	}
	order := make([]string, 0, len(selection))
	if _, ok := selection["normal"]; ok {
		order = append(order, "normal")
	}
	rest := make([]string, 0, len(selection))
	for group := range selection {
		if group == "normal" {
			continue
		}
		rest = append(rest, group)
	}
	sort.Strings(rest)
	order = append(order, rest...)
	out := make([]string, 0)
	seen := map[string]bool{}
	for _, group := range order {
		for _, raw := range ToStrings(selection[group]) {
			name := strings.TrimSpace(raw)
			if name == "" || seen[name] {
				continue
			}
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

// ActorSourceSummary mirrors CopySourceSummary for the actor sources.
func ActorSourceSummary(config map[string]any) string {
	names := ActorSourceNames(config)
	if len(names) == 0 {
		return "未配置来源"
	}
	return strings.Join(names, " → ")
}

// ActorGapDecision mirrors tasks._actor_gap_decision (#215 smart scrape).
//
// A film the inspector classified as complete (valid NFO, images and preview
// present) or preview-only (same but a missing preview.jpg) whose NFO has no
// <actor> tag becomes state "actors": the gap plan then creates one
// actor_backfill child that only fetches actress names. Every other state
// (new/copy/repair/review/deferred) keeps its primary repair, so a later smart
// run picks the actor gap up once the film is otherwise complete.
func ActorGapDecision(decision Decision, config map[string]any) Decision {
	state := DecisionState(decision)
	nfo := rawString(map[string]any(decision), "nfo")
	if (state != "complete" && state != "preview") || nfo == "" {
		return SmartPlanFields(decision, config, nil)
	}
	if !ToBool(decision["actors_missing"]) {
		return SmartPlanFields(decision, config, nil)
	}
	withReason := func(extra string) Decision {
		out := Decision{}
		for k, v := range decision {
			out[k] = v
		}
		reason := DecisionReason(decision)
		if reason != "" {
			reason += "；"
		}
		out["reason"] = reason + extra
		return out
	}
	if ToBool(decision["readonly"]) {
		next := withReason("智能跳过：NFO 缺少演员；目录只读，无法写入")
		next["state"] = "review"
		next["label"] = Labels["review"]
		return SmartPlanFields(next, config, nil)
	}
	if len(ActorSourceNames(config)) == 0 {
		return SmartPlanFields(withReason("智能跳过：NFO 缺少演员；预设未配置可补录演员的来源"), config, nil)
	}
	next := withReason("NFO 缺少演员，按预设来源补录演员（" + ActorSourceSummary(config) + "），不重刮其他字段")
	next["state"] = "actors"
	next["label"] = Labels["actors"]
	return SmartPlanFields(next, config, nil)
}

// SmartPlanFields mirrors tasks._smart_plan_fields.
func SmartPlanFields(decision Decision, config map[string]any, manualRecords map[string]map[string]any) Decision {
	state := DecisionState(decision)
	plot := strings.TrimSpace(rawString(map[string]any(decision), "nfo_plot"))
	identityValue := strings.TrimSpace(rawString(map[string]any(decision), "nfo_number"))
	if identityValue == "" {
		identityValue = strings.TrimSpace(rawString(map[string]any(decision), "identity"))
	}
	var manual map[string]any
	if manualRecords != nil && identityValue != "" {
		manual = manualRecords[identityValue]
	}
	manualPlot := manual != nil && strings.TrimSpace(rawString(manual, "plot")) != ""
	manualTitle := manual != nil && strings.TrimSpace(rawString(manual, "title")) != ""
	sourceSummary := CopySourceSummary(config)
	gaps := make([]string, 0)
	actions := make([]string, 0)
	add := func(values *[]string, item string) {
		if item == "" {
			return
		}
		for _, existing := range *values {
			if existing == item {
				return
			}
		}
		*values = append(*values, item)
	}
	nfo := rawString(map[string]any(decision), "nfo")
	if nfo == "" {
		add(&gaps, "NFO")
	} else if strings.TrimSpace(rawString(map[string]any(decision), "nfo_title")) == "" {
		add(&gaps, "标题")
	}
	if state != "new" {
		for _, kind := range ToStrings(decision["missing_kinds"]) {
			if label := GapLabels[kind]; label != "" {
				add(&gaps, label)
			} else {
				add(&gaps, kind)
			}
		}
		if plot == "" {
			add(&gaps, "简介")
		}
		if ToBool(decision["actors_missing"]) {
			add(&gaps, "演员")
		}
		if ToBool(decision["preview_missing"]) {
			add(&gaps, "预览")
		}
	}
	// 257: a film's missing preview.jpg is generated as an internal step of the
	// primary task, so the gap list still names it while only one task is made.
	if state == "new" && ToBool(decision["preview_missing"]) {
		add(&gaps, "预览")
	}
	switch state {
	case "new":
		add(&actions, "正常刮削")
	case "copy":
		add(&actions, fmt.Sprintf("补抓简介（%s）", sourceSummary))
	case "repair":
		add(&actions, "补齐缺失图片")
	case "preview":
		add(&actions, "本地生成预览（不联网）")
	case "actors":
		add(&actions, fmt.Sprintf("补齐缺失演员（%s）", ActorSourceSummary(config)))
	case "review", "deferred":
		add(&actions, "不自动处理，请查看原因")
	case "complete":
		add(&actions, "跳过")
	}
	if state == "repair" && ToBool(decision["copy_needed"]) {
		add(&actions, fmt.Sprintf("补抓简介（%s）", sourceSummary))
	}
	if (state == "new" || state == "copy" || state == "repair" || state == "actors") && ToBool(decision["preview_missing"]) {
		add(&actions, "本地生成预览（不联网）")
	}
	if ToBool(decision["readonly"]) && (state == "new" || state == "copy" || state == "repair") {
		actions = append([]string{"目录只读，无法写入缺失资料"}, actions...)
	}
	out := Decision{}
	for k, v := range decision {
		out[k] = v
	}
	out["gaps"] = gaps
	out["actions"] = actions
	out["manual_plot"] = manualPlot
	out["manual_title"] = manualTitle
	out["readonly"] = ToBool(decision["readonly"])
	return out
}

// CopyPlotDecision mirrors tasks._copy_plot_decision.
func CopyPlotDecision(decision Decision, config map[string]any, manualRecords map[string]map[string]any) Decision {
	state := DecisionState(decision)
	nfo := rawString(map[string]any(decision), "nfo")
	if (state != "complete" && state != "repair" && state != "preview") || nfo == "" {
		return SmartPlanFields(decision, config, manualRecords)
	}
	reason := DecisionReason(decision)
	withReason := func(extra string) Decision {
		out := Decision{}
		for k, v := range decision {
			out[k] = v
		}
		joined := reason
		if joined != "" {
			joined += "；"
		}
		out["reason"] = joined + extra
		return out
	}
	plot := strings.TrimSpace(rawString(map[string]any(decision), "nfo_plot"))
	var copywriting map[string]any
	if config != nil {
		copywriting = MapValue(config["copywriting"])
	}
	fetch := copywriting != nil && ToBool(copywriting["fetch"])
	sources := CopyCrawlerNames(config)
	enabled := fetch && len(sources) > 0
	if plot != "" {
		current := decision
		if state == "complete" && !strings.Contains(reason, "简介已存在") {
			current = withReason("NFO 简介已存在")
		}
		return SmartPlanFields(current, config, manualRecords)
	}
	if !enabled {
		if !fetch {
			return SmartPlanFields(withReason("智能跳过：NFO 缺少简介；预设未开启简介抓取"), config, manualRecords)
		}
		return SmartPlanFields(withReason("智能跳过：NFO 缺少简介；预设的文案爬虫列表为空"), config, manualRecords)
	}
	identityValue := strings.TrimSpace(rawString(map[string]any(decision), "nfo_number"))
	if identityValue == "" {
		identityValue = strings.TrimSpace(rawString(map[string]any(decision), "identity"))
	}
	if manualRecords != nil && identityValue != "" {
		if manual := manualRecords[identityValue]; manual != nil && strings.TrimSpace(rawString(manual, "plot")) != "" {
			return SmartPlanFields(withReason("智能跳过：NFO 缺少简介；人工简介已保护"), config, manualRecords)
		}
	}
	if ToBool(decision["readonly"]) {
		next := withReason("智能跳过：NFO 缺少简介；目录只读，无法写入")
		next["state"] = "review"
		next["label"] = Labels["review"]
		return SmartPlanFields(next, config, manualRecords)
	}
	if state == "repair" {
		next := withReason("另需按预设补抓简介")
		next["copy_needed"] = true
		return SmartPlanFields(next, config, manualRecords)
	}
	next := withReason("NFO 缺少简介，按预设补抓简介（" + CopySourceSummary(config) + "）")
	next["state"] = "copy"
	next["label"] = Labels["copy"]
	return SmartPlanFields(next, config, manualRecords)
}

// DiscoverVideos performs a simple recursive video discovery (internal
// transaction dirs excluded, minimum size filter applied).
func DiscoverVideos(inputPath string, inputFiles []string, minSize int64) ([]string, error) {
	videos, _, err := discoverVideosDetailed(inputPath, inputFiles, minSize)
	return videos, err
}

// discoverVideosDetailed is DiscoverVideos plus the per-video stat snapshot it
// already paid for. PrepareTasks seeds those stats into the size filter and the
// Inspector cache so each video is stat'ed once per scan instead of three times.
func discoverVideosDetailed(inputPath string, inputFiles []string, minSize int64) ([]string, map[string]*FileStat, error) {
	videos := make([]string, 0)
	stats := map[string]*FileStat{}
	if inputFiles != nil {
		for _, raw := range inputFiles {
			item := AbsPath(raw)
			if InternalMediaPath(item) {
				continue
			}
			info, err := statPath(item)
			if err != nil || info.IsDir() || !VideoExtensions[strings.ToLower(filepath.Ext(item))] {
				return nil, nil, fmt.Errorf("所选视频文件不存在或格式不支持: %s", item)
			}
			if info.Size() >= minSize {
				videos = append(videos, item)
				stats[item] = fileStatFromInfo(info)
			}
		}
		sortVideoPaths(videos)
		return videos, stats, nil
	}
	root := AbsPath(inputPath)
	if _, err := statPath(root); err != nil {
		return nil, nil, fmt.Errorf("无法读取输入目录: %v", err)
	}
	found, walkStats, err := walkVideoDirs(root, minSize)
	if err != nil {
		return nil, nil, err
	}
	sortVideoPaths(found)
	return found, walkStats, nil
}

// sortVideoPaths sorts by lowercased path with a raw-path tie break, so the
// discovered order is deterministic regardless of traversal concurrency.
func sortVideoPaths(videos []string) {
	sort.Slice(videos, func(a, b int) bool {
		la, lb := strings.ToLower(videos[a]), strings.ToLower(videos[b])
		if la != lb {
			return la < lb
		}
		return videos[a] < videos[b]
	})
}

// walkVideoDirs walks root recursively on a bounded worker pool. Sub-directory
// readdir and per-video stat calls overlap across folders; results are sorted
// by the caller, so traversal order does not leak into the output.
func walkVideoDirs(root string, minSize int64) ([]string, map[string]*FileStat, error) {
	workers := scanWorkerLimit()
	if workers < 1 {
		workers = 1
	}
	var (
		mu      sync.Mutex
		cond    = sync.NewCond(&mu)
		queue   = []string{root}
		pending = 1 // queued + in-flight directories
		rootErr error
		videos  = make([]string, 0, 256)
		stats   = map[string]*FileStat{}
	)
	work := func() {
		localVideos := make([]string, 0, 32)
		localStats := make(map[string]*FileStat, 32)
		for {
			mu.Lock()
			for len(queue) == 0 && pending > 0 {
				cond.Wait()
			}
			if len(queue) == 0 && pending == 0 {
				mu.Unlock()
				break
			}
			folder := queue[len(queue)-1]
			queue = queue[:len(queue)-1]
			mu.Unlock()

			subdirs, dirVideos, dirStats, err := scanVideoDir(folder, minSize)

			mu.Lock()
			if err != nil {
				if folder == root && rootErr == nil {
					rootErr = fmt.Errorf("无法读取输入目录: %v", err)
				}
			} else {
				localVideos = append(localVideos, dirVideos...)
				for key, value := range dirStats {
					localStats[key] = value
				}
				queue = append(queue, subdirs...)
				pending += len(subdirs)
			}
			pending--
			cond.Broadcast()
			mu.Unlock()
		}
		mu.Lock()
		videos = append(videos, localVideos...)
		for key, value := range localStats {
			stats[key] = value
		}
		mu.Unlock()
	}
	if workers == 1 {
		work()
	} else {
		var wg sync.WaitGroup
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				work()
			}()
		}
		wg.Wait()
	}
	if rootErr != nil {
		return nil, nil, rootErr
	}
	return videos, stats, nil
}

// scanVideoDir lists one directory: sub-directories to keep walking and video
// files (with their stat snapshot). Only video-suffixed entries are stat'ed.
func scanVideoDir(folder string, minSize int64) ([]string, []string, map[string]*FileStat, error) {
	entries, err := readDirPath(folder)
	if err != nil {
		return nil, nil, nil, err
	}
	subdirs := make([]string, 0, 4)
	videos := make([]string, 0, 4)
	stats := map[string]*FileStat{}
	for _, entry := range entries {
		full := filepath.Join(folder, entry.Name())
		if InternalMediaPath(full) {
			continue
		}
		if entry.IsDir() {
			subdirs = append(subdirs, full)
			continue
		}
		if !VideoExtensions[strings.ToLower(filepath.Ext(full))] {
			continue
		}
		info, infoErr := entry.Info()
		if infoErr != nil || !info.Mode().IsRegular() {
			continue
		}
		if info.Size() >= minSize {
			videos = append(videos, full)
			stats[full] = fileStatFromInfo(info)
		}
	}
	return subdirs, videos, stats, nil
}

// GroupVideos groups one directory's copies of a film identity and reports
// ambiguous multi-part groups as review decisions (mirrors multipart.group_files
// + the skip_scraped ambiguity branch).
func GroupVideos(videos []string) ([][]string, []Decision) {
	buckets := map[string][]string{}
	order := make([]string, 0)
	for _, video := range videos {
		identityValue := Identity(strings.TrimSuffix(filepath.Base(video), filepath.Ext(video)))
		key := filepath.Dir(video) + "\x00" + identityValue
		if identityValue == "" {
			key = video
		}
		if _, ok := buckets[key]; !ok {
			order = append(order, key)
		}
		buckets[key] = append(buckets[key], video)
	}
	groups := make([][]string, 0)
	ambiguous := make([]Decision, 0)
	for _, key := range order {
		paths := buckets[key]
		if len(paths) > 1 {
			numbers := make([]int, len(paths))
			bad := false
			seen := map[int]bool{}
			for idx, p := range paths {
				number, ok := PartNumber(p)
				if !ok || seen[number] {
					bad = true
					break
				}
				seen[number] = true
				numbers[idx] = number
			}
			if bad {
				names := make([]string, len(paths))
				for idx, p := range paths {
					names[idx] = filepath.Base(p)
				}
				ambiguous = append(ambiguous, Decision{
					"state": "review", "label": Labels["review"],
					"reason": "同番号文件的分 P 编号不明确或重复，请检查后重试: " + strings.Join(names, "、"),
					"path":   paths[0], "name": filepath.Base(paths[0]),
					"files":    append([]string(nil), paths...),
					"gaps":     []string{"分组歧义"},
					"actions":  []string{"不自动处理，请查看原因"},
					"readonly": false,
				})
				continue
			}
			sort.SliceStable(paths, func(a, b int) bool { return numbers[a] < numbers[b] })
		}
		groups = append(groups, paths)
	}
	return groups, ambiguous
}

// MinSizeBytes mirrors tasks._minimum_size_bytes.
func MinSizeBytes(config map[string]any) (int64, error) {
	scanner := MapValue(config["scanner"])
	var value any
	if scanner != nil {
		value = scanner["minimum_size"]
	}
	if value == nil {
		return 0, nil
	}
	switch v := value.(type) {
	case int:
		if v < 0 {
			return 0, nil
		}
		return int64(v), nil
	case int64:
		if v < 0 {
			return 0, nil
		}
		return v, nil
	case float64:
		if v < 0 {
			return 0, nil
		}
		return int64(v), nil
	}
	text := strings.TrimSpace(fmt.Sprint(value))
	re := regexp.MustCompile(`(?i)^\s*(\d+(?:\.\d+)?)\s*(b|kb|mb|gb|tb|pb|kib|mib|gib|tib|pib)?\s*$`)
	match := re.FindStringSubmatch(text)
	if match == nil {
		return 0, errors.New("预设中的最小匹配文件大小无效")
	}
	number, err := strconv.ParseFloat(match[1], 64)
	if err != nil {
		return 0, errors.New("预设中的最小匹配文件大小无效")
	}
	units := map[string]float64{
		"": 1, "b": 1, "kb": 1000, "mb": 1000 * 1000, "gb": 1e9, "tb": 1e12, "pb": 1e15,
		"kib": 1024, "mib": 1024 * 1024, "gib": 1024 * 1024 * 1024,
		"tib": 1024 * 1024 * 1024 * 1024, "pib": 1024 * 1024 * 1024 * 1024 * 1024,
	}
	unit := strings.ToLower(match[2])
	factor, ok := units[unit]
	if !ok {
		return 0, errors.New("预设中的最小匹配文件大小无效")
	}
	return int64(number * factor), nil
}

// PassesMinimumSize mirrors tasks._passes_minimum_size.
func PassesMinimumSize(p string, minimumSize int64, config map[string]any) bool {
	return passesMinimumSizeKnown(p, minimumSize, config, nil)
}

// passesMinimumSizeKnown is PassesMinimumSize with an optional stat snapshot
// from DiscoverVideos; a nil snapshot stats the path itself.
func passesMinimumSizeKnown(p string, minimumSize int64, config map[string]any, stat *FileStat) bool {
	if strings.ToLower(filepath.Ext(p)) == ".strm" {
		if scanner := MapValue(config["scanner"]); scanner != nil && ToBool(scanner["strm_ignore_minimum_size"]) {
			return true
		}
	}
	if stat != nil {
		return stat.Size >= minimumSize
	}
	info, err := statPath(p)
	if err != nil {
		return false
	}
	return info.Size() >= minimumSize
}

// CopyCodeFor mirrors tasks._copy_code_for.
func CopyCodeFor(nfoCode, videoName string) string {
	upper := strings.ToUpper(videoName)
	candidate := ""
	if match := fullCodeRe.FindStringSubmatch(upper); match != nil {
		candidate = match[1] + "-" + match[2]
	}
	code := strings.TrimSpace(nfoCode)
	if code == "" {
		return candidate
	}
	if candidate != "" && strings.ToUpper(candidate) != strings.ToUpper(code) && strings.HasSuffix(strings.ToUpper(candidate), strings.ToUpper(code)) {
		return candidate
	}
	return code
}

// Ensure path/strconv imports remain used in all build configurations.
var _ = path.Base
var _ = utf8.Valid
