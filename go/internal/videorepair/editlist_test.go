package videorepair

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// nearCFRStts builds a run-length stts table whose timestamps are the rounded
// cumulative mean duration meanNum/meanDen ticks per frame (what real muxers
// write for a near-constant frame rate). Example: 400404/10 produces deltas
// 40040/40041 with a cumulative drift of at most 0.5 tick.
func nearCFRStts(frames, meanNum, meanDen int64) []sttsEntry {
	var entries []sttsEntry
	prev := int64(0)
	for i := int64(1); i <= frames; i++ {
		t := (i*meanNum + meanDen/2) / meanDen
		delta := uint32(t - prev)
		prev = t
		if n := len(entries); n > 0 && entries[n-1].Delta == delta {
			entries[n-1].Count++
			continue
		}
		entries = append(entries, sttsEntry{Count: 1, Delta: delta})
	}
	return entries
}

// candidateTrackWithReorder builds a candidate-shaped track: N frames whose
// decode-order durations follow the exact mean of rate at timescale (rounded
// cumulatively, like an MKV millisecond timeline), plus a ctts permutation
// (cyclic shift by 2 slots) that moves display times without changing the
// media duration. When skipFrames > 0 the elst media_time is the display time
// of display frame skipFrames; otherwise it is the reorder delay sorted[0].
func candidateTrackWithReorder(timescale int64, frames int64, rate Rate, skipFrames int64) (*trackBox, []int64) {
	meanNum := timescale * rate.Den
	meanDen := rate.Num
	at := func(i int64) int64 { return (i*meanNum + meanDen/2) / meanDen }
	dts := make([]int64, frames)
	var entries []sttsEntry
	for i := int64(0); i < frames; i++ {
		dts[i] = at(i)
		duration := at(i+1) - at(i)
		if duration <= 0 {
			duration = 1
		}
		if n := len(entries); n > 0 && int64(entries[n-1].Delta) == duration {
			entries[n-1].Count++
			continue
		}
		entries = append(entries, sttsEntry{Count: 1, Delta: uint32(duration)})
	}
	sorted := append([]int64(nil), dts...)
	sortInt64(sorted)
	// ctts: sample i gets display time dts[(i+2) mod frames].
	shift := int64(2)
	if frames <= shift {
		shift = 0
	}
	cttsEntries := make([]cttsEntry, 0, frames)
	for idx := int64(0); idx < frames; idx++ {
		target := (idx + shift) % frames
		offset := int32(dts[target] - dts[idx])
		if n := len(cttsEntries); n > 0 && cttsEntries[n-1].Offset == offset {
			cttsEntries[n-1].Count++
			continue
		}
		cttsEntries = append(cttsEntries, cttsEntry{Count: 1, Offset: offset})
	}
	mediaTime := sorted[0]
	if skipFrames > 0 {
		mediaTime = sorted[skipFrames]
	}
	track := &trackBox{
		handler: "vide", mdhdTS: timescale, sampleCnt: frames, sttsCount: frames,
		stts: entries, sttsTicks: at(frames),
		ctts: &cttsInfo{Version: 1, Entries: cttsEntries, Total: frames, NonZero: true},
		elst: &elstInfo{Entries: []elstEntry{{SegmentDuration: 100, MediaTime: mediaTime, Rate: 0x00010000}}},
	}
	return track, sorted
}

