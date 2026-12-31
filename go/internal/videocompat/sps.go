package videocompat

import "fmt"

// spsAnalysis records what the codec parameter sets say about frame reordering.
// B frames normally require decoder output reordering; encoders advertise that
// need through max_num_reorder_frames (H.264 VUI) / sps_max_num_reorder_pics
// (HEVC SPS), the same signal ffprobe reports as stream.has_b_frames.
type spsAnalysis struct {
	Known      bool
	HasB       bool
	MaxReorder int
	Method     string
}

// parseH264SPS parses the subset of an H.264 SPS needed to determine frame
// reordering. nal includes the one-byte NAL header. It returns Known=false when
// the SPS is valid but carries no bitstream restriction and is not Baseline.
func parseH264SPS(nal []byte) (spsAnalysis, error) {
	if len(nal) < 4 {
		return spsAnalysis{}, fmt.Errorf("h264 SPS too short")
	}
	rbsp := unescapeRBSP(nal[1:])
	r := newBitReader(rbsp)
	profile, err := r.readBits(8)
	if err != nil {
		return spsAnalysis{}, err
	}
	constraints, err := r.readBits(8)
	if err != nil {
		return spsAnalysis{}, err
	}
	if _, err = r.readBits(8); err != nil { // level_idc
		return spsAnalysis{}, err
	}
	if _, err = r.readUE(); err != nil { // seq_parameter_set_id
		return spsAnalysis{}, err
	}
	switch profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		chromaFormat, err := r.readUE()
		if err != nil {
			return spsAnalysis{}, err
		}
		if chromaFormat == 3 {
			if err := r.skipBits(1); err != nil {
				return spsAnalysis{}, err
			}
		}
		if _, err := r.readUE(); err != nil { // bit_depth_luma_minus8
			return spsAnalysis{}, err
		}
		if _, err := r.readUE(); err != nil { // bit_depth_chroma_minus8
			return spsAnalysis{}, err
		}
		if err := r.skipBits(1); err != nil { // qpprime_y_zero_transform_bypass_flag
			return spsAnalysis{}, err
		}
		scaling, err := r.readBit()
		if err != nil {
			return spsAnalysis{}, err
		}
		if scaling == 1 {
			lists := 8
			if chromaFormat == 3 {
				lists = 12
			}
			for i := 0; i < lists; i++ {
				present, err := r.readBit()
				if err != nil {
					return spsAnalysis{}, err
				}
				if present == 0 {
					continue
				}
				size := 16
				if i >= 6 {
					size = 64
				}
				lastScale := int64(8)
				nextScale := int64(8)
				for j := 0; j < size; j++ {
					if nextScale != 0 {
						delta, err := r.readSE()
						if err != nil {
							return spsAnalysis{}, err
						}
						nextScale = (lastScale + delta + 256) % 256
					}
					if nextScale != 0 {
						lastScale = nextScale
					}
				}
			}
		}
	}
	if _, err := r.readUE(); err != nil { // log2_max_frame_num_minus4
		return spsAnalysis{}, err
	}
	pocType, err := r.readUE()
	if err != nil {
		return spsAnalysis{}, err
	}
	switch pocType {
	case 0:
		if _, err := r.readUE(); err != nil { // log2_max_pic_order_cnt_lsb_minus4
			return spsAnalysis{}, err
		}
	case 1:
		if err := r.skipBits(1); err != nil { // delta_pic_order_always_zero_flag
			return spsAnalysis{}, err
		}
		if _, err := r.readSE(); err != nil { // offset_for_non_ref_pic
			return spsAnalysis{}, err
		}
		if _, err := r.readSE(); err != nil { // offset_for_top_to_bottom_field
			return spsAnalysis{}, err
		}
		cycle, err := r.readUE()
		if err != nil {
			return spsAnalysis{}, err
		}
		if cycle > 256 {
			return spsAnalysis{}, fmt.Errorf("h264 poc cycle too large")
		}
		for i := uint64(0); i < cycle; i++ {
			if _, err := r.readSE(); err != nil {
				return spsAnalysis{}, err
			}
		}
	}
	if _, err := r.readUE(); err != nil { // max_num_ref_frames
		return spsAnalysis{}, err
	}
	if err := r.skipBits(1); err != nil { // gaps_in_frame_num_value_allowed_flag
		return spsAnalysis{}, err
	}
	if _, err := r.readUE(); err != nil { // pic_width_in_mbs_minus1
		return spsAnalysis{}, err
	}
	if _, err := r.readUE(); err != nil { // pic_height_in_map_units_minus1
		return spsAnalysis{}, err
	}
	frameMbsOnly, err := r.readBit()
	if err != nil {
		return spsAnalysis{}, err
	}
	if frameMbsOnly == 0 {
		if err := r.skipBits(1); err != nil { // mb_adaptive_frame_field_flag
			return spsAnalysis{}, err
		}
	}
	if err := r.skipBits(1); err != nil { // direct_8x8_inference_flag
		return spsAnalysis{}, err
	}
	crop, err := r.readBit()
	if err != nil {
		return spsAnalysis{}, err
	}
	if crop == 1 {
		for i := 0; i < 4; i++ {
			if _, err := r.readUE(); err != nil {
				return spsAnalysis{}, err
			}
		}
	}
	vui, err := r.readBit()
	if err != nil {
		return spsAnalysis{}, err
	}
	restriction := false
	maxReorder := uint64(0)
	if vui == 1 {
		restriction, maxReorder, err = parseH264VUI(r)
		if err != nil {
			// A truncated VUI is still useful when we know the profile is
			// Constrained Baseline; otherwise leave the answer unknown.
			return baselineAnalysis(profile, constraints), nil
		}
	}
	if restriction {
		return spsAnalysis{
			Known: true, HasB: maxReorder > 0, MaxReorder: int(maxReorder),
			Method: "h264_sps_vui_max_num_reorder_frames",
		}, nil
	}
	return baselineAnalysis(profile, constraints), nil
}

