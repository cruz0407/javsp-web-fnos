package videorepair

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/videocompat"
)

// CurrentCheckVersion binds persisted verification evidence to this rule set
// (325: job + attempt + source/output digests + check_version).
const CurrentCheckVersion = 2

// SourceStat is the identity snapshot used for race detection and DB records.
// It never carries a path or file name.
type SourceStat struct {
	Dev     uint64 `json:"dev,omitempty"`
	Ino     uint64 `json:"ino,omitempty"`
	Size    int64  `json:"size"`
	MTimeNS int64  `json:"mtime_ns"`
	CTimeNS int64  `json:"ctime_ns,omitempty"`
	Mode    uint32 `json:"mode,omitempty"`
	UID     uint32 `json:"uid,omitempty"`
	GID     uint32 `json:"gid,omitempty"`
	Nlink   uint32 `json:"nlink,omitempty"`
}

// Source is the read-only media input. Production (Linux) uses an already
// opened fd exposed to tools as /proc/self/fd/3; tests on other platforms use
// Path. The extension is passed explicitly so .part candidates are analyzed as
// MP4 without guessing from the temporary name.
type Source struct {
	File  *os.File
	Path  string
	Ext   string
	Size  int64
	Stat  SourceStat
	UseFD bool
}

// NewSourceFromFile builds a Source from an already-opened file descriptor.
func NewSourceFromFile(f *os.File, ext string) (*Source, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, failf(CodeCorrupt, "无法读取文件信息")
	}
	st := statFromInfo(info)
	return &Source{
		File: f, Ext: normalizeExt(ext), Size: info.Size(), Stat: st,
		UseFD: runtime.GOOS == "linux",
	}, nil
}

// NewSourceFromPath opens a path (used by tests and preview lookup). Paths are
// never accepted from HTTP clients directly.
func NewSourceFromPath(path, ext string) (*Source, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, failf(CodeSourceChanged, "无法打开源视频")
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, failf(CodeCorrupt, "无法读取文件信息")
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, failf(CodeUnsupportedTracks, "不是普通文件")
	}
	st := statFromInfo(info)
	return &Source{File: f, Path: path, Ext: normalizeExt(ext), Size: info.Size(), Stat: st}, nil
}

func normalizeExt(ext string) string {
	ext = strings.ToLower(strings.TrimSpace(ext))
	if ext == "" {
		return ".mp4"
	}
	if !strings.HasPrefix(ext, ".") {
		ext = "." + ext
	}
	return ext
}

// Close releases an fd-owned source.
func (s *Source) Close() {
	if s != nil && s.File != nil {
		_ = s.File.Close()
		s.File = nil
	}
}

// Arg returns the argument passed to ffmpeg/ffprobe: the inherited fd on
// Linux, or the internal path on development platforms.
func (s *Source) Arg() string {
	if s == nil {
		return ""
	}
	if s.UseFD && s.File != nil {
		return "/proc/self/fd/3"
	}
	return s.Path
}

// ExtraFiles returns the fd list for tool startup (source at fd 3).
func (s *Source) ExtraFiles() []*os.File {
	if s != nil && s.UseFD && s.File != nil {
		return []*os.File{s.File}
	}
	return nil
}

// ReaderAt returns the underlying reader at.
func (s *Source) ReaderAt() io.ReaderAt {
	if s != nil && s.File != nil {
		return s.File
	}
	return nil
}

// Identity is the stable source key (device+inode; hashed path fallback).
func (s *Source) Identity() string {
	if s.Stat.Ino != 0 || s.Stat.Dev != 0 {
		return fmt.Sprintf("dev:%d:ino:%d", s.Stat.Dev, s.Stat.Ino)
	}
	sum := sha256.Sum256([]byte(s.Path))
	return "path:" + hex.EncodeToString(sum[:8])
}

// ---------------------------------------------------------------------------
// ffprobe JSON view
// ---------------------------------------------------------------------------

type ffDisposition map[string]int

type ffSideData struct {
	SideDataType string  `json:"side_data_type"`
	Rotation     float64 `json:"rotation"`
}

