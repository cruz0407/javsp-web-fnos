package videorepair

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"javsp-go/internal/videocompat"
)

// Candidate is the rebuilt MP4 produced inside a private work directory. It
// carries the explicit .mp4 semantic extension even while the file is named
// candidate.part.
type Candidate struct {
	Path   string
	Size   int64
	SHA256 string
}

// Checks is the persisted, path-free verification evidence for one attempt.
// It binds the source/candidate digests and check_version (325).
type Checks struct {
	Quick                 bool     `json:"quick,omitempty"`
	CheckVersion          int      `json:"check_version"`
	Passed                bool     `json:"passed"`
	StructureOK           bool     `json:"structure_ok"`
	CandidateHasCtts      bool     `json:"candidate_has_ctts"`
	CttsSamples           int64    `json:"ctts_samples"`
	CttsHasNonzero        bool     `json:"ctts_has_nonzero"`
	SourceFrames          int64    `json:"source_frames"`
	CandidateFrames       int64    `json:"candidate_frames"`
	EditSkipFrames        int64    `json:"edit_skip_frames,omitempty"`
	PresentationFrames    int64    `json:"presentation_frames,omitempty"`
	SourceHasB            bool     `json:"source_has_b"`
	CandidateHasB         bool     `json:"candidate_has_b"`
	SourceRegressions     int64    `json:"source_regressions"`
	CandidateRegressions  int64    `json:"candidate_regressions"`
	CandidateDuplicates   int64    `json:"candidate_duplicates"`
	MaxPTSDeviationMs     float64  `json:"max_pts_deviation_ms"`
	SampleTimelineDrift   float64  `json:"sample_timeline_drift_ticks"`
	VideoPayloadOK        bool     `json:"video_payload_ok"`
	SourceAUs             int64    `json:"source_aus"`
	CandidateAUs          int64    `json:"candidate_aus"`
	AudioPayloadOK        bool     `json:"audio_payload_ok"`
	AudioPackets          int64    `json:"audio_packets"`
	AudioEffectiveSamples int64    `json:"audio_effective_samples"`
	AudioMaxPTSDeltaTicks int64    `json:"audio_max_pts_delta_ticks"`
	AudioParamsOK         bool     `json:"audio_params_ok"`
	AVDriftOK             bool     `json:"av_drift_ok"`
	VideoStartDeltaMs     float64  `json:"video_start_delta_ms"`
	VideoEndDeltaMs       float64  `json:"video_end_delta_ms"`
	AudioStartDeltaMs     float64  `json:"audio_start_delta_ms"`
	AudioEndDeltaMs       float64  `json:"audio_end_delta_ms"`
	ContainerDurationMs   float64  `json:"container_duration_ms"`
	SizeDeltaRatio        float64  `json:"size_delta_ratio"`
	CandidateSize         int64    `json:"candidate_size"`
	SourceSize            int64    `json:"source_size"`
	DecodedFrames         int64    `json:"decoded_frames"`
	DurationSeconds       float64  `json:"duration_seconds,omitempty"`
	DecodeBackend         string   `json:"decode_backend,omitempty"`
	DecodeFallback        string   `json:"decode_fallback,omitempty"`
	Failures              []string `json:"-"`
}

func (c *Checks) addFailure(code Code, detail string) {
	if c == nil {
		return
	}
	c.Failures = append(c.Failures, string(code)+": "+detail)
}

func (c *Checks) firstError() error {
	if c == nil || len(c.Failures) == 0 {
		return nil
	}
	code := CodeRecoveryRequired
	detail := "验证未通过"
	if len(c.Failures) > 0 {
		parts := strings.SplitN(c.Failures[0], ": ", 2)
		code = Code(parts[0])
		if len(parts) == 2 {
			detail = parts[1]
		}
	}
	return &Error{Code: code, Detail: detail}
}

type frameScan struct {
	Count             int64
	BCount            int64
	Regressions       int64
	Duplicates        int64
	DecodeErrors      int64
	MissingPTS        int64
	FirstPTS          int64
	LastPTS           int64
	LastDuration      int64
	HasFirst          bool
	HasLastDuration   bool
	MaxDeviationTicks float64
	MaxDeviationMs    float64
	MaxDeviationIdx   int64
}

func parseFrameLine(line string) (map[string]string, bool) {
	fields := parseCompactFields(line)
	if len(fields) == 0 {
		return nil, false
	}
	return fields, true
}

// scanVideoFrames streams ffprobe -show_frames (decoder output order). It never
// re-sorts or substitutes best_effort_timestamp. When VAAPI decode is selected
// and succeeds with the same frame count/no decode errors, it is reported as
// the actual backend; any failure falls back to CPU with the same thresholds.
func (r *Runner) scanVideoFrames(ctx context.Context, src *Source, decodeThreads int, rate Rate, timescale int64, choice DecodeChoice, expectedFrames int64) (*frameScan, string, string, error) {
	backend, reason := "cpu", choice.FallbackReason
	if choice.Backend == "vaapi" && choice.Device != "" {
		if err := r.verifyVAAPI(ctx, src, decodeThreads, choice.Device, expectedFrames); err == nil {
			backend = "vaapi"
		} else if CodeOf(err) != CodeDecodeError {
			return nil, "", "", err // cancellation, stall or launcher failure
		} else {
			reason = DetailOf(err) + "，已回退 CPU 解码"
		}
	}
	// ffprobe has no -hwaccel option. Its original decoded-frame timing and
	// error checks remain mandatory, even after a successful hardware pass.
	scan, err := r.scanVideoFramesOnce(ctx, src, decodeThreads, rate, timescale, expectedFrames)
	return scan, backend, reason, err
}