func TestDerivedNearConstantRateRealMainShapes(t *testing.T) {
	cases := []struct {
		frames                      int64
		ticks                       int64
		wantNum, wantDen            int64
	}{
		// Real library Main-group totals: mean 40040.4 ticks at 1.2 MHz.
		{215828, 8641839451, 258993600000, 8641839451},
		{244768, 9800608627, 293721600000, 9800608627},
		{272433, 10908326293, 326919600000, 10908326293},
	}
	for _, tc := range cases {
		entries := nearCFRStts(tc.frames, 400404, 10)
		track := &trackBox{
			mdhdTS: 1200000, sampleCnt: tc.frames, sttsCount: tc.frames,
			stts: entries, sttsTicks: tc.ticks,
		}
		rate, err := derivedNearConstantRate(track)
		if err != nil {
			t.Fatalf("frames=%d: derived rate failed: %v", tc.frames, err)
		}
		if rate != (Rate{Num: tc.wantNum, Den: tc.wantDen}) {
			t.Fatalf("frames=%d: derived rate = %s want %d/%d", tc.frames, rate, tc.wantNum, tc.wantDen)
		}
		if rateSupported(rate) != true || rateInWhitelist(rate) {
			t.Fatalf("derived rate %s must be supported but not whitelisted", rate)
		}
		avg := rate.String()
		got, err := rateUniqueness(track, avg, "30000/1001")
		if err != nil || got != rate {
			t.Fatalf("frames=%d: rateUniqueness(avg=%s) = %s %v", tc.frames, avg, got, err)
		}
		if _, err := rateUniqueness(track, "25/1", "25/1"); err == nil || CodeOf(err) != CodeRateUncertain {
			t.Fatalf("frames=%d: conflicting ffprobe average must be RATE_UNCERTAIN, got %v", tc.frames, err)
		}
		// Delivered exact rate is 29.96973057 fps, ~9e-6 relative off 2997/100.
		if !ratesClose(rate, Rate{Num: 2997, Den: 100}) {
			t.Fatalf("derived rate %s should stay inside the 2997/100 domain", rate)
		}
		if ratesClose(Rate{Num: 25, Den: 1}, Rate{Num: 2997, Den: 100}) {
			t.Fatal("25 fps must stay outside the whitelisted domain")
		}
	}
}

func TestDerivedNearConstantRateRejectsVFRJumpAndDrift(t *testing.T) {
	cases := []struct {
		name       string
		timescale  int64
		entries    []sttsEntry
		wantDetail string
	}{
		{
			name: "delta spread above one tick", timescale: 1200000,
			entries:    []sttsEntry{{Count: 5, Delta: 40040}, {Count: 5, Delta: 40042}},
			wantDetail: "样本时长存在跳变",
		},
		{
			name: "frame drop doubles one delta", timescale: 1200000,
			entries:    []sttsEntry{{Count: 5, Delta: 40040}, {Count: 1, Delta: 80080}, {Count: 5, Delta: 40040}},
			wantDetail: "样本时长存在跳变",
		},
		{
			name: "runs drift more than one tick", timescale: 1200000,
			entries: []sttsEntry{
				{Count: 100, Delta: 40040}, {Count: 67, Delta: 40041},
				{Count: 100, Delta: 40040}, {Count: 67, Delta: 40041},
			},
			wantDetail: "累计时间戳误差超出 1 tick",
		},
		{
			name: "25 fps outside domain", timescale: 25000,
			entries:    []sttsEntry{{Count: 75, Delta: 1000}},
			wantDetail: "精确帧率不在支持域内",
		},
		{
			name: "constant 30 fps outside domain", timescale: 30000,
			entries:    []sttsEntry{{Count: 120, Delta: 1000}},
			wantDetail: "精确帧率不在支持域内",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var frames, ticks int64
			for _, e := range tc.entries {
				frames += int64(e.Count)
				ticks += int64(e.Count) * int64(e.Delta)
			}
			track := &trackBox{
				mdhdTS: tc.timescale, sampleCnt: frames, sttsCount: frames,
				stts: tc.entries, sttsTicks: ticks,
			}
			if _, err := derivedNearConstantRate(track); err == nil || CodeOf(err) != CodeRateUncertain ||
				!strings.Contains(DetailOf(err), tc.wantDetail) {
				t.Fatalf("got %v, want RATE_UNCERTAIN detail %q", err, tc.wantDetail)
			}
			if _, err := rateUniqueness(track, "", ""); err == nil || CodeOf(err) != CodeRateUncertain {
				t.Fatalf("rateUniqueness must reject, got %v", err)
			}
		})
	}
}