type ffStream struct {
	Index              int               `json:"index"`
	CodecName          string            `json:"codec_name"`
	CodecType          string            `json:"codec_type"`
	CodecTagString     string            `json:"codec_tag_string"`
	Profile            string            `json:"profile"`
	Level              int               `json:"level"`
	Width              int               `json:"width"`
	Height             int               `json:"height"`
	PixFmt             string            `json:"pix_fmt"`
	SampleAspectRatio  string            `json:"sample_aspect_ratio"`
	DisplayAspectRatio string            `json:"display_aspect_ratio"`
	FieldOrder         string            `json:"field_order"`
	ColorRange         string            `json:"color_range"`
	ColorSpace         string            `json:"color_space"`
	ColorTransfer      string            `json:"color_transfer"`
	ColorPrimaries     string            `json:"color_primaries"`
	RFrameRate         string            `json:"r_frame_rate"`
	AvgFrameRate       string            `json:"avg_frame_rate"`
	TimeBase           string            `json:"time_base"`
	StartTime          string            `json:"start_time"`
	Duration           string            `json:"duration"`
	NbFrames           string            `json:"nb_frames"`
	HasBFrames         int               `json:"has_b_frames"`
	SampleRate         string            `json:"sample_rate"`
	Channels           int               `json:"channels"`
	ChannelLayout      string            `json:"channel_layout"`
	Tags               map[string]string `json:"tags"`
	Disposition        ffDisposition     `json:"disposition"`
	SideDataList       []ffSideData      `json:"side_data_list"`
}

type ffFormat struct {
	FormatName string            `json:"format_name"`
	Duration   string            `json:"duration"`
	StartTime  string            `json:"start_time"`
	Size       string            `json:"size"`
	Tags       map[string]string `json:"tags"`
}

type ffProbe struct {
	Streams  []ffStream `json:"streams"`
	Format   ffFormat   `json:"format"`
	Chapters []any      `json:"chapters"`
}

func (r *Runner) ffprobeJSON(ctx context.Context, src *Source, ignoreEdit, chapters bool) (*ffProbe, error) {
	args := []string{"-v", "error", "-protocol_whitelist", "file", "-threads", strconv.Itoa(decodeThreadCount(r.Policy().DecodeThreads)), "-f", "mov"}
	if ignoreEdit {
		args = append(args, "-ignore_editlist", "1")
	}
	args = append(args, "-show_streams", "-show_format")
	if chapters {
		args = append(args, "-show_chapters")
	}
	args = append(args, "-of", "json", src.Arg())
	res, err := r.Run(ctx, RunSpec{
		Tool: "ffprobe", Args: args, ExtraFiles: src.ExtraFiles(),
		Capture: true, MaxCapture: 4 << 20, Stagnation: 30 * time.Second, MaxStderr: 8 << 10,
	})
	if err != nil {
		return nil, err
	}
	if res.ExitCode != 0 {
		return nil, failf(CodeUnsupportedContain, "媒体探测失败（退出码 %d）", res.ExitCode)
	}
	if len(res.Stderr) > 0 && strings.TrimSpace(string(res.Stderr)) != "" {
		return nil, failf(CodeUnsupportedContain, "媒体探测报告错误")
	}
	var out ffProbe
	if err := json.Unmarshal(res.Stdout, &out); err != nil {
		return nil, failf(CodeUnsupportedContain, "媒体探测输出无法解析")
	}
	return &out, nil
}

// ---------------------------------------------------------------------------
// Plan
// ---------------------------------------------------------------------------

// VideoInfo is the safe persisted signature of the video stream.
type VideoInfo struct {
	Codec          string `json:"codec"`
	Profile        string `json:"profile"`
	Level          int    `json:"level"`
	Width          int    `json:"width"`
	Height         int    `json:"height"`
	PixFmt         string `json:"pix_fmt"`
	SAR            string `json:"sar"`
	FieldOrder     string `json:"field_order"`
	ColorRange     string `json:"color_range"`
	ColorSpace     string `json:"color_space"`
	ColorTransfer  string `json:"color_transfer"`
	ColorPrimaries string `json:"color_primaries"`
	Language       string `json:"language,omitempty"`
	Title          string `json:"title,omitempty"`
	Default        bool   `json:"default"`
}