func baselineAnalysis(profile, constraints uint64) spsAnalysis {
	// profile_idc 66 = Baseline; constraint_set1_flag (bit 6) with set0 marks
	// Constrained Baseline, which forbids B slices.
	if profile == 66 && constraints&0x40 != 0 {
		return spsAnalysis{Known: true, HasB: false, Method: "h264_sps_baseline_profile"}
	}
	return spsAnalysis{Known: false, Method: "h264_sps_no_vui"}
}

func parseH264VUI(r *bitReader) (bool, uint64, error) {
	aspect, err := r.readBit()
	if err != nil {
		return false, 0, err
	}
	if aspect == 1 {
		idc, err := r.readBits(8)
		if err != nil {
			return false, 0, err
		}
		if idc == 255 {
			if err := r.skipBits(32); err != nil { // sar_width/sar_height
				return false, 0, err
			}
		}
	}
	overscan, err := r.readBit()
	if err != nil {
		return false, 0, err
	}
	if overscan == 1 {
		if err := r.skipBits(1); err != nil {
			return false, 0, err
		}
	}
	videoSignal, err := r.readBit()
	if err != nil {
		return false, 0, err
	}
	if videoSignal == 1 {
		if err := r.skipBits(4); err != nil { // video_format(3) + full_range_flag(1)
			return false, 0, err
		}
		colour, err := r.readBit()
		if err != nil {
			return false, 0, err
		}
		if colour == 1 {
			if err := r.skipBits(24); err != nil {
				return false, 0, err
			}
		}
	}
	chromaLoc, err := r.readBit()
	if err != nil {
		return false, 0, err
	}
	if chromaLoc == 1 {
		for i := 0; i < 2; i++ {
			if _, err := r.readUE(); err != nil {
				return false, 0, err
			}
		}
	}
	timing, err := r.readBit()
	if err != nil {
		return false, 0, err
	}
	if timing == 1 {
		if err := r.skipBits(65); err != nil { // num_units_in_tick + time_scale + fixed_frame_rate_flag
			return false, 0, err
		}
	}
	nalHRD, err := r.readBit()
	if err != nil {
		return false, 0, err
	}
	if nalHRD == 1 {
		if err := skipH264HRD(r); err != nil {
			return false, 0, err
		}
	}
	vclHRD, err := r.readBit()
	if err != nil {
		return false, 0, err
	}
	if vclHRD == 1 {
		if err := skipH264HRD(r); err != nil {
			return false, 0, err
		}
	}
	if nalHRD == 1 || vclHRD == 1 {
		if err := r.skipBits(1); err != nil { // low_delay_hrd_flag
			return false, 0, err
		}
	}
	picStruct, err := r.readBit()
	if err != nil {
		return false, 0, err
	}
	_ = picStruct
	restriction, err := r.readBit()
	if err != nil {
		return false, 0, err
	}
	if restriction == 0 {
		return false, 0, nil
	}
	if err := r.skipBits(1); err != nil { // motion_vectors_over_pic_boundaries_flag
		return false, 0, err
	}
	if _, err := r.readUE(); err != nil { // max_bytes_per_pic_denom
		return false, 0, err
	}
	if _, err := r.readUE(); err != nil { // max_bits_per_mb_denom
		return false, 0, err
	}
	if _, err := r.readUE(); err != nil { // log2_max_mv_length_horizontal
		return false, 0, err
	}
	if _, err := r.readUE(); err != nil { // log2_max_mv_length_vertical
		return false, 0, err
	}
	maxReorder, err := r.readUE()
	if err != nil {
		return false, 0, err
	}
	if _, err := r.readUE(); err != nil { // max_dec_frame_buffering
		return false, 0, err
	}
	return true, maxReorder, nil
}