func TestDisplayTimelineWithEditSkipAndLargeDerivedRate(t *testing.T) {
	// Candidate timescale 16000 (ffmpeg's choice for the 29.97 family) with the
	// real 272433-frame derived rational: 16000*10908326293/326919600000 =
	// 533.87 ticks per frame. N=5000 keeps the test fast while every product in
	// the naive form (i*T*Den) would be ~1e19 and overflow int64.
	rate := Rate{Num: 326919600000, Den: 10908326293}
	track, sorted := candidateTrackWithReorder(16000, 5000, rate, 2)
	first, last, drift, dups, err := displayTimeline(track, rate, 2)
	if err != nil || dups != 0 {
		t.Fatalf("skip=2 display timeline must pass: %v (dups=%d)", err, dups)
	}
	if first != 0 {
		t.Fatalf("first presented sample must be display frame 2 at tick 0, got %d", first)
	}
	if wantLast := sorted[4999] - sorted[2]; last != wantLast {
		t.Fatalf("last presented tick = %d want %d", last, wantLast)
	}
	if drift > 2*16+1 {
		t.Fatalf("drift out of tolerance: %v", drift)
	}
	// Skipping one frame less than the edit media_time selects must fail: the
	// candidate would start one frame late (A/V drift of 33.4 ms).
	if _, _, _, _, err := displayTimeline(track, rate, 1); err == nil || CodeOf(err) != CodePTSInvalid ||
		!strings.Contains(DetailOf(err), "剪辑起点") {
		t.Fatalf("skip mismatch must be PTS_INVALID, got %v", err)
	}
	if _, _, _, _, err := displayTimeline(track, rate, 3); err == nil || CodeOf(err) != CodePTSInvalid {
		t.Fatalf("skip mismatch (3) must be PTS_INVALID, got %v", err)
	}
	// Moving media_time off the frame boundary by more than one frame must fail.
	offTrack := *track
	offElst := *track.elst
	offElst.Entries = []elstEntry{{SegmentDuration: 100, MediaTime: sorted[2] - 600, Rate: 0x00010000}}
	offTrack.elst = &offElst
	if _, _, _, _, err := displayTimeline(&offTrack, rate, 2); err == nil || CodeOf(err) != CodePTSInvalid {
		t.Fatalf("off-boundary media_time must be PTS_INVALID, got %v", err)
	}
	// Missing edit list cannot express a skip.
	noElst := *track
	noElst.elst = nil
	if _, _, _, _, err := displayTimeline(&noElst, rate, 2); err == nil || CodeOf(err) != CodePTSInvalid {
		t.Fatalf("skip without edit list must be PTS_INVALID, got %v", err)
	}
}

func TestDisplayTimelineNoSkipLegacyStillPasses(t *testing.T) {
	rate := Rate{Num: 2997, Den: 100}
	track, _ := candidateTrackWithReorder(16000, 300, rate, 0)
	first, _, drift, dups, err := displayTimeline(track, rate, 0)
	if err != nil || dups != 0 || first != 0 {
		t.Fatalf("skip=0 must pass with first=0: first=%d dups=%d err=%v", first, dups, err)
	}
	if drift > 2*16+1 {
		t.Fatalf("drift out of tolerance: %v", drift)
	}
}

