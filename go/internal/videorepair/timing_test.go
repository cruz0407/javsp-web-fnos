package videorepair

import (
	"bytes"
	"encoding/binary"
	"math"
	"strings"
	"testing"
)

func TestAnalyzeVideoSttsExactRatesAndTwoHourRounding(t *testing.T) {
	// 2997/100 with timescale 2997: delta 100 exact.
	cases := []struct {
		timescale int64
		delta     uint32
		frames    int64
		wantOK    bool
	}{
		{2997, 100, 120, true},
		{30000, 1001, 120, true},
		{2997, 100, 215784, true},   // 2h at 29.97
		{30000, 1001, 215784, true}, // 2h at 29.97 (30000/1001 timebase)
	}
	for _, c := range cases {
		track := &trackBox{
			mdhdTS: c.timescale, sttsCount: c.frames, sampleCnt: c.frames,
			stts:      []sttsEntry{{Count: uint32(c.frames), Delta: c.delta}},
			sttsTicks: int64(c.frames) * int64(c.delta),
		}
		rate := Rate{Num: c.timescale, Den: int64(c.delta)}
		g := gcd(rate.Num, rate.Den)
		rate.Num /= g
		rate.Den /= g
		ev, err := analyzeVideoStts(track, rate)
		if c.wantOK && err != nil {
			t.Fatalf("expected rate %s to pass: %v", rate, err)
		}
		if ev != nil && !ev.Exact {
			t.Fatalf("constant exact stts should be exact evidence")
		}
	}
	// Two-hour clip: the wrong candidate must exceed the 1-tick tolerance.
	long := &trackBox{
		mdhdTS: 2997, sttsCount: 215784, sampleCnt: 215784,
		stts:      []sttsEntry{{Count: 215784, Delta: 100}},
		sttsTicks: 21578400,
	}
	if _, err := analyzeVideoStts(long, Rate{Num: 30000, Den: 1001}); err == nil || CodeOf(err) != CodeRateUncertain {
		t.Fatalf("30000/1001 must not match a 2h 2997/100 sample table, got %v", err)
	}
	long30 := &trackBox{
		mdhdTS: 30000, sttsCount: 215784, sampleCnt: 215784,
		stts:      []sttsEntry{{Count: 215784, Delta: 1001}},
		sttsTicks: 215784 * 1001,
	}
	if _, err := analyzeVideoStts(long30, Rate{Num: 2997, Den: 100}); err == nil || CodeOf(err) != CodeRateUncertain {
		t.Fatalf("2997/100 must not match a 2h 30000/1001 sample table, got %v", err)
	}
	rate, err := rateUniqueness(long, "2997/100", "2997/100")
	if err != nil || rate != (Rate{Num: 2997, Den: 100}) {
		t.Fatalf("expected unique 2997/100, got %v %v", rate, err)
	}
}

func TestRateUniquenessShortClipUsesExactConstantEvidence(t *testing.T) {
	short := &trackBox{
		mdhdTS: 2997, sttsCount: 180, sampleCnt: 180,
		stts:      []sttsEntry{{Count: 180, Delta: 100}},
		sttsTicks: 18000,
	}
	// Both allowed rates fall within 1 tick for a 6s clip, but the constant
	// T/delta ratio is exact evidence for 2997/100.
	rate, err := rateUniqueness(short, "2997/100", "2997/100")
	if err != nil || rate != (Rate{Num: 2997, Den: 100}) {
		t.Fatalf("short clip exact evidence failed: %v %v", rate, err)
	}
	if _, err := rateUniqueness(short, "30000/1001", "30000/1001"); err == nil {
		t.Fatal("conflicting avg_frame_rate must be rejected")
	}
}

func TestRateRejectsVFRAndAmbiguity(t *testing.T) {
	vfr := &trackBox{
		mdhdTS: 2997, sttsCount: 4, sampleCnt: 4,
		stts:      []sttsEntry{{Count: 2, Delta: 90}, {Count: 2, Delta: 140}},
		sttsTicks: 2*90 + 2*140,
	}
	if _, err := analyzeVideoStts(vfr, Rate{Num: 2997, Den: 100}); err == nil || CodeOf(err) != CodeRateUncertain {
		t.Fatalf("VFR deltas must be rejected, got %v", err)
	}
	// A non-whitelisted timescale whose short prefix falls within tolerance for
	// both allowed rates and has no exact constant-ratio evidence.
	ambiguous := &trackBox{
		mdhdTS: 2998, sttsCount: 10, sampleCnt: 10,
		stts:      []sttsEntry{{Count: 10, Delta: 100}},
		sttsTicks: 1000,
	}
	if _, err := rateUniqueness(ambiguous, "0/0", "0/0"); err == nil || CodeOf(err) != CodeRateUncertain {
		t.Fatalf("ambiguous short table must be rejected without exact evidence, got %v", err)
	}
	countMismatch := &trackBox{mdhdTS: 2997, sttsCount: 3, sampleCnt: 4, stts: []sttsEntry{{Count: 3, Delta: 100}}}
	if _, err := analyzeVideoStts(countMismatch, Rate{Num: 2997, Den: 100}); err == nil {
		t.Fatal("stts/stsz count mismatch must be rejected")
	}
	zeroDelta := &trackBox{mdhdTS: 2997, sttsCount: 1, sampleCnt: 1, stts: []sttsEntry{{Count: 1, Delta: 0}}}
	if _, err := analyzeVideoStts(zeroDelta, Rate{Num: 2997, Den: 100}); err == nil {
		t.Fatal("zero delta must be rejected")
	}
}

func TestVideoEditValidation(t *testing.T) {
	rate := Rate{Num: 2997, Den: 100}
	// Fixture-shaped track: timescale 11988, constant delta 400 (2997/100),
	// 90 frames over 36000 media ticks, movie timescale 1000.
	newTrack := func(elst *elstInfo) *trackBox {
		return &trackBox{
			mdhdTS: 11988, sampleCnt: 90, sttsCount: 90,
			stts:      []sttsEntry{{Count: 90, Delta: 400}},
			sttsTicks: 36000, elst: elst,
		}
	}
	if plan, err := validateVideoEdit(newTrack(nil), 1000, rate); err != nil || plan.SkipFrames != 0 {
		t.Fatalf("no edit list must pass with no skip: %+v %v", plan, err)
	}
	identity := &elstInfo{Entries: []elstEntry{{SegmentDuration: 3003, MediaTime: 0, Rate: 0x10000}}}
	if plan, err := validateVideoEdit(newTrack(identity), 1000, rate); err != nil || plan.SkipFrames != 0 {
		t.Fatalf("identity full-length edit must pass: %+v %v", plan, err)
	}
	// Real High-group shape: media_time 800 = exactly 2 frames, segment covers
	// the presentation (88 frames) or the full media duration (ffmpeg style).
	skip2 := &elstInfo{Entries: []elstEntry{{SegmentDuration: 2936, MediaTime: 800, Rate: 0x10000}}}
	plan, err := validateVideoEdit(newTrack(skip2), 1000, rate)
	if err != nil || plan.SkipFrames != 2 || plan.SkipTicks != 800 {
		t.Fatalf("2-frame edit skip must pass: %+v %v", plan, err)
	}
	skip2Full := &elstInfo{Entries: []elstEntry{{SegmentDuration: 3003, MediaTime: 800, Rate: 0x10000}}}
	if plan, err := validateVideoEdit(newTrack(skip2Full), 1000, rate); err != nil || plan.SkipFrames != 2 {
		t.Fatalf("ffmpeg full-duration segment with edit skip must pass: %+v %v", plan, err)
	}
	bad := []struct {
		name string
		elst *elstInfo
	}{
		{"not on frame boundary", &elstInfo{Entries: []elstEntry{{SegmentDuration: 2936, MediaTime: 200, Rate: 0x10000}}}},
		{"negative start", &elstInfo{Entries: []elstEntry{{SegmentDuration: 2936, MediaTime: -400, Rate: 0x10000}}}},
		{"rate not 1", &elstInfo{Entries: []elstEntry{{SegmentDuration: 3003, MediaTime: 0, Rate: 0x8000}}}},
		{"short segment", &elstInfo{Entries: []elstEntry{{SegmentDuration: 1500, MediaTime: 0, Rate: 0x10000}}}},
		{"segment matches neither duration", &elstInfo{Entries: []elstEntry{{SegmentDuration: 2000, MediaTime: 800, Rate: 0x10000}}}},
		{"start at or beyond end", &elstInfo{Entries: []elstEntry{{SegmentDuration: 2936, MediaTime: 35700, Rate: 0x10000}}}},
		{"multi segment", &elstInfo{Entries: []elstEntry{{SegmentDuration: 3003, MediaTime: 0, Rate: 0x10000}, {SegmentDuration: 1, MediaTime: -1, Rate: 0x10000}}}},
		{"empty edit", &elstInfo{Entries: nil}},
	}
	for _, tc := range bad {
		if _, err := validateVideoEdit(newTrack(tc.elst), 1000, rate); err == nil || CodeOf(err) != CodeEditUnsafe {
			t.Fatalf("bad video edit %q must be EDIT_UNSAFE, got %v", tc.name, err)
		}
	}
	// Near-CFR Main shape: timescale 1200000, deltas 40041/40040, media_time
	// 40039 sits 2 ticks below frame 1 (40041) and must resolve to skip 1.
	nearCFR := &trackBox{
		mdhdTS: 1200000, sampleCnt: 4, sttsCount: 4,
		stts:      []sttsEntry{{Count: 1, Delta: 40041}, {Count: 2, Delta: 40040}, {Count: 1, Delta: 40041}},
		sttsTicks: 40041 + 2*40040 + 40041,
		elst:      &elstInfo{Entries: []elstEntry{{SegmentDuration: 100, MediaTime: 40039, Rate: 0x10000}}},
	}
	nearPlan, err := validateVideoEdit(nearCFR, 1000, Rate{Num: 326919600000, Den: 10908326293})
	if err != nil || nearPlan.SkipFrames != 1 || nearPlan.SkipTicks != 40041 {
		t.Fatalf("near-CFR 1-frame edit skip must pass: %+v %v", nearPlan, err)
	}
	nearCFR.elst.Entries[0].MediaTime = 40037
	if _, err := validateVideoEdit(nearCFR, 1000, Rate{Num: 326919600000, Den: 10908326293}); err == nil || CodeOf(err) != CodeEditUnsafe {
		t.Fatalf("media_time 4 ticks off the frame boundary must be EDIT_UNSAFE, got %v", err)
	}
}

