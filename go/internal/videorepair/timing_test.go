package videorepair

import (
	"bytes"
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
		{2997, 100, 215784, true}, // 2h at 29.97
	}
	for _, c := range cases {
		track := &trackBox{
			mdhdTS: c.timescale, sttsCount: c.frames, sampleCnt: c.frames,
			stts: []sttsEntry{{Count: uint32(c.frames), Delta: c.delta}},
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
	track := &trackBox{mdhdTS: 2997, sttsTicks: 18000}
	if err := validateVideoEdit(track, 1000, rate); err != nil {
		t.Fatalf("no edit list must pass: %v", err)
	}
	track.elst = &elstInfo{Entries: []elstEntry{{SegmentDuration: 6006, MediaTime: 0, Rate: 0x10000}}}
	if err := validateVideoEdit(track, 1000, rate); err != nil {
		t.Fatalf("identity full-length edit must pass: %v", err)
	}
	bad := []*elstInfo{
		{Entries: []elstEntry{{SegmentDuration: 6006, MediaTime: 200, Rate: 0x10000}}},       // non-zero start
		{Entries: []elstEntry{{SegmentDuration: 6006, MediaTime: 0, Rate: 0x8000}}},         // rate != 1
		{Entries: []elstEntry{{SegmentDuration: 3000, MediaTime: 0, Rate: 0x10000}}},        // short
		{Entries: []elstEntry{{SegmentDuration: 6006, MediaTime: 0, Rate: 0x10000}, {SegmentDuration: 1, MediaTime: -1, Rate: 0x10000}}},
	}
	for i, elst := range bad {
		tr := *track
		tr.elst = elst
		if err := validateVideoEdit(&tr, 1000, rate); err == nil || CodeOf(err) != CodeEditUnsafe {
			t.Fatalf("bad video edit %d must be EDIT_UNSAFE, got %v", i, err)
		}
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
	first, _, drift, dups, err := displayTimeline(good, Rate{Num: 2997, Den: 100})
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
	if _, _, _, _, err := displayTimeline(dup, Rate{Num: 2997, Den: 100}); err == nil {
		t.Fatal("zero delta duplicate must fail")
	}
	// Tail drift: an earlier sample stretched so the last frame jumps far
	// beyond the 2ms+tick tolerance.
	driftTrack := &trackBox{
		mdhdTS: 16000, sttsCount: 4, sampleCnt: 4,
		stts: []sttsEntry{{Count: 1, Delta: 534}, {Count: 1, Delta: 534}, {Count: 1, Delta: 4000}, {Count: 1, Delta: 534}},
		ctts: &cttsInfo{Version: 1, Entries: []cttsEntry{{Count: 4, Offset: 0}}, Total: 4},
	}
	if _, _, _, _, err := displayTimeline(driftTrack, Rate{Num: 2997, Den: 100}); err == nil || CodeOf(err) != CodePTSInvalid {
		t.Fatalf("tail drift must fail PTS_INVALID, got %v", err)
	}
	missing := &trackBox{mdhdTS: 16000, sttsCount: 4, sampleCnt: 4, stts: good.stts}
	if _, _, _, _, err := displayTimeline(missing, Rate{Num: 2997, Den: 100}); err == nil || CodeOf(err) != CodePTSInvalid {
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