func TestValidateCandidateVideoEdit(t *testing.T) {
	rate := Rate{Num: 2997, Den: 100}
	track, sorted := candidateTrackWithReorder(16000, 240, rate, 2)
	movieTS := int64(1000)
	mediaEnd := track.sttsTicks
	if mediaEnd <= 0 {
		t.Fatal("sttsTicks not set")
	}
	fullSeg := (mediaEnd*movieTS + track.mdhdTS/2) / track.mdhdTS
	presSeg := ((mediaEnd-sorted[2])*movieTS + track.mdhdTS/2) / track.mdhdTS
	track.elst.Entries[0].SegmentDuration = presSeg
	if err := validateCandidateVideoEdit(track, movieTS, 2); err != nil {
		t.Fatalf("presentation segment must pass: %v", err)
	}
	track.elst.Entries[0].SegmentDuration = fullSeg
	if err := validateCandidateVideoEdit(track, movieTS, 2); err != nil {
		t.Fatalf("full-duration segment must pass: %v", err)
	}
	badSeg := *track
	badElst := *track.elst
	badElst.Entries = []elstEntry{{SegmentDuration: 1000, MediaTime: sorted[2], Rate: 0x00010000}}
	badSeg.elst = &badElst
	if err := validateCandidateVideoEdit(&badSeg, movieTS, 2); err == nil || CodeOf(err) != CodePTSInvalid {
		t.Fatalf("segment matching neither duration must fail, got %v", err)
	}
	badRate := *track
	badRateElst := *track.elst
	badRateElst.Entries = []elstEntry{{SegmentDuration: fullSeg, MediaTime: sorted[2], Rate: 0x8000}}
	badRate.elst = &badRateElst
	if err := validateCandidateVideoEdit(&badRate, movieTS, 2); err == nil || CodeOf(err) != CodePTSInvalid {
		t.Fatalf("rate != 1 must fail, got %v", err)
	}
	noElst := *track
	noElst.elst = nil
	if err := validateCandidateVideoEdit(&noElst, movieTS, 2); err == nil || CodeOf(err) != CodePTSInvalid {
		t.Fatalf("missing edit list with skip must fail, got %v", err)
	}
	if err := validateCandidateVideoEdit(&noElst, movieTS, 0); err != nil {
		t.Fatalf("missing edit list without skip must pass: %v", err)
	}
	multi := *track
	multiElst := *track.elst
	multiElst.Entries = []elstEntry{track.elst.Entries[0], {SegmentDuration: 1, MediaTime: 0, Rate: 0x00010000}}
	multi.elst = &multiElst
	if err := validateCandidateVideoEdit(&multi, movieTS, 2); err == nil || CodeOf(err) != CodePTSInvalid {
		t.Fatalf("multi-segment candidate edit must fail, got %v", err)
	}
}

// ---------------------------------------------------------------------------
// Synthetic MP4 box builders for the in-place candidate edit patch test
// ---------------------------------------------------------------------------

func testBoxBytes(typ string, parts ...[]byte) []byte {
	size := 8
	for _, part := range parts {
		size += len(part)
	}
	out := make([]byte, 0, size)
	header := make([]byte, 8)
	binary.BigEndian.PutUint32(header[:4], uint32(size))
	copy(header[4:8], typ)
	out = append(out, header...)
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}

func testU32(v uint32) []byte {
	b := make([]byte, 4)
	binary.BigEndian.PutUint32(b, v)
	return b
}

func testI32(v int32) []byte { return testU32(uint32(v)) }

func testU64(v uint64) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint64(b, v)
	return b
}

