// Package videorepair implements the guarded lossless ctts repair pipeline
// (item 324 / plan 323+325): read-only probing and verification, fixed-argv
// tool execution, file transactions and the persistent admin queue.
package videorepair

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"os"
	"strings"
)

// Code is a stable, user-facing failure/skip classification. Jobs store only
// this code plus a readable Chinese detail; raw tool output, paths and media
// tags never leave the engine.
type Code string

const (
	CodeNone                Code = ""
	CodeNotRisk             Code = "NOT_RISK"
	CodeAlreadyCtts         Code = "NOT_RISK"
	CodeRateUncertain       Code = "RATE_UNCERTAIN"
	CodeEditUnsafe          Code = "EDIT_UNSAFE"
	CodeUnsupportedTracks   Code = "UNSUPPORTED_TRACKS"
	CodeUnsupportedVideo    Code = "UNSUPPORTED_VIDEO"
	CodeUnsupportedAudio    Code = "UNSUPPORTED_AUDIO"
	CodeUnsupportedMeta     Code = "UNSUPPORTED_METADATA"
	CodeUnsupportedContain  Code = "UNSUPPORTED_CONTAINER"
	CodeFragmented          Code = "FRAGMENTED"
	CodeCorrupt             Code = "CORRUPT_CONTAINER"
	CodeTooLarge            Code = "TOO_LARGE"
	CodeSourceChanged       Code = "SOURCE_CHANGED"
	CodeDecodeError         Code = "DECODE_ERROR"
	CodePTSInvalid          Code = "PTS_INVALID"
	CodePayloadChanged      Code = "PAYLOAD_CHANGED"
	CodeAVDrift             Code = "AV_DRIFT"
	CodeSizeDrift           Code = "SIZE_DRIFT"
	CodeToolUnavailable     Code = "TOOLS_UNAVAILABLE"
	CodeToolWarning         Code = "TOOL_WARNING"
	CodeStalled             Code = "STALLED"
	CodeBackupFailed        Code = "BACKUP_FAILED"
	CodeRecoveryRequired    Code = "RECOVERY_REQUIRED"
	CodeLowSpace            Code = "LOW_SPACE"
	CodePlatformUnsupported Code = "PLATFORM_UNSUPPORTED"
	CodeStoreUnavailable    Code = "STORE_UNAVAILABLE"
	CodeStalePreview        Code = "STALE_PREVIEW"
	CodeActiveJob           Code = "ACTIVE_JOB"
	CodeBusy                Code = "BUSY"
	CodeCommitLocked        Code = "COMMIT_LOCKED"
	CodeAmbiguous           Code = "AMBIGUOUS"
	CodeInvalidRequest      Code = "INVALID_REQUEST"
	CodeConflict            Code = "CONFLICT"
	CodeNotFound            Code = "NOT_FOUND"
	CodeCleanupFailed       Code = "CLEANUP_FAILED"
	CodeDisabled            Code = "DISABLED"
	CodeDeploymentDisabled  Code = "DEPLOYMENT_DISABLED"
	CodeRootUnavailable     Code = "ROOT_UNAVAILABLE"
	CodeRefreshPending      Code = "REFRESH_PENDING"
	CodeCleanupUnknown      Code = "CLEANUP_UNKNOWN"
)

// Error is a classified pipeline error with a safe detail string.
type Error struct {
	Code      Code
	Detail    string
	Retryable bool
	Err       error
}

func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Detail != "" {
		return string(e.Code) + ": " + e.Detail
	}
	if e.Err != nil {
		return string(e.Code) + ": " + e.Err.Error()
	}
	return string(e.Code)
}

func (e *Error) Unwrap() error { return e.Err }

func failf(code Code, format string, args ...any) *Error {
	return &Error{Code: code, Detail: fmt.Sprintf(format, args...)}
}

// Errorf builds a classified error for callers outside this package (wire).
func Errorf(code Code, detail string) error {
	return &Error{Code: code, Detail: detail}
}

// CodeOf extracts the classified code from an error.
func CodeOf(err error) Code {
	if err == nil {
		return CodeNone
	}
	var target *Error
	if errors.As(err, &target) {
		return target.Code
	}
	return CodeRecoveryRequired
}

// DetailOf returns a short safe detail for an error (never paths).
func DetailOf(err error) string {
	if err == nil {
		return ""
	}
	var target *Error
	if errors.As(err, &target) && target.Detail != "" {
		return target.Detail
	}
	return "处理失败"
}

// Rate is an exact rational frame rate (frames per second = Num/Den).
type Rate struct {
	Num int64 `json:"num"`
	Den int64 `json:"den"`
}

func (r Rate) String() string { return fmt.Sprintf("%d/%d", r.Num, r.Den) }

func (r Rate) valid() bool { return r.Num > 0 && r.Den > 0 }

// allowedRates is the closed whitelist for the first release. Rates are never
// guessed from the H.264 profile or inherited from a batch. A near-constant
// sample table may only derive an exact rational rate that stays within
// rateDerivedMaxRelativeDen of one of these rates (see
// derivedNearConstantRate).
var allowedRates = []Rate{{Num: 2997, Den: 100}, {Num: 30000, Den: 1001}}

// maxRateComponent bounds the numerator/denominator of any rate accepted by
// the engine. The exact near-CFR rate is frames*timescale/ticks reduced; the
// real 1.2 MHz Main files need 326919600000/10908326293, so 1e12 leaves
// headroom while keeping every timing comparison inside exact int64 range.
const (
	maxRateComponent = int64(1_000_000_000_000)
	maxRateTimescale = int64(10_000_000)
)

// rateDerivedMaxRelativeDen is the relative domain gate for a derived exact
// rational rate: |derived - allowed| / allowed <= 1/20000 (0.005%).
//
// Evidence: the near-CFR class is 2997/100-family footage whose muxer
// quantised frame durations to a 1 ms / 1.2 MHz grid (mean 40040.4 ticks =
// 33.367 ms => 29.96973057 fps, 9.0e-6 relative away from 2997/100). An
// ambiguous non-standard table (e.g. timescale 2998, delta 100 => 29.98 fps)
// is 3.3e-4 away and stays rejected as RATE_UNCERTAIN.
const rateDerivedMaxRelativeDen = int64(20000)

// rateArithmeticOK guards every int64 timing comparison: a rate component
// above maxRateComponent, a timescale above maxRateTimescale or a
// timescale*den product above MaxInt64/8 could overflow the drift checks.
func rateArithmeticOK(rate Rate, timescale int64) bool {
	if !rate.valid() || rate.Num > maxRateComponent || rate.Den > maxRateComponent {
		return false
	}
	if timescale <= 0 || timescale > maxRateTimescale {
		return false
	}
	return rate.Den <= (math.MaxInt64/8)/timescale
}

// ParseRate parses an exact rational string such as "2997/100" or the derived
// near-CFR rate "326919600000/10908326293".
func ParseRate(text string) (Rate, bool) {
	parts := strings.Split(strings.TrimSpace(text), "/")
	if len(parts) != 2 {
		return Rate{}, false
	}
	num, ok1 := parsePositiveInt(parts[0])
	den, ok2 := parsePositiveInt(parts[1])
	if !ok1 || !ok2 {
		return Rate{}, false
	}
	return Rate{Num: num, Den: den}, true
}

func parsePositiveInt(text string) (int64, bool) {
	text = strings.TrimSpace(text)
	if text == "" || len(text) > 18 {
		return 0, false
	}
	var value int64
	for _, r := range text {
		if r < '0' || r > '9' {
			return 0, false
		}
		digit := int64(r - '0')
		if value > (math.MaxInt64-digit)/10 {
			return 0, false
		}
		value = value*10 + digit
	}
	return value, value > 0
}

func rateInWhitelist(rate Rate) bool {
	for _, allowed := range allowedRates {
		if allowed == rate {
			return true
		}
	}
	return false
}

// rateWithinWhitelistDomain reports whether rate stays within
// 1/rateDerivedMaxRelativeDen of a whitelisted rate.
func rateWithinWhitelistDomain(rate Rate) bool {
	if !rate.valid() {
		return false
	}
	for _, allowed := range allowedRates {
		// |rate - allowed| / allowed <= 1/20000
		// <=> |rate.Num*allowed.Den - allowed.Num*rate.Den| * 20000
		//     <= allowed.Num*rate.Den
		left := new(big.Int).Mul(big.NewInt(rate.Num), big.NewInt(allowed.Den))
		left.Sub(left, new(big.Int).Mul(big.NewInt(allowed.Num), big.NewInt(rate.Den)))
		left.Abs(left)
		left.Mul(left, big.NewInt(rateDerivedMaxRelativeDen))
		right := new(big.Int).Mul(big.NewInt(allowed.Num), big.NewInt(rate.Den))
		if left.Cmp(right) <= 0 {
			return true
		}
	}
	return false
}

// ratesClose reports whether two rates agree within 1/20000 relative.
func ratesClose(a, b Rate) bool {
	if !a.valid() || !b.valid() {
		return false
	}
	left := new(big.Int).Mul(big.NewInt(a.Num), big.NewInt(b.Den))
	left.Sub(left, new(big.Int).Mul(big.NewInt(b.Num), big.NewInt(a.Den)))
	left.Abs(left)
	left.Mul(left, big.NewInt(rateDerivedMaxRelativeDen))
	right := new(big.Int).Mul(big.NewInt(b.Num), big.NewInt(a.Den))
	return left.Cmp(right) <= 0
}

// rateSupported reports whether a duration multiplier may be used for the
// lossless rebuild: either an exact whitelisted rate or a derived near-CFR
// exact rational rate inside the whitelisted domain.
func rateSupported(rate Rate) bool {
	return rateInWhitelist(rate) || rateWithinWhitelistDomain(rate)
}

// meanTicksParts splits the exact mean frame duration T*rate.Den/rate.Num
// into its integer part q and remainder rem (0 <= rem < rate.Num) so that
// T*rate.Den/rate.Num = q + rem/rate.Num. All drift checks below work on
// (q, rem) and stay inside exact int64 range for derived rates such as
// 326919600000/10908326293 at timescale 1200000 or 16000.
func meanTicksParts(timescale int64, rate Rate) (q, rem int64, ok bool) {
	if !rateArithmeticOK(rate, timescale) {
		return 0, 0, false
	}
	product := new(big.Int).Mul(big.NewInt(timescale), big.NewInt(rate.Den))
	qBig, remBig := new(big.Int), new(big.Int)
	qBig.QuoRem(product, big.NewInt(rate.Num), remBig)
	if !qBig.IsInt64() || !remBig.IsInt64() {
		return 0, 0, false
	}
	return qBig.Int64(), remBig.Int64(), true
}