func (r *Runner) scanVideoFramesOnce(ctx context.Context, src *Source, decodeThreads int, rate Rate, timescale int64, expectedFrames int64) (*frameScan, error) {
	decodeThreads = decodeThreadCount(decodeThreads)
	args := []string{"-v", "error", "-protocol_whitelist", "file"}
	args = append(args,
		"-f", "mov", "-threads", strconv.Itoa(decodeThreads),
		"-select_streams", "v:0", "-show_frames",
		"-show_entries", "frame=pts,best_effort_timestamp,duration,pict_type,decode_error_flags",
		"-of", "compact=p=0:nk=0", src.Arg())
	scan := &frameScan{}
	// Precompute the exact mean frame duration T*Den/Num as (q, rem) so the
	// per-frame deviation stays overflow-safe for derived near-CFR rates such
	// as 326919600000/10908326293 at candidate timescale 16000.
	var rateQ, rateRem int64
	rateOK := rate.valid() && timescale > 0
	if rateOK {
		rateQ, rateRem, rateOK = meanTicksParts(timescale, rate)
		rateOK = rateOK && rateQ > 0
	}
	var prev int64
	var index int64
	err := func() error {
		res, runErr := r.Run(ctx, RunSpec{
			Tool: "ffprobe", Args: args, ExtraFiles: src.ExtraFiles(),
			Stagnation: 180 * time.Second, MaxStderr: 16 << 10,
			OnLine: func(line []byte) error {
				fields, ok := parseFrameLine(string(line))
				if !ok {
					return nil
				}
				ptsText, hasPTS := fields["pts"]
				pts, perr := strconv.ParseInt(ptsText, 10, 64)
				if !hasPTS || perr != nil {
					scan.MissingPTS++
					return nil
				}
				if flagsText, ok := fields["decode_error_flags"]; ok {
					if flags, ferr := strconv.ParseInt(flagsText, 10, 64); ferr == nil && flags != 0 {
						scan.DecodeErrors++
					}
				}
				if fields["pict_type"] == "B" {
					scan.BCount++
				}
				if !scan.HasFirst {
					scan.FirstPTS = pts
					scan.HasFirst = true
				} else {
					if pts < prev {
						scan.Regressions++
					} else if pts == prev {
						scan.Duplicates++
					}
				}
				if rateOK {
					j := index
					m := (pts - scan.FirstPTS) - j*rateQ
					if m > math.MaxInt64/rate.Num/4 || m < -math.MaxInt64/rate.Num/4 ||
						(rateRem > 0 && (j > math.MaxInt64/rateRem/4 || j < -math.MaxInt64/rateRem/4)) {
						// Guard overflow as a hard deviation failure.
						scan.MaxDeviationMs = 1e9
						scan.MaxDeviationTicks = 1e9
					} else {
						diffScaled := m*rate.Num - j*rateRem
						if diffScaled < 0 {
							diffScaled = -diffScaled
						}
						// 2 ms + 1 output tick: |pts - i/fps| <= 2 ms + 1 tick.
						devTicks := float64(diffScaled) / float64(rate.Num)
						devMs := devTicks / float64(timescale) * 1000.0
						if devMs > scan.MaxDeviationMs {
							scan.MaxDeviationMs = devMs
							scan.MaxDeviationIdx = index
						}
						if devTicks > scan.MaxDeviationTicks {
							scan.MaxDeviationTicks = devTicks
						}
					}
				}
				if durText, ok := fields["duration"]; ok {
					if dur, derr := strconv.ParseInt(durText, 10, 64); derr == nil {
						scan.LastDuration = dur
						scan.HasLastDuration = true
					}
				} else {
					scan.HasLastDuration = false
				}
				prev = pts
				scan.LastPTS = pts
				index++
				scan.Count = index
				return nil
			},
		})
		if runErr != nil {
			return runErr
		}
		if res.ExitCode != 0 {
			return failf(CodeDecodeError, "全片解码失败（退出码 %d）", res.ExitCode)
		}
		if strings.TrimSpace(string(res.Stderr)) != "" {
			return failf(CodeDecodeError, "解码器报告错误")
		}
		return nil
	}()
	if err != nil {
		return scan, err
	}
	if scan.DecodeErrors > 0 || scan.MissingPTS > 0 {
		return scan, failf(CodeDecodeError, "解码出现损坏帧或缺少时间戳")
	}
	if expectedFrames > 0 && scan.Count != expectedFrames {
		return scan, failf(CodeDecodeError, "解码帧数与预期不一致")
	}
	if scan.Regressions > 0 || scan.Duplicates > 0 {
		// Regression/duplicate is reported by Verify for the source too (source
		// is allowed to have broken timestamps), so do not fail here.
	}
	return scan, nil
}

// audioHashScan captures ordered audio payload equality without buffering the
// full packet JSON: a single SHA-256 over canonical (size, data_hash) lines
// plus relative PTS values for the 1-tick timing comparison.
type audioHashScan struct {
	Packets       int64
	PayloadDigest [32]byte
	PTS           []int64
	TotalDuration int64
	LastDuration  int64
	TotalSize     int64
}