func TestAudioEditValidation(t *testing.T) {
	// Fixture-like AAC: priming 1024, total 289024 samples, 6s segment.
	elst := &elstInfo{Entries: []elstEntry{{SegmentDuration: 6000, MediaTime: 1024, Rate: 0x10000}}}
	if err := validateAudioEdit(elst, 48000, 1000, 289024, 1024, 0); err != nil {
		t.Fatalf("explained priming edit must pass: %v", err)
	}
	if err := validateAudioEdit(nil, 48000, 1000, 288000, 0, 0); err != nil {
		t.Fatalf("no edit without priming must pass: %v", err)
	}
	if err := validateAudioEdit(nil, 48000, 1000, 288000, 1024, 0); err == nil {
		t.Fatal("priming without edit list must be rejected")
	}
	wrongPriming := &elstInfo{Entries: []elstEntry{{SegmentDuration: 6000, MediaTime: 2048, Rate: 0x10000}}}
	if err := validateAudioEdit(wrongPriming, 48000, 1000, 289024, 1024, 0); err == nil || CodeOf(err) != CodeEditUnsafe {
		t.Fatalf("mismatched priming must be rejected, got %v", err)
	}
	segTooLong := &elstInfo{Entries: []elstEntry{{SegmentDuration: 6500, MediaTime: 1024, Rate: 0x10000}}}
	if err := validateAudioEdit(segTooLong, 48000, 1000, 289024, 1024, 0); err == nil {
		t.Fatal("segment not explained by priming/padding must be rejected")
	}
	tailPadded := &elstInfo{Entries: []elstEntry{{SegmentDuration: 5979, MediaTime: 1024, Rate: 0x10000}}}
	if err := validateAudioEdit(tailPadded, 48000, 1000, 289024, 1024, 1024); err != nil {
		t.Fatalf("tail padding explanation should be accepted within movie-timescale rounding: %v", err)
	}
	multi := &elstInfo{Entries: []elstEntry{{SegmentDuration: 6000, MediaTime: 1024, Rate: 0x10000}, {SegmentDuration: 1, MediaTime: 0, Rate: 0x10000}}}
	if err := validateAudioEdit(multi, 48000, 1000, 289024, 1024, 0); err == nil || CodeOf(err) != CodeEditUnsafe {
		t.Fatalf("multi-segment audio edit must be rejected, got %v", err)
	}
}

func TestDisplayTimelineMarksDuplicatesAndTailDrift(t *testing.T) {
	// Healthy candidate: timescale 16000, 4 frames at ~534 ticks with identity edit.
	good := &trackBox{
		mdhdTS: 16000, sttsCount: 4, sampleCnt: 4,
		stts: []sttsEntry{{Count: 1, Delta: 534}, {Count: 1, Delta: 534}, {Count: 1, Delta: 534}, {Count: 1, Delta: 534}},
		ctts: &cttsInfo{Version: 1, Entries: []cttsEntry{{Count: 4, Offset: 0}}, Total: 4},
	}
	first, _, drift, dups, err := displayTimeline(good, Rate{Num: 2997, Den: 100}, 0)
	if err != nil || first != 0 || dups != 0 {
		t.Fatalf("healthy timeline should pass: first=%d dups=%d err=%v", first, dups, err)
	}
	if drift > 2*16+1 {
		t.Fatalf("drift out of range: %v", drift)
	}
	// Duplicate display time from equal offsets.
	dup := &trackBox{
		mdhdTS: 16000, sttsCount: 2, sampleCnt: 2,
		stts: []sttsEntry{{Count: 2, Delta: 534}},
		ctts: &cttsInfo{Version: 1, Entries: []cttsEntry{{Count: 2, Offset: 0}}, Total: 2},
	}
	dup.stts = []sttsEntry{{Count: 1, Delta: 0}, {Count: 1, Delta: 534}}
	if _, _, _, _, err := displayTimeline(dup, Rate{Num: 2997, Den: 100}, 0); err == nil {
		t.Fatal("zero delta duplicate must fail")
	}
	// Tail drift: an earlier sample stretched so the last frame jumps far
	// beyond the 2ms+tick tolerance.
	driftTrack := &trackBox{
		mdhdTS: 16000, sttsCount: 4, sampleCnt: 4,
		stts: []sttsEntry{{Count: 1, Delta: 534}, {Count: 1, Delta: 534}, {Count: 1, Delta: 4000}, {Count: 1, Delta: 534}},
		ctts: &cttsInfo{Version: 1, Entries: []cttsEntry{{Count: 4, Offset: 0}}, Total: 4},
	}
	if _, _, _, _, err := displayTimeline(driftTrack, Rate{Num: 2997, Den: 100}, 0); err == nil || CodeOf(err) != CodePTSInvalid {
		t.Fatalf("tail drift must fail PTS_INVALID, got %v", err)
	}
	missing := &trackBox{mdhdTS: 16000, sttsCount: 4, sampleCnt: 4, stts: good.stts}
	if _, _, _, _, err := displayTimeline(missing, Rate{Num: 2997, Den: 100}, 0); err == nil || CodeOf(err) != CodePTSInvalid {
		t.Fatalf("missing ctts must fail PTS_INVALID, got %v", err)
	}
}

func TestAvcParamsCompatibleAllowsDefaultExtensionAndInBandDuplicates(t *testing.T) {
	sps := []byte{0x67, 0x64, 0, 0x1e}
	pps := []byte{0x68, 0xee}
	src := &avcConfig{Profile: 100, Compat: 0, Level: 30, LengthSize: 4, SPS: [][]byte{sps}, PPS: [][]byte{pps},
		Extension: []byte{0xFD, 0xF8, 0xF8, 0x00}, HasExtension: true}
	cand := &avcConfig{Profile: 100, Compat: 0, Level: 30, LengthSize: 4, SPS: [][]byte{sps}, PPS: [][]byte{pps}}
	if !avcParamsCompatible(src, cand) {
		t.Fatal("default High-profile avcC extension vs absent must be compatible")
	}
	otherSPS := &avcConfig{Profile: 100, Compat: 0, Level: 30, LengthSize: 4, SPS: [][]byte{{0x67, 0x64, 0, 0x1f}}, PPS: [][]byte{pps}}
	if avcParamsCompatible(src, otherSPS) {
		t.Fatal("different SPS bytes must be rejected")
	}
	otherExt := &avcConfig{Profile: 100, Compat: 0, Level: 30, LengthSize: 4, SPS: [][]byte{sps}, PPS: [][]byte{pps},
		Extension: []byte{0xF0, 0xF8, 0xF8, 0}, HasExtension: true}
	if avcParamsCompatible(src, otherExt) {
		t.Fatal("non-default extension difference must be rejected")
	}
	digester := newAUDigester(src)
	sample := append(append([]byte{0, 0, 0, 2}, pps...), []byte{0, 0, 0, 3, 0x65, 0xAA, 0xBB}...)
	d1, err := digester.digestSample(sample)
	if err != nil {
		t.Fatalf("digest with in-band PPS: %v", err)
	}
	withoutPPS := []byte{0, 0, 0, 3, 0x65, 0xAA, 0xBB}
	d2, err := digester.digestSample(withoutPPS)
	if err != nil {
		t.Fatalf("digest without PPS: %v", err)
	}
	if d1 != d2 {
		t.Fatal("identical in-band parameter set must be ignored")
	}
	changed := []byte{0, 0, 0, 3, 0x65, 0xAA, 0xBC}
	d3, _ := digester.digestSample(changed)
	if d1 == d3 {
		t.Fatal("changed VCL byte must change the AU digest")
	}
	if _, err := digester.digestSample([]byte{0, 0, 0, 9, 1}); err == nil {
		t.Fatal("overlong NAL must be rejected")
	}
	// Corrupt box structure cannot be parsed.
	if _, _, _, err := parseContainerFileFromReader(bytes.NewReader([]byte("not an mp4 file at all")), 20); err == nil {
		t.Fatal("garbage container must be rejected")
	}
}