// ---------------------------------------------------------------------------
// ISO BMFF boxes
// ---------------------------------------------------------------------------

const (
	// mp4MaxMoovBytes is the minimum adaptive moov payload cap (small files
	// keep the historical 128 MiB bound). Larger sources scale with size/32 up
	// to mp4MaxMoovBytesHard, see mp4LimitsForSourceSize.
	mp4MaxMoovBytes     = 128 << 20
	mp4MaxMoovBytesHard = 512 << 20

	// mp4MaxSamples is the base sample budget (historical 4M cap). Sources
	// above 16 GiB (4M samples * 4096 bytes) derive a larger budget at 4096
	// bytes per sample up to mp4MaxHardSamples.
	mp4MaxSamples        = 4_000_000
	mp4MinBytesPerSample = 4096

	// mp4MaxSourceSize is the single absolute support ceiling shared by
	// Probe, pipeline execution and container parsing. 256 GiB / 4096 bytes
	// equals mp4MaxHardSamples (64 Mi samples) so the source ceiling, sample
	// budget and memory bounds stay consistent.
	mp4MaxSourceSize  = 256 << 30
	mp4MaxHardSamples = mp4MaxSourceSize / mp4MinBytesPerSample

	// stts entries may legally be one per frame (the 29.97 family is often
	// timebase-quantised into alternating 33/34 ms deltas), so they scale with
	// the legal sample count, not with the tiny box count. mp4MaxSttsEntries is
	// the base floor; per-file limits derive from the source size and the
	// payload-length check in parseStts still bounds allocation to what the
	// moov actually contains. mp4MaxBoxCount remains only for the number of
	// container boxes.
	mp4MaxSttsEntries = mp4MaxSamples
	mp4MaxBoxCount    = 200_000
	// Long legal recordings write one stsc run per chunk (or even redundant
	// one-chunk entries). mp4MaxStsc/mp4MaxChunks are base floors; the
	// per-file limits follow the sample budget and the payload-length checks
	// in parseStsc/parseChunks still run before allocation.
	mp4MaxStsc   = 1_000_000
	mp4MaxChunks = 1_000_000

	// Duration is bounded by the sample budget at the slowest supported rate
	// (2997/100 fps), with the historical 6 h floor and a 7-day hard ceiling.
	mp4BaseMaxDurationSec = 6 * 3600
	mp4HardMaxDurationSec = 7 * 24 * 3600
)

// mp4Limits are the parser/validation limits derived from the source file
// size. Probe, candidate parsing in Build/Verify and source parsing in Verify
// all use the same derivation so probe and execution cannot disagree.
type mp4Limits struct {
	MaxMoovBytes   int64
	MaxSamples     int64
	MaxSttsEntries int64
	MaxStsc        int64
	MaxChunks      int64
	MaxDurationSec int64
}

// mp4LimitsForSourceSize derives finite, size-aware limits. Base floors keep
// historical small-file behavior; the per-sample and moov formulas only grow
// with the source until the hard safety ceilings, and every table allocation
// is additionally checked against the real box payload length before make().
func mp4LimitsForSourceSize(size int64) mp4Limits {
	if size < 0 {
		size = 0
	}
	rawSamples := size / mp4MinBytesPerSample
	samples := rawSamples
	if samples < mp4MaxSamples {
		samples = mp4MaxSamples
	}
	if samples > mp4MaxHardSamples {
		samples = mp4MaxHardSamples
	}
	moov := size / 32
	if moov < mp4MaxMoovBytes {
		moov = mp4MaxMoovBytes
	}
	if moov > mp4MaxMoovBytesHard {
		moov = mp4MaxMoovBytesHard
	}
	// Maximum media duration covered by the sample budget at 29.97 fps.
	duration := samples * 1001 / 30000
	if duration < mp4BaseMaxDurationSec {
		duration = mp4BaseMaxDurationSec
	}
	if duration > mp4HardMaxDurationSec {
		duration = mp4HardMaxDurationSec
	}
	stsc := rawSamples
	if stsc < mp4MaxStsc {
		stsc = mp4MaxStsc
	}
	if stsc > mp4MaxHardSamples {
		stsc = mp4MaxHardSamples
	}
	chunks := rawSamples
	if chunks < mp4MaxChunks {
		chunks = mp4MaxChunks
	}
	if chunks > mp4MaxHardSamples {
		chunks = mp4MaxHardSamples
	}
	return mp4Limits{
		MaxMoovBytes:   moov,
		MaxSamples:     samples,
		MaxSttsEntries: samples,
		MaxStsc:        stsc,
		MaxChunks:      chunks,
		MaxDurationSec: duration,
	}
}

func sourceSizeSupported(size int64) bool {
	return size > 0 && size <= mp4MaxSourceSize
}

// durationLimitExceeded rejects non-finite/negative durations and durations
// beyond the size-derived sample budget.
func durationLimitExceeded(containerDur, mediaDur float64, lim mp4Limits) bool {
	if math.IsNaN(containerDur) || math.IsNaN(mediaDur) ||
		math.IsInf(containerDur, 0) || math.IsInf(mediaDur, 0) ||
		containerDur < 0 || mediaDur < 0 {
		return true
	}
	limit := float64(lim.MaxDurationSec)
	return containerDur > limit || mediaDur > limit
}

type boxRef struct {
	typ    string
	offset int64 // absolute file offset of the box header
	size   int64 // total box size including header
	header int64
	start  int // payload start within moov buffer (for nested boxes)
	end    int
}

func (b boxRef) payloadSize() int64 { return b.size - b.header }

func readTopBoxes(r io.ReaderAt, fileSize int64) ([]boxRef, error) {
	var out []boxRef
	var off int64
	header := make([]byte, 16)
	for off+8 <= fileSize {
		if len(out) >= mp4MaxBoxCount {
			return nil, failf(CodeCorrupt, "盒数量超出上限")
		}
		n, err := r.ReadAt(header[:8], off)
		if err != nil && n < 8 {
			return nil, failf(CodeCorrupt, "读取盒头失败")
		}
		size32 := binary.BigEndian.Uint32(header[:4])
		typ := string(header[4:8])
		size := int64(size32)
		hdr := int64(8)
		if size32 == 1 {
			if n2, err2 := r.ReadAt(header[8:16], off+8); err2 != nil && n2 < 8 {
				return nil, failf(CodeCorrupt, "读取 largesize 失败")
			}
			size = int64(binary.BigEndian.Uint64(header[8:16]))
			hdr = 16
		} else if size32 == 0 {
			size = fileSize - off
		}
		if size < hdr {
			return nil, failf(CodeCorrupt, "盒大小无效")
		}
		if off+size > fileSize {
			if typ == "moov" {
				return nil, failf(CodeCorrupt, "moov 被截断")
			}
			size = fileSize - off
		}
		out = append(out, boxRef{typ: typ, offset: off, size: size, header: hdr})
		off += size
	}
	return out, nil
}

func parseChildBoxes(data []byte, start, end int) []boxRef {
	var out []boxRef
	off := start
	for off+8 <= end {
		if len(out) >= mp4MaxBoxCount {
			break
		}
		size32 := binary.BigEndian.Uint32(data[off : off+4])
		typ := string(data[off+4 : off+8])
		size := int(size32)
		hdr := 8
		if size32 == 1 {
			if off+16 > end {
				break
			}
			large := binary.BigEndian.Uint64(data[off+8 : off+16])
			if large > uint64(end-off) {
				break
			}
			size = int(large)
			hdr = 16
		} else if size32 == 0 {
			size = end - off
		}
		if size < hdr || off+size > end {
			break
		}
		out = append(out, boxRef{typ: typ, start: off, end: off + size, header: int64(hdr)})
		off += size
	}
	return out
}

func findChildBox(data []byte, start, end int, typ string) (boxRef, bool) {
	for _, b := range parseChildBoxes(data, start, end) {
		if b.typ == typ {
			return b, true
		}
	}
	return boxRef{}, false
}

func findPathBox(data []byte, start, end int, path ...string) (boxRef, bool) {
	cur := boxRef{start: start, end: end}
	ok := true
	for _, part := range path {
		cur, ok = findChildBox(data, cur.start+int(cur.header), cur.end, part)
		if !ok {
			return boxRef{}, false
		}
	}
	return cur, true
}

// ---------------------------------------------------------------------------
// Track / sample table parsing
// ---------------------------------------------------------------------------

type sttsEntry struct {
	Count uint32
	Delta uint32
}

type cttsEntry struct {
	Count  uint32
	Offset int32
}

type stscEntry struct {
	FirstChunk      uint32
	SamplesPerChunk uint32
	SampleDescIndex uint32
}

type elstEntry struct {
	SegmentDuration int64
	MediaTime       int64
	Rate            int32
}

type elstInfo struct {
	Version int
	Entries []elstEntry
}

type cttsInfo struct {
	Version int
	Entries []cttsEntry
	Total   int64
	Min     int64
	Max     int64
	NonZero bool
}

type avcConfig struct {
	Version      byte
	Profile      byte
	Compat       byte
	Level        byte
	LengthSize   int
	SPS          [][]byte
	PPS          [][]byte
	Extension    []byte
	Raw          []byte
	HasExtension bool
}

type trackBox struct {
	handler         string
	mdhdTS          int64
	mdhdDur         int64
	elst            *elstInfo
	elstRef         boxRef
	hasElstRef      bool
	stts            []sttsEntry
	sttsCount       int64
	sttsTicks       int64
	ctts            *cttsInfo
	sampleSize      uint32
	sampleCnt       int64
	sizes           []uint32
	stsc            []stscEntry
	chunks          []int64
	sampleDescCount int
	avcC            *avcConfig
	codec           string
	width           int32
	height          int32
	audioRate       int64
	audioChan       int
	esds            []byte
	drefSelf        bool
	hasDref         bool
	maxSamples      int64
}

type mvhdInfo struct {
	Timescale int64
	Duration  int64
}

// sampleLimit returns the custom track sample limit or the base safety floor
// for synthetic trackBox values built by tests.
func (t *trackBox) sampleLimit() int64 {
	if t != nil && t.maxSamples > 0 {
		return t.maxSamples
	}
	return mp4MaxSamples
}