func skipH264HRD(r *bitReader) error {
	cpbMinus1, err := r.readUE()
	if err != nil {
		return err
	}
	if cpbMinus1 > 31 {
		return fmt.Errorf("h264 cpb_cnt too large")
	}
	if err := r.skipBits(8); err != nil { // bit_rate_scale + cpb_size_scale
		return err
	}
	for i := uint64(0); i <= cpbMinus1; i++ {
		if _, err := r.readUE(); err != nil { // bit_rate_value_minus1
			return err
		}
		if _, err := r.readUE(); err != nil { // cpb_size_value_minus1
			return err
		}
		if err := r.skipBits(1); err != nil { // cbr_flag
			return err
		}
	}
	return r.skipBits(20) // four 5-bit delay/offset lengths
}

func h264SliceIsB(nal []byte) (bool, bool) {
	if len(nal) < 2 {
		return false, false
	}
	nalType := nal[0] & 0x1f
	if nalType != 1 && nalType != 5 {
		return false, false
	}
	rbsp := unescapeRBSP(clampSlice(nal[1:], 64))
	r := newBitReader(rbsp)
	if _, err := r.readUE(); err != nil { // first_mb_in_slice
		return false, false
	}
	sliceType, err := r.readUE()
	if err != nil {
		return false, false
	}
	return sliceType%5 == 1, true
}

