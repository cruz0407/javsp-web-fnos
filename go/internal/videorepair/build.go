package videorepair

import (
	"context"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// mkvmergeRebuildArgs builds the fixed rebuild argv. It deliberately omits
// --ui-language: the container's mkvmerge is built as a CLI-only binary without
// translation catalogues, so passing a language fails; default output is
// English and matches the "Progress: n%" parser.
func mkvmergeRebuildArgs(rate, outputName, rawName string) []string {
	return []string{"--output", outputName, "--default-duration", "0:" + rate + "p", rawName}
}

// Build runs the fixed three-step lossless rebuild inside workDir (private
// per-job directory created by the files layer):
//
//  1. ffmpeg extracts the H.264 Annex B stream from the source (ignore editlist);
//  2. mkvmerge rebuilds picture-order timestamps from the raw stream at RATE;
//  3. ffmpeg remuxes the rebuilt video with the original audio into candidate.part.
//
// It never writes outside workDir, never uses a shell and accepts only the
// whitelisted rational rate carried by the Plan (never a client string).
func (r *Runner) Build(ctx context.Context, plan *Plan, source *Source, workDir string, onProgress func(Progress)) (*Candidate, error) {
	return r.build(ctx, plan, source, workDir, onProgress, func(name string) {
		_ = os.Remove(filepath.Join(workDir, name))
	})
}

func (r *Runner) build(ctx context.Context, plan *Plan, source *Source, workDir string, onProgress func(Progress), removeIntermediate func(string)) (*Candidate, error) {
	if plan == nil || source == nil {
		return nil, failf(CodeInvalidRequest, "构建参数不完整")
	}
	if !rateSupported(plan.Rate) || plan.RateDerived != !rateInWhitelist(plan.Rate) {
		return nil, failf(CodeRateUncertain, "帧率不在支持范围")
	}
	if workDir == "" || !filepath.IsAbs(workDir) {
		return nil, failf(CodeInvalidRequest, "工作目录无效")
	}
	info, err := os.Stat(workDir)
	if err != nil || !info.IsDir() {
		return nil, failf(CodeInvalidRequest, "工作目录不存在")
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return nil, failf(CodeInvalidRequest, "工作目录不能是符号链接")
	}
	if runtime.GOOS == "linux" && info.Mode().Perm()&0o077 != 0 {
		return nil, failf(CodeInvalidRequest, "工作目录权限必须为 0700")
	}
	rawPath := filepath.Join(workDir, "raw.h264")
	mkvPath := filepath.Join(workDir, "rebuilt.mkv")
	candPath := filepath.Join(workDir, "candidate.part")
	for _, name := range []string{rawPath, mkvPath, candPath} {
		if _, serr := os.Lstat(name); serr == nil {
			return nil, failf(CodeConflict, "工作目录中已存在同名产物")
		}
	}
	emit := func(stage string, done, total int64, unit string, percent int) {
		if onProgress != nil {
			onProgress(Progress{Stage: stage, Done: done, Total: total, Unit: unit, Percent: percent})
		}
	}
	// Intermediates are unlinked as soon as the following step has consumed
	// them; the production callback also advises their pages before unlink.
	// Missing files on error cleanup are tolerated by every caller.
	removeIntermediateFile := func(name string) {
		if removeIntermediate != nil {
			removeIntermediate(name)
		}
	}
	stagnation := 180 * time.Second
	maxRaw := source.Size + source.Size/20 + 16<<20
	if maxRaw < 1<<20 {
		maxRaw = 1 << 20
	}

	// Step 1: extract Annex B raw H.264.
	extractArgs := []string{
		"-nostdin", "-n", "-v", "error", "-xerror", "-progress", "pipe:1", "-nostats",
		"-protocol_whitelist", "file", "-f", "mov", "-ignore_editlist", "1",
		"-i", source.Arg(), "-map", "0:v:0", "-an", "-sn", "-dn", "-c:v", "copy",
		"-bsf:v", "h264_mp4toannexb", "-f", "h264", "raw.h264",
	}
	res, err := r.Run(ctx, RunSpec{
		Tool: "ffmpeg", Args: extractArgs, Dir: workDir, ExtraFiles: source.ExtraFiles(),
		Stage: "extract", ProgressKind: "ffmpeg", TotalFrames: plan.FrameCount,
		Stagnation: stagnation, OnProgress: onProgress,
	})
	if err != nil {
		return nil, ensureErrorCode(err, CodeDecodeError)
	}
	if res.ExitCode != 0 || strings.TrimSpace(string(res.Stderr)) != "" {
		return nil, failf(CodeDecodeError, "抽流失败（退出码 %d）", res.ExitCode)
	}
	rawInfo, err := os.Lstat(rawPath)
	if err != nil || !rawInfo.Mode().IsRegular() || rawInfo.Size() <= 0 {
		return nil, failf(CodeDecodeError, "抽流产物缺失或为空")
	}
	if rawInfo.Size() > maxRaw {
		return nil, failf(CodeSizeDrift, "抽流产物超出预算")
	}
	emit("extract", plan.FrameCount, plan.FrameCount, "frame", 100)

	// Step 2: mkvmerge rebuilds AVC picture-order timestamps at the exact rate.
	// No --ui-language flag: the pinned CLI build installs no translation
	// catalogues (passing --ui-language fails with "no translation available");
	// mkvmerge's default output is English and the Progress parser expects it.
	mkvArgs := mkvmergeRebuildArgs(plan.Rate.String(), "rebuilt.mkv", "raw.h264")
	res, err = r.Run(ctx, RunSpec{
		Tool: "mkvmerge", Args: mkvArgs, Dir: workDir,
		Stage: "rebuild", ProgressKind: "mkvmerge", Stagnation: stagnation, OnProgress: onProgress,
	})
	if err != nil {
		return nil, ensureErrorCode(err, CodeToolWarning)
	}
	if res.ExitCode == 1 {
		return nil, failf(CodeToolWarning, "mkvmerge 报告警告（按合同拒绝）")
	}
	if res.ExitCode != 0 {
		return nil, failf(CodeToolWarning, "mkvmerge 重建失败（退出码 %d）", res.ExitCode)
	}
	mkvInfo, err := os.Lstat(mkvPath)
	if err != nil || !mkvInfo.Mode().IsRegular() || mkvInfo.Size() <= 0 {
		return nil, failf(CodeToolWarning, "重建产物缺失或为空")
	}
	if mkvInfo.Size() > rawInfo.Size()+rawInfo.Size()/4+16<<20 {
		return nil, failf(CodeSizeDrift, "重建产物超出预算")
	}
	emit("rebuild", 100, 100, "percent", 100)
	// mkvmerge already produced and validated rebuilt.mkv; raw.h264 is dead
	// before remux starts so it cannot stay resident with source/candidate.
	removeIntermediateFile("raw.h264")

	// Step 3: remux rebuilt video + original AAC audio into candidate.part.
	remuxArgs := []string{
		"-nostdin", "-n", "-v", "error", "-xerror", "-progress", "pipe:1", "-nostats",
		"-protocol_whitelist", "file", "-f", "matroska", "-i", "rebuilt.mkv",
		"-protocol_whitelist", "file", "-f", "mov", "-i", source.Arg(),
		"-map", "0:v:0", "-map", "1:a", "-map_metadata", "1",
		"-map_metadata:s:v:0", "1:s:v:0", "-map_metadata:s:a:0", "1:s:a:0",
		"-map_chapters", "-1", "-c", "copy", "-movflags", "+faststart", "-f", "mp4", "candidate.part",
	}
	res, err = r.Run(ctx, RunSpec{
		Tool: "ffmpeg", Args: remuxArgs, Dir: workDir, ExtraFiles: source.ExtraFiles(),
		Stage: "remux", ProgressKind: "ffmpeg", TotalFrames: plan.FrameCount,
		Stagnation: stagnation, OnProgress: onProgress,
	})
	if err != nil {
		return nil, ensureErrorCode(err, CodeDecodeError)
	}
	if res.ExitCode != 0 || strings.TrimSpace(string(res.Stderr)) != "" {
		return nil, failf(CodeDecodeError, "回封失败（退出码 %d）", res.ExitCode)
	}
	candInfo, err := os.Lstat(candPath)
	if err != nil || !candInfo.Mode().IsRegular() || candInfo.Size() <= 0 {
		return nil, failf(CodeDecodeError, "候选产物缺失或为空")
	}
	if candInfo.Size() > maxRaw {
		return nil, failf(CodeSizeDrift, "候选产物超出预算")
	}
	// The remux consumed rebuilt.mkv and produced a validated candidate: drop
	// the intermediate before any candidate edit/download or digest read.
	removeIntermediateFile("rebuilt.mkv")
	// A non-zero source video edit start (skip frames) is reproduced by a legal
	// single-segment rate-1 edit list on the candidate; the encoded frames stay
	// untouched (dropping leading display frames would break B-frame references
	// and change the AU hash set).
	if err := r.applyCandidateVideoEditSkip(candPath, plan); err != nil {
		return nil, err
	}
	emit("remux", plan.FrameCount, plan.FrameCount, "frame", 100)
	return &Candidate{Path: candPath, Size: candInfo.Size()}, nil
}

// applyCandidateVideoEditSkip rewrites the candidate MP4 video edit list so
// presentation starts at display frame plan.EditSkipFrames. The patch is in
// place (same elst box length), so no chunk offset moves: only media_time and
// segment_duration of the single video edit entry are rewritten. The segment
// duration is set to the presentation length after the skip (the convention
// the real 1.2 MHz Main sources use).
func (r *Runner) applyCandidateVideoEditSkip(path string, plan *Plan) error {
	if plan.EditSkipFrames <= 0 {
		return nil
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return failf(CodeSourceChanged, "无法打开候选以调整编辑表")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 {
		return failf(CodeSourceChanged, "候选产物无效")
	}
	limits := mp4LimitsForSourceSize(plan.SizeBytes)
	if plan.SizeBytes <= 0 {
		limits = mp4LimitsForSourceSize(info.Size())
	}
	moov, _, top, err := parseContainerFileFromReaderWithLimits(f, info.Size(), limits)
	if err != nil {
		return ensureErrorCode(err, CodePTSInvalid)
	}
	var moovRef boxRef
	found := false
	for _, box := range top {
		if box.typ == "moov" {
			moovRef, found = box, true
			break
		}
	}
	if !found {
		return failf(CodeCorrupt, "候选缺少 moov")
	}
	movieTS, err := mvhdTimescale(moov)
	if err != nil {
		return ensureErrorCode(err, CodePTSInvalid)
	}
	tracks, err := parseTracksWithLimits(moov, limits)
	if err != nil {
		return ensureErrorCode(err, CodePTSInvalid)
	}
	var video *trackBox
	for _, track := range tracks {
		if track.handler == "vide" {
			video = track
			break
		}
	}
	if video == nil {
		return failf(CodeUnsupportedTracks, "候选缺少视频轨")
	}
	if video.elst == nil || !video.hasElstRef {
		return failf(CodePTSInvalid, "候选缺少视频编辑表")
	}
	if len(video.elst.Entries) != 1 || video.elst.Entries[0].Rate != 0x00010000 {
		return failf(CodePTSInvalid, "候选编辑表不受支持")
	}
	sorted, maxEnd, err := candidateDisplayTimes(video)
	if err != nil {
		return err
	}
	skip := plan.EditSkipFrames
	if skip <= 0 || skip >= int64(len(sorted)) {
		return failf(CodePTSInvalid, "候选编辑跳过帧数异常")
	}
	newMediaTime := sorted[skip]
	if video.mdhdTS <= 0 || movieTS <= 0 || maxEnd <= newMediaTime || maxEnd > math.MaxInt64/movieTS {
		return failf(CodePTSInvalid, "候选展示时长无效")
	}
	segDur := ((maxEnd-newMediaTime)*movieTS + video.mdhdTS/2) / video.mdhdTS
	if segDur <= 0 {
		return failf(CodePTSInvalid, "候选展示时长无效")
	}
	payload := moovRef.offset + moovRef.header + int64(video.elstRef.start) + video.elstRef.header
	var buf [16]byte
	switch video.elst.Version {
	case 0:
		if newMediaTime > math.MaxInt32 || segDur > math.MaxUint32 {
			return failf(CodePTSInvalid, "候选编辑时间超出 32 位编辑表范围")
		}
		binary.BigEndian.PutUint32(buf[0:4], uint32(segDur))
		binary.BigEndian.PutUint32(buf[4:8], uint32(int32(newMediaTime)))
		if _, err := f.WriteAt(buf[:8], payload+8); err != nil {
			return failf(CodeRecoveryRequired, "候选编辑表写入失败")
		}
	case 1:
		binary.BigEndian.PutUint64(buf[0:8], uint64(segDur))
		binary.BigEndian.PutUint64(buf[8:16], uint64(newMediaTime))
		if _, err := f.WriteAt(buf[:16], payload+8); err != nil {
			return failf(CodeRecoveryRequired, "候选编辑表写入失败")
		}
	default:
		return failf(CodePTSInvalid, "候选编辑表版本不受支持")
	}
	if err := f.Sync(); err != nil {
		return failf(CodeRecoveryRequired, "候选编辑表落盘失败")
	}
	// Re-parse the patched file and require the rewrite to be visible.
	patched, _, _, err := parseContainerFileFromReaderWithLimits(f, info.Size(), limits)
	if err != nil {
		return ensureErrorCode(err, CodePTSInvalid)
	}
	patchedTracks, err := parseTracksWithLimits(patched, limits)
	if err != nil {
		return ensureErrorCode(err, CodePTSInvalid)
	}
	for _, track := range patchedTracks {
		if track.handler != "vide" || track.elst == nil || len(track.elst.Entries) != 1 {
			continue
		}
		entry := track.elst.Entries[0]
		if entry.MediaTime != newMediaTime || entry.SegmentDuration != segDur {
			return failf(CodeRecoveryRequired, "候选编辑表写入后校验不一致")
		}
		return nil
	}
	return failf(CodeRecoveryRequired, "候选编辑表写入后未找到")
}
