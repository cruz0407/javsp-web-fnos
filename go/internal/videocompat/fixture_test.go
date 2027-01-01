package videocompat

import (
	"encoding/binary"
	"os"
	"testing"
)

// testBitWriter produces the RBSP bytes for synthetic H.264/HEVC parameter sets
// and slice headers. The fixtures are tiny, neutral, and generated in-process:
// no real video or external encoder is required.
type testBitWriter struct {
	bits []byte
}

func (w *testBitWriter) bit(value uint64) {
	w.bits = append(w.bits, byte(value&1))
}

func (w *testBitWriter) bitsN(value uint64, count int) {
	for i := count - 1; i >= 0; i-- {
		w.bit((value >> uint(i)) & 1)
	}
}

func (w *testBitWriter) ue(value uint64) {
	code := value + 1
	length := 0
	for temp := code; temp > 0; temp >>= 1 {
		length++
	}
	for i := 0; i < length-1; i++ {
		w.bit(0)
	}
	w.bitsN(code, length)
}

func (w *testBitWriter) trailingBits() []byte {
	w.bit(1)
	for len(w.bits)%8 != 0 {
		w.bit(0)
	}
	out := make([]byte, len(w.bits)/8)
	for i, b := range w.bits {
		if b != 0 {
			out[i/8] |= 1 << uint(7-(i%8))
		}
	}
	return out
}

func escapeRBSP(data []byte) []byte {
	out := make([]byte, 0, len(data)+4)
	zeros := 0
	for _, b := range data {
		if zeros >= 2 && b <= 0x03 {
			out = append(out, 0x03)
			zeros = 0
		}
		out = append(out, b)
		if b == 0 {
			zeros++
		} else {
			zeros = 0
		}
	}
	return out
}