func parseFullBoxVersion(payload []byte) int {
	if len(payload) < 4 {
		return -1
	}
	return int(payload[0])
}

func parseMvhd(moov []byte, ref boxRef) (mvhdInfo, error) {
	payload := moov[ref.start+int(ref.header) : ref.end]
	ver := parseFullBoxVersion(payload)
	var ts, dur int64
	if ver == 1 {
		if len(payload) < 32 {
			return mvhdInfo{}, failf(CodeCorrupt, "mvhd 过短")
		}
		ts = int64(binary.BigEndian.Uint32(payload[20:24]))
		dur = int64(binary.BigEndian.Uint64(payload[24:32]))
	} else {
		if len(payload) < 20 {
			return mvhdInfo{}, failf(CodeCorrupt, "mvhd 过短")
		}
		ts = int64(binary.BigEndian.Uint32(payload[12:16]))
		dur = int64(binary.BigEndian.Uint32(payload[16:20]))
	}
	return mvhdInfo{Timescale: ts, Duration: dur}, nil
}

func parseMdhd(moov []byte, ref boxRef) (int64, int64, error) {
	payload := moov[ref.start+int(ref.header) : ref.end]
	if len(payload) < 20 {
		return 0, 0, failf(CodeCorrupt, "mdhd 过短")
	}
	if payload[0] == 1 {
		if len(payload) < 36 {
			return 0, 0, failf(CodeCorrupt, "mdhd v1 过短")
		}
		return int64(binary.BigEndian.Uint32(payload[20:24])), int64(binary.BigEndian.Uint64(payload[24:32])), nil
	}
	return int64(binary.BigEndian.Uint32(payload[12:16])), int64(binary.BigEndian.Uint32(payload[16:20])), nil
}

func parseElst(moov []byte, ref boxRef) (*elstInfo, error) {
	payload := moov[ref.start+int(ref.header) : ref.end]
	if len(payload) < 8 {
		return nil, failf(CodeCorrupt, "elst 过短")
	}
	ver := int(payload[0])
	count := int(binary.BigEndian.Uint32(payload[4:8]))
	entrySize := 12
	if ver == 1 {
		entrySize = 20
	}
	if count < 0 || count > 64 || 8+count*entrySize > len(payload) {
		return nil, failf(CodeCorrupt, "elst 条目异常")
	}
	info := &elstInfo{Version: ver}
	for i := 0; i < count; i++ {
		base := 8 + i*entrySize
		var segDur, mediaTime int64
		var rate int32
		if ver == 1 {
			segDur = int64(binary.BigEndian.Uint64(payload[base : base+8]))
			mediaTime = int64(binary.BigEndian.Uint64(payload[base+8 : base+16]))
			rate = int32(binary.BigEndian.Uint32(payload[base+16 : base+20]))
		} else {
			segDur = int64(binary.BigEndian.Uint32(payload[base : base+4]))
			mediaTime = int64(int32(binary.BigEndian.Uint32(payload[base+4 : base+8])))
			rate = int32(binary.BigEndian.Uint32(payload[base+8 : base+12]))
		}
		info.Entries = append(info.Entries, elstEntry{SegmentDuration: segDur, MediaTime: mediaTime, Rate: rate})
	}
	return info, nil
}

func parseStts(moov []byte, ref boxRef) ([]sttsEntry, int64, int64, error) {
	return parseSttsWithLimits(moov, ref, mp4LimitsForSourceSize(0))
}

func parseSttsWithLimits(moov []byte, ref boxRef, lim mp4Limits) ([]sttsEntry, int64, int64, error) {
	payload := moov[ref.start+int(ref.header) : ref.end]
	if len(payload) < 8 {
		return nil, 0, 0, failf(CodeCorrupt, "stts 过短")
	}
	// Validate the declared table length against the real box payload in int64
	// before allocating anything: a uint32 count must neither overflow the
	// 8+count*8 check nor drive an allocation larger than the box contains.
	count64 := int64(binary.BigEndian.Uint32(payload[4:8]))
	maxByPayload := int64(len(payload)-8) / 8
	if count64 > maxByPayload {
		return nil, 0, 0, failf(CodeCorrupt, "stts 表被截断")
	}
	if count64 > lim.MaxSttsEntries {
		return nil, 0, 0, failf(CodeCorrupt, "stts 条目数超出上限")
	}
	count := int(count64)
	entries := make([]sttsEntry, count)
	var totalCount, totalTicks int64
	for i := 0; i < count; i++ {
		at := 8 + i*8
		c := binary.BigEndian.Uint32(payload[at : at+4])
		d := binary.BigEndian.Uint32(payload[at+4 : at+8])
		entries[i] = sttsEntry{Count: c, Delta: d}
		// Guard both the per-entry product and the running sum against int64
		// overflow for corrupt huge count/delta pairs.
		if c != 0 && int64(d) > math.MaxInt64/int64(c) {
			return nil, 0, 0, failf(CodeCorrupt, "stts 时长溢出")
		}
		term := int64(c) * int64(d)
		if totalTicks > math.MaxInt64-term {
			return nil, 0, 0, failf(CodeCorrupt, "stts 时长溢出")
		}
		totalTicks += term
		if int64(c) > lim.MaxSamples-totalCount {
			return nil, 0, 0, failf(CodeCorrupt, "stts 样本数异常")
		}
		totalCount += int64(c)
	}
	return entries, totalCount, totalTicks, nil
}

func parseCtts(moov []byte, ref boxRef, sampleCount int64) (*cttsInfo, error) {
	return parseCttsWithLimits(moov, ref, sampleCount, mp4LimitsForSourceSize(0))
}

func parseCttsWithLimits(moov []byte, ref boxRef, sampleCount int64, lim mp4Limits) (*cttsInfo, error) {
	payload := moov[ref.start+int(ref.header) : ref.end]
	if len(payload) < 8 {
		return nil, failf(CodeCorrupt, "ctts 过短")
	}
	ver := int(payload[0])
	if ver != 0 && ver != 1 {
		return nil, failf(CodeCorrupt, "ctts 版本不受支持")
	}
	count64 := int64(binary.BigEndian.Uint32(payload[4:8]))
	maxByPayload := int64(len(payload)-8) / 8
	if count64 > maxByPayload {
		return nil, failf(CodeCorrupt, "ctts 条目异常")
	}
	if count64 > lim.MaxSamples {
		return nil, failf(CodeCorrupt, "ctts 条目数超出上限")
	}
	count := int(count64)
	info := &cttsInfo{Version: ver, Min: math.MaxInt64, Max: math.MinInt64}
	for i := 0; i < count; i++ {
		at := 8 + i*8
		c := binary.BigEndian.Uint32(payload[at : at+4])
		off := int32(binary.BigEndian.Uint32(payload[at+4 : at+8]))
		info.Entries = append(info.Entries, cttsEntry{Count: c, Offset: off})
		info.Total += int64(c)
		if int64(off) < info.Min {
			info.Min = int64(off)
		}
		if int64(off) > info.Max {
			info.Max = int64(off)
		}
		if off != 0 {
			info.NonZero = true
		}
		if info.Total > lim.MaxSamples {
			return nil, failf(CodeCorrupt, "ctts 样本数异常")
		}
	}
	if count == 0 {
		info.Min = 0
		info.Max = 0
	}
	if sampleCount >= 0 && info.Total != sampleCount {
		return nil, failf(CodeCorrupt, "ctts 样本数与 stsz 不一致")
	}
	return info, nil
}

func parseStsz(moov []byte, ref boxRef) (uint32, int64, []uint32, error) {
	return parseStszWithLimits(moov, ref, mp4LimitsForSourceSize(0))
}

func parseStszWithLimits(moov []byte, ref boxRef, lim mp4Limits) (uint32, int64, []uint32, error) {
	payload := moov[ref.start+int(ref.header) : ref.end]
	if len(payload) < 12 {
		return 0, 0, nil, failf(CodeCorrupt, "stsz 过短")
	}
	sampleSize := binary.BigEndian.Uint32(payload[4:8])
	count := int64(binary.BigEndian.Uint32(payload[8:12]))
	if count < 0 || count > lim.MaxSamples {
		return 0, 0, nil, failf(CodeCorrupt, "stsz 样本数异常")
	}
	if sampleSize != 0 {
		return sampleSize, count, nil, nil
	}
	if int64(len(payload)-12) < count*4 {
		return 0, 0, nil, failf(CodeCorrupt, "stsz 表被截断")
	}
	sizes := make([]uint32, count)
	for i := int64(0); i < count; i++ {
		at := 12 + int(i)*4
		sizes[i] = binary.BigEndian.Uint32(payload[at : at+4])
	}
	return 0, count, sizes, nil
}

func parseStsc(moov []byte, ref boxRef) ([]stscEntry, error) {
	return parseStscWithLimits(moov, ref, mp4LimitsForSourceSize(0))
}

func parseStscWithLimits(moov []byte, ref boxRef, lim mp4Limits) ([]stscEntry, error) {
	payload := moov[ref.start+int(ref.header) : ref.end]
	if len(payload) < 8 {
		return nil, failf(CodeCorrupt, "stsc 过短")
	}
	// Validate the declared table length against the real box payload before
	// considering the entry cap or allocating anything: a corrupt/truncated box
	// must never be accepted and a malicious count must not drive an OOM.
	count64 := int64(binary.BigEndian.Uint32(payload[4:8]))
	maxByPayload := int64(len(payload)-8) / 12
	if count64 > maxByPayload {
		return nil, failf(CodeCorrupt, "stsc 表被截断")
	}
	if count64 == 0 {
		return nil, failf(CodeCorrupt, "stsc 条目为空")
	}
	if count64 > lim.MaxStsc {
		return nil, failf(CodeCorrupt, "stsc 条目数超出上限")
	}
	count := int(count64)
	out := make([]stscEntry, count)
	var prevFirstChunk uint32
	for i := 0; i < count; i++ {
		at := 8 + i*12
		entry := stscEntry{
			FirstChunk:      binary.BigEndian.Uint32(payload[at : at+4]),
			SamplesPerChunk: binary.BigEndian.Uint32(payload[at+4 : at+8]),
			SampleDescIndex: binary.BigEndian.Uint32(payload[at+8 : at+12]),
		}
		// ISO/IEC 14496-12: the first entry must start at chunk 1 and subsequent
		// first_chunk values must be strictly increasing. Runs apply until the
		// next entry (the last entry covers all remaining chunks).
		if i == 0 {
			if entry.FirstChunk != 1 {
				return nil, failf(CodeCorrupt, "stsc 首条目 FirstChunk 非 1")
			}
		} else if entry.FirstChunk <= prevFirstChunk {
			return nil, failf(CodeCorrupt, "stsc FirstChunk 未严格递增")
		}
		if entry.SamplesPerChunk == 0 {
			return nil, failf(CodeCorrupt, "stsc 每块样本数为 0")
		}
		if entry.SampleDescIndex == 0 {
			return nil, failf(CodeCorrupt, "stsc 样本描述索引为 0")
		}
		prevFirstChunk = entry.FirstChunk
		out[i] = entry
	}
	return out, nil
}

