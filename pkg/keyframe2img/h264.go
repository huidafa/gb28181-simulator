package keyframe2img

import (
	"errors"
	"fmt"

	"gb28181-camera-simulator/pkg/keyframe2img/internal/h264"
	"gb28181-camera-simulator/pkg/keyframe2img/internal/h264/bitstream"
	"gb28181-camera-simulator/pkg/keyframe2img/internal/h264/nal"
	"gb28181-camera-simulator/pkg/keyframe2img/internal/yuv"
)

// H.264 nal_unit_type values relevant to a keyframe access unit.
const (
	h264NALNonIDR   = 1
	h264NALPartA    = 2
	h264NALPartB    = 3
	h264NALPartC    = 4
	h264NALIDR      = 5
	h264NALSEI      = 6
	h264NALSPS      = 7
	h264NALPPS      = 8
	h264NALAUD      = 9
	h264NALEOS      = 10
	h264NALEOStream = 11
	h264NALFiller   = 12
)

func decodeH264Frame(data []byte, opt decodeOptions) (*decodedFrame, error) {
	nals, err := splitAnnexB(data)
	if err != nil {
		return nil, err
	}

	spsByID := make(map[uint32]*h264.SPS)
	ppsByID := make(map[uint32]*h264.PPS)

	var (
		seenSPS, seenPPS bool
		seenVCL          bool
		pd               *h264.PictureDecoder
		picSPS           *h264.SPS
		picPPS           *h264.PPS
	)

	for i, raw := range nals {
		hdr := raw[0]
		if hdr&0x80 != 0 {
			return nil, fmt.Errorf("%w: NAL #%d has forbidden_zero_bit set", ErrInvalidStream, i)
		}
		refIDC := (hdr >> 5) & 0x03
		nalType := hdr & 0x1f

		switch nalType {
		case h264NALSPS, h264NALPPS:
			if seenVCL {
				return nil, fmt.Errorf("%w: NAL #%d is a parameter set after the keyframe slice", ErrInvalidStream, i)
			}
			rbsp, err := ebspToRBSP(raw[1:])
			if err != nil {
				return nil, fmt.Errorf("NAL #%d (SPS/PPS): %w", i, err)
			}
			if nalType == h264NALSPS {
				sps, err := h264.ParseSPS(rbsp)
				if err != nil {
					return nil, fmt.Errorf("%w: NAL #%d SPS: %v", ErrInvalidStream, i, err)
				}
				if err := validateH264SPS(sps, opt); err != nil {
					return nil, fmt.Errorf("NAL #%d SPS (id %d): %w", i, sps.ID, err)
				}
				spsByID[sps.ID] = sps
				seenSPS = true
			} else {
				pps, err := h264.ParsePPS(rbsp)
				if err != nil {
					if errors.Is(err, h264.ErrFMO) {
						return nil, fmt.Errorf("%w: NAL #%d PPS uses slice groups (FMO)", ErrUnsupported, i)
					}
					return nil, fmt.Errorf("%w: NAL #%d PPS: %v", ErrInvalidStream, i, err)
				}
				if pps.ID > 255 {
					return nil, fmt.Errorf("%w: NAL #%d PPS id %d out of range", ErrInvalidStream, i, pps.ID)
				}
				if err := validateH264PPS(pps); err != nil {
					return nil, fmt.Errorf("NAL #%d PPS (id %d): %w", i, pps.ID, err)
				}
				ppsByID[pps.ID] = pps
				seenPPS = true
			}

		case h264NALSEI, h264NALAUD, h264NALFiller, h264NALEOS, h264NALEOStream:
			// Non-VCL metadata, not needed for reconstruction. Still validate
			// the EBSP/RBSP conversion so malformed payloads are rejected.
			if _, err := ebspToRBSP(raw[1:]); err != nil {
				return nil, fmt.Errorf("NAL #%d (type %d): %w", i, nalType, err)
			}

		case h264NALIDR:
			if !seenSPS || !seenPPS {
				return nil, fmt.Errorf("%w: H.264 requires SPS and PPS before the IDR slice (NAL #%d)", ErrMissingParameterSet, i)
			}
			if refIDC == 0 {
				return nil, fmt.Errorf("%w: NAL #%d IDR slice has nal_ref_idc=0", ErrInvalidStream, i)
			}
			rbsp, err := ebspToRBSP(raw[1:])
			if err != nil {
				return nil, fmt.Errorf("NAL #%d (IDR): %w", i, err)
			}

			// Read the first three Exp-Golomb values to find the referenced PPS
			// and the slice type before committing to a frame allocation.
			br := bitstream.NewReader(rbsp)
			firstMB := br.UE()
			sliceType := br.UE()
			ppsID := br.UE()
			if err := br.Err(); err != nil {
				return nil, fmt.Errorf("%w: NAL #%d IDR slice header: %v", ErrInvalidStream, i, err)
			}
			if sliceType%5 == uint32(h264.SliceSI) {
				return nil, fmt.Errorf("%w: NAL #%d uses an SI slice", ErrUnsupported, i)
			}
			if sliceType%5 != uint32(h264.SliceI) {
				return nil, fmt.Errorf("%w: NAL #%d IDR slice is not an I slice", ErrInvalidStream, i)
			}
			pps := ppsByID[ppsID]
			if pps == nil {
				return nil, fmt.Errorf("%w: IDR slice references PPS %d which has not appeared", ErrMissingParameterSet, ppsID)
			}
			sps := spsByID[pps.SPSID]
			if sps == nil {
				return nil, fmt.Errorf("%w: PPS %d references SPS %d which has not appeared", ErrMissingParameterSet, ppsID, pps.SPSID)
			}

			if !seenVCL {
				if firstMB != 0 {
					return nil, fmt.Errorf("%w: first IDR slice must have first_mb_in_slice=0, got %d", ErrInvalidStream, firstMB)
				}
				// The active parameter-set pair is fixed for the picture.
				pd = h264.NewPictureDecoder(sps, pps)
				picSPS, picPPS = sps, pps
			} else {
				if firstMB == 0 {
					return nil, fmt.Errorf("%w: NAL #%d starts a second picture", ErrMultiplePictures, i)
				}
				// Every slice of one picture uses the same active parameter
				// sets in the subset this decoder supports.
				if pps != picPPS || sps != picSPS {
					return nil, fmt.Errorf("%w: slices of the picture reference different PPS/SPS", ErrUnsupported)
				}
			}

			sliceHeader, err := pd.DecodeSlice(rbsp, nal.TypeIDR, refIDC)
			if err != nil {
				if errors.Is(err, h264.ErrInterSlice) {
					return nil, fmt.Errorf("%w: %v", ErrNotKeyframe, err)
				}
				if errors.Is(err, h264.ErrNotImplemented) {
					return nil, fmt.Errorf("%w: %v", ErrUnsupported, err)
				}
				return nil, fmt.Errorf("%w: decoding IDR slice NAL #%d: %v", ErrInvalidStream, i, err)
			}
			if sliceHeader.DisableDeblock > 2 {
				return nil, fmt.Errorf("%w: invalid disable_deblocking_filter_idc %d", ErrInvalidStream, sliceHeader.DisableDeblock)
			}
			seenVCL = true

		case h264NALNonIDR:
			if !seenVCL {
				return nil, fmt.Errorf("%w: first H.264 slice is a non-IDR slice (NAL #%d)", ErrNotKeyframe, i)
			}
			return nil, fmt.Errorf("%w: NAL #%d belongs to another, non-IDR picture", ErrMultiplePictures, i)

		case h264NALPartA, h264NALPartB, h264NALPartC:
			return nil, fmt.Errorf("%w: H.264 slice data partitioning (NAL type %d)", ErrUnsupported, nalType)

		case 24, 25, 26, 27, 28, 29, 30, 31:
			// Unspecified NAL unit types (H.264 Table 7-1): ignore, matching common decoders.

		default:
			return nil, fmt.Errorf("%w: H.264 NAL unit type %d at NAL #%d", ErrUnsupported, nalType, i)
		}
	}

	if !seenVCL {
		if !seenSPS || !seenPPS {
			return nil, fmt.Errorf("%w: no IDR slice and no complete parameter sets", ErrMissingParameterSet)
		}
		return nil, fmt.Errorf("%w: no IDR slice found", ErrNotKeyframe)
	}
	if pd == nil {
		return nil, fmt.Errorf("%w: incomplete H.264 picture", ErrInvalidStream)
	}
	frame, err := pd.Finish()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidStream, err)
	}

	// CroppedYUV returns compact 4:2:0 planes for the visible region.
	cw, ch := frame.CropWidth/2, frame.CropHeight/2
	if frame.CropWidth <= 0 || frame.CropHeight <= 0 || frame.CropWidth > frame.CodedWidth || frame.CropHeight > frame.CodedHeight {
		return nil, fmt.Errorf("%w: invalid cropped H.264 dimensions %dx%d", ErrInvalidStream, frame.CropWidth, frame.CropHeight)
	}
	y, cb, cr := frame.CroppedYUV()
	if len(y) != frame.CropWidth*frame.CropHeight || len(cb) != cw*ch || len(cr) != cw*ch {
		return nil, fmt.Errorf("%w: unexpected H.264 plane dimensions", ErrInvalidStream)
	}

	info := yuv.Info{
		Width:     frame.CropWidth,
		Height:    frame.CropHeight,
		FullRange: picSPS.FullRange,
	}
	if picSPS.ColourDescriptionPresent {
		info.Matrix = yuv.Matrix(picSPS.ColorMatrix)
	}
	return &decodedFrame{y: y, cb: cb, cr: cr, info: info}, nil
}