// AudioInfo is the safe persisted signature of the AAC stream.
type AudioInfo struct {
	Codec         string `json:"codec"`
	Profile       string `json:"profile"`
	SampleRate    int    `json:"sample_rate"`
	Channels      int    `json:"channels"`
	ChannelLayout string `json:"channel_layout"`
	Language      string `json:"language,omitempty"`
	Title         string `json:"title,omitempty"`
	Default       bool   `json:"default"`
	ESDSHash      string `json:"esds_hash"`
}

// Plan is the complete output of Probe. Only the safe JSON fields are stored
// in checks/audit; raw tags/probes never leave the engine.
type Plan struct {
	CheckVersion           int               `json:"check_version"`
	Code                   Code              `json:"code,omitempty"`
	Detail                 string            `json:"detail,omitempty"`
	Variant                string            `json:"variant,omitempty"`
	Rate                   Rate              `json:"rate"`
	RateDerived            bool              `json:"rate_derived,omitempty"`
	RateText               string            `json:"rate_text"`
	Timescale              int64             `json:"timescale"`
	FrameCount             int64             `json:"frame_count"`
	EditSkipFrames         int64             `json:"edit_skip_frames,omitempty"`
	EditSkipTicks          int64             `json:"edit_skip_ticks,omitempty"`
	Video                  VideoInfo         `json:"video"`
	Audio                  AudioInfo         `json:"audio"`
	AudioPriming           int64             `json:"audio_priming"`
	AudioTailDiscard       int64             `json:"audio_tail_discard"`
	AudioPackets           int64             `json:"audio_packets"`
	AudioTotalSamples      int64             `json:"audio_total_samples"`
	AudioEffectiveStartSec float64           `json:"audio_effective_start_seconds"`
	AudioEffectiveEndSec   float64           `json:"audio_effective_end_seconds"`
	VideoPlannedStartSec   float64           `json:"video_planned_start_seconds"`
	VideoPlannedEndSec     float64           `json:"video_planned_end_seconds"`
	ContainerDurationSec   float64           `json:"container_duration_seconds"`
	DurationSec            float64           `json:"duration_seconds"`
	SizeBytes              int64             `json:"size_bytes"`
	SourceKey              string            `json:"source_key"`
	SourceStat             SourceStat        `json:"source_stat"`
	GlobalTags             map[string]string `json:"-"`
	Tools                  ToolVersions      `json:"tools,omitempty"`
	MovieTimescale         int64             `json:"-"`
	VideoEdit              *elstInfo         `json:"-"`
	AudioEdit              *elstInfo         `json:"-"`
	VideoTrack             *trackBox         `json:"-"`
	AudioTrack             *trackBox         `json:"-"`
}

// Media info field values shared by Probe and Verify.
func videoInfoFromStream(s ffStream) VideoInfo {
	return VideoInfo{
		Codec: s.CodecName, Profile: s.Profile, Level: s.Level, Width: s.Width, Height: s.Height,
		PixFmt: s.PixFmt, SAR: s.SampleAspectRatio, FieldOrder: s.FieldOrder,
		ColorRange: s.ColorRange, ColorSpace: s.ColorSpace,
		ColorTransfer: s.ColorTransfer, ColorPrimaries: s.ColorPrimaries,
		Language: s.Tags["language"], Title: s.Tags["title"], Default: s.Disposition["default"] == 1,
	}
}

func audioInfoFromStream(s ffStream, esdsHash string) AudioInfo {
	rate, _ := strconv.Atoi(s.SampleRate)
	return AudioInfo{
		Codec: s.CodecName, Profile: s.Profile, SampleRate: rate,
		Channels: s.Channels, ChannelLayout: s.ChannelLayout,
		Language: s.Tags["language"], Title: s.Tags["title"],
		Default: s.Disposition["default"] == 1, ESDSHash: esdsHash,
	}
}

var allowedFormatTags = map[string]bool{
	"major_brand": true, "minor_version": true, "compatible_brands": true, "encoder": true,
	"title": true, "artist": true, "album": true, "album_artist": true, "composer": true,
	"comment": true, "genre": true, "date": true, "creation_time": true, "copyright": true,
	"description": true, "grouping": true, "lyrics": true,
}