func (r *Runner) scanAudioHashes(ctx context.Context, src *Source) (*audioHashScan, error) {
	args := []string{
		"-v", "error", "-protocol_whitelist", "file", "-f", "mov", "-ignore_editlist", "1",
		"-select_streams", "a:0", "-show_packets", "-show_data_hash", "sha256",
		"-show_entries", "packet=pts,dts,duration,size,data_hash",
		"-of", "compact=p=0:nk=0", src.Arg(),
	}
	scan := &audioHashScan{}
	hasher := sha256.New()
	err := func() error {
		res, runErr := r.Run(ctx, RunSpec{
			Tool: "ffprobe", Args: args, ExtraFiles: src.ExtraFiles(),
			Stagnation: 180 * time.Second, MaxStderr: 16 << 10,
			OnLine: func(line []byte) error {
				fields := parseCompactFields(string(line))
				if _, ok := fields["data_hash"]; !ok {
					if _, hasPTS := fields["pts"]; hasPTS {
						return failf(CodePayloadChanged, "音频包缺少数据摘要")
					}
					return nil
				}
				pts, perr := strconv.ParseInt(fields["pts"], 10, 64)
				dur, _ := strconv.ParseInt(fields["duration"], 10, 64)
				size, _ := strconv.ParseInt(fields["size"], 10, 64)
				if perr != nil {
					return failf(CodePayloadChanged, "音频包缺少时间戳")
				}
				scan.PTS = append(scan.PTS, pts)
				scan.Packets++
				scan.TotalDuration += dur
				scan.TotalSize += size
				scan.LastDuration = dur
				fmt.Fprintf(hasher, "%d|%s\n", size, fields["data_hash"])
				return nil
			},
		})
		if runErr != nil {
			return runErr
		}
		if res.ExitCode != 0 {
			return failf(CodeDecodeError, "音频载荷读取失败")
		}
		if strings.TrimSpace(string(res.Stderr)) != "" {
			return failf(CodeDecodeError, "音频载荷读取报告错误")
		}
		return nil
	}()
	if err != nil {
		return scan, err
	}
	copy(scan.PayloadDigest[:], hasher.Sum(nil))
	return scan, nil
}

// audioNormalScan captures the presentation view effective sample range and
// priming/tail padding evidence.
type audioNormalScan struct {
	Packets         int64
	FirstPTS        int64
	FirstSkip       int64
	LastPTS         int64
	LastDuration    int64
	LastDiscard     int64
	TotalDuration   int64
	SkipSum         int64
	DiscardSum      int64
	EffectiveStart  int64
	EffectiveEnd    int64
	EffectiveSample int64
}

func (r *Runner) scanAudioNormal(ctx context.Context, src *Source) (*audioNormalScan, error) {
	args := []string{
		"-v", "error", "-protocol_whitelist", "file", "-f", "mov",
		"-select_streams", "a:0", "-show_packets",
		"-show_entries", "packet=pts,duration:packet_side_data=side_data_type,skip_samples,discard_padding",
		"-of", "compact=p=0:nk=0", src.Arg(),
	}
	scan := &audioNormalScan{}
	err := func() error {
		res, runErr := r.Run(ctx, RunSpec{
			Tool: "ffprobe", Args: args, ExtraFiles: src.ExtraFiles(),
			Stagnation: 180 * time.Second, MaxStderr: 16 << 10,
			OnLine: func(line []byte) error {
				fields := parseCompactFields(string(line))
				if _, ok := fields["pts"]; !ok {
					return nil
				}
				pts, perr := strconv.ParseInt(fields["pts"], 10, 64)
				if perr != nil {
					return failf(CodeDecodeError, "音频包时间戳无法解析")
				}
				dur, _ := strconv.ParseInt(fields["duration"], 10, 64)
				skip, discard := int64(0), int64(0)
				for key, value := range fields {
					switch {
					case strings.HasSuffix(key, ":skip_samples"):
						skip, _ = strconv.ParseInt(value, 10, 64)
					case strings.HasSuffix(key, ":discard_padding"):
						discard, _ = strconv.ParseInt(value, 10, 64)
					}
				}
				if scan.Packets == 0 {
					scan.FirstPTS = pts
					scan.FirstSkip = skip
				}
				scan.Packets++
				scan.TotalDuration += dur
				scan.SkipSum += skip
				scan.DiscardSum += discard
				scan.LastPTS = pts
				scan.LastDuration = dur
				scan.LastDiscard = discard
				return nil
			},
		})
		if runErr != nil {
			return runErr
		}
		if res.ExitCode != 0 {
			return failf(CodeDecodeError, "音频播放视图读取失败")
		}
		if strings.TrimSpace(string(res.Stderr)) != "" {
			return failf(CodeDecodeError, "音频播放视图报告错误")
		}
		return nil
	}()
	if err != nil {
		return scan, err
	}
	scan.EffectiveStart = scan.FirstPTS + scan.FirstSkip
	scan.EffectiveEnd = scan.LastPTS + scan.LastDuration - scan.LastDiscard
	scan.EffectiveSample = scan.TotalDuration - scan.SkipSum - scan.DiscardSum
	return scan, nil
}