// avc349SPS is a synthetic 28-byte Main-profile SPS whose length and header
// match the 349 field capture (profile 77); interior zero bytes must be
// preserved by normalization.
func avc349SPS() []byte {
	return []byte{
		0x67, 0x4d, 0x00, 0x28, 0xab, 0xdc, 0xe1, 0x40,
		0x16, 0xec, 0x04, 0x40, 0x00, 0x00, 0x03, 0x00,
		0x40, 0x00, 0x00, 0x0f, 0x03, 0xc5, 0x0a, 0x2f,
		0x90, 0x1e, 0x46, 0xa8,
	}
}

// buildAvcCPayload serializes an avcC box body the way parseAvcC reads it.
func buildAvcCPayload(profile, compat, level, lengthByte byte, sps, pps [][]byte) []byte {
	out := []byte{1, profile, compat, level, lengthByte, byte(0xe0 | len(sps))}
	for _, nal := range sps {
		var n [2]byte
		binary.BigEndian.PutUint16(n[:], uint16(len(nal)))
		out = append(out, n[:]...)
		out = append(out, nal...)
	}
	out = append(out, byte(len(pps)))
	for _, nal := range pps {
		var n [2]byte
		binary.BigEndian.PutUint16(n[:], uint16(len(nal)))
		out = append(out, n[:]...)
		out = append(out, nal...)
	}
	return out
}

func TestAvcParamsCompatible349DuplicateSPSAndTrailingZeroPPS(t *testing.T) {
	sps := avc349SPS()
	pps := []byte{0x68, 0xeb, 0xec, 0xb2}
	ppsPad := []byte{0x68, 0xeb, 0xec, 0xb2, 0x00}
	// Field capture: source avcC len=80 (two identical SPS, PPS 68ebecb2 and
	// 68ebecb200); candidate avcC len=43 (one SPS, one PPS 68ebecb2).
	srcPayload := buildAvcCPayload(77, 64, 40, 0xff, [][]byte{sps, append([]byte(nil), sps...)}, [][]byte{pps, ppsPad})
	candPayload := buildAvcCPayload(77, 64, 40, 0xff, [][]byte{sps}, [][]byte{pps})
	if len(srcPayload) != 80 || len(candPayload) != 43 {
		t.Fatalf("349 avcC sizes: src=%d cand=%d, want 80 and 43", len(srcPayload), len(candPayload))
	}
	src, err := parseAvcC(srcPayload)
	if err != nil {
		t.Fatalf("parse source avcC: %v", err)
	}
	cand, err := parseAvcC(candPayload)
	if err != nil {
		t.Fatalf("parse candidate avcC: %v", err)
	}
	if src.Profile != 77 || src.Compat != 64 || src.Level != 40 || src.LengthSize != 4 || src.HasExtension {
		t.Fatalf("source 349 fields: %+v", *src)
	}
	if cand.Profile != 77 || cand.Compat != 64 || cand.Level != 40 || cand.LengthSize != 4 || cand.HasExtension {
		t.Fatalf("candidate 349 fields: %+v", *cand)
	}
	if len(src.SPS) != 2 || len(cand.SPS) != 1 || len(src.PPS) != 2 || len(cand.PPS) != 1 {
		t.Fatalf("parameter set counts: src %d/%d cand %d/%d", len(src.SPS), len(src.PPS), len(cand.SPS), len(cand.PPS))
	}
	if !bytes.Equal(src.PPS[0], pps) || !bytes.Equal(src.PPS[1], ppsPad) || !bytes.Equal(cand.PPS[0], pps) {
		t.Fatalf("unexpected parsed PPS bytes")
	}
	if !avcParamsCompatible(src, cand) || !avcParamsCompatible(cand, src) {
		t.Fatal("349 duplicated SPS and trailing-zero PPS must be compatible")
	}
}