var allowedStreamTags = map[string]bool{
	"language": true, "handler_name": true, "encoder": true, "vendor_id": true,
	"creation_time": true, "title": true,
}

func checkTags(tags map[string]string, allowed map[string]bool) bool {
	for key := range tags {
		if !allowed[key] {
			return false
		}
	}
	return true
}

func splitRational(text string) (num, den int64, ok bool) {
	parts := strings.Split(strings.TrimSpace(text), "/")
	if len(parts) != 2 {
		return 0, 0, false
	}
	num, ok1 := parsePositiveInt(parts[0])
	den, ok2 := parsePositiveInt(parts[1])
	if !ok1 || !ok2 || num == 0 || den == 0 {
		return 0, 0, false
	}
	return num, den, true
}

// Probe performs the bounded preflight read (no full-film decode, no writes):
// Go box/timing checks plus two ffprobe views and the 319 detector. It returns
// a classified Code for ineligible files (NOT_RISK, UNSUPPORTED_*, EDIT_UNSAFE,
// RATE_UNCERTAIN, CORRUPT_CONTAINER, etc.).
func (r *Runner) Probe(ctx context.Context, src *Source) (*Plan, error) {
	if src == nil {
		return nil, failf(CodeUnsupportedTracks, "缺少源文件")
	}
	plan := &Plan{
		CheckVersion: CurrentCheckVersion,
		SizeBytes:    src.Size,
		SourceKey:    src.Identity(),
		SourceStat:   src.Stat,
		Tools:        versionsFromRunner(r),
	}
	fail := func(code Code, format string, args ...any) (*Plan, error) {
		plan.Code = code
		plan.Detail = fmt.Sprintf(format, args...)
		return plan, &Error{Code: code, Detail: plan.Detail}
	}
	reader := src.ReaderAt()
	if reader == nil {
		return fail(CodeSourceChanged, "缺少可读文件描述符")
	}
	ext := src.Ext
	if ext != ".mp4" && ext != ".m4v" {
		if ext == ".mov" {
			return fail(CodeUnsupportedContain, "首版仅支持非分片 MP4，MOV 已跳过")
		}
		return fail(CodeUnsupportedContain, "仅支持 MP4 容器")
	}
	if src.Size <= 0 {
		return fail(CodeCorrupt, "文件大小无效")
	}
	if !sourceSizeSupported(src.Size) {
		return fail(CodeTooLarge, "源文件超过 %d GiB 支持上限", mp4MaxSourceSize>>30)
	}
	limits := mp4LimitsForSourceSize(src.Size)
	moov, fileSize, top, err := parseContainerFileFromReaderWithLimits(reader, src.Size, limits)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	hasFtyp := false
	for _, box := range top {
		if box.typ == "ftyp" {
			hasFtyp = true
		}
	}
	if !hasFtyp {
		return fail(CodeUnsupportedContain, "缺少 ftyp 头")
	}
	movieTS, err := mvhdTimescale(moov)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	plan.MovieTimescale = movieTS
	tracks, err := parseTracksWithLimits(moov, limits)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	var videoTrack, audioTrack *trackBox
	videoCount, audioCount := 0, 0
	for _, track := range tracks {
		switch track.handler {
		case "vide":
			videoCount++
			if videoTrack == nil {
				videoTrack = track
			}
		case "soun":
			audioCount++
			if audioTrack == nil {
				audioTrack = track
			}
		default:
			return fail(CodeUnsupportedTracks, "包含不支持的数据/字幕/附件轨")
		}
	}
	if videoCount != 1 {
		return fail(CodeUnsupportedTracks, "视频轨数量不是 1")
	}
	if audioCount != 1 {
		return fail(CodeUnsupportedTracks, "音频轨数量不是 1（无音轨或多音轨已跳过）")
	}
	if !videoTrack.hasDref || !videoTrack.drefSelf {
		return fail(CodeUnsupportedTracks, "视频轨不是自包含数据引用")
	}
	if !audioTrack.hasDref || !audioTrack.drefSelf {
		return fail(CodeUnsupportedTracks, "音频轨不是自包含数据引用")
	}
	plan.VideoTrack = videoTrack
	plan.AudioTrack = audioTrack
	plan.VideoEdit = videoTrack.elst
	plan.AudioEdit = audioTrack.elst
	plan.Timescale = videoTrack.mdhdTS
	plan.FrameCount = videoTrack.sampleCnt
	plan.DurationSec = float64(videoTrack.sttsTicks) / float64(videoTrack.mdhdTS)

	// Two ffprobe views: default presentation and ignore-edit physical view.
	defView, err := r.ffprobeJSON(ctx, src, false, true)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	physView, err := r.ffprobeJSON(ctx, src, true, false)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	if len(defView.Chapters) > 0 {
		return fail(CodeUnsupportedTracks, "包含章节，首版跳过")
	}
	if brand := strings.TrimSpace(defView.Format.Tags["major_brand"]); brand == "qt" || brand == "qt  " {
		return fail(CodeUnsupportedContain, "QuickTime MOV 已跳过")
	}
	if !checkTags(defView.Format.Tags, allowedFormatTags) {
		return fail(CodeUnsupportedMeta, "包含未列入白名单的全局元数据")
	}
	var videoStream, audioStream *ffStream
	for i := range defView.Streams {
		stream := &defView.Streams[i]
		switch stream.CodecType {
		case "video":
			if stream.Disposition["attached_pic"] == 1 {
				return fail(CodeUnsupportedTracks, "包含封面图轨")
			}
			if videoStream != nil {
				return fail(CodeUnsupportedTracks, "存在多个视频流")
			}
			videoStream = stream
		case "audio":
			if audioStream != nil {
				return fail(CodeUnsupportedTracks, "存在多个音频流")
			}
			audioStream = stream
		default:
			return fail(CodeUnsupportedTracks, "包含字幕或数据流")
		}
		if !checkTags(stream.Tags, allowedStreamTags) {
			return fail(CodeUnsupportedMeta, "包含未列入白名单的流元数据")
		}
		if len(stream.SideDataList) > 0 {
			for _, sd := range stream.SideDataList {
				if sd.Rotation != 0 && int(sd.Rotation)%360 != 0 {
					return fail(CodeUnsupportedVideo, "视频包含旋转矩阵")
				}
			}
		}
	}
	if videoStream == nil || audioStream == nil {
		return fail(CodeUnsupportedTracks, "缺少视频或音频流")
	}
	if rotate := strings.TrimSpace(videoStream.Tags["rotate"]); rotate != "" && rotate != "0" {
		return fail(CodeUnsupportedVideo, "视频包含旋转标记")
	}
	// Video codec/format contract.
	if videoStream.CodecName != "h264" || videoStream.CodecTagString != "avc1" {
		return fail(CodeUnsupportedVideo, "仅支持 H.264 avc1 8-bit")
	}
	if videoStream.Profile != "High" && videoStream.Profile != "Main" {
		return fail(CodeUnsupportedVideo, "仅支持 H.264 Main/High profile")
	}
	if videoStream.Width <= 0 || videoStream.Height <= 0 || videoStream.Width > 1920 || videoStream.Height > 1080 {
		return fail(CodeUnsupportedVideo, "分辨率超出自持范围（≤1920×1080）")
	}
	if videoStream.PixFmt != "yuv420p" {
		return fail(CodeUnsupportedVideo, "仅支持 yuv420p 8-bit")
	}
	if videoStream.FieldOrder != "progressive" {
		return fail(CodeUnsupportedVideo, "仅支持逐行扫描视频")
	}
	if videoStream.SampleAspectRatio != "" && videoStream.SampleAspectRatio != "1:1" && videoStream.SampleAspectRatio != "N/A" {
		// Non-square pixels are accepted but must stay identical in verify.
		if _, _, ok := splitRational(videoStream.SampleAspectRatio); !ok {
			return fail(CodeUnsupportedVideo, "样本宽高比无法解析")
		}
	}
	plan.Video = videoInfoFromStream(*videoStream)
	// Audio contract.
	if audioStream.CodecName != "aac" || audioStream.Profile != "LC" || audioStream.CodecTagString != "mp4a" {
		return fail(CodeUnsupportedAudio, "仅支持 AAC-LC 音频")
	}
	if audioStream.Channels < 1 || audioStream.Channels > 2 || audioStream.ChannelLayout == "" {
		return fail(CodeUnsupportedAudio, "仅支持单/双声道 AAC-LC")
	}
	if audioStream.SampleRate == "" {
		return fail(CodeUnsupportedAudio, "音频采样率缺失")
	}
	esdsSum := sha256.Sum256(audioTrack.esds)
	esdsHash := hex.EncodeToString(esdsSum[:])
	if len(audioTrack.esds) == 0 {
		return fail(CodeUnsupportedAudio, "音频缺少 esds/ASC 配置")
	}
	if audioStream.Profile == "__conflict__" || videoStream.Profile == "__conflict__" {
		return fail(CodeCorrupt, "默认视图与忽略编辑表视图的流参数冲突")
	}
	plan.Audio = audioInfoFromStream(*audioStream, esdsHash)
	if parsedNB, perr := strconv.ParseInt(strings.TrimSpace(videoStream.NbFrames), 10, 64); perr == nil && parsedNB != videoTrack.sampleCnt {
		return fail(CodeCorrupt, "nb_frames 与 stsz 样本数不一致")
	}
	crossCheckStreams(physView, videoStream, audioStream)

	// 319 detector on the same open fd (bounded sample read only).
	analysis := videocompat.AnalyzeFile(src.File, ".mp4")
	if src.File == nil {
		if f, oerr := os.Open(src.Path); oerr == nil {
			analysis = videocompat.AnalyzeFile(f, ".mp4")
			_ = f.Close()
		}
	}
	switch {
	case analysis.State == "missing":
		return fail(CodeSourceChanged, "源文件不可读取")
	case analysis.State == "error":
		return plan, failWith(plan, CodeCorrupt, "兼容性检测读取失败")
	case analysis.State == "unsupported":
		return fail(CodeUnsupportedVideo, "兼容性检测不支持该文件")
	}
	if !analysis.MissingCtts {
		return fail(CodeNotRisk, "视频已有 ctts，不在无损修复范围")
	}
	if !analysis.HasBFrames || !analysis.Risk {
		return fail(CodeNotRisk, "缺少 ctts 但未检测到 B 帧，无需修复")
	}
	if videoTrack.ctts != nil {
		return fail(CodeNotRisk, "检测到 ctts 样本表，无需修复")
	}
	if audioTrack == nil || audioTrack.sttsTicks <= 0 || audioTrack.sttsCount <= 0 {
		return fail(CodeCorrupt, "音频样本表无效")
	}
	// Rate determination: integer sample table + exact unique evidence.
	rate, rateErr := rateUniqueness(videoTrack, videoStream.AvgFrameRate, videoStream.RFrameRate)
	if rateErr != nil {
		return fail(CodeOf(rateErr), "%s", DetailOf(rateErr))
	}
	plan.Rate = rate
	plan.RateDerived = !rateInWhitelist(rate)
	plan.RateText = rate.String()
	plan.Variant = variantForRate(rate, videoStream.Profile)
	// Sample table consistency.
	if videoTrack.sttsCount != videoTrack.sampleCnt {
		return fail(CodeCorrupt, "stts 与 stsz 样本数不一致")
	}
	// Source video edit list: single segment, rate 1, whole-frame start; a
	// non-zero start skips the leading presentation frames.
	edit, err := validateVideoEdit(videoTrack, movieTS, rate)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	plan.EditSkipFrames = edit.SkipFrames
	plan.EditSkipTicks = edit.SkipTicks
	// Audio priming/tail from the presentation view (bounded first/last probe).
	firstPacket, err := r.audioEdgePacket(ctx, src, true, 0)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	if firstPacket == nil {
		return fail(CodeCorrupt, "无法读取首个音频包")
	}
	priming := firstPacket.SkipSamples
	tailDiscard := int64(0)
	containerDur, _ := strconv.ParseFloat(defView.Format.Duration, 64)
	var lastPacket *edgePacket
	if containerDur > 0.5 {
		if pkt, lerr := r.audioEdgePacket(ctx, src, false, containerDur-0.5); lerr == nil && pkt != nil {
			lastPacket = pkt
			tailDiscard = pkt.DiscardPadding
			plan.AudioTailDiscard = tailDiscard
		}
	}
	plan.AudioPriming = priming
	plan.AudioTotalSamples = audioTrack.sttsTicks
	plan.AudioPackets = audioTrack.sttsCount
	if err := validateAudioEdit(audioTrack.elst, audioTrack.mdhdTS, movieTS, audioTrack.sttsTicks, priming, tailDiscard); err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	plan.AudioEffectiveStartSec = float64(firstPacket.PTS+firstPacket.SkipSamples) / float64(audioTrack.mdhdTS)
	if lastPacket != nil {
		plan.AudioEffectiveEndSec = float64(lastPacket.PTS+lastPacket.Duration-lastPacket.DiscardPadding) / float64(audioTrack.mdhdTS)
	} else {
		plan.AudioEffectiveEndSec = float64(audioTrack.sttsTicks-priming-tailDiscard) / float64(audioTrack.mdhdTS)
	}
	plan.VideoPlannedStartSec = 0
	presentationFrames := videoTrack.sampleCnt - edit.SkipFrames
	plan.VideoPlannedEndSec = float64(presentationFrames) * float64(rate.Den) / float64(rate.Num)
	plan.ContainerDurationSec = containerDur
	if durationLimitExceeded(containerDur, plan.DurationSec, limits) {
		return fail(CodeTooLarge, "视频时长异常或超过上限（%d 小时）", limits.MaxDurationSec/3600)
	}
	plan.GlobalTags = map[string]string{}
	for key, value := range defView.Format.Tags {
		switch key {
		case "major_brand", "minor_version", "compatible_brands", "encoder":
			continue
		}
		plan.GlobalTags[key] = value
	}
	_ = fileSize
	return plan, nil
}