// scanAUStreams hashes every video access unit (decode order) of both files in
// parallel channels. Parameter sets identical to avcC that the Annex B round
// trip duplicated in-band are ignored; everything else must match exactly.
func scanAUStreams(ctx context.Context, sourceFile *os.File, sourceSize int64, sourceTrack *trackBox, candFile *os.File, candSize int64, candTrack *trackBox) (int64, int64, bool, error) {
	srcDig := newAUDigester(sourceTrack.avcC)
	candDig := newAUDigester(candTrack.avcC)
	type auResult struct {
		digest [32]byte
		err    error
	}
	run := func(file *os.File, size int64, track *trackBox, dig *auDigester, out chan<- auResult) {
		defer close(out)
		maxSize := int64(0)
		if track.sampleSize > 0 {
			maxSize = int64(track.sampleSize)
		}
		for _, s := range track.sizes {
			if int64(s) > maxSize {
				maxSize = int64(s)
			}
		}
		if maxSize <= 0 || maxSize > 64<<20 {
			out <- auResult{err: failf(CodeCorrupt, "样本大小异常")}
			return
		}
		buf := make([]byte, int(maxSize))
		_ = dig
		err := track.forEachSample(size, func(index int, offset int64, sampleSize int32) error {
			if sampleSize > int32(len(buf)) {
				return failf(CodeCorrupt, "样本超出缓冲区")
			}
			select {
			case <-ctx.Done():
				return failf(CodeRecoveryRequired, "验证已取消")
			default:
			}
			n, rerr := file.ReadAt(buf[:sampleSize], offset)
			if rerr != nil && n != int(sampleSize) {
				return failf(CodeCorrupt, "读取视频样本失败")
			}
			hash, derr := dig.digestSample(buf[:sampleSize])
			if derr != nil {
				return derr
			}
			out <- auResult{digest: hash}
			return nil
		})
		if err != nil {
			out <- auResult{err: err}
		}
	}
	srcCh := make(chan auResult, 16)
	candCh := make(chan auResult, 16)
	go run(sourceFile, sourceSize, sourceTrack, srcDig, srcCh)
	go run(candFile, candSize, candTrack, candDig, candCh)
	var srcCount, candCount int64
	payloadOK := true
	var firstErr error
	for {
		srcRes, ok1 := <-srcCh
		candRes, ok2 := <-candCh
		if !ok1 && !ok2 {
			break
		}
		if ok1 && srcRes.err != nil && firstErr == nil {
			firstErr = srcRes.err
		}
		if ok2 && candRes.err != nil && firstErr == nil {
			firstErr = candRes.err
		}
		if ok1 {
			srcCount++
		}
		if ok2 {
			candCount++
		}
		if ok1 && ok2 {
			if srcRes.digest != candRes.digest {
				payloadOK = false
			}
		} else {
			payloadOK = false
		}
	}
	if firstErr != nil {
		return srcCount, candCount, false, firstErr
	}
	if srcCount != candCount {
		payloadOK = false
	}
	return srcCount, candCount, payloadOK, nil
}

// Verify executes the full-film contract from plan §4.3 on source + candidate.
// Any failure returns a classified error and Checks.Passed=false. It never
// modifies either file.
func (r *Runner) Verify(ctx context.Context, plan *Plan, source *Source, candidate *Candidate) (*Checks, error) {
	return r.verify(ctx, plan, source, candidate, nil, false)
}

// QuickCheck verifies the MP4 sample tables and stream metadata without decoding
// frames or comparing payloads. For an installed file reuse the locked target fd.
func (r *Runner) QuickCheck(ctx context.Context, plan *Plan, candidate *Candidate, locked *os.File) (*Checks, error) {
	return r.verify(ctx, plan, nil, candidate, locked, true)
}