// validateStscMapping cross-checks the parsed stsc runs against the chunk and
// sample-description tables. It runs after both tables are parsed.
func validateStscMapping(stsc []stscEntry, chunkCount, sampleDescCount int) error {
	if len(stsc) == 0 {
		return nil
	}
	if chunkCount > 0 && int64(stsc[len(stsc)-1].FirstChunk) > int64(chunkCount) {
		return failf(CodeCorrupt, "stsc FirstChunk 超出 stco 块数")
	}
	if sampleDescCount > 0 {
		for _, entry := range stsc {
			if entry.SampleDescIndex == 0 || int(entry.SampleDescIndex) > sampleDescCount {
				return failf(CodeCorrupt, "stsc 样本描述索引越界")
			}
		}
	}
	return nil
}

func parseChunks(moov []byte, stco, co64 *boxRef) ([]int64, error) {
	return parseChunksWithLimits(moov, stco, co64, mp4LimitsForSourceSize(0))
}

func parseChunksWithLimits(moov []byte, stco, co64 *boxRef, lim mp4Limits) ([]int64, error) {
	var ref boxRef
	wide := false
	if stco != nil {
		ref = *stco
	} else if co64 != nil {
		ref = *co64
		wide = true
	} else {
		return nil, nil
	}
	payload := moov[ref.start+int(ref.header) : ref.end]
	if len(payload) < 8 {
		return nil, failf(CodeCorrupt, "stco 过短")
	}
	boxType := "stco"
	entrySize := int64(4)
	if wide {
		boxType = "co64"
		entrySize = 8
	}
	count64 := int64(binary.BigEndian.Uint32(payload[4:8]))
	maxByPayload := int64(len(payload)-8) / entrySize
	if count64 > maxByPayload {
		return nil, failf(CodeCorrupt, "%s 表被截断", boxType)
	}
	if count64 > lim.MaxChunks {
		return nil, failf(CodeCorrupt, "%s 条目数超出上限", boxType)
	}
	count := int(count64)
	out := make([]int64, count)
	if wide {
		for i := 0; i < count; i++ {
			at := 8 + i*8
			out[i] = int64(binary.BigEndian.Uint64(payload[at : at+8]))
		}
	} else {
		for i := 0; i < count; i++ {
			at := 8 + i*4
			out[i] = int64(binary.BigEndian.Uint32(payload[at : at+4]))
		}
	}
	return out, nil
}

func parseStsd(moov []byte, ref boxRef, track *trackBox) error {
	payload := moov[ref.start+int(ref.header) : ref.end]
	if len(payload) < 8 {
		return nil
	}
	count := int(binary.BigEndian.Uint32(payload[4:8]))
	if count < 1 || count > 8 {
		return failf(CodeUnsupportedTracks, "样本描述数量异常")
	}
	track.sampleDescCount = count
	entries := parseChildBoxes(payload, 8, len(payload))
	if len(entries) == 0 {
		return failf(CodeCorrupt, "stsd 样本描述缺失")
	}
	entry := entries[0]
	track.codec = entry.typ
	switch entry.typ {
	case "avc1":
		if entry.end-entry.start < 8+78 {
			return failf(CodeCorrupt, "avc1 样本描述过短")
		}
		track.width = int32(binary.BigEndian.Uint16(payload[entry.start+8+24 : entry.start+8+26]))
		track.height = int32(binary.BigEndian.Uint16(payload[entry.start+8+26 : entry.start+8+28]))
		children := parseChildBoxes(payload, entry.start+8+78, entry.end)
		for _, child := range children {
			if child.typ == "avcC" {
				cfg, err := parseAvcC(payload[child.start+int(child.header) : child.end])
				if err != nil {
					return err
				}
				track.avcC = cfg
				break
			}
		}
		if track.avcC == nil {
			return failf(CodeUnsupportedVideo, "缺少 avcC 配置")
		}
	case "mp4a":
		// AudioSampleEntry: 8 bytes box header + 28 bytes fixed fields.
		if entry.end-entry.start < 8+28 {
			return failf(CodeCorrupt, "mp4a 样本描述过短")
		}
		track.audioChan = int(binary.BigEndian.Uint16(payload[entry.start+8+16 : entry.start+8+18]))
		track.audioRate = int64(binary.BigEndian.Uint32(payload[entry.start+8+24:entry.start+8+28]) >> 16)
		children := parseChildBoxes(payload, entry.start+8+28, entry.end)
		for _, child := range children {
			if child.typ == "esds" {
				track.esds = append([]byte(nil), payload[child.start+int(child.header):child.end]...)
			}
		}
	default:
		// Recorded so Probe can classify unsupported codecs.
	}
	return nil
}

func parseAvcC(payload []byte) (*avcConfig, error) {
	if len(payload) < 7 {
		return nil, failf(CodeUnsupportedVideo, "avcC 过短")
	}
	cfg := &avcConfig{
		Version:    payload[0],
		Profile:    payload[1],
		Compat:     payload[2],
		Level:      payload[3],
		LengthSize: int(payload[4]&0x03) + 1,
		Raw:        append([]byte(nil), payload...),
	}
	if cfg.Version != 1 || cfg.LengthSize != 4 {
		return nil, failf(CodeUnsupportedVideo, "avcC 版本或 NAL 长度字段不受支持")
	}
	pos := 6
	spsCount := int(payload[5] & 0x1f)
	for i := 0; i < spsCount; i++ {
		if pos+2 > len(payload) {
			return nil, failf(CodeCorrupt, "avcC SPS 长度缺失")
		}
		n := int(binary.BigEndian.Uint16(payload[pos : pos+2]))
		pos += 2
		if n <= 0 || pos+n > len(payload) {
			return nil, failf(CodeCorrupt, "avcC SPS 越界")
		}
		cfg.SPS = append(cfg.SPS, append([]byte(nil), payload[pos:pos+n]...))
		pos += n
	}
	if pos >= len(payload) {
		return nil, failf(CodeCorrupt, "avcC PPS 计数缺失")
	}
	ppsCount := int(payload[pos])
	pos++
	for i := 0; i < ppsCount; i++ {
		if pos+2 > len(payload) {
			return nil, failf(CodeCorrupt, "avcC PPS 长度缺失")
		}
		n := int(binary.BigEndian.Uint16(payload[pos : pos+2]))
		pos += 2
		if n <= 0 || pos+n > len(payload) {
			return nil, failf(CodeCorrupt, "avcC PPS 越界")
		}
		cfg.PPS = append(cfg.PPS, append([]byte(nil), payload[pos:pos+n]...))
		pos += n
	}
	if pos < len(payload) {
		rest := payload[pos:]
		cfg.Extension = append([]byte(nil), rest...)
		cfg.HasExtension = len(rest) > 0
	}
	return cfg, nil
}

func avcDefaultExtension(ext []byte) bool {
	// ISO/IEC 14496-15 High-profile avcC extension defaults:
	// chroma_format=1 (0xFD), bit_depth_luma_minus8=0 (0xF8),
	// bit_depth_chroma_minus8=0 (0xF8), numOfSequenceParameterSetExt=0.
	if len(ext) == 0 {
		return true
	}
	return len(ext) == 4 && ext[0] == 0xFD && ext[1] == 0xF8 && ext[2] == 0xF8 && ext[3] == 0x00
}

func parseTracks(moov []byte) ([]*trackBox, error) {
	return parseTracksWithLimits(moov, mp4LimitsForSourceSize(0))
}

