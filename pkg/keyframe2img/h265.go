package keyframe2img

import (
	"bytes"
	"errors"
	"fmt"

	"gb28181-camera-simulator/pkg/keyframe2img/internal/hevc"
	"gb28181-camera-simulator/pkg/keyframe2img/internal/yuv"
)

// H.265 nal_unit_type ranges used by the keyframe wrapper.
const (
	h265NALVPS        = 32
	h265NALSPS        = 33
	h265NALPPS        = 34
	h265NALAUD        = 35
	h265NALEOS        = 36
	h265NALEOB        = 37
	h265NALFD         = 38
	h265NALPrefixSEI  = 39
	h265NALSuffixSEI  = 40
	h265NALIRAPMin    = 16 // BLA_W_LP
	h265NALIRAPMax    = 21 // CRA_NUT; 22/23 are reserved IRAP types
	h265NALReserved22 = 22
	h265NALReserved23 = 23
)

type h265NAL struct {
	index int
	unit  hevc.NALUnit
	typ   uint8
}

func decodeH265Frame(data []byte, opt decodeOptions) (*decodedFrame, error) {
	rawNALs, err := splitAnnexB(data)
	if err != nil {
		return nil, err
	}

	nals := make([]h265NAL, 0, len(rawNALs))
	var seenVPS, seenSPS, seenPPS, seenVCL bool
	for i, raw := range rawNALs {
		if len(raw) < 2 {
			return nil, fmt.Errorf("%w: NAL #%d is too short for a two-byte HEVC NAL header", ErrInvalidStream, i)
		}
		b0, b1 := raw[0], raw[1]
		if b0&0x80 != 0 {
			return nil, fmt.Errorf("%w: NAL #%d has forbidden_zero_bit set", ErrInvalidStream, i)
		}
		typ := (b0 >> 1) & 0x3f
		layerID := (b0&0x01)<<5 | b1>>3
		tidPlus1 := b1 & 0x07
		if tidPlus1 == 0 {
			return nil, fmt.Errorf("%w: NAL #%d has nuh_temporal_id_plus1=0", ErrInvalidStream, i)
		}
		if layerID != 0 {
			return nil, fmt.Errorf("%w: NAL #%d has non-zero nuh_layer_id=%d (only single-layer streams are supported)", ErrUnsupported, i, layerID)
		}
		rbsp, err := ebspToRBSP(raw[2:])
		if err != nil {
			return nil, fmt.Errorf("NAL #%d (type %d): %w", i, typ, err)
		}
		if len(rbsp) == 0 && typ < 32 {
			return nil, fmt.Errorf("%w: VCL NAL #%d has an empty RBSP", ErrInvalidStream, i)
		}

		isVCL := typ < 32
		if isVCL {
			firstSliceInPic := len(rbsp) > 0 && rbsp[0]&0x80 != 0
			if !seenVCL {
				switch {
				case typ >= h265NALIRAPMin && typ <= h265NALIRAPMax:
					// IRAP I-slice candidate; parameter sets must precede it.
				case typ == h265NALReserved22 || typ == h265NALReserved23:
					return nil, fmt.Errorf("%w: NAL #%d uses reserved IRAP nal_unit_type %d", ErrUnsupported, i, typ)
				default:
					return nil, fmt.Errorf("%w: first H.265 VCL NAL #%d has non-IRAP nal_unit_type %d", ErrNotKeyframe, i, typ)
				}
				if !seenVPS || !seenSPS || !seenPPS {
					return nil, fmt.Errorf("%w: H.265 requires VPS, SPS and PPS before the first IRAP slice (NAL #%d)", ErrMissingParameterSet, i)
				}
				if !firstSliceInPic {
					return nil, fmt.Errorf("%w: NAL #%d is the first VCL NAL but first_slice_segment_in_pic_flag is 0", ErrInvalidStream, i)
				}
				seenVCL = true
			} else {
				if firstSliceInPic {
					return nil, fmt.Errorf("%w: NAL #%d starts a second picture", ErrMultiplePictures, i)
				}
				if typ < h265NALIRAPMin || typ > h265NALIRAPMax {
					if typ < h265NALIRAPMin {
						return nil, fmt.Errorf("%w: NAL #%d has non-IRAP type %d inside an IRAP picture", ErrInvalidStream, i, typ)
					}
					return nil, fmt.Errorf("%w: NAL #%d uses reserved IRAP nal_unit_type %d", ErrUnsupported, i, typ)
				}
			}
		} else {
			switch typ {
			case h265NALVPS:
				if seenVCL {
					return nil, fmt.Errorf("%w: NAL #%d is a VPS after the first slice", ErrInvalidStream, i)
				}
				seenVPS = true
			case h265NALSPS:
				if seenVCL {
					return nil, fmt.Errorf("%w: NAL #%d is an SPS after the first slice", ErrInvalidStream, i)
				}
				seenSPS = true
			case h265NALPPS:
				if seenVCL {
					return nil, fmt.Errorf("%w: NAL #%d is a PPS after the first slice", ErrInvalidStream, i)
				}
				seenPPS = true
			case h265NALAUD, h265NALEOS, h265NALEOB, h265NALFD, h265NALPrefixSEI, h265NALSuffixSEI:
				// Metadata; validated for Annex-B framing above and ignored.
			default:
				if typ >= 48 {
					// Unspecified non-VCL NAL (types 48..63): ignore per spec.
					continue
				}
				return nil, fmt.Errorf("%w: H.265 NAL unit type %d at NAL #%d", ErrUnsupported, typ, i)
			}
		}

		// Let the HEVC NAL parser build the unit as well: besides RBSP it records
		// the EBSP positions of emulation-prevention bytes, which wavefront and
		// tile entry_point_offsets are relative to. Dropping that metadata makes
		// WPP substreams start at the wrong byte and corrupts the picture.
		unit, ok := hevc.ParseNAL(raw)
		if !ok || unit.Type != hevc.NALType(typ) || unit.LayerID != layerID || unit.TemporalID != tidPlus1-1 {
			return nil, fmt.Errorf("%w: NAL #%d could not be parsed as an HEVC NAL unit", ErrInvalidStream, i)
		}
		if !bytes.Equal(unit.RBSP, rbsp) {
			return nil, fmt.Errorf("%w: NAL #%d has inconsistent RBSP extraction", ErrInvalidStream, i)
		}
		nals = append(nals, h265NAL{index: i, typ: typ, unit: unit})
	}

	if !seenVCL {
		if !seenVPS || !seenSPS || !seenPPS {
			return nil, fmt.Errorf("%w: no IRAP slice and no complete VPS/SPS/PPS set", ErrMissingParameterSet)
		}
		return nil, fmt.Errorf("%w: no H.265 IRAP slice found", ErrNotKeyframe)
	}

	var dec hevc.Decoder
	dec.FrameSizeLimit(opt.maxPixels)
	var pics []*hevc.Picture
	release := func() {
		for _, p := range pics {
			p.Release()
		}
	}

	for _, n := range nals {
		out, err := dec.DecodeNAL(n.unit)
		pics = append(pics, out...)
		if err != nil {
			release()
			return nil, fmt.Errorf("NAL #%d (type %d): %w", n.index, n.typ, mapH265Error(err))
		}
	}
	pics = append(pics, dec.Flush()...)

	if len(pics) == 0 {
		release()
		return nil, fmt.Errorf("%w: H.265 decoder produced no picture", ErrInvalidStream)
	}
	if len(pics) > 1 {
		release()
		return nil, fmt.Errorf("%w: H.265 decoder produced %d pictures", ErrMultiplePictures, len(pics))
	}
	p := pics[0]
	defer p.Release()
	if p.Corrupt {
		return nil, fmt.Errorf("%w: H.265 picture is incomplete or failed to decode", ErrInvalidStream)
	}
	if p.ChromaFormat != 1 || p.BitDepth != 8 || p.BitDepthC != 8 {
		return nil, fmt.Errorf("%w: H.265 chroma_format=%d bit_depth=%d/%d (only 8-bit 4:2:0 is supported)", ErrUnsupported, p.ChromaFormat, p.BitDepth, p.BitDepthC)
	}
	if p.Width <= 0 || p.Height <= 0 || p.CropW <= 0 || p.CropH <= 0 ||
		p.CropX < 0 || p.CropY < 0 || p.CropX+p.CropW > p.Width || p.CropY+p.CropH > p.Height {
		return nil, fmt.Errorf("%w: invalid H.265 picture/crop geometry", ErrInvalidStream)
	}
	if len(p.Y16) != 0 || len(p.Cb16) != 0 || len(p.Cr16) != 0 {
		return nil, fmt.Errorf("%w: 16-bit H.265 planes", ErrUnsupported)
	}

	// Visible region and its co-sited chroma region.
	cx := p.CropX * p.WidthC / p.Width
	cy := p.CropY * p.HeightC / p.Height
	cw := p.CropW * p.WidthC / p.Width
	ch := p.CropH * p.HeightC / p.Height
	if cw <= 0 || ch <= 0 || p.StrideY < p.Width || p.StrideC < p.WidthC {
		return nil, fmt.Errorf("%w: invalid H.265 plane geometry", ErrInvalidStream)
	}

	y := make([]byte, p.CropW*p.CropH)
	for row := 0; row < p.CropH; row++ {
		src := (p.CropY+row)*p.StrideY + p.CropX
		if src < 0 || src+p.CropW > len(p.Y) {
			return nil, fmt.Errorf("%w: H.265 luma plane is truncated", ErrInvalidStream)
		}
		copy(y[row*p.CropW:], p.Y[src:src+p.CropW])
	}
	cb := make([]byte, cw*ch)
	cr := make([]byte, cw*ch)
	for row := 0; row < ch; row++ {
		src := (cy+row)*p.StrideC + cx
		if src < 0 || src+cw > len(p.Cb) || src+cw > len(p.Cr) {
			return nil, fmt.Errorf("%w: H.265 chroma plane is truncated", ErrInvalidStream)
		}
		copy(cb[row*cw:], p.Cb[src:src+cw])
		copy(cr[row*cw:], p.Cr[src:src+cw])
	}

	return &decodedFrame{
		y:  y,
		cb: cb,
		cr: cr,
		info: yuv.Info{
			Width:     p.CropW,
			Height:    p.CropH,
			Matrix:    yuv.Matrix(p.ColorMatrix),
			FullRange: p.FullRange,
		},
	}, nil
}

func mapH265Error(err error) error {
	switch {
	case errors.Is(err, hevc.ErrNotKeyframe):
		return fmt.Errorf("%w: %v", ErrNotKeyframe, err)
	case errors.Is(err, hevc.ErrMissingVPS):
		return fmt.Errorf("%w: %v", ErrMissingParameterSet, err)
	case errors.Is(err, hevc.ErrTooLarge):
		return fmt.Errorf("%w: %v", ErrFrameTooLarge, err)
	case errors.Is(err, hevc.ErrUnsupported):
		return fmt.Errorf("%w: %v", ErrUnsupported, err)
	case errors.Is(err, hevc.ErrInvalid):
		return fmt.Errorf("%w: %v", ErrInvalidStream, err)
	default:
		return fmt.Errorf("%w: %v", ErrInvalidStream, err)
	}
}