func failWith(plan *Plan, code Code, detail string) error {
	plan.Code = code
	plan.Detail = detail
	return &Error{Code: code, Detail: detail}
}

func versionsFromRunner(r *Runner) ToolVersions {
	if r == nil {
		return ToolVersions{}
	}
	return r.CachedVersions()
}

func variantForRate(rate Rate, profile string) string {
	return profile + "-" + rate.String()
}

// crossCheckStreams enforces that the default and ignore-edit views agree on
// track identity/codec parameters; only start/duration may differ due to edits.
func crossCheckStreams(phys *ffProbe, video, audio *ffStream) {
	if phys == nil {
		return
	}
	for i := range phys.Streams {
		stream := &phys.Streams[i]
		switch stream.CodecType {
		case "video":
			if video != nil && (stream.CodecName != video.CodecName || stream.Width != video.Width ||
				stream.Height != video.Height || stream.PixFmt != video.PixFmt || stream.Profile != video.Profile) {
				video.Profile = "__conflict__"
			}
		case "audio":
			if audio != nil && (stream.CodecName != audio.CodecName || stream.SampleRate != audio.SampleRate ||
				stream.Channels != audio.Channels || stream.Profile != audio.Profile) {
				audio.Profile = "__conflict__"
			}
		}
	}
}