// buildCandidateMP4 assembles a minimal faststart MP4 (ftyp + moov + mdat) with
// one H.264 video track whose stts/ctts/elst mirror a rebuilt candidate. It is
// only used to exercise the in-place elst patch through the real box parser.
func buildCandidateMP4(t *testing.T, elstVersion int, track *trackBox, elstMediaTime int64, elstSegDur int64) []byte {
	t.Helper()
	const sampleSizes = 6
	n := int(track.sampleCnt)
	mdatPayload := make([]byte, n*sampleSizes)
	for i := 0; i < n; i++ {
		binary.BigEndian.PutUint32(mdatPayload[i*sampleSizes:], 2)
	}
	sttsParts := [][]byte{testU32(0), testU32(uint32(len(track.stts)))}
	for _, e := range track.stts {
		sttsParts = append(sttsParts, testU32(e.Count), testU32(e.Delta))
	}
	stts := testBoxBytes("stts", sttsParts...)
	cttsParts := [][]byte{{1, 0, 0, 0}, testU32(uint32(len(track.ctts.Entries)))}
	for _, e := range track.ctts.Entries {
		cttsParts = append(cttsParts, testU32(e.Count), testI32(e.Offset))
	}
	ctts := testBoxBytes("ctts", cttsParts...)
	stszParts := [][]byte{testU32(0), testU32(0), testU32(uint32(n))}
	for i := 0; i < n; i++ {
		stszParts = append(stszParts, testU32(sampleSizes))
	}
	stsz := testBoxBytes("stsz", stszParts...)
	stsc := testBoxBytes("stsc", testU32(0), testU32(1), testU32(1), testU32(uint32(n)), testU32(1))
	sps := []byte{0x67, 0x64, 0x00, 0x1e}
	pps := []byte{0x68, 0xee}
	avccPayload := []byte{1, 100, 0, 40, 0xff, 0xe1, 0, byte(len(sps))}
	avccPayload = append(avccPayload, sps...)
	avccPayload = append(avccPayload, 1, 0, byte(len(pps)))
	avccPayload = append(avccPayload, pps...)
	visual := make([]byte, 78)
	visual[7] = 1
	binary.BigEndian.PutUint16(visual[24:26], 320)
	binary.BigEndian.PutUint16(visual[26:28], 180)
	binary.BigEndian.PutUint16(visual[42:44], 1)
	avc1 := testBoxBytes("avc1", visual, testBoxBytes("avcC", avccPayload))
	stsd := testBoxBytes("stsd", testU32(0), testU32(1), avc1)
	mdhdPayload := append(testU32(0), testU32(0)...)
	mdhdPayload = append(mdhdPayload, testU32(0)...)
	mdhdPayload = append(mdhdPayload, testU32(uint32(track.mdhdTS))...)
	mdhdPayload = append(mdhdPayload, testU32(uint32(track.sttsTicks))...)
	mdhdPayload = append(mdhdPayload, 0x55, 0xc4, 0, 0)
	mdhd := testBoxBytes("mdhd", mdhdPayload)
	hdlrPayload := append(testU32(0), testU32(0)...)
	hdlrPayload = append(hdlrPayload, []byte("vide")...)
	hdlrPayload = append(hdlrPayload, make([]byte, 12)...)
	hdlrPayload = append(hdlrPayload, 0)
	hdlr := testBoxBytes("hdlr", hdlrPayload)

	buildStbl := func(stcoOffset uint32) []byte {
		stco := testBoxBytes("stco", testU32(0), testU32(1), testU32(stcoOffset))
		return testBoxBytes("stbl", stsd, stts, ctts, stsc, stsz, stco)
	}
	var elst *[]byte
	buildElst := func() []byte {
		if elstVersion == 1 {
			return testBoxBytes("elst", []byte{1, 0, 0, 0}, testU32(1), testU64(uint64(elstSegDur)), testU64(uint64(elstMediaTime)), testU32(0x00010000))
		}
		return testBoxBytes("elst", testU32(0), testU32(1), testU32(uint32(elstSegDur)), testI32(int32(elstMediaTime)), testU32(0x00010000))
	}
	elstBytes := buildElst()
	elst = &elstBytes
	buildMoov := func(stcoOffset uint32) []byte {
		minf := testBoxBytes("minf", buildStbl(stcoOffset))
		mdia := testBoxBytes("mdia", mdhd, hdlr, minf)
		edts := testBoxBytes("edts", *elst)
		trak := testBoxBytes("trak", edts, mdia)
		mvhdPayload := append(testU32(0), testU32(0)...)
		mvhdPayload = append(mvhdPayload, testU32(0)...)
		mvhdPayload = append(mvhdPayload, testU32(1000)...)
		mvhdPayload = append(mvhdPayload, testU32(uint32(track.sttsTicks/100))...)
		mvhdPayload = append(mvhdPayload, testU32(0x00010000)...)
		mvhdPayload = append(mvhdPayload, 0x01, 0x00)
		mvhdPayload = append(mvhdPayload, make([]byte, 2+8+36+24)...)
		mvhdPayload = append(mvhdPayload, testU32(2)...)
		mvhd := testBoxBytes("mvhd", mvhdPayload)
		return testBoxBytes("moov", mvhd, trak)
	}
	probeMoov := buildMoov(0)
	probeStbl := parseChildBoxes(probeMoov, 0, len(probeMoov))
	_ = probeStbl
	ftyp := testBoxBytes("ftyp", []byte("isom"), testU32(0x200), []byte("isomiso2mp41"))
	mdatOffset := uint32(len(ftyp) + len(probeMoov) + 8)
	moov := buildMoov(mdatOffset)
	if len(moov) != len(probeMoov) {
		t.Fatal("moov size changed while fixing chunk offset")
	}
	out := append([]byte{}, ftyp...)
	out = append(out, moov...)
	out = append(out, testBoxBytes("mdat", mdatPayload)...)
	return out
}

