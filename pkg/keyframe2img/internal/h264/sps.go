// Package h264 is the keyframe-only H.264/AVC decoder used by keyframe2img.
// It is adapted from github.com/mgvs/go-openh264/h264 (BSD-2; see LICENSE and
// NOTICE in this directory) and extended for picture-wide multi-slice
// decoding, VUI colour metadata and strict keyframe validation. The module
// wrapper (DecodeH264) enforces the input contract; this package contains no
// inter-frame prediction.
package h264

import (
	"fmt"

	"gb28181-camera-simulator/pkg/keyframe2img/internal/h264/bitstream"
)

// SPS is the subset of the Sequence Parameter Set (ISO/IEC 14496-10)
// needed for frame dimensions, chroma format and profile.
type SPS struct {
	ProfileIDC uint8
	LevelIDC   uint8
	ID         uint32

	ChromaFormatIDC     uint32 // 0=mono, 1=4:2:0, 2=4:2:2, 3=4:4:4
	SeparateColourPlane bool
	BitDepthLuma        uint32
	BitDepthChroma      uint32

	// Fields needed to parse the slice header.
	Log2MaxFrameNum         int // log2_max_frame_num_minus4 + 4
	PicOrderCntType         uint32
	Log2MaxPocLsb           int  // log2_max_pic_order_cnt_lsb_minus4 + 4 (type 0)
	DeltaPicOrderAlwaysZero bool // type 1

	FrameMbsOnly   bool
	WidthMbs       uint32 // pic_width_in_mbs
	HeightMapUnits uint32 // pic_height_in_map_units

	CropLeft, CropRight, CropTop, CropBottom uint32

	// Optional coding tools. TransformBypass is rejected by the wrapper;
	// scaling matrices are parsed and applied during dequantization.
	TransformBypass bool
	// ScalingListsPresent reports seq_scaling_matrix_present_flag.
	ScalingListsPresent bool
	Scaling4x4          [6][16]uint8 // raster order: [0]=Intra Y, [1]=Intra Cb, [2]=Intra Cr, [3..5]=Inter
	Scaling8x8          [2][64]uint8 // raster order: [0]=Intra Y, [1]=Inter Y

	// Video usability information (colour description subset).
	ColourDescriptionPresent bool
	FullRange                bool
	ColorPrimaries           uint16
	ColorTransfer            uint16
	ColorMatrix              uint16

	// Computed (after cropping), in pixels.
	Width   int
	Height  int
	OffsetX int // luma pixel origin of the visible (cropped) region
	OffsetY int
}

// isHighProfile lists the profiles whose SPS contains the
// chroma_format_idc / bit_depth / scaling matrix block.
func isHighProfile(p uint8) bool {
	switch p {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		return true
	}
	return false
}