func validateH264SPS(s *h264.SPS, opt decodeOptions) error {
	if s.ID > 31 {
		return fmt.Errorf("%w: seq_parameter_set_id %d out of range", ErrInvalidStream, s.ID)
	}
	if s.ChromaFormatIDC != 1 || s.SeparateColourPlane {
		return fmt.Errorf("%w: chroma_format_idc=%d (only 8-bit 4:2:0 is supported)", ErrUnsupported, s.ChromaFormatIDC)
	}
	if s.BitDepthLuma != 8 || s.BitDepthChroma != 8 {
		return fmt.Errorf("%w: %d/%d-bit samples (only 8-bit is supported)", ErrUnsupported, s.BitDepthLuma, s.BitDepthChroma)
	}
	if !s.FrameMbsOnly {
		return fmt.Errorf("%w: interlaced/field-coded H.264 (frame_mbs_only_flag=0)", ErrUnsupported)
	}
	if s.TransformBypass {
		return fmt.Errorf("%w: qpprime_y_zero_transform_bypass_flag", ErrUnsupported)
	}
	if s.Width <= 0 || s.Height <= 0 {
		return fmt.Errorf("%w: invalid SPS dimensions %dx%d", ErrInvalidStream, s.Width, s.Height)
	}
	codedW := int64(s.WidthMbs) * 16
	codedH := int64(s.HeightMapUnits) * 16
	if codedW <= 0 || codedH <= 0 || codedW > 1<<16 || codedH > 1<<16 {
		return fmt.Errorf("%w: invalid coded dimensions %dx%d", ErrInvalidStream, codedW, codedH)
	}
	if codedW*codedH > int64(opt.maxPixels) {
		return fmt.Errorf("%w: %dx%d exceeds max pixels %d", ErrFrameTooLarge, codedW, codedH, opt.maxPixels)
	}
	return nil
}

func validateH264PPS(p *h264.PPS) error {
	if p.NumSliceGroupsMinus1 != 0 {
		return fmt.Errorf("%w: slice groups (FMO)", ErrUnsupported)
	}
	if p.RedundantPicCntPresent {
		return fmt.Errorf("%w: redundant_pic_cnt_present_flag", ErrUnsupported)
	}
	if p.SecondChromaQPIndexOffset != p.ChromaQPIndexOffset {
		return fmt.Errorf("%w: second_chroma_qp_index_offset differs from chroma_qp_index_offset", ErrUnsupported)
	}
	return nil
}