func TestAvcParamsCompatibleNormalizesParameterSets(t *testing.T) {
	sps := avc349SPS()
	spsAlt := append([]byte(nil), sps...)
	spsAlt[len(spsAlt)-1] = 0xa9 // one byte differs
	spsThird := append([]byte(nil), sps...)
	spsThird[4] = 0xac
	pps := []byte{0x68, 0xeb, 0xec, 0xb2}
	ppsAlt := []byte{0x68, 0xeb, 0xec, 0xb3}
	ppsThird := []byte{0x68, 0xee, 0x3c, 0x80}
	cfg := func(spsList, ppsList [][]byte) *avcConfig {
		return &avcConfig{Profile: 77, Compat: 64, Level: 40, LengthSize: 4, SPS: spsList, PPS: ppsList}
	}
	withExt := func(c *avcConfig, ext []byte) *avcConfig {
		out := *c
		out.Extension = ext
		out.HasExtension = len(ext) > 0
		return &out
	}
	mutCand := func(mutate func(*avcConfig)) *avcConfig {
		c := cfg([][]byte{sps}, [][]byte{pps})
		mutate(c)
		return c
	}
	cases := []struct {
		name    string
		src     *avcConfig
		cand    *avcConfig
		want    bool
		wantRev bool
	}{
		{"duplicate identical SPS collapses 2 to 1", cfg([][]byte{sps, sps}, [][]byte{pps}), cfg([][]byte{sps}, [][]byte{pps}), true, true},
		{"duplicate PPS collapses", cfg([][]byte{sps}, [][]byte{pps, pps}), cfg([][]byte{sps}, [][]byte{pps}), true, true},
		{"both sides duplicate identically", cfg([][]byte{sps, sps}, [][]byte{pps, pps}), cfg([][]byte{sps, sps}, [][]byte{pps, pps}), true, true},
		{"PPS trailing zero equivalent", cfg([][]byte{sps}, [][]byte{pps, {0x68, 0xeb, 0xec, 0xb2, 0x00}}), cfg([][]byte{sps}, [][]byte{pps}), true, true},
		{"PPS multiple trailing zeros equivalent", cfg([][]byte{sps}, [][]byte{{0x68, 0xeb, 0xec, 0xb2, 0x00, 0x00, 0x00}}), cfg([][]byte{sps}, [][]byte{pps}), true, true},
		{"distinct SPS set matches regardless of order", cfg([][]byte{sps, spsAlt}, [][]byte{pps}), cfg([][]byte{spsAlt, sps}, [][]byte{pps}), true, true},
		{"candidate subset of distinct SPS allowed", cfg([][]byte{sps, spsAlt}, [][]byte{pps}), cfg([][]byte{sps}, [][]byte{pps}), true, false},
		{"extra distinct SPS rejected", cfg([][]byte{sps}, [][]byte{pps}), cfg([][]byte{sps, spsAlt}, [][]byte{pps}), false, true},
		{"one byte SPS change rejected", cfg([][]byte{sps}, [][]byte{pps}), cfg([][]byte{spsAlt}, [][]byte{pps}), false, false},
		{"extra distinct SPS superset rejected", cfg([][]byte{sps, spsAlt}, [][]byte{pps}), cfg([][]byte{sps, spsAlt, spsThird}, [][]byte{pps}), false, true},
		{"candidate subset of distinct PPS allowed", cfg([][]byte{sps}, [][]byte{pps, ppsAlt}), cfg([][]byte{sps}, [][]byte{pps}), true, false},
		{"extra distinct PPS rejected", cfg([][]byte{sps}, [][]byte{pps}), cfg([][]byte{sps}, [][]byte{pps, ppsThird}), false, true},
		{"one byte PPS change rejected", cfg([][]byte{sps}, [][]byte{pps}), cfg([][]byte{sps}, [][]byte{ppsAlt}), false, false},
		{"interior zero is not trailing padding", cfg([][]byte{sps}, [][]byte{{0x68, 0xeb, 0x00, 0xb2}}), cfg([][]byte{sps}, [][]byte{{0x68, 0xeb, 0xb2}}), false, false},
		{"candidate profile mismatch rejected", cfg([][]byte{sps}, [][]byte{pps}), mutCand(func(c *avcConfig) { c.Profile = 100 }), false, false},
		{"candidate compat mismatch rejected", cfg([][]byte{sps}, [][]byte{pps}), mutCand(func(c *avcConfig) { c.Compat = 1 }), false, false},
		{"candidate level mismatch rejected", cfg([][]byte{sps}, [][]byte{pps}), mutCand(func(c *avcConfig) { c.Level = 41 }), false, false},
		{"candidate header matches source SPS triple accepted", cfg([][]byte{sps}, [][]byte{pps}), mutCand(func(c *avcConfig) { c.Compat = 0 }), true, false},
		{"lengthSize mismatch rejected", cfg([][]byte{sps}, [][]byte{pps}), mutCand(func(c *avcConfig) { c.LengthSize = 2 }), false, false},
		{"empty SPS list rejected", cfg(nil, [][]byte{pps}), cfg(nil, [][]byte{pps}), false, false},
		{"empty PPS list rejected", cfg([][]byte{sps}, nil), cfg([][]byte{sps}, nil), false, false},
		{"empty SPS versus populated rejected", cfg(nil, [][]byte{pps}), cfg([][]byte{sps}, [][]byte{pps}), false, false},
		{"all-zero SPS rejected", cfg([][]byte{{0, 0, 0}}, [][]byte{pps}), cfg([][]byte{{0, 0, 0}}, [][]byte{pps}), false, false},
		{"all-zero PPS rejected", cfg([][]byte{sps}, [][]byte{{0, 0}}), cfg([][]byte{sps}, [][]byte{{0, 0}}), false, false},
		{"header-only SPS after padding strip rejected", cfg([][]byte{{0x67}}, [][]byte{pps}), cfg([][]byte{{0x67}}, [][]byte{pps}), false, false},
		{"short SPS without profile bytes rejected", cfg([][]byte{{0x67, 0x4d}}, [][]byte{pps}), cfg([][]byte{{0x67, 0x4d}}, [][]byte{pps}), false, false},
		{"empty NAL entry rejected", cfg([][]byte{sps, {}}, [][]byte{pps}), cfg([][]byte{sps}, [][]byte{pps}), false, false},
		{"PPS bytes in SPS slot rejected", cfg([][]byte{pps}, [][]byte{pps}), cfg([][]byte{pps}, [][]byte{pps}), false, false},
		{"SPS bytes in PPS slot rejected", cfg([][]byte{sps}, [][]byte{sps}), cfg([][]byte{sps}, [][]byte{sps}), false, false},
		{"forbidden zero bit set rejected", cfg([][]byte{append([]byte{0xe7}, sps[1:]...)}, [][]byte{pps}), cfg([][]byte{append([]byte{0xe7}, sps[1:]...)}, [][]byte{pps}), false, false},
		{"default extension versus absent", withExt(cfg([][]byte{sps}, [][]byte{pps}), []byte{0xfd, 0xf8, 0xf8, 0x00}), cfg([][]byte{sps}, [][]byte{pps}), true, true},
		{"equal non-default extension accepted", withExt(cfg([][]byte{sps}, [][]byte{pps}), []byte{0xf0, 0xf8, 0xf8, 0x00}), withExt(cfg([][]byte{sps}, [][]byte{pps}), []byte{0xf0, 0xf8, 0xf8, 0x00}), true, true},
		{"different non-default extension rejected", withExt(cfg([][]byte{sps}, [][]byte{pps}), []byte{0xf0, 0xf8, 0xf8, 0x00}), withExt(cfg([][]byte{sps}, [][]byte{pps}), []byte{0xf0, 0xf8, 0xf8, 0x01}), false, false},
		{"non-default extension versus absent rejected", withExt(cfg([][]byte{sps}, [][]byte{pps}), []byte{0xf0, 0xf8, 0xf8, 0x00}), cfg([][]byte{sps}, [][]byte{pps}), false, false},
	}
	for _, c := range cases {
		if got := avcParamsCompatible(c.src, c.cand); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
		if got := avcParamsCompatible(c.cand, c.src); got != c.wantRev {
			t.Errorf("%s (reversed): got %v want %v", c.name, got, c.wantRev)
		}
	}
	// Normalization itself: only trailing zeros are stripped.
	if got := avcNormalizeParamSet([]byte{0x68, 0xeb, 0x00, 0xb2, 0x00}, 8); !bytes.Equal(got, []byte{0x68, 0xeb, 0x00, 0xb2}) {
		t.Fatalf("unexpected normalized PPS: %x", got)
	}
	if got := avcNormalizeParamSet([]byte{0x68, 0x00, 0x00}, 8); got != nil {
		t.Fatalf("header-only NAL must normalize to nil, got %x", got)
	}
	if got := avcNormalizeParamSet(nil, 7); got != nil {
		t.Fatalf("nil NAL must normalize to nil, got %x", got)
	}
	if !avcParamsCompatible(nil, nil) || avcParamsCompatible(nil, cfg([][]byte{sps}, [][]byte{pps})) {
		t.Fatal("nil config handling changed")
	}
}

func TestAvcParamsCompatible362HMN485MultiSPSSubset(t *testing.T) {
	// HMN-485 real structure: source avcC len=81, header 77/64/42, two
	// distinct 28-byte SPS (67 4d 40 2a level 4.2 and 67 4d 40 28 level 4.0)
	// and two distinct PPS (68ebe132c8 and 68ebecb200); candidate avcC len=43,
	// header 77/64/40, one level-4.0 SPS and 68ebecb2 (source PPS without the
	// trailing zero).
	sps42 := append([]byte(nil), avc349SPS()...)
	sps42[2] = 0x40 // compat 64 like the real 67 4d 40 2a SPS
	sps42[3] = 0x2a // level 4.2
	sps40 := append([]byte(nil), sps42...)
	sps40[3] = 0x28 // level 4.0
	ppsA := []byte{0x68, 0xeb, 0xe1, 0x32, 0xc8}
	ppsB := []byte{0x68, 0xeb, 0xec, 0xb2, 0x00}
	ppsNorm := []byte{0x68, 0xeb, 0xec, 0xb2}
	srcPayload := buildAvcCPayload(77, 64, 42, 0xff, [][]byte{sps42, sps40}, [][]byte{ppsA, ppsB})
	candPayload := buildAvcCPayload(77, 64, 40, 0xff, [][]byte{sps40}, [][]byte{ppsNorm})
	if len(srcPayload) != 81 || len(candPayload) != 43 {
		t.Fatalf("avcC sizes: src=%d cand=%d, want 81 and 43", len(srcPayload), len(candPayload))
	}
	src, err := parseAvcC(srcPayload)
	if err != nil {
		t.Fatalf("parse source avcC: %v", err)
	}
	cand, err := parseAvcC(candPayload)
	if err != nil {
		t.Fatalf("parse candidate avcC: %v", err)
	}
	if src.Profile != 77 || src.Compat != 64 || src.Level != 42 || src.LengthSize != 4 || src.HasExtension {
		t.Fatalf("source fields: %+v", *src)
	}
	if cand.Profile != 77 || cand.Compat != 64 || cand.Level != 40 || cand.LengthSize != 4 || cand.HasExtension {
		t.Fatalf("candidate fields: %+v", *cand)
	}
	if len(src.SPS) != 2 || len(src.PPS) != 2 || len(cand.SPS) != 1 || len(cand.PPS) != 1 {
		t.Fatalf("parameter counts: src %d/%d cand %d/%d", len(src.SPS), len(src.PPS), len(cand.SPS), len(cand.PPS))
	}
	// Candidate subset of the source parameter sets/levels must be accepted;
	// the reverse direction adds the level-4.2 SPS that the candidate source
	// does not contain and must stay rejected.
	if !avcParamsCompatible(src, cand) {
		t.Fatal("HMN-485 candidate subset of source parameter sets must be compatible")
	}
	if avcParamsCompatible(cand, src) {
		t.Fatal("reversed HMN-485 direction adds an unknown SPS and must reject")
	}
	// Negative cases still reject as PAYLOAD_CHANGED inputs.
	cases := []struct {
		name       string
		payload    []byte
		wantCompat bool
	}{
		{
			name:    "candidate extra new SPS rejected",
			payload: buildAvcCPayload(77, 64, 40, 0xff, [][]byte{sps40, append(append(append([]byte(nil), sps40[:3]...), 0x29), sps40[4:]...)}, [][]byte{ppsNorm}),
		},
		{
			name:    "candidate changed PPS rejected",
			payload: buildAvcCPayload(77, 64, 40, 0xff, [][]byte{sps40}, [][]byte{{0x68, 0xeb, 0xec, 0xb3}}),
		},
		{
			name:    "candidate missing PPS rejected",
			payload: buildAvcCPayload(77, 64, 40, 0xff, [][]byte{sps40}, nil),
		},
		{
			name:    "candidate header level matching no source SPS rejected",
			payload: buildAvcCPayload(77, 64, 41, 0xff, [][]byte{sps40}, [][]byte{ppsNorm}),
		},
		{
			name:       "candidate header matches source header fallback accepted",
			payload:    buildAvcCPayload(77, 64, 42, 0xff, [][]byte{sps40}, [][]byte{ppsNorm}),
			wantCompat: true,
		},
		{
			name:       "candidate selecting source level 4.2 SPS accepted",
			payload:    buildAvcCPayload(77, 64, 42, 0xff, [][]byte{sps42}, [][]byte{ppsA}),
			wantCompat: true,
		},
		{
			name:       "candidate PPS trailing zero variants accepted",
			payload:    buildAvcCPayload(77, 64, 40, 0xff, [][]byte{sps40}, [][]byte{ppsB}),
			wantCompat: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := parseAvcC(tc.payload)
			if err != nil {
				t.Fatalf("parse candidate avcC: %v", err)
			}
			if got := avcParamsCompatible(src, c); got != tc.wantCompat {
				t.Fatalf("avcParamsCompatible = %v, want %v", got, tc.wantCompat)
			}
		})
	}
	// Normalized SPS header parsing requires the 4-byte SPS header prefix.
	if _, ok := avcSPSFields([]byte{0x67, 0x4d, 0x40}); ok {
		t.Fatal("3-byte SPS must not yield header fields")
	}
	if h, ok := avcSPSFields(sps42); !ok || h != (avcSPSHeader{Profile: 77, Compat: 64, Level: 42}) {
		t.Fatalf("SPS header fields = %+v ok=%v", h, ok)
	}
}