// ParseSPS parses an SPS RBSP (without the NAL header byte).
func ParseSPS(rbsp []byte) (*SPS, error) {
	r := bitstream.NewReader(rbsp)
	s := &SPS{
		ChromaFormatIDC: 1, // default 4:2:0
		BitDepthLuma:    8,
		BitDepthChroma:  8,
		ColorPrimaries:  2, // unspecified
		ColorTransfer:   2,
		ColorMatrix:     2,
	}

	s.ProfileIDC = uint8(r.U(8))
	r.U(8) // constraint_set0..5_flag + reserved_zero_2bits
	s.LevelIDC = uint8(r.U(8))
	s.ID = r.UE()

	if isHighProfile(s.ProfileIDC) {
		s.ChromaFormatIDC = r.UE()
		if s.ChromaFormatIDC == 3 {
			s.SeparateColourPlane = r.Flag()
		}
		s.BitDepthLuma = r.UE() + 8
		s.BitDepthChroma = r.UE() + 8
		s.TransformBypass = r.Flag() // qpprime_y_zero_transform_bypass_flag
		if r.Flag() {                // seq_scaling_matrix_present_flag
			s.ScalingListsPresent = true
			n := 8
			if s.ChromaFormatIDC == 3 {
				n = 12
			}
			for i := 0; i < n; i++ {
				present := r.Flag() // seq_scaling_list_present_flag[i]
				switch {
				case i < 6:
					jvt := defaultScaling4[0][:]
					if i >= 3 {
						jvt = defaultScaling4[1][:]
					}
					if present {
						list := parseScalingList(r, 16, jvt)
						copy(s.Scaling4x4[i][:], list[:16])
					} else {
						switch i {
						case 0:
							s.Scaling4x4[0] = defaultScaling4[0]
						case 1:
							s.Scaling4x4[1] = s.Scaling4x4[0]
						case 2:
							s.Scaling4x4[2] = s.Scaling4x4[1]
						case 3:
							s.Scaling4x4[3] = defaultScaling4[1]
						case 4:
							s.Scaling4x4[4] = s.Scaling4x4[3]
						case 5:
							s.Scaling4x4[5] = s.Scaling4x4[4]
						}
					}
				case i < 8:
					idx := i - 6
					jvt := defaultScaling8[idx][:]
					if present {
						list := parseScalingList(r, 64, jvt)
						copy(s.Scaling8x8[idx][:], list[:64])
					} else {
						s.Scaling8x8[idx] = defaultScaling8[idx]
					}
				default:
					// 4:4:4 chroma 8x8 lists are parsed but not used (decoder rejects 4:4:4).
					if present {
						_ = parseScalingList(r, 64, defaultScaling8[0][:])
					}
				}
			}
		}
	}

	s.Log2MaxFrameNum = int(r.UE()) + 4 // log2_max_frame_num_minus4 + 4
	s.PicOrderCntType = r.UE()
	switch s.PicOrderCntType {
	case 0:
		s.Log2MaxPocLsb = int(r.UE()) + 4 // log2_max_pic_order_cnt_lsb_minus4 + 4
	case 1:
		s.DeltaPicOrderAlwaysZero = r.Flag()
		r.SE() // offset_for_non_ref_pic
		r.SE() // offset_for_top_to_bottom_field
		num := r.UE()
		if num > 255 {
			return nil, fmt.Errorf("h264: num_ref_frames_in_pic_order_cnt_cycle %d out of range", num)
		}
		for i := uint32(0); i < num; i++ {
			r.SE() // offset_for_ref_frame[i]
			if r.Err() != nil {
				break
			}
		}
	}

	r.UE()   // max_num_ref_frames
	r.Flag() // gaps_in_frame_num_value_allowed_flag

	s.WidthMbs = r.UE() + 1
	s.HeightMapUnits = r.UE() + 1
	s.FrameMbsOnly = r.Flag()
	if !s.FrameMbsOnly {
		r.Flag() // mb_adaptive_frame_field_flag
	}
	r.Flag() // direct_8x8_inference_flag

	if r.Flag() { // frame_cropping_flag
		s.CropLeft = r.UE()
		s.CropRight = r.UE()
		s.CropTop = r.UE()
		s.CropBottom = r.UE()
	}
	// vui_parameters_present_flag and the VUI are not needed for dimensions 鈥?skip them.

	// Only the colour-description prefix of the VUI is needed for image
	// conversion. The remainder is not required for keyframe reconstruction.
	if r.Flag() { // vui_parameters_present_flag
		parseVUIColour(r, s)
	}

	if err := r.Err(); err != nil {
		return nil, err
	}
	s.computeDimensions()
	return s, nil
}

// parseVUIColour parses the VUI fields up to and including the colour
// description. It deliberately stops before timing/HRD syntax, none of which
// affects the decoded picture.
func parseVUIColour(r *bitstream.Reader, s *SPS) {
	if r.Flag() { // aspect_ratio_info_present_flag
		if r.U(8) == 255 { // aspect_ratio_idc == Extended_SAR
			r.U(16) // sar_width
			r.U(16) // sar_height
		}
	}
	if r.Flag() { // overscan_info_present_flag
		r.Flag() // overscan_appropriate_flag
	}
	if r.Flag() { // video_signal_type_present_flag
		r.U(3)                 // video_format
		s.FullRange = r.Flag() // video_full_range_flag
		if r.Flag() {          // colour_description_present_flag
			s.ColourDescriptionPresent = true
			s.ColorPrimaries = uint16(r.U(8))
			s.ColorTransfer = uint16(r.U(8))
			s.ColorMatrix = uint16(r.U(8))
		}
	}
}

// ChromaArrayType is a derived parameter: it is 0 when colour
// planes are separate, otherwise it equals chroma_format_idc.
func (s *SPS) ChromaArrayType() uint32 {
	if s.SeparateColourPlane {
		return 0
	}
	return s.ChromaFormatIDC
}

// chromaSub returns SubWidthC, SubHeightC for the chroma format.
func chromaSub(idc uint32) (subW, subH int) {
	switch idc {
	case 1: // 4:2:0
		return 2, 2
	case 2: // 4:2:2
		return 2, 1
	default: // 3 = 4:4:4
		return 1, 1
	}
}

// computeDimensions computes width/height in pixels accounting for cropping.
func (s *SPS) computeDimensions() {
	width := int(s.WidthMbs) * 16
	height := int(s.HeightMapUnits) * 16
	frameMbsOnly := 1
	if !s.FrameMbsOnly {
		frameMbsOnly = 0
		height *= 2 // fields: the map-units height is doubled
	}

	var cropUnitX, cropUnitY int
	if s.ChromaFormatIDC == 0 { // monochrome: ChromaArrayType=0
		cropUnitX = 1
		cropUnitY = 2 - frameMbsOnly
	} else {
		subW, subH := chromaSub(s.ChromaFormatIDC)
		cropUnitX = subW
		cropUnitY = subH * (2 - frameMbsOnly)
	}

	width -= int(s.CropLeft+s.CropRight) * cropUnitX
	height -= int(s.CropTop+s.CropBottom) * cropUnitY
	s.Width = width
	s.Height = height
	s.OffsetX = int(s.CropLeft) * cropUnitX // luma pixel origin of the visible region
	s.OffsetY = int(s.CropTop) * cropUnitY
}