// audioEdgePacket reads one audio packet from the start (fromStart) or from
// startSec onward in the normal presentation view.
type edgePacket struct {
	PTS            int64
	Duration       int64
	SkipSamples    int64
	DiscardPadding int64
}

func (r *Runner) audioEdgePacket(ctx context.Context, src *Source, fromStart bool, startSec float64) (*edgePacket, error) {
	args := []string{"-v", "error", "-protocol_whitelist", "file", "-f", "mov", "-select_streams", "a:0", "-show_packets",
		"-show_entries", "packet=pts,duration:packet_side_data=side_data_type,skip_samples,discard_padding"}
	interval := "%+#1"
	if fromStart {
		interval = "%+#1"
	} else {
		interval = fmt.Sprintf("%.3f%%+1.0", startSec)
	}
	args = append(args, "-of", "compact=p=0:nk=0", "-read_intervals", interval, src.Arg())
	var last *edgePacket
	err := func() error {
		res, runErr := r.Run(ctx, RunSpec{
			Tool: "ffprobe", Args: args, ExtraFiles: src.ExtraFiles(),
			Stagnation: 30 * time.Second, MaxStderr: 4 << 10,
			OnLine: func(line []byte) error {
				fields := parseCompactFields(string(line))
				if _, ok := fields["pts"]; !ok {
					return nil
				}
				pkt := &edgePacket{}
				pkt.PTS, _ = strconv.ParseInt(fields["pts"], 10, 64)
				pkt.Duration, _ = strconv.ParseInt(fields["duration"], 10, 64)
				for key, value := range fields {
					switch {
					case strings.HasSuffix(key, ":skip_samples"):
						pkt.SkipSamples, _ = strconv.ParseInt(value, 10, 64)
					case strings.HasSuffix(key, ":discard_padding"):
						pkt.DiscardPadding, _ = strconv.ParseInt(value, 10, 64)
					}
				}
				last = pkt
				return nil
			},
		})
		if runErr != nil {
			return runErr
		}
		if res.ExitCode != 0 {
			return failf(CodeUnsupportedContain, "音频包探测失败")
		}
		return nil
	}()
	if err != nil {
		return nil, err
	}
	if fromStart {
		// %+#1 returns one packet; keep that one.
	}
	return last, nil
}