func (r *Runner) verify(ctx context.Context, plan *Plan, source *Source, candidate *Candidate, locked *os.File, quick bool) (*Checks, error) {
	checks := &Checks{CheckVersion: CurrentCheckVersion, Quick: quick}
	start := time.Now()
	policy := r.Policy()
	decodeThreads := decodeThreadCount(policy.DecodeThreads)
	fail := func(code Code, format string, args ...any) (*Checks, error) {
		detail := fmt.Sprintf(format, args...)
		checks.Passed = false
		checks.addFailure(code, detail)
		checks.DurationSeconds = time.Since(start).Seconds()
		return checks, &Error{Code: code, Detail: detail}
	}
	if plan == nil || (!quick && source == nil) || candidate == nil {
		return fail(CodeInvalidRequest, "验证参数不完整")
	}
	checks.SourceSize = plan.SizeBytes
	if plan.Rate == (Rate{}) || !rateSupported(plan.Rate) || plan.RateDerived != !rateInWhitelist(plan.Rate) {
		return fail(CodeRateUncertain, "帧率不在支持范围")
	}
	if plan.EditSkipFrames < 0 || plan.EditSkipFrames >= plan.FrameCount || plan.FrameCount <= 0 {
		return fail(CodeEditUnsafe, "编辑跳过帧数超出样本表范围")
	}
	presentationFrames := plan.FrameCount - plan.EditSkipFrames
	checks.EditSkipFrames = plan.EditSkipFrames
	checks.PresentationFrames = presentationFrames
	candPath := candidate.Path
	candFile := locked
	if candFile == nil {
		info, err := os.Lstat(candPath)
		if err != nil || !info.Mode().IsRegular() {
			return fail(CodeSourceChanged, "候选产物不存在或不是普通文件")
		}
		candFile, err = os.Open(candPath)
		if err != nil {
			return fail(CodeSourceChanged, "无法打开候选文件")
		}
		defer candFile.Close()
	}
	candInfo, err := candFile.Stat()
	if err != nil || !candInfo.Mode().IsRegular() || candInfo.Size() <= 0 {
		return fail(CodeSourceChanged, "候选产物不存在或不是普通文件")
	}
	checks.CandidateSize = candInfo.Size()
	candidate.Size = candInfo.Size()
	if plan.SizeBytes > 0 {
		limit := int64(float64(plan.SizeBytes)*0.03) + 1<<20
		diff := candInfo.Size() - plan.SizeBytes
		if diff < 0 {
			diff = -diff
		}
		checks.SizeDeltaRatio = float64(diff) / float64(plan.SizeBytes)
		if diff > limit {
			return fail(CodeSizeDrift, "候选大小超出源文件允许偏差")
		}
	}
	limits := mp4LimitsForSourceSize(plan.SizeBytes)
	if plan.SizeBytes <= 0 {
		limits = mp4LimitsForSourceSize(candInfo.Size())
	}

	// 1) Candidate structure, timing and 319 verdict.
	analysis := videocompat.AnalyzeFile(candFile, ".mp4")
	if analysis.State != "ok" || analysis.MissingCtts || analysis.Risk {
		return fail(CodePTSInvalid, "候选重新检测未通过（缺少 ctts 或仍有直放风险）")
	}
	checks.CandidateHasCtts = !analysis.MissingCtts && analysis.State == "ok"
	candMoov, candSize, top, err := parseContainerFileFromReaderWithLimits(candFile, candInfo.Size(), limits)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	candMovieTS, err := mvhdTimescale(candMoov)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	candTracks, err := parseTracksWithLimits(candMoov, limits)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	var candVideo, candAudio *trackBox
	for _, track := range candTracks {
		switch track.handler {
		case "vide":
			if candVideo == nil {
				candVideo = track
			}
		case "soun":
			if candAudio == nil {
				candAudio = track
			}
		}
	}
	if candVideo == nil || candAudio == nil {
		return fail(CodeUnsupportedTracks, "候选缺少视频或音频轨")
	}
	if candVideo.ctts == nil {
		return fail(CodePTSInvalid, "候选缺少 ctts")
	}
	if candVideo.ctts.Total != candVideo.sampleCnt || candVideo.ctts.Total != plan.FrameCount || candVideo.sampleCnt != plan.FrameCount {
		return fail(CodePTSInvalid, "候选 ctts/stsz 样本数与源不一致")
	}
	if !candVideo.ctts.NonZero {
		return fail(CodePTSInvalid, "候选 ctts 不含非零显示偏移")
	}
	checks.CttsSamples = candVideo.ctts.Total
	checks.CttsHasNonzero = candVideo.ctts.NonZero
	if err := validateCandidateVideoEdit(candVideo, candMovieTS, plan.EditSkipFrames); err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	firstSample, lastSample, sampleDriftTicks, _, tlErr := displayTimeline(candVideo, plan.Rate, plan.EditSkipFrames)
	if tlErr != nil {
		return fail(CodeOf(tlErr), "%s", DetailOf(tlErr))
	}
	checks.SampleTimelineDrift = sampleDriftTicks
	if quick {
		if len(candTracks) != 2 {
			return fail(CodeUnsupportedTracks, "候选轨道数量与计划不一致")
		}
		if err := r.checkFastMetadata(ctx, plan, candFile, candPath, top, candVideo, candAudio, candMovieTS, firstSample, lastSample, checks); err != nil {
			return fail(CodeOf(err), "%s", DetailOf(err))
		}
		checks.StructureOK = true
		checks.Passed = true
		checks.DurationSeconds = time.Since(start).Seconds()
		return checks, nil
	}

	// 2) Full decode scans (source + candidate).
	sourceFile, err := os.Open(source.Path)
	if err != nil {
		if source.File != nil {
			sourceFile = source.File
		} else {
			return fail(CodeSourceChanged, "无法打开源文件用于验证")
		}
	}
	if sourceFile != source.File {
		defer sourceFile.Close()
	}
	srcMoov, srcSize, _, err := parseContainerFileFromReaderWithLimits(sourceFile, source.Size, limits)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	srcTracks, err := parseTracksWithLimits(srcMoov, limits)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	var srcVideo, srcAudio *trackBox
	for _, track := range srcTracks {
		switch track.handler {
		case "vide":
			if srcVideo == nil {
				srcVideo = track
			}
		case "soun":
			if srcAudio == nil {
				srcAudio = track
			}
		}
	}
	if srcVideo == nil || srcAudio == nil {
		return fail(CodeUnsupportedTracks, "源缺少视频或音频轨")
	}
	// Re-derive the rate and edit skip from the source boxes so a persisted
	// plan can never widen the accepted classes.
	srcMovieTS, err := mvhdTimescale(srcMoov)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	if plan.RateDerived {
		derived, derr := derivedNearConstantRate(srcVideo)
		if derr != nil || derived != plan.Rate {
			return fail(CodeRateUncertain, "源样本表精确帧率与计划不一致")
		}
	}
	srcEdit, editErr := validateVideoEdit(srcVideo, srcMovieTS, plan.Rate)
	if editErr != nil {
		return fail(CodeOf(editErr), "%s", DetailOf(editErr))
	}
	if srcEdit.SkipFrames != plan.EditSkipFrames {
		return fail(CodeEditUnsafe, "源视频编辑跳过帧数与计划不一致")
	}
	choice := decodeChoiceFor(policy, r.HardwareCaps(ctx))
	srcFrames, srcBackend, srcFallback, err := r.scanVideoFrames(ctx, source, decodeThreads, Rate{}, 0, choice, presentationFrames)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	_ = srcBackend
	checks.SourceFrames = srcFrames.Count
	checks.SourceRegressions = srcFrames.Regressions
	checks.SourceHasB = srcFrames.BCount > 0
	if srcFrames.DecodeErrors > 0 || srcFrames.MissingPTS > 0 {
		return fail(CodeDecodeError, "源视频解码出现损坏帧或缺少时间戳")
	}
	if srcFrames.Count != presentationFrames {
		return fail(CodeDecodeError, "源解码展示帧数与样本表不一致")
	}
	if !checks.SourceHasB {
		return fail(CodeNotRisk, "源视频没有检测到 B 帧")
	}

	candSrcPath := &Source{Path: candPath, Ext: ".mp4", Size: candInfo.Size(), Stat: statFromInfo(candInfo)}
	candDef, err := r.ffprobeJSON(ctx, candSrcPath, false, true)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	var candVideoStream, candAudioStream *ffStream
	for i := range candDef.Streams {
		s := &candDef.Streams[i]
		if s.CodecType == "video" && candVideoStream == nil {
			candVideoStream = s
		}
		if s.CodecType == "audio" && candAudioStream == nil {
			candAudioStream = s
		}
	}
	if candVideoStream == nil || candAudioStream == nil {
		return fail(CodeUnsupportedTracks, "候选流结构与源不一致")
	}
	candTimescale, _, okTB := parseTimeBase(candVideoStream.TimeBase)
	if !okTB || candTimescale <= 0 {
		return fail(CodePTSInvalid, "候选视频时基无法解析")
	}
	candFrames, candBackend, candFallback, err := r.scanVideoFrames(ctx, candSrcPath, decodeThreads, plan.Rate, candTimescale, choice, presentationFrames)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	if candBackend == "vaapi" && srcBackend == "vaapi" {
		checks.DecodeBackend = "vaapi"
	} else if candBackend == "vaapi" {
		checks.DecodeBackend = "vaapi(candidate)+cpu(source)"
	} else if srcBackend == "vaapi" {
		checks.DecodeBackend = "cpu(candidate)+vaapi(source)"
	} else {
		checks.DecodeBackend = "cpu"
	}
	checks.DecodeFallback = candFallback
	if checks.DecodeFallback == "" {
		checks.DecodeFallback = srcFallback
	}
	checks.CandidateFrames = candFrames.Count
	checks.DecodedFrames = candFrames.Count
	checks.CandidateRegressions = candFrames.Regressions
	checks.CandidateDuplicates = candFrames.Duplicates
	checks.CandidateHasB = candFrames.BCount > 0
	checks.MaxPTSDeviationMs = candFrames.MaxDeviationMs
	if candFrames.DecodeErrors > 0 || candFrames.MissingPTS > 0 {
		return fail(CodeDecodeError, "候选全片解码出现损坏帧或缺少时间戳")
	}
	if candFrames.Count != presentationFrames {
		return fail(CodeDecodeError, "候选解码展示帧数缺失")
	}
	if candFrames.Count != srcFrames.Count {
		return fail(CodeDecodeError, "源与候选解码帧数不一致")
	}
	if candFrames.Regressions != 0 || candFrames.Duplicates != 0 {
		return fail(CodePTSInvalid, "候选显示时间存在倒退或重复")
	}
	if !checks.CandidateHasB {
		return fail(CodeNotRisk, "候选未检测到 B 帧")
	}
	tolMs := 2.0 + 1000.0/float64(candTimescale)
	if candFrames.MaxDeviationMs > tolMs {
		return fail(CodePTSInvalid, "候选显示时间相对帧率偏差超出 2ms+1 tick")
	}
	if firstSample < -1 || firstSample > candTimescale/500+1 {
		return fail(CodePTSInvalid, "候选样本显示起点异常")
	}

	// 3) Video payload: stream signature, avcC SPS/PPS and per-AU digests.
	candVideoInfo := videoInfoFromStream(*candVideoStream)
	checks.VideoPayloadOK = true
	videoOK := videoSignatureEqual(plan.Video, candVideoInfo)
	if !videoOK {
		checks.VideoPayloadOK = false
		return fail(CodePayloadChanged, "候选视频编码参数或画面属性与源不一致")
	}
	if !avcParamsCompatible(srcVideo.avcC, candVideo.avcC) {
		checks.VideoPayloadOK = false
		return fail(CodePayloadChanged, "候选 avcC 参数集与源不一致")
	}
	srcAUs, candAUs, payloadOK, auErr := scanAUStreams(ctx, sourceFile, srcSize, srcVideo, candFile, candSize, candVideo)
	checks.SourceAUs = srcAUs
	checks.CandidateAUs = candAUs
	if auErr != nil {
		checks.VideoPayloadOK = false
		return fail(CodeOf(auErr), "%s", DetailOf(auErr))
	}
	if !payloadOK || srcAUs != candAUs || srcAUs != plan.FrameCount {
		checks.VideoPayloadOK = false
		return fail(CodePayloadChanged, "候选视频逐样本载荷摘要与源不一致")
	}
	if srcVideo.avcC == nil || candVideo.avcC == nil {
		checks.VideoPayloadOK = false
		return fail(CodePayloadChanged, "缺少 avcC 配置")
	}

	// 4) Audio metadata + payload hashes + presentation range.
	srcAudioInfo := plan.Audio
	candAudioInfo := audioInfoFromStream(*candAudioStream, sha256Hex(candAudio.esds))
	checks.AudioParamsOK = audioParamsEqual(srcAudioInfo, candAudioInfo)
	if !checks.AudioParamsOK {
		return fail(CodePayloadChanged, "候选音频编码参数、ASC 或轨属性与源不一致")
	}
	srcHash, err := r.scanAudioHashes(ctx, source)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	candHash, err := r.scanAudioHashes(ctx, candSrcPath)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	checks.AudioPackets = srcHash.Packets
	if srcHash.Packets != candHash.Packets || srcHash.PayloadDigest != candHash.PayloadDigest {
		checks.AudioPayloadOK = false
		return fail(CodePayloadChanged, "候选音频逐包载荷摘要或包数不一致")
	}
	if srcHash.TotalDuration != candHash.TotalDuration || srcHash.TotalSize != candHash.TotalSize {
		checks.AudioPayloadOK = false
		return fail(CodePayloadChanged, "候选音频总时长或总字节不一致")
	}
	maxPTSDelta := int64(0)
	n := len(srcHash.PTS)
	if len(candHash.PTS) < n {
		n = len(candHash.PTS)
	}
	baseSrc, baseCand := int64(0), int64(0)
	if len(srcHash.PTS) > 0 {
		baseSrc = srcHash.PTS[0]
	}
	if len(candHash.PTS) > 0 {
		baseCand = candHash.PTS[0]
	}
	for i := 0; i < n; i++ {
		diff := (srcHash.PTS[i] - baseSrc) - (candHash.PTS[i] - baseCand)
		if diff < 0 {
			diff = -diff
		}
		if diff > maxPTSDelta {
			maxPTSDelta = diff
		}
	}
	checks.AudioMaxPTSDeltaTicks = maxPTSDelta
	if maxPTSDelta > 1 {
		checks.AudioPayloadOK = false
		return fail(CodeAVDrift, "候选音频包时间轴相对源偏差超过 1 tick")
	}
	checks.AudioPayloadOK = true

	srcNormal, err := r.scanAudioNormal(ctx, source)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	candNormal, err := r.scanAudioNormal(ctx, candSrcPath)
	if err != nil {
		return fail(CodeOf(err), "%s", DetailOf(err))
	}
	if srcNormal.Packets != srcHash.Packets || candNormal.Packets != candHash.Packets {
		return fail(CodePayloadChanged, "音频播放视图包数不一致")
	}
	checks.AudioEffectiveSamples = srcNormal.EffectiveSample
	audioTS := srcAudio.mdhdTS
	if audioTS <= 0 {
		return fail(CodeCorrupt, "音频时基无效")
	}
	if srcNormal.FirstSkip != plan.AudioPriming || candNormal.FirstSkip != srcNormal.FirstSkip {
		return fail(CodeAVDrift, "候选音频 priming 与源不一致")
	}
	if srcNormal.LastDiscard != plan.AudioTailDiscard || candNormal.LastDiscard != srcNormal.LastDiscard {
		return fail(CodeAVDrift, "候选音频尾填充/裁剪与源不一致")
	}
	if srcNormal.EffectiveSample != candNormal.EffectiveSample {
		return fail(CodeAVDrift, "候选音频有效采样数与源不一致")
	}
	// 5) Sync and duration thresholds.
	frameSec := float64(plan.Rate.Den) / float64(plan.Rate.Num)
	candVideoStartSec := float64(candFrames.FirstPTS) / float64(candTimescale)
	candVideoEndSec := float64(candFrames.LastPTS) / float64(candTimescale)
	if candFrames.HasLastDuration {
		candVideoEndSec += float64(candFrames.LastDuration) / float64(candTimescale)
	} else {
		candVideoEndSec += frameSec
	}
	candAudioStartSec := float64(candNormal.FirstPTS+candNormal.FirstSkip) / float64(audioTS)
	candAudioEndSec := float64(candNormal.LastPTS+candNormal.LastDuration-candNormal.LastDiscard) / float64(audioTS)
	srcAudioStartSec := plan.AudioEffectiveStartSec
	srcAudioEndSec := plan.AudioEffectiveEndSec
	videoStartDeltaMs := (candVideoStartSec - plan.VideoPlannedStartSec) * 1000
	videoEndDeltaMs := (candVideoEndSec - plan.VideoPlannedEndSec) * 1000
	audioStartDeltaMs := (candAudioStartSec - srcAudioStartSec) * 1000
	audioEndDeltaMs := (candAudioEndSec - srcAudioEndSec) * 1000
	checks.VideoStartDeltaMs = videoStartDeltaMs
	checks.VideoEndDeltaMs = videoEndDeltaMs
	checks.AudioStartDeltaMs = audioStartDeltaMs
	checks.AudioEndDeltaMs = audioEndDeltaMs
	frameMs := frameSec * 1000
	avTol := 0.001 + float64(1)/float64(audioTS)
	if absFloat(videoStartDeltaMs) > frameMs+1e-6 || absFloat(videoEndDeltaMs) > frameMs+1e-6 {
		return fail(CodeAVDrift, "候选视频起止与源计划偏差超过 1 帧")
	}
	if absFloat(audioStartDeltaMs)/1000 > avTol || absFloat(audioEndDeltaMs)/1000 > avTol {
		return fail(CodeAVDrift, "候选音频有效起止与源偏差超过 1ms+1 tick")
	}
	srcAVStart := plan.VideoPlannedStartSec - srcAudioStartSec
	candAVStart := candVideoStartSec - candAudioStartSec
	srcAVEnd := plan.VideoPlannedEndSec - srcAudioEndSec
	candAVEnd := candVideoEndSec - candAudioEndSec
	aacPacketSec := 1024.0 / float64(audioTS)
	if absFloat(candAVStart-srcAVStart) > frameSec || absFloat(candAVStart) > 0.080 {
		return fail(CodeAVDrift, "候选音画起点同步偏差超限")
	}
	// Absolute A/V end bound: the source's own legal edit skip (k frames) can
	// legitimately end the video presentation k frames before the audio, so the
	// bound allows that skip plus one frame of quantisation and one AAC packet
	// on top of the 80 ms floor. The candidate must still match the source
	// presentation within one frame (strict), so this never masks a candidate
	// drift or a missing/extra frame.
	avEndBound := 0.080
	if bound := (float64(plan.EditSkipFrames)+1)*frameSec + aacPacketSec; bound > avEndBound {
		avEndBound = bound
	}
	if absFloat(candAVEnd-srcAVEnd) > frameSec || absFloat(candAVEnd) > avEndBound {
		return fail(CodeAVDrift, "候选音画终点同步偏差超限")
	}
	candContainerDur, _ := strconv.ParseFloat(candDef.Format.Duration, 64)
	containerTolMs := frameMs
	if aacPacketMs := 1024.0 / float64(audioTS) * 1000; aacPacketMs > containerTolMs {
		containerTolMs = aacPacketMs
	}
	containerTolMs += 2
	containerDeltaMs := (candContainerDur - plan.ContainerDurationSec) * 1000
	checks.ContainerDurationMs = containerDeltaMs
	if absFloat(containerDeltaMs) > containerTolMs {
		return fail(CodeAVDrift, "候选容器时长与源偏差超限")
	}
	checks.AVDriftOK = true
	checks.StructureOK = true
	checks.Passed = true
	checks.DurationSeconds = time.Since(start).Seconds()
	return checks, nil
}

