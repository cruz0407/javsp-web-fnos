package videorepair

import (
	"context"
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
	if plan == nil || source == nil {
		return nil, failf(CodeInvalidRequest, "构建参数不完整")
	}
	if !rateInWhitelist(plan.Rate) {
		return nil, failf(CodeRateUncertain, "帧率不在白名单")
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
	// Intermediates are no longer needed once the remux succeeded.
	_ = os.Remove(rawPath)
	_ = os.Remove(mkvPath)
	emit("remux", plan.FrameCount, plan.FrameCount, "frame", 100)
	return &Candidate{Path: candPath, Size: candInfo.Size()}, nil
}