// parseHEVCSPS parses the HEVC SPS through sps_max_num_reorder_pics. nal
// includes the two-byte NAL header.
func parseHEVCSPS(nal []byte) (spsAnalysis, error) {
	if len(nal) < 4 {
		return spsAnalysis{}, fmt.Errorf("hevc SPS too short")
	}
	rbsp := unescapeRBSP(nal[2:])
	r := newBitReader(rbsp)
	if _, err := r.readBits(4); err != nil { // sps_video_parameter_set_id
		return spsAnalysis{}, err
	}
	maxSubLayersMinus1, err := r.readBits(3)
	if err != nil {
		return spsAnalysis{}, err
	}
	if maxSubLayersMinus1 > 6 {
		return spsAnalysis{}, fmt.Errorf("hevc sub-layers out of range")
	}
	if _, err := r.readBit(); err != nil { // sps_temporal_id_nesting_flag
		return spsAnalysis{}, err
	}
	if err := skipHEVCProfileTierLevel(r, int(maxSubLayersMinus1)); err != nil {
		return spsAnalysis{}, err
	}
	if _, err := r.readUE(); err != nil { // sps_seq_parameter_set_id
		return spsAnalysis{}, err
	}
	chromaFormat, err := r.readUE()
	if err != nil {
		return spsAnalysis{}, err
	}
	if chromaFormat == 3 {
		if err := r.skipBits(1); err != nil { // separate_colour_plane_flag
			return spsAnalysis{}, err
		}
	}
	if _, err := r.readUE(); err != nil { // pic_width_in_luma_samples
		return spsAnalysis{}, err
	}
	if _, err := r.readUE(); err != nil { // pic_height_in_luma_samples
		return spsAnalysis{}, err
	}
	conformance, err := r.readBit()
	if err != nil {
		return spsAnalysis{}, err
	}
	if conformance == 1 {
		for i := 0; i < 4; i++ {
			if _, err := r.readUE(); err != nil {
				return spsAnalysis{}, err
			}
		}
	}
	if _, err := r.readUE(); err != nil { // bit_depth_luma_minus8
		return spsAnalysis{}, err
	}
	if _, err := r.readUE(); err != nil { // bit_depth_chroma_minus8
		return spsAnalysis{}, err
	}
	if _, err := r.readUE(); err != nil { // log2_max_pic_order_cnt_lsb_minus4
		return spsAnalysis{}, err
	}
	orderingInfoPresent, err := r.readBit()
	if err != nil {
		return spsAnalysis{}, err
	}
	start := 0
	if orderingInfoPresent == 0 {
		start = int(maxSubLayersMinus1)
	}
	maxReorder := uint64(0)
	for i := start; i <= int(maxSubLayersMinus1); i++ {
		if _, err := r.readUE(); err != nil { // sps_max_dec_pic_buffering_minus1
			return spsAnalysis{}, err
		}
		reorder, err := r.readUE()
		if err != nil {
			return spsAnalysis{}, err
		}
		if reorder > maxReorder {
			maxReorder = reorder
		}
		if _, err := r.readUE(); err != nil { // sps_max_latency_increase_plus1
			return spsAnalysis{}, err
		}
	}
	return spsAnalysis{
		Known: true, HasB: maxReorder > 0, MaxReorder: int(maxReorder),
		Method: "hevc_sps_max_num_reorder_pics",
	}, nil
}

func skipHEVCProfileTierLevel(r *bitReader, maxSubLayersMinus1 int) error {
	// general_profile_space(2) + tier_flag(1) + profile_idc(5) +
	// compatibility flags(32) + constraint flags(48) = 88 bits, then level_idc(8).
	if err := r.skipBits(88); err != nil {
		return err
	}
	if err := r.skipBits(8); err != nil {
		return err
	}
	profilePresent := make([]bool, maxSubLayersMinus1)
	levelPresent := make([]bool, maxSubLayersMinus1)
	for i := 0; i < maxSubLayersMinus1; i++ {
		p, err := r.readBit()
		if err != nil {
			return err
		}
		l, err := r.readBit()
		if err != nil {
			return err
		}
		profilePresent[i] = p == 1
		levelPresent[i] = l == 1
	}
	if maxSubLayersMinus1 > 0 {
		for i := maxSubLayersMinus1; i < 8; i++ {
			if err := r.skipBits(2); err != nil { // reserved_zero_2bits
				return err
			}
		}
	}
	for i := 0; i < maxSubLayersMinus1; i++ {
		if profilePresent[i] {
			if err := r.skipBits(88); err != nil { // sub_layer profile fields
				return err
			}
		}
		if levelPresent[i] {
			if err := r.skipBits(8); err != nil { // sub_layer_level_idc
				return err
			}
		}
	}
	return nil
}

func hevcSliceIsB(nal []byte) (bool, bool) {
	if len(nal) < 3 {
		return false, false
	}
	nalType := (nal[0] >> 1) & 0x3f
	if nalType > 31 {
		return false, false // non-VCL NAL unit
	}
	rbsp := unescapeRBSP(clampSlice(nal[2:], 64))
	r := newBitReader(rbsp)
	firstSlice, err := r.readBit()
	if err != nil || firstSlice == 0 {
		return false, false
	}
	if nalType >= 16 && nalType <= 23 { // IRAP picture
		if err := r.skipBits(1); err != nil { // no_output_of_prior_pics_flag
			return false, false
		}
	}
	if _, err := r.readUE(); err != nil { // slice_pic_parameter_set_id
		return false, false
	}
	sliceType, err := r.readUE()
	if err != nil {
		return false, false
	}
	// HEVC slice_type: 0=B, 1=P, 2=I.
	return sliceType == 0, true
}