func videoSignatureEqual(a, b VideoInfo) bool {
	return a.Codec == b.Codec && a.Profile == b.Profile && a.Level == b.Level &&
		a.Width == b.Width && a.Height == b.Height && a.PixFmt == b.PixFmt &&
		equalSAR(a.SAR, b.SAR) && a.FieldOrder == b.FieldOrder &&
		a.ColorRange == b.ColorRange && a.ColorSpace == b.ColorSpace &&
		a.ColorTransfer == b.ColorTransfer && a.ColorPrimaries == b.ColorPrimaries &&
		a.Language == b.Language && a.Title == b.Title && a.Default == b.Default
}

func equalSAR(a, b string) bool {
	normalize := func(value string) string {
		switch strings.TrimSpace(value) {
		case "", "N/A", "0:1", "1:1":
			return "1:1"
		}
		return strings.TrimSpace(value)
	}
	return normalize(a) == normalize(b)
}

func audioParamsEqual(a, b AudioInfo) bool {
	return a.Codec == b.Codec && a.Profile == b.Profile && a.SampleRate == b.SampleRate &&
		a.Channels == b.Channels && a.ChannelLayout == b.ChannelLayout &&
		a.Language == b.Language && a.Title == b.Title && a.Default == b.Default &&
		a.ESDSHash == b.ESDSHash
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func parseTimeBase(text string) (int64, int64, bool) {
	num, den, ok := splitRational(text)
	if !ok || num <= 0 || den <= 0 {
		return 0, 0, false
	}
	// time_base "1/T" or "N/T": ticks per second = den/num.
	if den%num != 0 {
		return 0, 0, false
	}
	return den / num, num, true
}

func absFloat(value float64) float64 {
	if value < 0 {
		return -value
	}
	return value
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// verifyCandidateSHA256 computes the full candidate digest with bounded
// buffering (used by commit before backup/replace).
func verifyCandidateSHA256(ctx context.Context, path string, bucket *RateBucket) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, failf(CodeBackupFailed, "无法打开候选以计算摘要")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", 0, failf(CodeBackupFailed, "候选不是普通文件")
	}
	h := sha256.New()
	buf := make([]byte, 256<<10)
	var total int64
	for {
		select {
		case <-ctx.Done():
			return "", 0, &Error{Code: CodeRecoveryRequired, Detail: "任务已取消", Retryable: true}
		default:
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			if bucket != nil && bucket.Enabled() {
				wait := bucket.Take(int64(n))
				if wait > 0 {
					timer := time.NewTimer(wait)
					select {
					case <-ctx.Done():
						timer.Stop()
						return "", 0, &Error{Code: CodeRecoveryRequired, Detail: "任务已取消", Retryable: true}
					case <-timer.C:
					}
				}
			}
			_, _ = h.Write(buf[:n])
			total += int64(n)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", 0, failf(CodeBackupFailed, "读取候选计算摘要失败")
		}
	}
	if total != info.Size() || total <= 0 {
		return "", 0, failf(CodeBackupFailed, "候选摘要读取不完整")
	}
	return hex.EncodeToString(h.Sum(nil)), total, nil
}