func testBox(typ string, parts ...[]byte) []byte {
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

func fullBoxHeader(version byte, flags uint32) []byte {
	out := make([]byte, 4)
	out[0] = version
	out[1] = byte(flags >> 16)
	out[2] = byte(flags >> 8)
	out[3] = byte(flags)
	return out
}

func u32(value uint32) []byte {
	out := make([]byte, 4)
	binary.BigEndian.PutUint32(out, value)
	return out
}

func makeH264SPS(profile int, constraints int, maxReorder int, restriction bool) []byte {
	w := &testBitWriter{}
	w.bitsN(uint64(profile), 8)
	w.bitsN(uint64(constraints), 8)
	w.bitsN(40, 8) // level_idc
	w.ue(0)
	if profile == 100 || profile == 110 || profile == 122 || profile == 244 {
		w.ue(1) // chroma_format_idc 4:2:0
		w.ue(0) // bit_depth_luma_minus8
		w.ue(0) // bit_depth_chroma_minus8
		w.bit(0)
		w.bit(0) // seq_scaling_matrix_present_flag
	}
	w.ue(0)  // log2_max_frame_num_minus4
	w.ue(0)  // pic_order_cnt_type
	w.ue(0)  // log2_max_pic_order_cnt_lsb_minus4
	w.ue(1)  // max_num_ref_frames
	w.bit(0) // gaps_in_frame_num_value_allowed_flag
	w.ue(19) // pic_width_in_mbs_minus1
	w.ue(14) // pic_height_in_map_units_minus1
	w.bit(1) // frame_mbs_only_flag
	w.bit(1) // direct_8x8_inference_flag
	w.bit(0) // frame_cropping_flag
	if profile == 66 && constraints == 0x40 {
		w.bit(0) // vui_parameters_present_flag: Baseline needs no VUI
	} else {
		w.bit(1) // vui_parameters_present_flag
		w.bit(0) // aspect_ratio_info_present_flag
		w.bit(0) // overscan_info_present_flag
		w.bit(0) // video_signal_type_present_flag
		w.bit(0) // chroma_loc_info_present_flag
		w.bit(0) // timing_info_present_flag
		w.bit(0) // nal_hrd_parameters_present_flag
		w.bit(0) // vcl_hrd_parameters_present_flag
		w.bit(0) // pic_struct_present_flag
		if restriction {
			w.bit(1) // bitstream_restriction_flag
			w.bit(1) // motion_vectors_over_pic_boundaries_flag
			w.ue(0)
			w.ue(0)
			w.ue(0)
			w.ue(0)
			w.ue(uint64(maxReorder))
			w.ue(uint64(maxReorder + 1))
		} else {
			w.bit(0) // bitstream_restriction_flag
		}
	}
	rbsp := w.trailingBits()
	nal := append([]byte{0x67}, escapeRBSP(rbsp)...)
	return nal
}

func makeH264SliceNAL(sliceType int, idr bool) []byte {
	w := &testBitWriter{}
	w.ue(0)                 // first_mb_in_slice
	w.ue(uint64(sliceType)) // 0=P, 1=B, 2=I
	rbsp := w.trailingBits()
	header := byte(0x41)
	if idr {
		header = 0x65
	}
	return append([]byte{header}, escapeRBSP(rbsp)...)
}

func makeHEVCSPS(maxReorder int) []byte {
	w := &testBitWriter{}
	w.bitsN(0, 4) // sps_video_parameter_set_id
	w.bitsN(0, 3) // sps_max_sub_layers_minus1
	w.bit(1)      // sps_temporal_id_nesting_flag
	// profile_tier_level general part: 8 + 32 + 48 + 8 bits
	w.bitsN(0, 8)
	w.bitsN(0, 32)
	w.bitsN(0, 48)
	w.bitsN(120, 8)
	w.ue(0)   // sps_seq_parameter_set_id
	w.ue(1)   // chroma_format_idc 4:2:0
	w.ue(160) // pic_width_in_luma_samples
	w.ue(120) // pic_height_in_luma_samples
	w.bit(0)  // conformance_window_flag
	w.ue(0)   // bit_depth_luma_minus8
	w.ue(0)   // bit_depth_chroma_minus8
	w.ue(0)   // log2_max_pic_order_cnt_lsb_minus4
	w.bit(1)  // sps_sub_layer_ordering_info_present_flag
	w.ue(4)   // sps_max_dec_pic_buffering_minus1
	w.ue(uint64(maxReorder))
	w.ue(0) // sps_max_latency_increase_plus1
	rbsp := w.trailingBits()
	return append([]byte{0x42, 0x01}, escapeRBSP(rbsp)...)
}

func makeHEVCSliceNAL(sliceType int) []byte {
	w := &testBitWriter{}
	w.bit(1)                // first_slice_segment_in_pic_flag
	w.ue(0)                 // slice_pic_parameter_set_id
	w.ue(uint64(sliceType)) // 0=B, 1=P, 2=I
	rbsp := w.trailingBits()
	return append([]byte{0x02, 0x01}, escapeRBSP(rbsp)...) // TRAIL_R NAL type 1
}

type fixtureSpec struct {
	ext               string
	codec             string
	profile           int
	constraints       int
	maxReorder        int
	restriction       bool
	ctts              bool
	slices            []string // "I", "P", "B"
	fragmented        bool
	truncatedMoov     bool
	oneChunkPerSample bool
}

func buildMP4(t *testing.T, spec fixtureSpec) []byte {
	t.Helper()
	if spec.ext == "" {
		spec.ext = ".mp4"
	}
	if spec.codec == "" {
		spec.codec = "h264"
	}
	if spec.profile == 0 {
		spec.profile = 100
	}
	if spec.slices == nil {
		spec.slices = []string{"I", "P", "B", "P"}
	}
	sampleNALs := make([][]byte, 0, len(spec.slices))
	for _, slice := range spec.slices {
		if spec.codec == "hevc" {
			sliceType := 2
			if slice == "P" {
				sliceType = 1
			} else if slice == "B" {
				sliceType = 0
			}
			sampleNALs = append(sampleNALs, makeHEVCSliceNAL(sliceType))
			continue
		}
		sliceType := 2
		if slice == "P" {
			sliceType = 0
		} else if slice == "B" {
			sliceType = 1
		}
		sampleNALs = append(sampleNALs, makeH264SliceNAL(sliceType, slice == "I"))
	}
	var sampleSizes []uint32
	var mdatPayload []byte
	for _, nal := range sampleNALs {
		sample := append(u32(uint32(len(nal))), nal...)
		sampleSizes = append(sampleSizes, uint32(len(sample)))
		mdatPayload = append(mdatPayload, sample...)
	}
	ftyp := testBox("ftyp", []byte("isom"), u32(0x200), []byte("isomiso2mp41"))
	mdat := testBox("mdat", mdatPayload)
	sampleDataOffset := len(ftyp) + 8

	var config []byte
	if spec.codec == "hevc" {
		sps := makeHEVCSPS(spec.maxReorder)
		hvcCPayload := make([]byte, 23)
		hvcCPayload[0] = 1
		hvcCPayload[21] = 0x03                  // lengthSizeMinusOne = 3 (4-byte lengths)
		hvcCPayload[22] = 1                     // one array
		hvcCPayload = append(hvcCPayload, 0xa1) // completeness=1, NAL type 33 (SPS)
		hvcCPayload = append(hvcCPayload, 0, 1)
		hvcCPayload = append(hvcCPayload, byte(len(sps)>>8), byte(len(sps)))
		hvcCPayload = append(hvcCPayload, sps...)
		config = testBox("hvcC", hvcCPayload)
	} else {
		sps := makeH264SPS(spec.profile, spec.constraints, spec.maxReorder, spec.restriction)
		avcc := []byte{1, byte(spec.profile), byte(spec.constraints), 40, 0xff, 0xe1}
		avcc = append(avcc, byte(len(sps)>>8), byte(len(sps)))
		avcc = append(avcc, sps...)
		config = testBox("avcC", avcc)
	}
	fourcc := "avc1"
	if spec.codec == "hevc" {
		fourcc = "hev1"
	}
	visual := make([]byte, 78)
	visual[6] = 0 // data_reference_index high byte
	visual[7] = 1
	binary.BigEndian.PutUint16(visual[24:26], 160)
	binary.BigEndian.PutUint16(visual[26:28], 120)
	visual[40] = 0
	binary.BigEndian.PutUint16(visual[42:44], 1)
	entryPayload := append(visual, config...)
	stsd := testBox("stsd", fullBoxHeader(0, 0), u32(1), testBox(fourcc, entryPayload))

	stts := testBox("stts", fullBoxHeader(0, 0), u32(1), u32(uint32(len(sampleNALs))), u32(1000))
	var stsc, stco []byte
	if spec.oneChunkPerSample {
		// Legal layout with one chunk per sample and a redundant stsc run for
		// every chunk (large long-video files in the library look like this).
		n := len(sampleNALs)
		stscParts := [][]byte{fullBoxHeader(0, 0), u32(uint32(n))}
		stcoParts := [][]byte{fullBoxHeader(0, 0), u32(uint32(n))}
		offset := uint32(sampleDataOffset)
		for i, size := range sampleSizes {
			stscParts = append(stscParts, u32(uint32(i+1)), u32(1), u32(1))
			stcoParts = append(stcoParts, u32(offset))
			offset += size
		}
		stsc = testBox("stsc", stscParts...)
		stco = testBox("stco", stcoParts...)
	} else {
		stsc = testBox("stsc", fullBoxHeader(0, 0), u32(1), u32(1), u32(uint32(len(sampleNALs))), u32(1))
		stco = testBox("stco", fullBoxHeader(0, 0), u32(1), u32(uint32(sampleDataOffset)))
	}
	stszParts := [][]byte{fullBoxHeader(0, 0), u32(0), u32(uint32(len(sampleNALs)))}
	for _, size := range sampleSizes {
		stszParts = append(stszParts, u32(size))
	}
	stsz := testBox("stsz", stszParts...)
	stblParts := [][]byte{stsd, stts}
	if spec.ctts {
		stblParts = append(stblParts, testBox("ctts", fullBoxHeader(0, 0), u32(1), u32(uint32(len(sampleNALs))), u32(0)))
	}
	stblParts = append(stblParts, stsc, stsz, stco)
	stbl := testBox("stbl", stblParts...)
	minf := testBox("minf", stbl)
	hdlrPayload := append(fullBoxHeader(0, 0), u32(0)...)
	hdlrPayload = append(hdlrPayload, []byte("vide")...)
	hdlrPayload = append(hdlrPayload, make([]byte, 12)...)
	hdlrPayload = append(hdlrPayload, 0)
	hdlr := testBox("hdlr", hdlrPayload)
	mdia := testBox("mdia", hdlr, minf)
	trak := testBox("trak", mdia)
	moov := testBox("moov", trak)
	if spec.truncatedMoov {
		moov = moov[:len(moov)-4]
		// Claim the original size so the top-level reader notices truncation.
		binary.BigEndian.PutUint32(moov[:4], uint32(len(moov)+8))
	}
	out := append([]byte{}, ftyp...)
	if spec.fragmented {
		out = append(out, testBox("moof")...)
	}
	out = append(out, mdat...)
	out = append(out, moov...)
	return out
}

func writeFixture(t *testing.T, dir, name string, spec fixtureSpec) string {
	t.Helper()
	path := dir + string(os.PathSeparator) + name
	if err := os.WriteFile(path, buildMP4(t, spec), 0o644); err != nil {
		t.Fatalf("write fixture %s: %v", name, err)
	}
	return path
}