func TestMp4LimitsAdaptiveForLargeSources(t *testing.T) {
	lim27 := mp4LimitsForSourceSize(27 << 30)
	const want27Samples = int64((27 << 30) / 4096) // 7,077,888
	if lim27.MaxSamples != want27Samples || lim27.MaxSttsEntries != want27Samples {
		t.Fatalf("27GiB samples/stts = %d/%d, want %d", lim27.MaxSamples, lim27.MaxSttsEntries, want27Samples)
	}
	if lim27.MaxSamples <= int64(mp4MaxSamples) {
		t.Fatalf("27GiB sample budget %d must exceed old base %d", lim27.MaxSamples, mp4MaxSamples)
	}
	if lim27.MaxMoovBytes != 512<<20 {
		t.Fatalf("27GiB moov cap = %d, want 512 MiB", lim27.MaxMoovBytes)
	}
	if lim27.MaxStsc != want27Samples || lim27.MaxChunks != want27Samples {
		t.Fatalf("27GiB stsc/chunks = %d/%d, want %d", lim27.MaxStsc, lim27.MaxChunks, want27Samples)
	}
	if lim27.MaxDurationSec != want27Samples*1001/30000 || lim27.MaxDurationSec <= 6*3600 {
		t.Fatalf("27GiB duration cap = %d, want sample-derived > 6h", lim27.MaxDurationSec)
	}

	lim64 := mp4LimitsForSourceSize(64 << 30)
	const want64Samples = int64((64 << 30) / 4096) // 16,777,216
	if lim64.MaxSamples != want64Samples || lim64.MaxSttsEntries != want64Samples {
		t.Fatalf("64GiB samples/stts = %d/%d, want %d", lim64.MaxSamples, lim64.MaxSttsEntries, want64Samples)
	}
	if lim64.MaxMoovBytes != 512<<20 {
		t.Fatalf("64GiB moov cap = %d, want 512 MiB", lim64.MaxMoovBytes)
	}

	lim16 := mp4LimitsForSourceSize(16 << 30)
	if lim16.MaxSamples != int64((16<<30)/4096) {
		t.Fatalf("16GiB samples = %d", lim16.MaxSamples)
	}
	small := mp4LimitsForSourceSize(1 << 20)
	if small.MaxSamples != int64(mp4MaxSamples) || small.MaxMoovBytes != int64(mp4MaxMoovBytes) {
		t.Fatalf("small source floors changed: %+v", small)
	}

	maxLim := mp4LimitsForSourceSize(mp4MaxSourceSize)
	if maxLim.MaxSamples != mp4MaxHardSamples || maxLim.MaxSttsEntries != mp4MaxHardSamples {
		t.Fatalf("hard sample ceiling = %d/%d, want %d", maxLim.MaxSamples, maxLim.MaxSttsEntries, mp4MaxHardSamples)
	}
	if maxLim.MaxDurationSec != int64(mp4HardMaxDurationSec) {
		t.Fatalf("hard duration ceiling = %d, want %d", maxLim.MaxDurationSec, mp4HardMaxDurationSec)
	}
	// Size support gate: 27GiB/64GiB/256GiB pass, one byte over fails.
	for _, size := range []int64{27 << 30, 64 << 30, mp4MaxSourceSize} {
		if !sourceSizeSupported(size) {
			t.Fatalf("size %d must be supported", size)
		}
	}
	if sourceSizeSupported(mp4MaxSourceSize+1) || sourceSizeSupported(0) || sourceSizeSupported(-1) {
		t.Fatal("out-of-range source sizes must be rejected")
	}
}

func TestSourceSize27GiBPassesExecutionGateAndBudget(t *testing.T) {
	const size = int64(27) << 30
	plan := &Plan{SizeBytes: size}
	// This is the exact gate shared by Probe and runJob; with 154 GiB free
	// the ~118 GiB budget passes, and insufficient free space (not the size
	// gate) is what yields LOW_SPACE.
	if !sourceSizeSupported(plan.SizeBytes) {
		t.Fatal("27GiB plan must pass the unified Probe/execution size gate")
	}
	budget := repairBudgetBytes(plan.SizeBytes, 5)
	const available = int64(154) << 30
	if budget > available {
		t.Fatalf("27GiB repair budget %d exceeds available %d", budget, available)
	}
	if budget <= plan.SizeBytes*4 || budget >= plan.SizeBytes*5 {
		t.Fatalf("27GiB repair budget = %d, want 4.2*S + 5GiB", budget)
	}
	if !sourceSizeSupported(plan.SizeBytes) || !(int64(100)<<30 < budget) {
		t.Fatal("low-space case must remain a budget failure, not a size rejection")
	}
	lim := mp4LimitsForSourceSize(size)
	if durationLimitExceeded(10*3600, 10*3600, lim) {
		t.Fatal("27GiB 10h video must pass the size-derived duration limit")
	}
	if durationLimitExceeded(6*3600+1, 6*3600+1, lim) {
		t.Fatal("duration above old 6h must not be rejected for a 27GiB source")
	}
	if !durationLimitExceeded(float64(lim.MaxDurationSec)+1, 1, lim) {
		t.Fatal("duration above the derived limit must be rejected")
	}
	if !durationLimitExceeded(1, float64(lim.MaxDurationSec)+1, lim) {
		t.Fatal("media duration above the derived limit must be rejected")
	}
	if !durationLimitExceeded(math.NaN(), 1, lim) || !durationLimitExceeded(1, -1, lim) {
		t.Fatal("malformed durations must be rejected")
	}
}