func parseCompactFields(line string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.Split(line, "|") {
		if key, value, ok := strings.Cut(part, "="); ok {
			out[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	return out
}

// parseContainerFileFromReader mirrors parseContainerFile for an io.ReaderAt
// and derives limits from fileSize (used by tests and standalone callers).
func parseContainerFileFromReader(r io.ReaderAt, fileSize int64) ([]byte, int64, []boxRef, error) {
	return parseContainerFileFromReaderWithLimits(r, fileSize, mp4LimitsForSourceSize(fileSize))
}

// parseContainerFileFromReaderWithLimits parses a container using explicit
// size-derived limits so Probe, candidate parsing and source parsing agree.
func parseContainerFileFromReaderWithLimits(r io.ReaderAt, fileSize int64, lim mp4Limits) ([]byte, int64, []boxRef, error) {
	if !sourceSizeSupported(fileSize) {
		return nil, 0, nil, failf(CodeTooLarge, "文件大小超出修复范围")
	}
	top, err := readTopBoxes(r, fileSize)
	if err != nil {
		return nil, 0, nil, err
	}
	var moovRef *boxRef
	for i := range top {
		switch top[i].typ {
		case "moov":
			if moovRef == nil {
				moovRef = &top[i]
			}
		case "moof":
			return nil, 0, nil, failf(CodeFragmented, "分片 MP4 不受支持")
		}
	}
	if moovRef == nil {
		return nil, 0, nil, failf(CodeCorrupt, "未找到 moov")
	}
	if moovRef.payloadSize() <= 0 || moovRef.payloadSize() > lim.MaxMoovBytes {
		return nil, 0, nil, failf(CodeCorrupt, "moov 大小异常")
	}
	moov := make([]byte, moovRef.payloadSize())
	n, rerr := r.ReadAt(moov, moovRef.offset+moovRef.header)
	if rerr != nil && int64(n) != int64(len(moov)) {
		return nil, 0, nil, failf(CodeCorrupt, "读取 moov 失败")
	}
	return moov, fileSize, top, nil
}

// IsValidExtension reports whether a file name extension can enter repair.
func IsValidExtension(ext string) bool {
	switch strings.ToLower(filepath.Ext("x" + ext)) {
	case ".mp4", ".m4v", ".mov":
		return true
	}
	return ext == ".mp4"
}

// ErrPlatformDisabled is returned by the writing pipeline on non-Linux hosts.
var ErrPlatformDisabled = &Error{Code: CodePlatformUnsupported, Detail: "当前平台不支持同盘原子替换，仅可只读探测/验证"}

func errnoSafe(err error) string {
	if err == nil {
		return ""
	}
	return "操作失败"
}

// ensureErrorCode is a helper to keep errors classified.
func ensureErrorCode(err error, fallback Code) error {
	if err == nil {
		return nil
	}
	var target *Error
	if errors.As(err, &target) {
		return err
	}
	return &Error{Code: fallback, Detail: "处理失败", Err: err}
}