func parseTracksWithLimits(moov []byte, lim mp4Limits) ([]*trackBox, error) {
	var tracks []*trackBox
	for _, trakRef := range parseChildBoxes(moov, 0, len(moov)) {
		if trakRef.typ != "trak" {
			continue
		}
		mdiaRef, ok := findChildBox(moov, trakRef.start+int(trakRef.header), trakRef.end, "mdia")
		if !ok {
			continue
		}
		hdlrRef, ok := findChildBox(moov, mdiaRef.start+int(mdiaRef.header), mdiaRef.end, "hdlr")
		if !ok {
			continue
		}
		hdlrPayload := moov[hdlrRef.start+int(hdlrRef.header) : hdlrRef.end]
		if len(hdlrPayload) < 12 {
			continue
		}
		track := &trackBox{handler: string(hdlrPayload[8:12]), maxSamples: lim.MaxSamples}

		// dref self-contained check (minf/dinf/dref).
		if minf, ok := findChildBox(moov, mdiaRef.start+int(mdiaRef.header), mdiaRef.end, "minf"); ok {
			if dref, ok := findPathBox(moov, minf.start+int(minf.header), minf.end, "dinf", "dref"); ok {
				payload := moov[dref.start+int(dref.header) : dref.end]
				if len(payload) >= 8 {
					entries := parseChildBoxes(payload, 8, len(payload))
					track.hasDref = true
					track.drefSelf = true
					for _, e := range entries {
						flags := uint32(0)
						if len(payload) >= e.start+int(e.header)+4 {
							ep := payload[e.start+int(e.header) : e.start+int(e.header)+4]
							flags = binary.BigEndian.Uint32(ep) & 0xffffff
						}
						if e.typ != "url " || flags&0x01 == 0 {
							track.drefSelf = false
						}
					}
				}
			}
		}

		if mdhdRef, ok := findChildBox(moov, mdiaRef.start+int(mdiaRef.header), mdiaRef.end, "mdhd"); ok {
			ts, dur, err := parseMdhd(moov, mdhdRef)
			if err != nil {
				return nil, err
			}
			track.mdhdTS = ts
			track.mdhdDur = dur
		}
		if edtsRef, ok := findChildBox(moov, trakRef.start+int(trakRef.header), trakRef.end, "edts"); ok {
			if elstRef, ok := findChildBox(moov, edtsRef.start+int(edtsRef.header), edtsRef.end, "elst"); ok {
				info, err := parseElst(moov, elstRef)
				if err != nil {
					return nil, err
				}
				track.elst = info
				track.elstRef = elstRef
				track.hasElstRef = true
			}
		}
		minfRef, ok := findChildBox(moov, mdiaRef.start+int(mdiaRef.header), mdiaRef.end, "minf")
		if !ok {
			return nil, failf(CodeCorrupt, "minf 缺失")
		}
		stblRef, ok := findChildBox(moov, minfRef.start+int(minfRef.header), minfRef.end, "stbl")
		if !ok {
			return nil, failf(CodeCorrupt, "stbl 缺失")
		}
		stblStart := stblRef.start + int(stblRef.header)
		var stszRef, cttsRef, stcoRef, co64Ref, stscRef, stsdRef, sttsRef *boxRef
		for _, child := range parseChildBoxes(moov, stblStart, stblRef.end) {
			c := child
			switch c.typ {
			case "stsd":
				stsdRef = &c
			case "stts":
				sttsRef = &c
			case "ctts":
				cttsRef = &c
			case "stsz":
				stszRef = &c
			case "stsc":
				stscRef = &c
			case "stco":
				stcoRef = &c
			case "co64":
				co64Ref = &c
			}
		}
		if stsdRef == nil {
			return nil, failf(CodeCorrupt, "stsd 缺失")
		}
		if err := parseStsd(moov, *stsdRef, track); err != nil {
			return nil, err
		}
		if sttsRef != nil {
			stts, count, ticks, err := parseSttsWithLimits(moov, *sttsRef, lim)
			if err != nil {
				return nil, err
			}
			track.stts = stts
			track.sttsCount = count
			track.sttsTicks = ticks
		} else if track.handler == "vide" {
			return nil, failf(CodeCorrupt, "stts 缺失")
		}
		if stszRef != nil {
			sampleSize, sampleCnt, sizes, err := parseStszWithLimits(moov, *stszRef, lim)
			if err != nil {
				return nil, err
			}
			track.sampleSize = sampleSize
			track.sampleCnt = sampleCnt
			track.sizes = sizes
		} else if track.handler == "vide" {
			return nil, failf(CodeCorrupt, "stsz 缺失")
		}
		if track.handler == "vide" && cttsRef != nil {
			ctts, err := parseCttsWithLimits(moov, *cttsRef, track.sampleCnt, lim)
			if err != nil {
				return nil, err
			}
			track.ctts = ctts
		}
		if stscRef != nil {
			stsc, err := parseStscWithLimits(moov, *stscRef, lim)
			if err != nil {
				return nil, err
			}
			track.stsc = stsc
		}
		chunks, err := parseChunksWithLimits(moov, stcoRef, co64Ref, lim)
		if err != nil {
			return nil, err
		}
		track.chunks = chunks
		if err := validateStscMapping(track.stsc, len(track.chunks), track.sampleDescCount); err != nil {
			return nil, err
		}
		tracks = append(tracks, track)
	}
	return tracks, nil
}

// mvhdTimescale finds the movie timescale.
func mvhdTimescale(moov []byte) (int64, error) {
	ref, ok := findChildBox(moov, 0, len(moov), "mvhd")
	if !ok {
		return 0, failf(CodeCorrupt, "mvhd 缺失")
	}
	info, err := parseMvhd(moov, ref)
	if err != nil {
		return 0, err
	}
	if info.Timescale <= 0 {
		return 0, failf(CodeCorrupt, "mvhd timescale 无效")
	}
	return info.Timescale, nil
}

// ---------------------------------------------------------------------------
// Sample iteration / AU hashes
// ---------------------------------------------------------------------------

// forEachSample enumerates MP4 samples in decode order across stsc/stco/stsz.
func (t *trackBox) forEachSample(fileSize int64, fn func(index int, offset int64, size int32) error) error {
	if t.sampleCnt <= 0 || len(t.stsc) == 0 || len(t.chunks) == 0 {
		return failf(CodeCorrupt, "样本表为空")
	}
	stscIndex := 0
	var sampleIndex int64
	for chunkIndex := 1; chunkIndex <= len(t.chunks) && sampleIndex < t.sampleCnt; chunkIndex++ {
		for stscIndex+1 < len(t.stsc) && int64(t.stsc[stscIndex+1].FirstChunk) <= int64(chunkIndex) {
			stscIndex++
		}
		if int64(t.stsc[stscIndex].FirstChunk) > int64(chunkIndex) {
			break
		}
		perChunk := int64(t.stsc[stscIndex].SamplesPerChunk)
		if perChunk <= 0 {
			return failf(CodeCorrupt, "stsc 样本数无效")
		}
		off := t.chunks[chunkIndex-1]
		for j := int64(0); j < perChunk && sampleIndex < t.sampleCnt; j++ {
			size := t.sampleSize
			if t.sampleSize == 0 {
				if sampleIndex >= int64(len(t.sizes)) {
					return failf(CodeCorrupt, "stsz 表不完整")
				}
				size = t.sizes[sampleIndex]
			}
			if size <= 0 || off < 0 || off+int64(size) > fileSize {
				return failf(CodeCorrupt, "样本范围越界")
			}
			if err := fn(int(sampleIndex), off, int32(size)); err != nil {
				return err
			}
			off += int64(size)
			sampleIndex++
		}
	}
	if sampleIndex != t.sampleCnt {
		return failf(CodeCorrupt, "样本映射不完整")
	}
	return nil
}

func (t *trackBox) sampleSizeAt(index int64) (int32, bool) {
	if t.sampleSize > 0 {
		return int32(t.sampleSize), true
	}
	if index < 0 || index >= int64(len(t.sizes)) {
		return 0, false
	}
	return int32(t.sizes[index]), true
}

// auDigester hashes length-prefixed NAL units of one access unit, ignoring
// byte-identical SPS/PPS parameter sets that the Annex B round trip duplicated
// in-band (the avcC parameter sets must match separately).
type auDigester struct {
	lengthSize int
	params     map[string]bool
	auHash     [32]byte
}

func newAUDigester(cfg *avcConfig) *auDigester {
	d := &auDigester{lengthSize: cfg.LengthSize, params: map[string]bool{}}
	for _, nal := range append(append([][]byte{}, cfg.SPS...), cfg.PPS...) {
		d.params[string(nal)] = true
	}
	return d
}

func (d *auDigester) digestSample(buf []byte) ([32]byte, error) {
	h := sha256.New()
	pos := 0
	for pos+d.lengthSize <= len(buf) {
		n := 0
		for i := 0; i < d.lengthSize; i++ {
			n = (n << 8) | int(buf[pos+i])
		}
		pos += d.lengthSize
		if n <= 0 || pos+n > len(buf) {
			return [32]byte{}, failf(CodeCorrupt, "NAL 长度越界")
		}
		nal := buf[pos : pos+n]
		pos += n
		if len(nal) > 0 && (nal[0]&0x1f == 7 || nal[0]&0x1f == 8) && d.params[string(nal)] {
			continue
		}
		var lenBuf [4]byte
		binary.BigEndian.PutUint32(lenBuf[:], uint32(len(nal)))
		h.Write(lenBuf[:])
		h.Write(nal)
	}
	if pos != len(buf) {
		return [32]byte{}, failf(CodeCorrupt, "样本尾部存在不完整 NAL 长度")
	}
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out, nil
}

// avcNormalizeParamSet validates one stored SPS/PPS NAL unit and strips the
// H.264 trailing_zero_8bits padding that some muxers retain at the end of a
// parameter set. Only trailing 0x00 bytes are removed: the NAL header, every
// interior byte and the avcC length prefix stay untouched. It returns nil for
// empty, all-zero or mislabelled parameter sets.
func avcNormalizeParamSet(nal []byte, nalType byte) []byte {
	if len(nal) < 2 || nal[0]&0x80 != 0 || nal[0]&0x1f != nalType {
		return nil
	}
	end := len(nal)
	for end > 0 && nal[end-1] == 0 {
		end--
	}
	if end < 2 {
		return nil
	}
	return nal[:end]
}

// avcUniqueParamSets normalizes and deduplicates one parameter set list while
// keeping the order of first appearance. Empty lists and any invalid entry
// reject the whole list.
func avcUniqueParamSets(list [][]byte, nalType byte) ([][]byte, bool) {
	if len(list) == 0 {
		return nil, false
	}
	seen := make(map[string]bool, len(list))
	out := make([][]byte, 0, len(list))
	for _, nal := range list {
		norm := avcNormalizeParamSet(nal, nalType)
		if norm == nil {
			return nil, false
		}
		key := string(norm)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, norm)
	}
	if len(out) == 0 {
		return nil, false
	}
	return out, true
}

// avcSPSHeader is the profile/compat/level triple carried by an SPS NAL unit.
type avcSPSHeader struct {
	Profile byte
	Compat  byte
	Level   byte
}

// avcSPSFields parses profile_idc/constraint_flags/level_idc from a normalized
// SPS NAL unit (NAL header 0x67, bytes [1]=profile, [2]=constraint, [3]=level).
func avcSPSFields(nal []byte) (avcSPSHeader, bool) {
	if len(nal) < 4 || nal[0]&0x80 != 0 || nal[0]&0x1f != 7 {
		return avcSPSHeader{}, false
	}
	return avcSPSHeader{Profile: nal[1], Compat: nal[2], Level: nal[3]}, true
}