func TestParseSttsAdaptiveLimitBeyondOldCap(t *testing.T) {
	lim := mp4LimitsForSourceSize(27 << 30)
	// Count above the old 4M base cap and below the 27GiB-derived cap.
	const count = 4_000_001
	if int64(count) <= int64(mp4MaxSamples) || int64(count) >= lim.MaxSttsEntries {
		t.Fatalf("test count %d outside old/new boundary (%d/%d)", count, mp4MaxSamples, lim.MaxSttsEntries)
	}
	payload := make([]byte, 8+count*8)
	binary.BigEndian.PutUint32(payload[4:8], uint32(count))
	for i := 0; i < count; i++ {
		at := 8 + i*8
		binary.BigEndian.PutUint32(payload[at:at+4], 1)
		binary.BigEndian.PutUint32(payload[at+4:at+8], 1)
	}
	data, ref := wrapTestBox("stts", payload)
	if _, _, _, err := parseStts(data, ref); err == nil || !strings.Contains(DetailOf(err), "stts 条目数超出上限") {
		t.Fatalf("base limit must still reject >4M entries: %v", err)
	}
	entries, total, ticks, err := parseSttsWithLimits(data, ref, lim)
	if err != nil {
		t.Fatalf("size-derived limit must accept %d entries: %v", count, err)
	}
	if len(entries) != count || total != count || ticks != count {
		t.Fatalf("parsed entries=%d total=%d ticks=%d", len(entries), total, ticks)
	}
}

func TestParserLimitsAreWiredToAdaptiveValues(t *testing.T) {
	// Small-scale equivalent of the adaptive limits: lowering the struct caps
	// must reject exactly above each cap before allocating.
	lim := mp4Limits{MaxSamples: 100, MaxSttsEntries: 100, MaxStsc: 2, MaxChunks: 2}

	// stts: 100 entries accepted; 101 declared rejected by entry cap; 100
	// entries summing to 101 rejected by sample cap.
	makeStts := func(declared uint32, countWithTwo uint32) ([]byte, boxRef) {
		payload := make([]byte, 8+101*8)
		binary.BigEndian.PutUint32(payload[4:8], declared)
		for i := 0; i < 101; i++ {
			at := 8 + i*8
			binary.BigEndian.PutUint32(payload[at:at+4], 1)
			binary.BigEndian.PutUint32(payload[at+4:at+8], 1)
		}
		if countWithTwo != 0 {
			binary.BigEndian.PutUint32(payload[8:12], countWithTwo)
		}
		return wrapTestBox("stts", payload)
	}
	sttsData, sttsRef := makeStts(100, 0)
	if entries, total, _, err := parseSttsWithLimits(sttsData, sttsRef, lim); err != nil || len(entries) != 100 || total != 100 {
		t.Fatalf("stts at limit: entries=%d total=%d err=%v", len(entries), total, err)
	}
	sttsOverCap, sttsOverCapRef := makeStts(101, 0)
	if _, _, _, err := parseSttsWithLimits(sttsOverCap, sttsOverCapRef, lim); err == nil || !strings.Contains(DetailOf(err), "stts 条目数超出上限") {
		t.Fatalf("stts entry cap not enforced: %v", err)
	}
	sttsOverSamples, sttsOverSamplesRef := makeStts(100, 2)
	if _, _, _, err := parseSttsWithLimits(sttsOverSamples, sttsOverSamplesRef, lim); err == nil || !strings.Contains(DetailOf(err), "stts 样本数异常") {
		t.Fatalf("stts sample cap not enforced: %v", err)
	}

	// stsz: 100 samples accepted; 101 rejected by sample cap.
	makeStsz := func(count uint32) ([]byte, boxRef) {
		payload := make([]byte, 12+100*4)
		binary.BigEndian.PutUint32(payload[4:8], 0)
		binary.BigEndian.PutUint32(payload[8:12], count)
		return wrapTestBox("stsz", payload)
	}
	stszData, stszRef := makeStsz(100)
	if _, cnt, _, err := parseStszWithLimits(stszData, stszRef, lim); err != nil || cnt != 100 {
		t.Fatalf("stsz at limit: cnt=%d err=%v", cnt, err)
	}
	stszOver, stszOverRef := makeStsz(101)
	if _, _, _, err := parseStszWithLimits(stszOver, stszOverRef, lim); err == nil || !strings.Contains(DetailOf(err), "stsz 样本数异常") {
		t.Fatalf("stsz sample cap not enforced: %v", err)
	}

	// ctts: 101 entries rejected by entry cap; 100 entries summing to 101 by
	// sample cap.
	makeCtts := func(declared uint32, firstCount uint32) ([]byte, boxRef) {
		payload := make([]byte, 8+101*8)
		binary.BigEndian.PutUint32(payload[4:8], declared)
		if firstCount == 0 {
			firstCount = 1
		}
		for i := 0; i < 101; i++ {
			at := 8 + i*8
			c := uint32(1)
			if i == 0 {
				c = firstCount
			}
			binary.BigEndian.PutUint32(payload[at:at+4], c)
		}
		return wrapTestBox("ctts", payload)
	}
	cttsOverCap, cttsOverCapRef := makeCtts(101, 1)
	if _, err := parseCttsWithLimits(cttsOverCap, cttsOverCapRef, -1, lim); err == nil || !strings.Contains(DetailOf(err), "ctts 条目数超出上限") {
		t.Fatalf("ctts entry cap not enforced: %v", err)
	}
	cttsOverSamples, cttsOverSamplesRef := makeCtts(100, 2)
	if _, err := parseCttsWithLimits(cttsOverSamples, cttsOverSamplesRef, -1, lim); err == nil || !strings.Contains(DetailOf(err), "ctts 样本数异常") {
		t.Fatalf("ctts sample cap not enforced: %v", err)
	}

	// stsc/chunks: 3 entries rejected when cap is 2.
	stscData, stscRef := makeLargeStscTestBox(3)
	if _, err := parseStscWithLimits(stscData, stscRef, lim); err == nil || !strings.Contains(DetailOf(err), "stsc 条目数超出上限") {
		t.Fatalf("stsc cap not enforced: %v", err)
	}
	chunkPayload := make([]byte, 8+3*4)
	binary.BigEndian.PutUint32(chunkPayload[4:8], 3)
	chunkData, chunkRef := wrapTestBox("stco", chunkPayload)
	if _, err := parseChunksWithLimits(chunkData, &chunkRef, nil, lim); err == nil || !strings.Contains(DetailOf(err), "stco 条目数超出上限") {
		t.Fatalf("chunk cap not enforced: %v", err)
	}
}

func TestParseContainerAdaptiveMoovLimit(t *testing.T) {
	payload := make([]byte, 16)
	moov := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(moov[:4], uint32(len(moov)))
	copy(moov[4:8], "moov")
	data := moov
	limTooSmall := mp4Limits{MaxMoovBytes: int64(len(payload) - 1)}
	if _, _, _, err := parseContainerFileFromReaderWithLimits(bytes.NewReader(data), int64(len(data)), limTooSmall); err == nil || !strings.Contains(DetailOf(err), "moov 大小异常") {
		t.Fatalf("adaptive moov cap not enforced: %v", err)
	}
	limOK := mp4Limits{MaxMoovBytes: int64(len(payload))}
	if _, _, _, err := parseContainerFileFromReaderWithLimits(bytes.NewReader(data), int64(len(data)), limOK); err != nil {
		t.Fatalf("moov at adaptive cap must parse: %v", err)
	}
	if _, _, _, err := parseContainerFileFromReaderWithLimits(bytes.NewReader(data), mp4MaxSourceSize+1, limOK); err == nil || CodeOf(err) != CodeTooLarge {
		t.Fatalf("size above unified support limit must be TOO_LARGE, got %v", err)
	}
}

func wrapTestBox(typ string, payload []byte) ([]byte, boxRef) {
	data := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(data[:4], uint32(len(data)))
	copy(data[4:8], typ)
	copy(data[8:], payload)
	return data, boxRef{start: 0, header: 8, end: len(data)}
}

func makeSttsTestBox(entries []sttsEntry, declared uint32) ([]byte, boxRef) {
	payload := make([]byte, 8+len(entries)*8)
	binary.BigEndian.PutUint32(payload[4:8], declared)
	for i, entry := range entries {
		at := 8 + i*8
		binary.BigEndian.PutUint32(payload[at:at+4], entry.Count)
		binary.BigEndian.PutUint32(payload[at+4:at+8], entry.Delta)
	}
	return wrapTestBox("stts", payload)
}