func TestApplyCandidateVideoEditSkipPatchesElstInPlace(t *testing.T) {
	rate := Rate{Num: 2997, Den: 100}
	for _, version := range []int{0, 1} {
		t.Run(fmt.Sprintf("elst_v%d", version), func(t *testing.T) {
			track, sorted := candidateTrackWithReorder(16000, 60, rate, 2)
			fullSeg := (track.sttsTicks*1000 + track.mdhdTS/2) / track.mdhdTS
			data := buildCandidateMP4(t, version, track, sorted[0], fullSeg)
			path := filepath.Join(t.TempDir(), "candidate.part")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			r := &Runner{}
			if err := r.applyCandidateVideoEditSkip(path, &Plan{EditSkipFrames: 2}); err != nil {
				t.Fatalf("patch failed: %v", err)
			}
			patched, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(patched) != len(data) {
				t.Fatalf("in-place patch changed file size %d -> %d", len(data), len(patched))
			}
			moov, size, _, perr := parseContainerFileFromReader(byteReaderAt(patched), int64(len(patched)))
			if perr != nil {
				t.Fatal(perr)
			}
			if size != int64(len(patched)) {
				t.Fatalf("size parse %d", size)
			}
			tracks, perr := parseTracks(moov)
			if perr != nil {
				t.Fatal(perr)
			}
			var video *trackBox
			for _, tr := range tracks {
				if tr.handler == "vide" {
					video = tr
				}
			}
			if video == nil || video.elst == nil || len(video.elst.Entries) != 1 {
				t.Fatal("patched candidate lost its video edit list")
			}
			entry := video.elst.Entries[0]
			if entry.Rate != 0x00010000 {
				t.Fatalf("edit rate changed: %#x", entry.Rate)
			}
			if entry.MediaTime != sorted[2] {
				t.Fatalf("media_time = %d want sorted[2] = %d", entry.MediaTime, sorted[2])
			}
			maxEnd := int64(0)
			for i := range sorted {
				if sorted[i] > maxEnd {
					maxEnd = sorted[i]
				}
			}
			_ = maxEnd
			displaySorted, mediaEnd, derr := candidateDisplayTimes(video)
			if derr != nil {
				fatal := derr
				t.Fatalf("candidateDisplayTimes: %v", fatal)
			}
			if displaySorted[2] != sorted[2] {
				t.Fatalf("patched media_time %d differs from expected display frame 2 %d", entry.MediaTime, sorted[2])
			}
			wantSeg := ((mediaEnd - sorted[2])*1000 + video.mdhdTS/2) / video.mdhdTS
			if entry.SegmentDuration != wantSeg {
				t.Fatalf("segment_duration = %d want %d", entry.SegmentDuration, wantSeg)
			}
			if err := validateCandidateVideoEdit(video, 1000, 2); err != nil {
				t.Fatalf("patched candidate edit must validate: %v", err)
			}
			// Recompute the display timeline against the patched media_time.
			first, _, _, _, tlErr := displayTimeline(video, rate, 2)
			if tlErr != nil || first != 0 {
				t.Fatalf("patched candidate timeline invalid: first=%d err=%v", first, tlErr)
			}
			// Number of bytes actually changed must be limited to the two edit
			// fields (4+4 for v0, 8+8 for v1): no payload byte is touched.
			changed := 0
			for i := range data {
				if data[i] != patched[i] {
					changed++
				}
			}
			if changed == 0 || changed > 16 {
				t.Fatalf("unexpected number of changed bytes: %d", changed)
			}
		})
	}
}

