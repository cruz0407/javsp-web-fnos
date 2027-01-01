package videocompat

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	maxMoovBytes      = 128 << 20
	scanSampleLimit   = 180
	maxSampleReadSize = 16384
)

// Result is the persisted per-video verdict. It contains no path: callers add
// the path only for admin responses and never log it.
type Result struct {
	State        string `json:"state"` // ok | unsupported | error | missing
	Reason       string `json:"reason"`
	Container    string `json:"container"`
	VideoCodec   string `json:"video_codec"`
	MissingCtts  bool   `json:"missing_ctts"`
	HasBFrames   bool   `json:"has_b_frames"`
	Risk         bool   `json:"risk"`
	DetectMethod string `json:"detect_method"`
	VideoTracks  int    `json:"video_tracks"`
}

// Analyze checks one indexed video file. Non-MP4/MOV files, fragmented MP4 and
// unsupported codecs are reported as unsupported rather than risky.
func Analyze(path string) Result {
	ext := strings.ToLower(filepath.Ext(path))
	if !isMP4ContainerExt(ext) {
		return Result{State: "unsupported", Reason: "非 MP4/MOV 视频，已跳过检测", Container: extensionContainer(ext)}
	}
	info, err := os.Stat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return Result{State: "missing", Reason: "文件不存在"}
		}
		return Result{State: "error", Reason: "无法读取文件信息"}
	}
	if info.IsDir() {
		return Result{State: "unsupported", Reason: "不是视频文件"}
	}
	return analyzeFile(path, ext)
}

func isMP4ContainerExt(ext string) bool {
	switch ext {
	case ".mp4", ".m4v", ".mov":
		return true
	}
	return false
}

func extensionContainer(ext string) string {
	switch ext {
	case ".mov":
		return "mov"
	case ".mp4", ".m4v":
		return "mp4"
	}
	if ext == "" {
		return ""
	}
	return strings.TrimPrefix(ext, ".")
}

func analyzeFile(path, ext string) Result {
	container := "mp4"
	if ext == ".mov" {
		container = "mov"
	}
	f, err := os.Open(path)
	if err != nil {
		return Result{State: "error", Reason: "无法打开视频文件", Container: container}
	}
	defer f.Close()
	return AnalyzeFile(f, ext)
}