func TestParseSttsAcceptsLargeLegalTable(t *testing.T) {
	// Real 29.97 candidates after mkvmerge+ffmpeg remux can carry one stts entry
	// per frame with alternating 33/34 ms deltas (~270k entries for ACHJ-089).
	// The old 200k box-count cap rejected them as CORRUPT_CONTAINER.
	const frames = 270303
	payload := make([]byte, 8+frames*8)
	binary.BigEndian.PutUint32(payload[4:8], frames)
	var wantTicks int64
	for i := 0; i < frames; i++ {
		delta := uint32(33)
		if i%2 == 1 {
			delta = 34
		}
		at := 8 + i*8
		binary.BigEndian.PutUint32(payload[at:at+4], 1)
		binary.BigEndian.PutUint32(payload[at+4:at+8], delta)
		wantTicks += int64(delta)
	}
	data, ref := wrapTestBox("stts", payload)
	entries, count, ticks, err := parseStts(data, ref)
	if err != nil {
		t.Fatalf("legal stts with %d entries must parse: %v", frames, err)
	}
	if len(entries) != frames || count != frames || ticks != wantTicks {
		t.Fatalf("entries=%d count=%d ticks=%d, want %d/%d/%d", len(entries), count, ticks, frames, frames, wantTicks)
	}
	if entries[0] != (sttsEntry{Count: 1, Delta: 33}) || entries[1] != (sttsEntry{Count: 1, Delta: 34}) {
		t.Fatalf("unexpected leading entries: %+v %+v", entries[0], entries[1])
	}
	last := entries[frames-1]
	if last != (sttsEntry{Count: 1, Delta: 33}) {
		t.Fatalf("last entry = %+v", last)
	}
}

func TestParseSttsRejectsMalformedTruncatedAndOverflow(t *testing.T) {
	cases := []struct {
		name       string
		entries    []sttsEntry
		declared   uint32
		wantDetail string
	}{
		{name: "truncated table", entries: []sttsEntry{{Count: 1, Delta: 33}}, declared: 2, wantDetail: "stts 表被截断"},
		{name: "count field beyond payload", entries: nil, declared: 0xffffffff, wantDetail: "stts 表被截断"},
		{name: "total samples above cap single", entries: []sttsEntry{{Count: mp4MaxSamples + 1, Delta: 33}}, declared: 1, wantDetail: "stts 样本数异常"},
		{name: "total samples above cap sum", entries: []sttsEntry{{Count: 2_500_000, Delta: 33}, {Count: 1_500_001, Delta: 33}}, declared: 2, wantDetail: "stts 样本数异常"},
		{name: "huge count uint32 no overflow", entries: []sttsEntry{{Count: 0xffffffff, Delta: 1}}, declared: 1, wantDetail: "stts 样本数异常"},
		{name: "ticks multiplication overflow", entries: []sttsEntry{{Count: 0xffffffff, Delta: 0xffffffff}}, declared: 1, wantDetail: "stts 时长溢出"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, ref := makeSttsTestBox(tc.entries, tc.declared)
			if _, _, _, err := parseStts(data, ref); err == nil || CodeOf(err) != CodeCorrupt || !strings.Contains(DetailOf(err), tc.wantDetail) {
				t.Fatalf("got %v, want CORRUPT_CONTAINER detail %q", err, tc.wantDetail)
			}
		})
	}
	t.Run("short header", func(t *testing.T) {
		data, ref := wrapTestBox("stts", []byte{0, 0, 0, 0})
		if _, _, _, err := parseStts(data, ref); err == nil || CodeOf(err) != CodeCorrupt || !strings.Contains(DetailOf(err), "stts 过短") {
			t.Fatalf("short stts must be rejected, got %v", err)
		}
	})
	t.Run("payload shorter than one entry", func(t *testing.T) {
		payload := make([]byte, 8)
		binary.BigEndian.PutUint32(payload[4:8], 1)
		data, ref := wrapTestBox("stts", payload)
		if _, _, _, err := parseStts(data, ref); err == nil || CodeOf(err) != CodeCorrupt || !strings.Contains(DetailOf(err), "stts 表被截断") {
			t.Fatalf("declared entry with empty payload must be truncated, got %v", err)
		}
	})
}

func TestParseSttsEntryCapBoundary(t *testing.T) {
	// Exactly the cap is accepted; one entry above the cap is rejected without
	// parsing or allocating the entry slice. The same 32 MiB payload is reused
	// so the test checks both sides of the boundary with one allocation.
	count := mp4MaxSttsEntries
	payload := make([]byte, 8+(count+1)*8)
	for i := 0; i < count; i++ {
		at := 8 + i*8
		binary.BigEndian.PutUint32(payload[at:at+4], 1)
		binary.BigEndian.PutUint32(payload[at+4:at+8], 1)
	}
	binary.BigEndian.PutUint32(payload[4:8], uint32(count+1))
	data, ref := wrapTestBox("stts", payload)
	if _, _, _, err := parseStts(data, ref); err == nil || CodeOf(err) != CodeCorrupt || !strings.Contains(DetailOf(err), "stts 条目数超出上限") {
		t.Fatalf("entries above cap must be rejected, got %v", err)
	}
	// Rewrite the declared count to the exact cap and trim the unused entry
	// payload via a box ref that still contains it (extra trailing bytes are
	// not an error; only declared entries are read).
	binary.BigEndian.PutUint32(data[12:16], uint32(count))
	entries, total, ticks, err := parseStts(data, ref)
	if err != nil {
		t.Fatalf("entry count equal to cap must be accepted: %v", err)
	}
	if len(entries) != count || total != mp4MaxSamples || ticks != mp4MaxSamples {
		t.Fatalf("entries=%d total=%d ticks=%d, want %d/%d/%d", len(entries), total, ticks, count, mp4MaxSamples, mp4MaxSamples)
	}
}

func makeStscTestBox(entries []stscEntry, declared uint32) ([]byte, boxRef) {
	payload := make([]byte, 8+len(entries)*12)
	binary.BigEndian.PutUint32(payload[4:8], declared)
	for i, entry := range entries {
		at := 8 + i*12
		binary.BigEndian.PutUint32(payload[at:at+4], entry.FirstChunk)
		binary.BigEndian.PutUint32(payload[at+4:at+8], entry.SamplesPerChunk)
		binary.BigEndian.PutUint32(payload[at+8:at+12], entry.SampleDescIndex)
	}
	return wrapTestBox("stsc", payload)
}

func makeLargeStscTestBox(count int) ([]byte, boxRef) {
	payload := make([]byte, 8+count*12)
	binary.BigEndian.PutUint32(payload[4:8], uint32(count))
	for i := 0; i < count; i++ {
		at := 8 + i*12
		binary.BigEndian.PutUint32(payload[at:at+4], uint32(i+1))
		binary.BigEndian.PutUint32(payload[at+4:at+8], uint32(1+(i%2)))
		binary.BigEndian.PutUint32(payload[at+8:at+12], 1)
	}
	return wrapTestBox("stsc", payload)
}

func TestParseStscAcceptsLargeLegalTable(t *testing.T) {
	// Real long recordings in the library carry up to ~250k stsc entries; the
	// old 100,000 cap rejected them as CORRUPT_CONTAINER before any other check.
	for _, count := range []int{100001, 250204} {
		data, ref := makeLargeStscTestBox(count)
		entries, err := parseStsc(data, ref)
		if err != nil {
			t.Fatalf("legal stsc with %d entries must parse: %v", count, err)
		}
		if len(entries) != count {
			t.Fatalf("entry count = %d want %d", len(entries), count)
		}
		if entries[0].FirstChunk != 1 || entries[0].SamplesPerChunk != 1 || entries[0].SampleDescIndex != 1 {
			t.Fatalf("first entry = %+v", entries[0])
		}
		last := entries[count-1]
		if last.FirstChunk != uint32(count) || last.SamplesPerChunk != uint32(1+((count-1)%2)) {
			t.Fatalf("last entry = %+v", last)
		}
	}
}