// avcParamsCompatible compares SPS/PPS by normalized content and rejects
// unknown changes. Each list is reduced to a unique set after stripping
// trailing_zero padding (349). A candidate may select a subset of the source
// parameter sets (multi-parameter-set/adaptive streams such as HMN-485), so
// every candidate SPS/PPS must exist in the source set; source-only extra
// sets are allowed. New/changed candidate sets still reject. The candidate
// avcC header profile/compat/level must match one of the source SPS headers
// (or the source avcC header as the legacy compatibility fallback) instead of
// being hard-equal to the source header.
func avcParamsCompatible(src, cand *avcConfig) bool {
	if src == nil || cand == nil {
		return src == nil && cand == nil
	}
	if src.LengthSize != cand.LengthSize {
		return false
	}
	srcSPS, ok := avcUniqueParamSets(src.SPS, 7)
	if !ok {
		return false
	}
	candSPS, ok := avcUniqueParamSets(cand.SPS, 7)
	if !ok {
		return false
	}
	srcSPSSet := make(map[string]bool, len(srcSPS))
	srcHeaders := make(map[avcSPSHeader]bool, len(srcSPS))
	for _, nal := range srcSPS {
		header, ok := avcSPSFields(nal)
		if !ok {
			return false
		}
		srcSPSSet[string(nal)] = true
		srcHeaders[header] = true
	}
	for _, nal := range candSPS {
		if _, ok := avcSPSFields(nal); !ok {
			return false
		}
		if !srcSPSSet[string(nal)] {
			return false
		}
	}
	candHeader := avcSPSHeader{Profile: cand.Profile, Compat: cand.Compat, Level: cand.Level}
	if !srcHeaders[candHeader] && candHeader != (avcSPSHeader{Profile: src.Profile, Compat: src.Compat, Level: src.Level}) {
		return false
	}
	srcPPS, ok := avcUniqueParamSets(src.PPS, 8)
	if !ok {
		return false
	}
	candPPS, ok := avcUniqueParamSets(cand.PPS, 8)
	if !ok {
		return false
	}
	srcPPSSet := make(map[string]bool, len(srcPPS))
	for _, nal := range srcPPS {
		srcPPSSet[string(nal)] = true
	}
	for _, nal := range candPPS {
		if !srcPPSSet[string(nal)] {
			return false
		}
	}
	if src.HasExtension || cand.HasExtension {
		if !avcDefaultExtension(src.Extension) || !avcDefaultExtension(cand.Extension) {
			if string(src.Extension) != string(cand.Extension) {
				return false
			}
		}
	}
	return true
}

// ---------------------------------------------------------------------------
// Timing validation
// ---------------------------------------------------------------------------

type rateEvidence struct {
	Rate          Rate
	TicksPerFrame int64
	Exact         bool
	WorstDriftNum int64 // numerator of ticks drift scaled by Num (diff <= Num means <= 1 tick)
}

// analyzeVideoStts checks Σcount=N, delta>0 and cumulative prefix tolerance for
// a candidate rate. It only accepts constant or adjacent rounding deltas.
//
// Overflow-safe form: with mean = T*den/num the scaled drift is
// d_k = prefix_k*num - k*T*den, and d_{k+1} = d_k + delta*num - T*den. Because
// the loop rejects as soon as |d_k| > num, |d_k| is bounded by num and the
// increment by T*den, both guarded by rateArithmeticOK.
func analyzeVideoStts(track *trackBox, rate Rate) (*rateEvidence, error) {
	if track == nil || track.mdhdTS <= 0 {
		return nil, failf(CodeCorrupt, "视频时基无效")
	}
	if track.sttsCount <= 0 || track.sttsCount != track.sampleCnt {
		return nil, failf(CodeCorrupt, "stts 与 stsz 样本数不一致")
	}
	if track.sttsTicks <= 0 {
		return nil, failf(CodeCorrupt, "stts 时长无效")
	}
	q, rem, ok := meanTicksParts(track.mdhdTS, rate)
	if !ok || q <= 0 {
		return nil, failf(CodeRateUncertain, "帧率超出支持范围")
	}
	hi := q
	if rem != 0 {
		hi = q + 1
	}
	meanNum := track.mdhdTS * rate.Den // bounded by rateArithmeticOK
	var drift, k, worst int64
	for _, entry := range track.stts {
		if entry.Delta == 0 {
			return nil, failf(CodeCorrupt, "stts delta 为 0")
		}
		if int64(entry.Delta) != q && int64(entry.Delta) != hi {
			return nil, failf(CodeRateUncertain, "样本时长与帧率不符")
		}
		step := int64(entry.Delta)*rate.Num - meanNum
		for i := uint32(0); i < entry.Count; i++ {
			drift += step
			k++
			// |prefix*num - k*T*den| <= num  <=>  |prefix - k*T*den/num| <= 1 tick
			abs := drift
			if abs < 0 {
				abs = -abs
			}
			if abs > rate.Num {
				return nil, failf(CodeRateUncertain, "累计时间戳误差超出 1 tick")
			}
			if abs > worst {
				worst = abs
			}
			if k > track.sampleLimit() {
				return nil, failf(CodeRateUncertain, "样本数超出上限")
			}
		}
	}
	return &rateEvidence{Rate: rate, TicksPerFrame: q, Exact: rem == 0 && len(track.stts) == 1 && track.stts[0].Count > 0, WorstDriftNum: worst}, nil
}

// derivedNearConstantRate resolves a near-constant sample table (all deltas
// take at most two adjacent integer tick values, no missing/duplicated frames,
// cumulative deviation from the exact mean <= 1 tick) to its exact rational
// average rate frames*timescale/ticks reduced. Example: timescale 1200000,
// 272433 frames, stts deltas 40040/40041, ticks 10908326293 =>
// 326919600000/10908326293 = 29.96973057 fps (the 1 ms-quantised 2997/100
// family). Real VFR (delta spread > 1), frame drops/jumps and tables whose
// exact rate is outside the whitelisted domain are rejected with a clear
// RATE_UNCERTAIN reason.
func derivedNearConstantRate(track *trackBox) (Rate, error) {
	if track == nil || track.mdhdTS <= 0 || track.mdhdTS > maxRateTimescale {
		return Rate{}, failf(CodeCorrupt, "视频时基无效")
	}
	if track.sttsCount <= 0 || track.sttsCount != track.sampleCnt {
		return Rate{}, failf(CodeCorrupt, "stts 与 stsz 样本数不一致")
	}
	if track.sttsTicks <= 0 {
		return Rate{}, failf(CodeCorrupt, "stts 时长无效")
	}
	var minDelta, maxDelta uint32
	hasDelta := false
	for _, entry := range track.stts {
		if entry.Count == 0 {
			continue
		}
		if entry.Delta == 0 {
			return Rate{}, failf(CodeCorrupt, "stts delta 为 0")
		}
		if !hasDelta {
			minDelta, maxDelta, hasDelta = entry.Delta, entry.Delta, true
			continue
		}
		if entry.Delta < minDelta {
			minDelta = entry.Delta
		}
		if entry.Delta > maxDelta {
			maxDelta = entry.Delta
		}
	}
	if !hasDelta {
		return Rate{}, failf(CodeRateUncertain, "样本表为空")
	}
	if maxDelta-minDelta > 1 {
		return Rate{}, failf(CodeRateUncertain, "样本时长存在跳变（VFR 或时间跳变）")
	}
	// Exact mean rate from the totals: frames*timescale/ticks, reduced.
	// sttsCount <= sampleLimit() (<= 64M) and mdhdTS <= maxRateTimescale so the
	// product fits int64 (6.7e7 * 1e7 = 6.7e14).
	rate := Rate{Num: track.sttsCount * track.mdhdTS, Den: track.sttsTicks}
	g := gcd(rate.Num, rate.Den)
	rate.Num /= g
	rate.Den /= g
	if !rateArithmeticOK(rate, track.mdhdTS) {
		return Rate{}, failf(CodeRateUncertain, "帧率参数超出支持范围")
	}
	if !rateWithinWhitelistDomain(rate) {
		return Rate{}, failf(CodeRateUncertain, "精确帧率不在支持域内")
	}
	if _, err := analyzeVideoStts(track, rate); err != nil {
		return Rate{}, err
	}
	return rate, nil
}

// exactConstantRate returns the exact rate when the sample table has one
// constant delta and the timescale/delta ratio is one of the whitelisted rates.
func exactConstantRate(track *trackBox) (Rate, bool) {
	if len(track.stts) != 1 || track.stts[0].Delta == 0 {
		return Rate{}, false
	}
	rate := Rate{Num: track.mdhdTS, Den: int64(track.stts[0].Delta)}
	g := gcd(rate.Num, rate.Den)
	rate.Num /= g
	rate.Den /= g
	if rateInWhitelist(rate) {
		return rate, true
	}
	return Rate{}, false
}

