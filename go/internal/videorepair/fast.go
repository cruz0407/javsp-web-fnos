package videorepair

import (
	"context"
	"math"
	"os"
	"strconv"
)

// Candidate files are single, fast-start MP4s produced by the local remux.
// Check each range against mdat without ever reading the samples themselves.
func checkMediaRanges(top []boxRef, size int64, tracks ...*trackBox) error {
	var start, end int64
	moov := false
	for _, box := range top {
		switch box.typ {
		case "moov":
			if moov {
				return failf(CodeCorrupt, "候选包含重复 moov")
			}
			moov = true
		case "mdat":
			if !moov || end != 0 {
				return failf(CodeCorrupt, "候选媒体数据布局异常")
			}
			start, end = box.offset+box.header, box.offset+box.size
		}
	}
	for _, track := range tracks {
		prev := start
		err := track.forEachSample(size, func(_ int, off int64, n int32) error {
			if n <= 0 || off < prev || off > end-int64(n) {
				return failf(CodeCorrupt, "候选样本位置超出媒体数据范围")
			}
			prev = off + int64(n)
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *Runner) checkFastMetadata(ctx context.Context, p *Plan, f *os.File, path string, top []boxRef, v, a *trackBox, movieTS, first, last int64, c *Checks) error {
	if err := checkMediaRanges(top, c.CandidateSize, v, a); err != nil {
		return err
	}
	if v.avcC == nil || p.VideoTrack != nil && !avcParamsCompatible(p.VideoTrack.avcC, v.avcC) {
		return failf(CodePayloadChanged, "候选视频配置与计划不一致")
	}
	if a.mdhdTS <= 0 || a.sampleCnt != p.AudioPackets || a.sttsCount != p.AudioPackets || a.sttsTicks != p.AudioTotalSamples {
		return failf(CodeAVDrift, "候选音频包数或采样时长与计划不一致")
	}
	if err := validateAudioEdit(a.elst, a.mdhdTS, movieTS, a.sttsTicks, p.AudioPriming, p.AudioTailDiscard); err != nil {
		return err
	}
	frame := float64(p.Rate.Den) / float64(p.Rate.Num)
	c.VideoStartDeltaMs = (float64(first)/float64(v.mdhdTS) - p.VideoPlannedStartSec) * 1000
	c.VideoEndDeltaMs = (float64(last)/float64(v.mdhdTS) + frame - p.VideoPlannedEndSec) * 1000
	if math.Abs(c.VideoStartDeltaMs) > 2+1000/float64(v.mdhdTS) || math.Abs(c.VideoEndDeltaMs) > 2+1000/float64(v.mdhdTS) {
		return failf(CodeAVDrift, "候选展示时长与计划不一致")
	}
	input, err := NewSourceFromFile(f, ".mp4")
	if err != nil {
		return err
	}
	input.Path = path
	meta, err := r.ffprobeJSON(ctx, input, false, true)
	if err != nil {
		return err
	}
	if len(meta.Streams) != 2 || len(meta.Chapters) != 0 {
		return failf(CodeUnsupportedTracks, "候选流结构与计划不一致")
	}
	video, audio := meta.Streams[0], meta.Streams[1]
	if video.CodecType != "video" || audio.CodecType != "audio" || !videoSignatureEqual(p.Video, videoInfoFromStream(video)) || !audioParamsEqual(p.Audio, audioInfoFromStream(audio, sha256Hex(a.esds))) {
		return failf(CodePayloadChanged, "候选音视频编码参数与计划不一致")
	}
	duration, err := strconv.ParseFloat(meta.Format.Duration, 64)
	if err != nil || duration <= 0 || math.IsNaN(duration) || math.Abs(duration-p.ContainerDurationSec) > math.Max(frame, 1024/float64(a.mdhdTS))+.002 {
		return failf(CodeAVDrift, "候选容器时长与计划不一致")
	}
	c.ContainerDurationMs = (duration - p.ContainerDurationSec) * 1000
	c.AudioPackets = a.sampleCnt
	c.AudioParamsOK = true
	return nil
}