func TestParseStscRejectsMalformedAndOversizedTables(t *testing.T) {
	cases := []struct {
		name       string
		entries    []stscEntry
		declared   uint32
		wantDetail string
	}{
		{name: "empty", entries: nil, declared: 0, wantDetail: "stsc 条目为空"},
		{name: "truncated", entries: []stscEntry{{FirstChunk: 1, SamplesPerChunk: 1, SampleDescIndex: 1}}, declared: 2, wantDetail: "stsc 表被截断"},
		{name: "first chunk not one", entries: []stscEntry{{FirstChunk: 2, SamplesPerChunk: 1, SampleDescIndex: 1}}, declared: 1, wantDetail: "stsc 首条目 FirstChunk 非 1"},
		{name: "not strictly increasing", entries: []stscEntry{{FirstChunk: 1, SamplesPerChunk: 1, SampleDescIndex: 1}, {FirstChunk: 1, SamplesPerChunk: 2, SampleDescIndex: 1}}, declared: 2, wantDetail: "stsc FirstChunk 未严格递增"},
		{name: "decreasing", entries: []stscEntry{{FirstChunk: 1, SamplesPerChunk: 1, SampleDescIndex: 1}, {FirstChunk: 3, SamplesPerChunk: 2, SampleDescIndex: 1}, {FirstChunk: 2, SamplesPerChunk: 2, SampleDescIndex: 1}}, declared: 3, wantDetail: "stsc FirstChunk 未严格递增"},
		{name: "zero samples per chunk", entries: []stscEntry{{FirstChunk: 1, SamplesPerChunk: 0, SampleDescIndex: 1}}, declared: 1, wantDetail: "stsc 每块样本数为 0"},
		{name: "zero sample description", entries: []stscEntry{{FirstChunk: 1, SamplesPerChunk: 1, SampleDescIndex: 0}}, declared: 1, wantDetail: "stsc 样本描述索引为 0"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, ref := makeStscTestBox(tc.entries, tc.declared)
			if _, err := parseStsc(data, ref); err == nil || CodeOf(err) != CodeCorrupt || !strings.Contains(DetailOf(err), tc.wantDetail) {
				t.Fatalf("got %v, want CORRUPT_CONTAINER detail %q", err, tc.wantDetail)
			}
		})
	}
	t.Run("short header", func(t *testing.T) {
		data, ref := wrapTestBox("stsc", []byte{0, 0, 0, 0})
		if _, err := parseStsc(data, ref); err == nil || CodeOf(err) != CodeCorrupt || !strings.Contains(DetailOf(err), "stsc 过短") {
			t.Fatalf("short stsc must be rejected, got %v", err)
		}
	})
	t.Run("over limit", func(t *testing.T) {
		count := int(mp4MaxStsc + 1)
		data := make([]byte, 16+count*12)
		binary.BigEndian.PutUint32(data[:4], uint32(len(data)))
		copy(data[4:8], "stsc")
		binary.BigEndian.PutUint32(data[12:16], uint32(count))
		ref := boxRef{start: 0, header: 8, end: len(data)}
		if _, err := parseStsc(data, ref); err == nil || CodeOf(err) != CodeCorrupt || !strings.Contains(DetailOf(err), "stsc 条目数超出上限") {
			t.Fatalf("stsc above new cap must be rejected, got %v", err)
		}
	})
}

func TestParseStscCountsBeyondNewCapWithoutAllocation(t *testing.T) {
	// A malicious declared count with a tiny payload must fail the payload-length
	// check first (no allocation based on the attacker-controlled count).
	payload := make([]byte, 8)
	binary.BigEndian.PutUint32(payload[4:8], 0xffffffff)
	data, ref := wrapTestBox("stsc", payload)
	if _, err := parseStsc(data, ref); err == nil || CodeOf(err) != CodeCorrupt || !strings.Contains(DetailOf(err), "截断") {
		t.Fatalf("oversized count with tiny payload must be truncated, got %v", err)
	}
}

func TestValidateStscMapping(t *testing.T) {
	good := []stscEntry{{FirstChunk: 1, SamplesPerChunk: 1, SampleDescIndex: 1}}
	if err := validateStscMapping(good, 1, 1); err != nil {
		t.Fatalf("valid mapping rejected: %v", err)
	}
	if err := validateStscMapping(good, 0, 1); err != nil {
		t.Fatalf("unknown chunk table must not reject mapping: %v", err)
	}
	beyond := []stscEntry{{FirstChunk: 1, SamplesPerChunk: 1, SampleDescIndex: 1}, {FirstChunk: 5, SamplesPerChunk: 1, SampleDescIndex: 1}}
	if err := validateStscMapping(beyond, 4, 1); err == nil || !strings.Contains(DetailOf(err), "超出 stco 块数") {
		t.Fatalf("first chunk beyond chunk count must be rejected, got %v", err)
	}
	outOfRange := []stscEntry{{FirstChunk: 1, SamplesPerChunk: 1, SampleDescIndex: 2}}
	if err := validateStscMapping(outOfRange, 1, 1); err == nil || !strings.Contains(DetailOf(err), "样本描述索引越界") {
		t.Fatalf("sample description index out of range must be rejected, got %v", err)
	}
}

func TestParseChunksAcceptsLargeTablesAndRejectsTruncated(t *testing.T) {
	count := 600_000 // above the old 500k cap, realistic for a long one-chunk-per-frame file
	payload := make([]byte, 8+count*4)
	binary.BigEndian.PutUint32(payload[4:8], uint32(count))
	for i := 0; i < count; i++ {
		binary.BigEndian.PutUint32(payload[8+i*4:12+i*4], uint32(1000+i*10))
	}
	data, ref := wrapTestBox("stco", payload)
	chunks, err := parseChunks(data, &ref, nil)
	if err != nil {
		t.Fatalf("legal 600k stco must parse: %v", err)
	}
	if len(chunks) != count || chunks[0] != 1000 || chunks[count-1] != int64(1000+(count-1)*10) {
		t.Fatalf("unexpected chunk table len=%d first=%d last=%d", len(chunks), chunks[0], chunks[len(chunks)-1])
	}
	// Same payload with a larger declared count is truncated, not accepted.
	binary.BigEndian.PutUint32(data[12:16], uint32(count+1))
	if _, err := parseChunks(data, &ref, nil); err == nil || CodeOf(err) != CodeCorrupt || !strings.Contains(DetailOf(err), "stco 表被截断") {
		t.Fatalf("truncated stco must be rejected, got %v", err)
	}
	// co64 uses 8-byte entries and keeps its own box name in the error.
	co64Payload := make([]byte, 8+8)
	binary.BigEndian.PutUint32(co64Payload[4:8], 2)
	co64Data, co64Ref := wrapTestBox("co64", co64Payload)
	if _, err := parseChunks(co64Data, nil, &co64Ref); err == nil || !strings.Contains(DetailOf(err), "co64 表被截断") {
		t.Fatalf("truncated co64 must be rejected, got %v", err)
	}
}

func TestParseChunksRejectsCountAboveNewCap(t *testing.T) {
	count := int(mp4MaxChunks + 1)
	data := make([]byte, 16+count*4)
	binary.BigEndian.PutUint32(data[:4], uint32(len(data)))
	copy(data[4:8], "stco")
	binary.BigEndian.PutUint32(data[12:16], uint32(count))
	ref := boxRef{start: 0, header: 8, end: len(data)}
	if _, err := parseChunks(data, &ref, nil); err == nil || CodeOf(err) != CodeCorrupt || !strings.Contains(DetailOf(err), "stco 条目数超出上限") {
		t.Fatalf("stco above new cap must be rejected, got %v", err)
	}
}

func TestForEachSampleUsesLastStscRunAndChunkOrder(t *testing.T) {
	track := &trackBox{
		sampleSize: 10,
		sampleCnt:  7,
		stsc: []stscEntry{
			{FirstChunk: 1, SamplesPerChunk: 2, SampleDescIndex: 1},
			{FirstChunk: 3, SamplesPerChunk: 1, SampleDescIndex: 1},
		},
		chunks: []int64{100, 200, 300, 400, 500},
	}
	var offsets []int64
	if err := track.forEachSample(1000, func(index int, offset int64, size int32) error {
		if size != 10 {
			t.Fatalf("sample %d size = %d", index, size)
		}
		offsets = append(offsets, offset)
		return nil
	}); err != nil {
		t.Fatalf("forEachSample failed: %v", err)
	}
	want := []int64{100, 110, 200, 210, 300, 400, 500}
	if len(offsets) != len(want) {
		t.Fatalf("offset count = %d want %d (%v)", len(offsets), len(want), offsets)
	}
	for i := range want {
		if offsets[i] != want[i] {
			t.Fatalf("offset[%d] = %d want %d (all=%v)", i, offsets[i], want[i], offsets)
		}
	}
}

func TestParseCompactFieldsAndTimeBase(t *testing.T) {
	fields := parseCompactFields("pts=100|duration=100|side_datum/skip_samples:skip_samples=1024")
	if fields["pts"] != "100" || fields["side_datum/skip_samples:skip_samples"] != "1024" {
		t.Fatalf("unexpected compact parse: %v", fields)
	}
	ts, _, ok := parseTimeBase("1/16000")
	if !ok || ts != 16000 {
		t.Fatalf("time base parse failed: %d %v", ts, ok)
	}
	if _, _, ok := parseTimeBase("0/0"); ok {
		t.Fatal("0/0 time base must be invalid")
	}
	if (Rate{Num: 30000, Den: 1001}).String() != "30000/1001" {
		t.Fatal("rate formatting")
	}
	if _, ok := ParseRate("latest"); ok {
		t.Fatal("non-rational rate must fail")
	}
}
