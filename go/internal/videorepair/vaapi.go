package videorepair

import (
	"context"
	"strconv"
	"strings"
)

// verifyVAAPI is only called during full verification, never to detect a device.
// hwdownload requires hardware surfaces; a silent software decode cannot pass.
// Only the null sink gets synthetic timestamps (source CTTS may be broken).
// No frame duplication/drop, no output file, no change to the ffprobe PTS gate.
func (r *Runner) verifyVAAPI(ctx context.Context, src *Source, threads int, device string, expected int64) error {
	if threads < 1 || threads > 2 {
		threads = 1
	}
	args := []string{"-nostdin", "-v", "error", "-xerror", "-nostats", "-progress", "pipe:1",
		"-protocol_whitelist", "file", "-hwaccel", "vaapi", "-hwaccel_device", device, "-hwaccel_output_format", "vaapi",
		"-threads", strconv.Itoa(threads), "-f", "mov", "-i", src.Arg(), "-map", "0:v:0", "-an", "-sn", "-dn",
		"-vf", "hwdownload,format=nv12,settb=1/30,setpts=N", "-fps_mode", "passthrough", "-f", "null", "-"}
	var count int64
	var ended bool
	result, err := r.Run(ctx, RunSpec{Tool: "ffmpeg", Args: args, ExtraFiles: src.ExtraFiles(), OnLine: func(line []byte) error {
		key, value, _ := strings.Cut(string(line), "=")
		switch key {
		case "frame":
			count, _ = strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		case "progress":
			ended = value == "end"
		}
		return nil
	}})
	if err != nil {
		return err
	}
	if result.ExitCode != 0 || len(result.Stderr) > 0 {
		return failf(CodeDecodeError, "ffmpeg VAAPI 全片解码或硬件帧下载失败（退出码 %d）", result.ExitCode)
	}
	if !ended || count != expected || count <= 0 {
		return failf(CodeDecodeError, "VAAPI 未报告完整的预期帧数")
	}
	return nil
}