func gcd(a, b int64) int64 {
	if a < 0 {
		a = -a
	}
	if b < 0 {
		b = -b
	}
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// rateUniqueness resolves the allowed rate. Whitelisted candidates that only
// fall within tolerance require exact unique timebase evidence (constant exact
// ratio or exact avg/r frame rates agreeing). When no whitelisted candidate
// passes, a near-constant sample table may resolve to its exact rational
// average rate (derivedNearConstantRate); anything else is RATE_UNCERTAIN.
func rateUniqueness(track *trackBox, avgRate, rRate string) (Rate, error) {
	var matched []Rate
	var evidence []*rateEvidence
	for _, candidate := range allowedRates {
		ev, err := analyzeVideoStts(track, candidate)
		if err == nil {
			matched = append(matched, candidate)
			evidence = append(evidence, ev)
		}
	}
	avg, avgOK := ParseRate(avgRate)
	rr, rOK := ParseRate(rRate)
	derived, derivedErr := derivedNearConstantRate(track)
	if len(matched) == 1 {
		ev := evidence[0]
		if !avgOK || avg == ev.Rate {
			return ev.Rate, nil
		}
		// Cross-check exact ffprobe frame rates when they parse as rationals.
		if rOK && rr == ev.Rate {
			return ev.Rate, nil
		}
		// A near-constant table can have an exact average slightly different
		// from the whitelisted rate; ffprobe then reports that exact average.
		if derivedErr == nil && ratesClose(avg, derived) {
			return derived, nil
		}
		return Rate{}, failf(CodeRateUncertain, "帧率证据冲突")
	}
	if len(matched) == 2 {
		// Two allowed rates fell within the tolerance (short clips can do this).
		if exact, ok := exactConstantRate(track); ok {
			if (avgOK && avg != exact) || (rOK && rr != exact) {
				return Rate{}, failf(CodeRateUncertain, "帧率证据冲突")
			}
			return exact, nil
		}
		if avgOK && rOK && avg == rr && rateInWhitelist(avg) {
			for _, candidate := range matched {
				if candidate == avg {
					return avg, nil
				}
			}
		}
		if derivedErr == nil && avgOK && ratesClose(avg, derived) && avg != derived {
			// Both whitelisted rates fell in tolerance but the exact table mean
			// is a different (quantised) rational: use the exact mean.
			return derived, nil
		}
		return Rate{}, failf(CodeRateUncertain, "帧率候选不唯一且缺少精确时基证据")
	}
	// No whitelisted candidate matched the sample table: only a near-constant
	// table with an exact rational average inside the whitelisted domain passes.
	if derivedErr == nil {
		if avgOK && !ratesClose(avg, derived) {
			return Rate{}, failf(CodeRateUncertain, "帧率证据冲突")
		}
		return derived, nil
	}
	return Rate{}, derivedErr
}

// videoEditPlan is the validated source video edit result: the presentation
// starts at display frame SkipFrames (media time SkipTicks) and runs for
// PresentationFrames = sampleCnt - SkipFrames frames.
type videoEditPlan struct {
	SkipFrames  int64
	SkipTicks   int64
	HasEditList bool
}

// videoEditSkipToleranceTicks is how far an edit-list media_time may sit from
// the frame boundary it selects. Evidence: the 11988/400 files have
// media_time 800 = exactly 2 frames; the 1200000/40040-40041 files have
// media_time 40039 against frame 1 at 40040 or 40041 (the exact mean is
// 40040.4, i.e. 1.4 ticks): <= 2 ticks accepts both because deltas are
// quantised to 1 tick.
const videoEditSkipToleranceTicks = int64(2)

// firstDisplayTimeAtOrAfter walks the decode-order stts table (source has no
// ctts, so the media timeline is the sample start offset) and returns the
// first sample index whose start time is >= mediaTime together with that
// start time. ok is false when no sample starts at or after mediaTime.
func firstDisplayTimeAtOrAfter(track *trackBox, mediaTime int64) (index, displayTicks int64, ok bool) {
	var at int64
	var k int64
	for _, entry := range track.stts {
		if entry.Delta == 0 {
			return 0, 0, false
		}
		for i := uint32(0); i < entry.Count; i++ {
			if at >= mediaTime {
				return k, at, true
			}
			at += int64(entry.Delta)
			k++
			if k > track.sampleLimit() {
				return 0, 0, false
			}
		}
	}
	if k > 0 && at >= mediaTime {
		// mediaTime == end of the last sample: there is no frame at or after it.
		return 0, 0, false
	}
	return 0, 0, false
}

// validateVideoEdit enforces the source video edit-list rule: at most one
// segment with rate 1 whose media_time is on a whole frame boundary (0 or a
// small frame-boundary quantisation). Non-zero media_time skips SkipFrames
// leading presentation frames; the segment duration must cover either the full
// media duration (ffmpeg convention) or the presentation duration (the real
// 1.2 MHz files use this) within one movie tick. Multi-segment edits, rate != 1,
// negative/out-of-range offsets and segments that match neither duration are
// rejected as EDIT_UNSAFE.
func validateVideoEdit(track *trackBox, movieTimescale int64, rate Rate) (videoEditPlan, error) {
	_ = rate
	if track == nil {
		return videoEditPlan{}, failf(CodeUnsupportedTracks, "缺少视频轨")
	}
	if track.elst == nil {
		return videoEditPlan{}, nil
	}
	if len(track.elst.Entries) != 1 {
		return videoEditPlan{}, failf(CodeEditUnsafe, "视频轨包含多段或空剪辑")
	}
	entry := track.elst.Entries[0]
	if entry.Rate != 0x00010000 {
		return videoEditPlan{}, failf(CodeEditUnsafe, "视频编辑速率不为 1")
	}
	if entry.MediaTime < 0 {
		return videoEditPlan{}, failf(CodeEditUnsafe, "视频编辑起点为负")
	}
	if entry.SegmentDuration <= 0 {
		return videoEditPlan{}, failf(CodeEditUnsafe, "视频编辑时长为空")
	}
	if movieTimescale <= 0 || track.mdhdTS <= 0 || track.sttsTicks <= 0 {
		return videoEditPlan{}, failf(CodeEditUnsafe, "视频时基无效")
	}
	if track.sttsTicks > math.MaxInt64/movieTimescale || entry.SegmentDuration > math.MaxInt64/track.mdhdTS {
		return videoEditPlan{}, failf(CodeEditUnsafe, "视频时基超出支持范围")
	}
	plan := videoEditPlan{HasEditList: true}
	if entry.MediaTime > 0 {
		if track.sttsCount <= 0 || track.sttsCount != track.sampleCnt {
			return videoEditPlan{}, failf(CodeEditUnsafe, "无法解析视频编辑起点")
		}
		skip, boundary, ok := firstDisplayTimeAtOrAfter(track, entry.MediaTime)
		if !ok || skip <= 0 {
			return videoEditPlan{}, failf(CodeEditUnsafe, "视频编辑起点越界")
		}
		if skip >= track.sampleCnt {
			return videoEditPlan{}, failf(CodeEditUnsafe, "视频编辑跳过的帧数不小于总帧数")
		}
		if boundary-entry.MediaTime > videoEditSkipToleranceTicks {
			return videoEditPlan{}, failf(CodeEditUnsafe, "视频编辑起点不在帧边界上")
		}
		plan.SkipFrames = skip
		plan.SkipTicks = boundary
	}
	// Segment duration: full media duration (ffmpeg writes track duration) or
	// presentation duration after the edit start. Tolerance is two movie ticks
	// (muxers round the millisecond duration either way); a segment matching
	// neither is EDIT_UNSAFE.
	fullNum := track.sttsTicks * movieTimescale
	presentationNum := (track.sttsTicks - plan.SkipTicks) * movieTimescale
	actualNum := entry.SegmentDuration * track.mdhdTS
	tolerance := 2 * track.mdhdTS
	if plan.SkipTicks > 0 && presentationNum <= 0 {
		return videoEditPlan{}, failf(CodeEditUnsafe, "视频编辑后无可用展示时长")
	}
	if absDiff64(fullNum, actualNum) > tolerance && absDiff64(presentationNum, actualNum) > tolerance {
		return videoEditPlan{}, failf(CodeEditUnsafe, "视频编辑时长与可用展示时长不一致")
	}
	return plan, nil
}

func absDiff64(a, b int64) int64 {
	diff := a - b
	if diff < 0 {
		diff = -diff
	}
	return diff
}

// validateCandidateVideoEdit checks the candidate video edit list against the
// rebuild contract: at most one segment, rate 1, non-negative media_time and a
// segment duration covering either the full media duration (ffmpeg writes the
// track duration) or the presentation duration after the edit start (what the
// patched candidate writes), within one movie tick.
func validateCandidateVideoEdit(track *trackBox, movieTimescale, skipFrames int64) error {
	if track == nil {
		return failf(CodePTSInvalid, "候选缺少视频轨")
	}
	if track.elst == nil {
		if skipFrames > 0 {
			return failf(CodePTSInvalid, "候选缺少视频编辑表")
		}
		return nil
	}
	if len(track.elst.Entries) != 1 {
		return failf(CodePTSInvalid, "候选编辑表包含多段或空剪辑")
	}
	entry := track.elst.Entries[0]
	if entry.Rate != 0x00010000 {
		return failf(CodePTSInvalid, "候选编辑速率不为 1")
	}
	if entry.MediaTime < 0 {
		return failf(CodePTSInvalid, "候选编辑起点为负")
	}
	if entry.SegmentDuration <= 0 {
		return failf(CodePTSInvalid, "候选编辑时长为空")
	}
	if movieTimescale <= 0 || track.mdhdTS <= 0 || track.sttsTicks <= 0 {
		return failf(CodePTSInvalid, "候选时基无效")
	}
	if track.sttsTicks > math.MaxInt64/movieTimescale || entry.SegmentDuration > math.MaxInt64/track.mdhdTS {
		return failf(CodePTSInvalid, "候选时基超出支持范围")
	}
	// Full media duration (ffmpeg writes the track duration) or the display
	// presentation length (max display end minus media_time, what the edit-skip
	// patch writes); both within one movie tick.
	maxEnd := track.sttsTicks
	if track.ctts != nil {
		_, end, derr := candidateDisplayTimes(track)
		if derr != nil {
			return derr
		}
		maxEnd = end
	}
	if maxEnd > math.MaxInt64/movieTimescale || entry.MediaTime >= maxEnd {
		return failf(CodePTSInvalid, "候选编辑起点超出媒体时长")
	}
	fullNum := track.sttsTicks * movieTimescale
	presentationNum := (maxEnd - entry.MediaTime) * movieTimescale
	actualNum := entry.SegmentDuration * track.mdhdTS
	tolerance := 2 * track.mdhdTS
	if absDiff64(fullNum, actualNum) > tolerance && absDiff64(presentationNum, actualNum) > tolerance {
		return failf(CodePTSInvalid, "候选编辑时长与展示时长不一致")
	}
	return nil
}

// candidateDisplayTimes expands decode-order DTS plus ctts offsets for a
// candidate track and returns the sorted display times (media ticks, no edit
// applied) and the maximum display end (last display time + frame duration).
func candidateDisplayTimes(track *trackBox) (sorted []int64, maxEnd int64, err error) {
	if track == nil || track.sttsCount <= 0 || track.sttsCount != track.sampleCnt {
		return nil, 0, failf(CodePTSInvalid, "候选样本计数不一致")
	}
	if track.ctts == nil || track.ctts.Total != track.sampleCnt || len(track.ctts.Entries) == 0 {
		return nil, 0, failf(CodePTSInvalid, "候选 ctts 覆盖不足")
	}
	if track.sampleCnt > track.sampleLimit() {
		return nil, 0, failf(CodePTSInvalid, "候选样本数异常")
	}
	n := int(track.sampleCnt)
	if n <= 0 {
		return nil, 0, failf(CodePTSInvalid, "候选样本数异常")
	}
	sorted = make([]int64, 0, n)
	var dts int64
	cttsPos := 0
	cttsLeft := int64(track.ctts.Entries[0].Count)
	curOff := int64(track.ctts.Entries[0].Offset)
	for _, entry := range track.stts {
		for i := uint32(0); i < entry.Count; i++ {
			for cttsLeft == 0 {
				cttsPos++
				if cttsPos >= len(track.ctts.Entries) {
					return nil, 0, failf(CodePTSInvalid, "候选 ctts 覆盖不足")
				}
				cttsLeft = int64(track.ctts.Entries[cttsPos].Count)
				curOff = int64(track.ctts.Entries[cttsPos].Offset)
			}
			display := dts + curOff
			sorted = append(sorted, display)
			end := display + int64(entry.Delta)
			if end > maxEnd {
				maxEnd = end
			}
			cttsLeft--
			dts += int64(entry.Delta)
		}
	}
	if int64(len(sorted)) != track.sampleCnt {
		return nil, 0, failf(CodePTSInvalid, "候选时间线样本数不一致")
	}
	sortInt64(sorted)
	for i := 1; i < len(sorted); i++ {
		if sorted[i] == sorted[i-1] {
			return nil, 0, failf(CodePTSInvalid, "候选显示时间存在重复")
		}
	}
	return sorted, maxEnd, nil
}

// validateAudioEdit checks the AAC edit list against priming/tail-padding
// evidence. media_time must equal the first packet skip_samples and the
// segment must cover totalSamples - mediaTime - tailDiscard within 1 audio tick.
func validateAudioEdit(elst *elstInfo, audioTimescale, movieTimescale, totalSamples, priming, tailDiscard int64) error {
	if audioTimescale <= 0 || movieTimescale <= 0 {
		return failf(CodeCorrupt, "音频时基无效")
	}
	if elst == nil {
		if priming != 0 || tailDiscard != 0 {
			return failf(CodeEditUnsafe, "音频存在无编辑表解释的 priming/padding")
		}
		return nil
	}
	if len(elst.Entries) != 1 {
		return failf(CodeEditUnsafe, "音频轨包含多段或空剪辑")
	}
	entry := elst.Entries[0]
	if entry.Rate != 0x00010000 || entry.MediaTime < 0 {
		return failf(CodeEditUnsafe, "音频编辑表不安全")
	}
	if entry.MediaTime != priming {
		return failf(CodeEditUnsafe, "音频编辑起点与 priming 不一致")
	}
	if totalSamples <= 0 {
		return failf(CodeCorrupt, "音频总采样数无效")
	}
	effective := totalSamples - priming - tailDiscard
	if effective <= 0 {
		return failf(CodeEditUnsafe, "音频有效采样为空")
	}
	// segment_duration is in movie timescale; convert to audio ticks.
	segTicks := (entry.SegmentDuration*audioTimescale + movieTimescale/2) / movieTimescale
	diff := segTicks - effective
	if diff < 0 {
		diff = -diff
	}
	// 1 audio tick + one movie-timescale tick (edit durations are stored in
	// the movie timescale, e.g. 1 ms = 48 ticks at 48 kHz).
	tolerance := int64(1) + (audioTimescale+movieTimescale-1)/movieTimescale
	if diff > tolerance {
		return failf(CodeEditUnsafe, "音频编辑时长无法由 priming/padding 解释")
	}
	return nil
}

// displayTimeline maps candidate samples (decode order DTS + ctts - edit) to
// display ticks and validates the exact sorted timeline against i/fps.
//
// A candidate repair of a source with a non-zero video edit start keeps every
// encoded frame (dropping leading picture-order frames would break B-frame
// references) and skips them through the MP4 edit list: media_time is the
// display time of display frame skipFrames, so the first skipFrames display
// times are negative and the presented frames sit at (i-skipFrames)/fps.
// Tolerance is 2 ms + 1 output tick (accounts for MKV millisecond rounding).
// Reference ticks are evaluated as (q, rem) parts so derived rates such as
// 326919600000/10908326293 never overflow int64.
func displayTimeline(track *trackBox, rate Rate, skipFrames int64) (first, last int64, worstDriftTicks float64, duplicates int, err error) {
	if track.ctts == nil {
		return 0, 0, 0, 0, failf(CodePTSInvalid, "候选缺少 ctts")
	}
	if track.sttsCount != track.sampleCnt || track.ctts.Total != track.sampleCnt {
		return 0, 0, 0, 0, failf(CodePTSInvalid, "候选样本计数不一致")
	}
	if track.mdhdTS <= 0 {
		return 0, 0, 0, 0, failf(CodePTSInvalid, "候选时基无效")
	}
	if track.sampleCnt > track.sampleLimit() {
		return 0, 0, 0, 0, failf(CodePTSInvalid, "候选样本数异常")
	}
	n := int(track.sampleCnt)
	if n <= 0 {
		return 0, 0, 0, 0, failf(CodePTSInvalid, "候选样本数异常")
	}
	if skipFrames < 0 || skipFrames >= int64(n) {
		return 0, 0, 0, 0, failf(CodePTSInvalid, "候选编辑跳过帧数异常")
	}
	mediaTime := int64(0)
	if track.elst != nil {
		if len(track.elst.Entries) != 1 || track.elst.Entries[0].Rate != 0x00010000 {
			return 0, 0, 0, 0, failf(CodePTSInvalid, "候选编辑表不受支持")
		}
		mediaTime = track.elst.Entries[0].MediaTime
		if mediaTime < 0 {
			return 0, 0, 0, 0, failf(CodePTSInvalid, "候选编辑起点为负")
		}
	} else if skipFrames > 0 {
		return 0, 0, 0, 0, failf(CodePTSInvalid, "候选缺少视频编辑表")
	}
	q, rem, ok := meanTicksParts(track.mdhdTS, rate)
	if !ok || q <= 0 {
		return 0, 0, 0, 0, failf(CodePTSInvalid, "候选帧率超出支持范围")
	}
	// Expand DTS + ctts offsets per sample.
	pts := make([]int64, 0, n)
	var dts int64
	cttsPos := 0
	var cttsLeft int64
	if len(track.ctts.Entries) == 0 {
		return 0, 0, 0, 0, failf(CodePTSInvalid, "候选 ctts 为空")
	}
	cttsLeft = int64(track.ctts.Entries[0].Count)
	curOff := int64(track.ctts.Entries[0].Offset)
	for _, entry := range track.stts {
		for i := uint32(0); i < entry.Count; i++ {
			for cttsLeft == 0 {
				cttsPos++
				if cttsPos >= len(track.ctts.Entries) {
					return 0, 0, 0, 0, failf(CodePTSInvalid, "候选 ctts 覆盖不足")
				}
				cttsLeft = int64(track.ctts.Entries[cttsPos].Count)
				curOff = int64(track.ctts.Entries[cttsPos].Offset)
			}
			pts = append(pts, dts+curOff-mediaTime)
			cttsLeft--
			dts += int64(entry.Delta)
		}
	}
	if int64(len(pts)) != track.sampleCnt {
		return 0, 0, 0, 0, failf(CodePTSInvalid, "候选时间线样本数不一致")
	}
	sortInt64(pts)
	for i := 1; i < len(pts); i++ {
		if pts[i] == pts[i-1] {
			duplicates++
		}
	}
	if duplicates > 0 {
		return 0, 0, 0, duplicates, failf(CodePTSInvalid, "候选显示时间存在重复")
	}
	// Exactly skipFrames display times must fall before the edit start.
	skipped := int64(0)
	for _, value := range pts {
		if value < 0 {
			skipped++
		}
	}
	if skipped != skipFrames {
		return 0, 0, 0, 0, failf(CodePTSInvalid, "候选剪辑起点与跳过帧数不一致")
	}
	// Compare each sorted display tick against (i-skipFrames) * T*den/num:
	// |value*Num - (i-skip)*T*Den| <= tolTicks*Num, evaluated on (q, rem) so
	// m = value - (i-skip)*q stays small (<= frames if within tolerance).
	tolTicks := track.mdhdTS/500 + 1 // 2 ms floor + 1 tick
	if q > math.MaxInt64/8 || rate.Num > math.MaxInt64/(tolTicks+2) {
		return 0, 0, 0, 0, failf(CodePTSInvalid, "候选时基超出支持范围")
	}
	tolScaled := tolTicks * rate.Num
	worst := 0.0
	for i, value := range pts {
		j := int64(i) - skipFrames
		m := value - j*q
		if m > math.MaxInt64/rate.Num/4 || m < -math.MaxInt64/rate.Num/4 {
			return 0, 0, 0, 0, failf(CodePTSInvalid, "候选显示时间与帧率偏差过大")
		}
		if rem > 0 && (j > math.MaxInt64/rem/4 || j < -math.MaxInt64/rem/4) {
			return 0, 0, 0, 0, failf(CodePTSInvalid, "候选显示时间与帧率偏差过大")
		}
		diff := m*rate.Num - j*rem
		if diff < 0 {
			diff = -diff
		}
		if diff > tolScaled {
			return 0, 0, 0, 0, failf(CodePTSInvalid, "候选显示时间与帧率偏差过大")
		}
		drift := float64(diff) / float64(rate.Num)
		if drift > worst {
			worst = drift
		}
	}
	return pts[skipFrames], pts[len(pts)-1], worst, 0, nil
}

func sortInt64(values []int64) {
	// Insertion sort is poor for 200k frames; use a simple quicksort.
	quickSortInt64(values, 0, len(values)-1)
}

func quickSortInt64(a []int64, lo, hi int) {
	for lo < hi {
		if hi-lo < 16 {
			for i := lo + 1; i <= hi; i++ {
				v := a[i]
				j := i - 1
				for j >= lo && a[j] > v {
					a[j+1] = a[j]
					j--
				}
				a[j+1] = v
			}
			return
		}
		mid := lo + (hi-lo)/2
		pivot := a[mid]
		i, j := lo, hi
		for i <= j {
			for a[i] < pivot {
				i++
			}
			for a[j] > pivot {
				j--
			}
			if i <= j {
				a[i], a[j] = a[j], a[i]
				i++
				j--
			}
		}
		if j-lo < hi-i {
			if lo < j {
				quickSortInt64(a, lo, j)
			}
			lo = i
		} else {
			if i < hi {
				quickSortInt64(a, i, hi)
			}
			hi = j
		}
	}
}

// parseContainer is a small helper used by tests and filesystem helpers to
// parse a local file's top-level structure.
func parseContainerFile(f *os.File) (moov []byte, fileSize int64, top []boxRef, err error) {
	info, err := f.Stat()
	if err != nil {
		return nil, 0, nil, failf(CodeCorrupt, "无法读取文件信息")
	}
	fileSize = info.Size()
	lim := mp4LimitsForSourceSize(fileSize)
	moov, _, top, err = parseContainerFileFromReaderWithLimits(f, fileSize, lim)
	if err != nil {
		return nil, 0, nil, err
	}
	return moov, fileSize, top, nil
}