func TestApplyCandidateVideoEditSkipWith270kSttsEntries(t *testing.T) {
	// Regression for ACHJ-089: a 29.97 candidate remuxed through mkvmerge+ffmpeg
	// carries one stts entry per frame with alternating 33/34 ms deltas
	// (270303 entries > the old 200k box-count cap). Parsing, candidate display
	// times and the edit-skip rewrite must all succeed.
	const frames = 270303
	const timescale = 1000
	const movieTS = 1000
	const shift = 2

	// 2997/100 rounded cumulatively to 1 ms ticks: deltas alternate 33/34 ms
	// and every frame gets its own entry (no run merging), the exact shape that
	// produced >200k stts entries after the remux.
	at := func(i int64) int64 { return (i*1000*100 + 2997/2) / 2997 }
	dts := make([]int64, frames)
	stts := make([]sttsEntry, frames)
	for i := 0; i < frames; i++ {
		dts[i] = at(int64(i))
		delta := uint32(at(int64(i+1)) - at(int64(i)))
		if delta != 33 && delta != 34 {
			t.Fatalf("unexpected fixture delta %d at frame %d", delta, i)
		}
		stts[i] = sttsEntry{Count: 1, Delta: delta}
	}
	ticks := at(frames)
	if len(stts) != frames {
		t.Fatalf("fixture stts entries = %d want %d", len(stts), frames)
	}
	cttsEntries := make([]cttsEntry, frames)
	for i := 0; i < frames; i++ {
		target := (i + shift) % frames
		offset := dts[target] - dts[i]
		if offset < math.MinInt32 || offset > math.MaxInt32 {
			t.Fatalf("ctts offset %d out of int32 range", offset)
		}
		cttsEntries[i] = cttsEntry{Count: 1, Offset: int32(offset)}
	}
	track := &trackBox{
		handler: "vide", mdhdTS: timescale, sampleCnt: frames, sttsCount: frames,
		stts: stts, sttsTicks: ticks,
		ctts: &cttsInfo{Version: 1, Entries: cttsEntries, Total: frames, NonZero: true},
		elst: &elstInfo{Entries: []elstEntry{{SegmentDuration: 100, MediaTime: 0, Rate: 0x00010000}}},
	}
	fullSeg := (track.sttsTicks*movieTS + track.mdhdTS/2) / track.mdhdTS
	data := buildCandidateMP4(t, 0, track, 0, fullSeg)

	moov, _, _, err := parseContainerFileFromReader(byteReaderAt(data), int64(len(data)))
	if err != nil {
		t.Fatalf("parse candidate containers: %v", err)
	}
	tracks, err := parseTracks(moov)
	if err != nil {
		t.Fatalf("parseTracks with %d stts entries: %v", frames, err)
	}
	var video *trackBox
	for _, tr := range tracks {
		if tr.handler == "vide" {
			video = tr
		}
	}
	if video == nil {
		t.Fatal("candidate video track missing")
	}
	if len(video.stts) != frames || video.sttsCount != frames || video.sampleCnt != frames || video.sttsTicks != ticks {
		t.Fatalf("parsed stts entries=%d count=%d samples=%d ticks=%d, want %d/%d/%d/%d",
			len(video.stts), video.sttsCount, video.sampleCnt, video.sttsTicks, frames, frames, frames, ticks)
	}
	displaySorted, maxEnd, err := candidateDisplayTimes(video)
	if err != nil {
		t.Fatalf("candidateDisplayTimes with %d entries: %v", frames, err)
	}
	if len(displaySorted) != frames || displaySorted[shift] != dts[shift] {
		t.Fatalf("display times len=%d sorted[%d]=%d want %d", len(displaySorted), shift, displaySorted[shift], dts[shift])
	}

	path := filepath.Join(t.TempDir(), "candidate.part")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	r := &Runner{}
	if err := r.applyCandidateVideoEditSkip(path, &Plan{EditSkipFrames: shift}); err != nil {
		t.Fatalf("applyCandidateVideoEditSkip with %d stts entries: %v", frames, err)
	}
	patched, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(patched) != len(data) {
		t.Fatalf("in-place patch changed file size %d -> %d", len(data), len(patched))
	}
	patchedMoov, _, _, err := parseContainerFileFromReader(byteReaderAt(patched), int64(len(patched)))
	if err != nil {
		t.Fatal(err)
	}
	patchedTracks, err := parseTracks(patchedMoov)
	if err != nil {
		t.Fatal(err)
	}
	var patchedVideo *trackBox
	for _, tr := range patchedTracks {
		if tr.handler == "vide" {
			patchedVideo = tr
		}
	}
	if patchedVideo == nil || patchedVideo.elst == nil || len(patchedVideo.elst.Entries) != 1 {
		t.Fatal("patched candidate lost its video edit list")
	}
	entry := patchedVideo.elst.Entries[0]
	if len(patchedVideo.stts) != frames || patchedVideo.sttsCount != frames {
		t.Fatalf("patched stts entries=%d count=%d want %d", len(patchedVideo.stts), patchedVideo.sttsCount, frames)
	}
	if entry.MediaTime != displaySorted[shift] {
		t.Fatalf("patched media_time = %d want %d", entry.MediaTime, displaySorted[shift])
	}
	wantSeg := ((maxEnd - displaySorted[shift])*movieTS + patchedVideo.mdhdTS/2) / patchedVideo.mdhdTS
	if entry.SegmentDuration != wantSeg {
		t.Fatalf("patched segment_duration = %d want %d", entry.SegmentDuration, wantSeg)
	}
	if err := validateCandidateVideoEdit(patchedVideo, movieTS, shift); err != nil {
		t.Fatalf("patched candidate edit must validate: %v", err)
	}
	first, _, _, dups, err := displayTimeline(patchedVideo, Rate{Num: 2997, Den: 100}, shift)
	if err != nil || dups != 0 || first != 0 {
		t.Fatalf("patched candidate timeline must pass: first=%d dups=%d err=%v", first, dups, err)
	}
}

func TestApplyCandidateVideoEditSkipRequiresEditListAndSkip(t *testing.T) {
	rate := Rate{Num: 2997, Den: 100}
	track, sorted := candidateTrackWithReorder(16000, 30, rate, 0)
	fullSeg := (track.sttsTicks*1000 + track.mdhdTS/2) / track.mdhdTS
	data := buildCandidateMP4(t, 0, track, sorted[0], fullSeg)
	path := filepath.Join(t.TempDir(), "candidate.part")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	r := &Runner{}
	if err := r.applyCandidateVideoEditSkip(path, &Plan{EditSkipFrames: 0}); err != nil {
		t.Fatalf("skip 0 must be a no-op: %v", err)
	}
	if err := r.applyCandidateVideoEditSkip(path, &Plan{EditSkipFrames: 30}); err == nil || CodeOf(err) != CodePTSInvalid {
		t.Fatalf("skip >= frames must be PTS_INVALID, got %v", err)
	}
}