// AnalyzeFile runs the same MP4/MOV ctts + B-frame detection on an already
// opened file (item 324 fd-anchored repair pipeline). The caller keeps
// ownership of f; only ReadAt/Stat are used so its offset is untouched.
func AnalyzeFile(f *os.File, ext string) Result {
	ext = strings.ToLower(ext)
	container := "mp4"
	if ext == ".mov" {
		container = "mov"
	}
	if !isMP4ContainerExt(ext) {
		return Result{State: "unsupported", Reason: "非 MP4/MOV 视频，已跳过检测", Container: extensionContainer(ext)}
	}
	if f == nil {
		return Result{State: "error", Reason: "无法打开视频文件", Container: container}
	}
	info, err := f.Stat()
	if err != nil {
		return Result{State: "error", Reason: "无法读取视频文件信息", Container: container}
	}
	if info.IsDir() {
		return Result{State: "unsupported", Reason: "不是视频文件", Container: container}
	}
	top, err := readTopBoxes(f, info.Size())
	if err != nil {
		return Result{State: "error", Reason: "MP4 结构损坏：" + err.Error(), Container: container}
	}
	var moov *topBox
	hasMoof := false
	for i := range top {
		switch top[i].typ {
		case "ftyp":
			// Present on normal MP4/MOV files; absence is tolerated so minimal
			// fixtures and some MOV writers still parse.
		case "moov":
			if moov == nil {
				moov = &top[i]
			}
		case "moof":
			hasMoof = true
		}
	}
	if moov == nil {
		return Result{State: "error", Reason: "未找到 moov 结构（文件损坏或不是有效 MP4/MOV）", Container: container}
	}
	if hasMoof {
		return Result{State: "unsupported", Reason: "分片 MP4（moof），未按 stbl 判定 ctts", Container: container}
	}
	payloadSize := moov.size - moov.header
	if payloadSize <= 0 || payloadSize > maxMoovBytes {
		return Result{State: "error", Reason: "moov 大小异常", Container: container}
	}
	payload := make([]byte, payloadSize)
	if _, err := f.ReadAt(payload, moov.offset+moov.header); err != nil {
		return Result{State: "error", Reason: "读取 moov 失败", Container: container}
	}
	tracks, err := parseVideoTracks(payload)
	if err != nil {
		return Result{State: "error", Reason: "解析 moov 失败", Container: container}
	}
	if len(tracks) == 0 {
		return Result{State: "unsupported", Reason: "未找到视频轨", Container: container}
	}
	var analyses []trackAnalysis
	for i := range tracks {
		analyses = append(analyses, analyzeTrack(f, &tracks[i]))
	}
	primary := analyses[0]
	riskIndex := -1
	for i, item := range analyses {
		if item.risk {
			riskIndex = i
			break
		}
	}
	out := Result{
		State:        "ok",
		Container:    container,
		VideoCodec:   primary.codec,
		MissingCtts:  primary.missingCtts,
		HasBFrames:   primary.hasB,
		Risk:         riskIndex >= 0,
		DetectMethod: primary.method,
		VideoTracks:  len(tracks),
	}
	if riskIndex >= 0 {
		chosen := analyses[riskIndex]
		out.VideoCodec = chosen.codec
		out.MissingCtts = chosen.missingCtts
		out.HasBFrames = chosen.hasB
		out.DetectMethod = chosen.method
		out.Reason = "缺少 ctts 且检测到 B 帧，直连播放可能抽搐"
	} else if primary.unsupportedReason != "" {
		out.State = "unsupported"
		out.Reason = primary.unsupportedReason
		out.Risk = false
	} else {
		// If another track was unsupported but the primary is fine, keep the
		// verdict ok; unsupported is only reported when no track was analyzed.
		anyOk := false
		for _, item := range analyses {
			if item.unsupportedReason == "" {
				anyOk = true
				break
			}
		}
		if !anyOk {
			out.State = "unsupported"
			out.Reason = primary.unsupportedReason
			out.Risk = false
		} else {
			switch {
			case primary.missingCtts && primary.hasB:
				out.Reason = "缺少 ctts 且检测到 B 帧，直连播放可能抽搐"
			case primary.missingCtts:
				out.Reason = "缺少 ctts 但未检测到 B 帧，通常可正常播放"
			case primary.hasB:
				out.Reason = "含 ctts 与 B 帧，时间戳完整"
			default:
				out.Reason = "未发现直放兼容性问题"
			}
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// ISO BMFF boxes
// ---------------------------------------------------------------------------

type topBox struct {
	typ    string
	offset int64
	size   int64
	header int64
}

type box struct {
	typ     string
	start   int
	payload int
	end     int
}

func (b box) length() int { return b.end - b.start }

func readTopBoxes(f *os.File, fileSize int64) ([]topBox, error) {
	var out []topBox
	var off int64
	header := make([]byte, 16)
	steps := 0
	for off+8 <= fileSize {
		steps++
		if steps > 100000 {
			return nil, fmt.Errorf("box 数量异常")
		}
		n, err := f.ReadAt(header, off)
		if err != nil && n < 8 {
			return nil, fmt.Errorf("读取 box 头失败")
		}
		size32 := binary.BigEndian.Uint32(header[:4])
		typ := string(header[4:8])
		size := int64(size32)
		hdr := int64(8)
		if size32 == 1 {
			if n < 16 {
				return nil, fmt.Errorf("读取 largesize 失败")
			}
			size = int64(binary.BigEndian.Uint64(header[8:16]))
			hdr = 16
		} else if size32 == 0 {
			size = fileSize - off
		}
		if size < hdr {
			return nil, fmt.Errorf("box %s 大小无效", printableType(typ))
		}
		if off+size > fileSize {
			if typ == "moov" {
				return nil, fmt.Errorf("moov 被截断")
			}
			size = fileSize - off
		}
		out = append(out, topBox{typ: typ, offset: off, size: size, header: hdr})
		off += size
	}
	return out, nil
}

func printableType(value string) string {
	out := make([]rune, 0, len(value))
	for _, r := range value {
		if r >= 0x20 && r < 0x7f {
			out = append(out, r)
		} else {
			out = append(out, '?')
		}
	}
	return string(out)
}

func listBoxes(data []byte, start, end int) []box {
	if start < 0 {
		start = 0
	}
	if end > len(data) {
		end = len(data)
	}
	var out []box
	for start+8 <= end {
		size := int(binary.BigEndian.Uint32(data[start : start+4]))
		typ := string(data[start+4 : start+8])
		hdr := 8
		if size == 1 {
			if start+16 > end {
				break
			}
			large := binary.BigEndian.Uint64(data[start+8 : start+16])
			if large > uint64(end-start) {
				break
			}
			size = int(large)
			hdr = 16
		} else if size == 0 {
			size = end - start
		}
		if size < hdr || start+size > end {
			break
		}
		out = append(out, box{typ: typ, start: start, payload: start + hdr, end: start + size})
		start += size
	}
	return out
}

func findChild(data []byte, parent box, typ string) (box, bool) {
	for _, child := range listBoxes(data, parent.payload, parent.end) {
		if child.typ == typ {
			return child, true
		}
	}
	return box{}, false
}

// ---------------------------------------------------------------------------
// Track parsing
// ---------------------------------------------------------------------------

type stscEntry struct {
	firstChunk        uint32
	samplesPerChunk   uint32
	sampleDescription uint32
}

type trackInfo struct {
	codec         string
	lengthSize    int
	configType    string
	configData    []byte
	hasCtts       bool
	sampleCount   int
	defaultSample int
	sampleSizes   []uint32
	stsc          []stscEntry
	chunkOffsets  []uint64
}

type sampleSpan struct {
	offset int64
	size   int64
}

type trackAnalysis struct {
	codec             string
	missingCtts       bool
	hasB              bool
	risk              bool
	method            string
	unsupportedReason string
}

func parseVideoTracks(moov []byte) ([]trackInfo, error) {
	var tracks []trackInfo
	for _, child := range listBoxes(moov, 0, len(moov)) {
		if child.typ != "trak" {
			continue
		}
		mdia, ok := findChild(moov, child, "mdia")
		if !ok {
			continue
		}
		hdlr, ok := findChild(moov, mdia, "hdlr")
		if !ok || hdlr.payload+12 > hdlr.end {
			continue
		}
		handler := string(moov[hdlr.payload+8 : hdlr.payload+12])
		if handler != "vide" {
			continue
		}
		minf, ok := findChild(moov, mdia, "minf")
		if !ok {
			continue
		}
		stbl, ok := findChild(moov, minf, "stbl")
		if !ok {
			continue
		}
		tracks = append(tracks, parseStbl(moov, stbl))
	}
	return tracks, nil
}

func parseStbl(data []byte, stbl box) trackInfo {
	info := trackInfo{lengthSize: 4}
	for _, child := range listBoxes(data, stbl.payload, stbl.end) {
		switch child.typ {
		case "stsd":
			parseStsd(data, child, &info)
		case "ctts":
			info.hasCtts = true
		case "stsz":
			parseStsz(data, child, &info)
		case "stsc":
			parseStsc(data, child, &info)
		case "stco":
			parseStco(data, child, &info)
		case "co64":
			parseCo64(data, child, &info)
		}
	}
	return info
}

func parseStsd(data []byte, stsd box, info *trackInfo) {
	// FullBox: version/flags(4) + entry_count(4), then sample entries.
	if stsd.payload+8 > stsd.end {
		return
	}
	for _, entry := range listBoxes(data, stsd.payload+8, stsd.end) {
		codec := fourccCodec(entry.typ)
		if codec == "" {
			continue
		}
		if info.codec == "" {
			info.codec = codec
		}
		// VisualSampleEntry fixed fields are 78 bytes after the box header.
		childrenStart := entry.payload + 78
		if childrenStart > entry.end {
			continue
		}
		for _, child := range listBoxes(data, childrenStart, entry.end) {
			if child.typ == "avcC" || child.typ == "hvcC" {
				if info.configData == nil {
					info.configType = child.typ
					info.configData = append([]byte(nil), data[child.payload:child.end]...)
				}
			}
		}
		if codec == "h264" {
			if info.configType == "avcC" && len(info.configData) >= 7 {
				info.lengthSize = int(info.configData[4]&0x03) + 1
			}
			if info.codec == "h264" && info.configData != nil {
				break
			}
		}
		if codec == "hevc" {
			if info.configType == "hvcC" && len(info.configData) >= 23 {
				info.lengthSize = int(info.configData[21]&0x03) + 1
			}
			if info.codec == "hevc" && info.configData != nil {
				break
			}
		}
	}
}

func fourccCodec(typ string) string {
	switch typ {
	case "avc1", "avc3", "avc2", "avc4":
		return "h264"
	case "hvc1", "hev1":
		return "hevc"
	case "mp4v", "vp09", "av01", "av1c", "encv":
		return typ
	}
	return ""
}

func parseStsz(data []byte, stsz box, info *trackInfo) {
	payload := data[stsz.payload:stsz.end]
	if len(payload) < 12 {
		return
	}
	sampleSize := int(binary.BigEndian.Uint32(payload[4:8]))
	count := int(binary.BigEndian.Uint32(payload[8:12]))
	if count < 0 || count > 100000000 {
		return
	}
	info.sampleCount = count
	info.defaultSample = sampleSize
	if sampleSize == 0 {
		available := (len(payload) - 12) / 4
		limit := count
		if limit > 1024 {
			limit = 1024
		}
		if limit > available {
			limit = available
		}
		info.sampleSizes = make([]uint32, limit)
		for i := 0; i < limit; i++ {
			info.sampleSizes[i] = binary.BigEndian.Uint32(payload[12+i*4 : 16+i*4])
		}
	}
}

func parseStsc(data []byte, stsc box, info *trackInfo) {
	payload := data[stsc.payload:stsc.end]
	if len(payload) < 8 {
		return
	}
	count := int(binary.BigEndian.Uint32(payload[4:8]))
	maxEntries := (len(payload) - 8) / 12
	if count > maxEntries {
		count = maxEntries
	}
	// Long recordings may carry >100k stsc entries (one run per chunk). The
	// detector only reads the first scanSampleLimit (180) samples; stsc runs are
	// ordered by first_chunk, so the leading 10,000 entries already cover the
	// first 4,096 chunk offsets parsed below. Parsing stays memory-bounded while
	// keeping the sampled B-frame verdict exact.
	if count > 10000 {
		count = 10000
	}
	for i := 0; i < count; i++ {
		at := 8 + i*12
		info.stsc = append(info.stsc, stscEntry{
			firstChunk:        binary.BigEndian.Uint32(payload[at : at+4]),
			samplesPerChunk:   binary.BigEndian.Uint32(payload[at+4 : at+8]),
			sampleDescription: binary.BigEndian.Uint32(payload[at+8 : at+12]),
		})
	}
}

func parseStco(data []byte, stco box, info *trackInfo) {
	payload := data[stco.payload:stco.end]
	if len(payload) < 8 {
		return
	}
	count := int(binary.BigEndian.Uint32(payload[4:8]))
	maxEntries := (len(payload) - 8) / 4
	if count > maxEntries {
		count = maxEntries
	}
	if count > 4096 {
		count = 4096
	}
	for i := 0; i < count; i++ {
		at := 8 + i*4
		info.chunkOffsets = append(info.chunkOffsets, uint64(binary.BigEndian.Uint32(payload[at:at+4])))
	}
}

func parseCo64(data []byte, co64 box, info *trackInfo) {
	payload := data[co64.payload:co64.end]
	if len(payload) < 8 {
		return
	}
	count := int(binary.BigEndian.Uint32(payload[4:8]))
	maxEntries := (len(payload) - 8) / 8
	if count > maxEntries {
		count = maxEntries
	}
	if count > 4096 {
		count = 4096
	}
	for i := 0; i < count; i++ {
		at := 8 + i*8
		info.chunkOffsets = append(info.chunkOffsets, binary.BigEndian.Uint64(payload[at:at+8]))
	}
}

func (t *trackInfo) sampleSizeAt(index int) int {
	if t.defaultSample > 0 {
		return t.defaultSample
	}
	if index >= 0 && index < len(t.sampleSizes) {
		return int(t.sampleSizes[index])
	}
	return 0
}

func (t *trackInfo) sampleSpans(limit int) []sampleSpan {
	if t.sampleCount > 0 && limit > t.sampleCount {
		limit = t.sampleCount
	}
	if limit <= 0 || len(t.chunkOffsets) == 0 || len(t.stsc) == 0 {
		return nil
	}
	out := make([]sampleSpan, 0, limit)
	stscIndex := 0
	sampleIndex := 0
	for chunkIndex := 1; chunkIndex <= len(t.chunkOffsets) && sampleIndex < limit; chunkIndex++ {
		for stscIndex+1 < len(t.stsc) && int(t.stsc[stscIndex+1].firstChunk) <= chunkIndex {
			stscIndex++
		}
		if t.stsc[stscIndex].firstChunk > uint32(chunkIndex) {
			break
		}
		perChunk := int(t.stsc[stscIndex].samplesPerChunk)
		if perChunk <= 0 {
			break
		}
		offset := t.chunkOffsets[chunkIndex-1]
		for j := 0; j < perChunk && sampleIndex < limit; j++ {
			size := t.sampleSizeAt(sampleIndex)
			if size <= 0 {
				break
			}
			out = append(out, sampleSpan{offset: int64(offset), size: int64(size)})
			offset += uint64(size)
			sampleIndex++
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// Detection
// ---------------------------------------------------------------------------

func analyzeTrack(f *os.File, track *trackInfo) trackAnalysis {
	if track.codec == "" {
		return trackAnalysis{unsupportedReason: "未识别的视频编码格式"}
	}
	if track.codec != "h264" && track.codec != "hevc" {
		return trackAnalysis{codec: track.codec, missingCtts: !track.hasCtts,
			unsupportedReason: "不支持的视频编码（" + track.codec + "），未判定 B 帧"}
	}
	var sps spsAnalysis
	if track.codec == "h264" {
		if nal, ok := h264SPSFromConfig(track.configData); ok {
			if parsed, err := parseH264SPS(nal); err == nil {
				sps = parsed
			}
		}
	} else {
		if nal, ok := hevcSPSFromConfig(track.configData); ok {
			if parsed, err := parseHEVCSPS(nal); err == nil {
				sps = parsed
			}
		}
	}
	hasB := sps.Known && sps.HasB
	method := sps.Method
	if !hasB {
		scanB, sampleSps, sampled := scanSamplesForB(f, track)
		if sampleSps != nil && sampleSps.Known && !sps.Known {
			sps = *sampleSps
			method = sps.Method
		}
		if scanB {
			hasB = true
			method = joinMethod(method, "slice_scan_b")
		} else if sampled > 0 {
			method = joinMethod(method, "slice_scan")
		}
	}
	if method == "" {
		method = "unknown"
	}
	missing := !track.hasCtts
	return trackAnalysis{
		codec:       track.codec,
		missingCtts: missing,
		hasB:        hasB,
		risk:        missing && hasB,
		method:      method,
	}
}

func joinMethod(base, extra string) string {
	if base == "" || base == "unknown" {
		return extra
	}
	return base + "+" + extra
}

func h264SPSFromConfig(avcc []byte) ([]byte, bool) {
	if len(avcc) < 7 {
		return nil, false
	}
	count := int(avcc[5] & 0x1f)
	pos := 6
	for i := 0; i < count; i++ {
		if pos+2 > len(avcc) {
			return nil, false
		}
		length := int(binary.BigEndian.Uint16(avcc[pos : pos+2]))
		pos += 2
		if length <= 0 || pos+length > len(avcc) {
			return nil, false
		}
		nal := avcc[pos : pos+length]
		pos += length
		if len(nal) > 0 && nal[0]&0x1f == 7 {
			return nal, true
		}
	}
	return nil, false
}

func hevcSPSFromConfig(hvcc []byte) ([]byte, bool) {
	if len(hvcc) < 23 {
		return nil, false
	}
	numArrays := int(hvcc[22])
	pos := 23
	for i := 0; i < numArrays && pos < len(hvcc); i++ {
		header := hvcc[pos]
		pos++
		nalType := header & 0x3f
		if pos+2 > len(hvcc) {
			break
		}
		count := int(binary.BigEndian.Uint16(hvcc[pos : pos+2]))
		pos += 2
		for j := 0; j < count; j++ {
			if pos+2 > len(hvcc) {
				return nil, false
			}
			length := int(binary.BigEndian.Uint16(hvcc[pos : pos+2]))
			pos += 2
			if length <= 0 || pos+length > len(hvcc) {
				return nil, false
			}
			nal := hvcc[pos : pos+length]
			pos += length
			if nalType == 33 || (len(nal) > 1 && (nal[0]>>1)&0x3f == 33) {
				return nal, true
			}
		}
	}
	return nil, false
}

func readNALLength(prefix []byte, lengthSize int) int {
	if lengthSize <= 0 || len(prefix) < lengthSize {
		return 0
	}
	value := 0
	for i := 0; i < lengthSize; i++ {
		value = (value << 8) | int(prefix[i])
	}
	return value
}

func scanSamplesForB(f *os.File, track *trackInfo) (bool, *spsAnalysis, int) {
	spans := track.sampleSpans(scanSampleLimit)
	if len(spans) == 0 {
		return false, nil, 0
	}
	var foundSPS *spsAnalysis
	sampled := 0
	for _, span := range spans {
		if span.size <= 0 {
			continue
		}
		readSize := span.size
		if readSize > maxSampleReadSize {
			readSize = maxSampleReadSize
		}
		buf := make([]byte, readSize)
		n, _ := f.ReadAt(buf, span.offset)
		if n <= 0 {
			continue
		}
		buf = buf[:n]
		sampled++
		pos := 0
		for pos+track.lengthSize <= len(buf) && int64(pos) < span.size {
			nalLen := readNALLength(buf[pos:pos+track.lengthSize], track.lengthSize)
			pos += track.lengthSize
			if nalLen <= 0 {
				break
			}
			avail := nalLen
			if pos+avail > len(buf) {
				avail = len(buf) - pos
			}
			if avail <= 0 {
				break
			}
			nal := buf[pos : pos+avail]
			if track.codec == "h264" {
				if foundSPS == nil && len(nal) > 0 && nal[0]&0x1f == 7 {
					if parsed, err := parseH264SPS(nal); err == nil && parsed.Known {
						copy := parsed
						foundSPS = &copy
					}
				}
				if isB, ok := h264SliceIsB(nal); ok && isB {
					return true, foundSPS, sampled
				}
			} else if track.codec == "hevc" {
				if foundSPS == nil && len(nal) > 1 && (nal[0]>>1)&0x3f == 33 {
					if parsed, err := parseHEVCSPS(nal); err == nil && parsed.Known {
						copy := parsed
						foundSPS = &copy
					}
				}
				if isB, ok := hevcSliceIsB(nal); ok && isB {
					return true, foundSPS, sampled
				}
			}
			if nalLen > avail {
				break
			}
			pos += nalLen
		}
	}
	return false, foundSPS, sampled
}
