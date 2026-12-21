// Package keyframe2img converts a single H.264 or H.265 keyframe access unit
// in Annex-B format into an opaque RGBA image.
//
// Only intra keyframes are supported. The parameter sets required by the
// keyframe must precede its first slice:
//
//   - H.264: SPS, PPS, then IDR slices of one picture.
//   - H.265: VPS, SPS, PPS, then IRAP (BLA/IDR/CRA) I slices of one picture.
//
// The implementation is pure Go, uses no cgo, and performs no inter-frame
// prediction or reference-picture management.
package keyframe2img

import (
	"fmt"
	"image"
)

// Codec identifies a video coding format.
type Codec int

const (
	CodecUnknown Codec = iota
	CodecH264
	CodecH265
)

func (c Codec) String() string {
	switch c {
	case CodecH264:
		return "H.264"
	case CodecH265:
		return "H.265"
	default:
		return "unknown"
	}
}

// DefaultMaxPixels bounds the coded luma sample count when no WithMaxPixels
// option is supplied (64 megapixels, comfortably above 8K UHD at ~33 MP).
const DefaultMaxPixels = 64 << 20

type decodeOptions struct {
	maxPixels int
}

// Option configures Decode, DecodeH264 and DecodeH265.
type Option func(*decodeOptions)

// WithMaxPixels sets the maximum accepted coded luma sample count before
// conformance cropping: macroblock-aligned width*height for H.264 and
// SPS pic_width_in_luma_samples*pic_height_in_luma_samples for H.265.
// A value <= 0 restores DefaultMaxPixels.
func WithMaxPixels(n int) Option {
	return func(o *decodeOptions) {
		if n <= 0 {
			n = DefaultMaxPixels
		}
		o.maxPixels = n
	}
}

func applyOptions(opts []Option) decodeOptions {
	o := decodeOptions{maxPixels: DefaultMaxPixels}
	for _, fn := range opts {
		if fn != nil {
			fn(&o)
		}
	}
	return o
}

// Decode converts one keyframe access unit to an opaque *image.RGBA. The
// codec is detected from the parameter-set NAL units; when the format cannot
// be determined unambiguously, call DecodeH264 or DecodeH265 explicitly.
func Decode(data []byte, opts ...Option) (*image.RGBA, error) {
	codec, err := detectCodec(data)
	if err != nil {
		return nil, err
	}
	switch codec {
	case CodecH264:
		return DecodeH264(data, opts...)
	case CodecH265:
		return DecodeH265(data, opts...)
	default:
		return nil, fmt.Errorf("%w: could not determine codec", ErrInvalidStream)
	}
}

// DecodeH264 converts one H.264 keyframe access unit (SPS, PPS, IDR) to an
// opaque *image.RGBA.
func DecodeH264(data []byte, opts ...Option) (*image.RGBA, error) {
	f, err := decodeH264Frame(data, applyOptions(opts))
	if err != nil {
		return nil, err
	}
	return f.rgba(), nil
}

// DecodeH265 converts one H.265 keyframe access unit (VPS, SPS, PPS and one
// IRAP picture) to an opaque *image.RGBA.
func DecodeH265(data []byte, opts ...Option) (*image.RGBA, error) {
	f, err := decodeH265Frame(data, applyOptions(opts))
	if err != nil {
		return nil, err
	}
	return f.rgba(), nil
}

// detectCodec inspects the NAL units before the first slice. H.264 parameter
// sets (SPS=7, PPS=8) and H.265 parameter sets (VPS=32, SPS=33, PPS=34) have
// disjoint two-byte header interpretations, so a valid keyframe access unit
// yields exactly one candidate.
func detectCodec(data []byte) (Codec, error) {
	nals, err := splitAnnexB(data)
	if err != nil {
		return CodecUnknown, err
	}
	h264PS, h265PS := false, false
	for _, nal := range nals {
		b0 := nal[0]
		if b0&0x80 != 0 {
			return CodecUnknown, fmt.Errorf("%w: forbidden_zero_bit is set", ErrInvalidStream)
		}
		// H.264: nal_ref_idc | nal_unit_type(5). Parameter sets are 7 and 8.
		t264 := b0 & 0x1f
		if t264 == 7 || t264 == 8 {
			h264PS = true
		}
		// H.265: forbidden(1) | nal_unit_type(6) | layer_id(6) | tid_plus1(3).
		// Base-layer parameter sets must have layer_id=0 and a non-zero
		// nuh_temporal_id_plus1. Requiring layer_id=0 also prevents an H.264
		// IDR slice (e.g. 0x45) from being mistaken for an H.265 PPS.
		if len(nal) >= 2 {
			t265 := (b0 >> 1) & 0x3f
			layerID := (b0&0x01)<<5 | nal[1]>>3
			tidPlus1 := nal[1] & 0x07
			if layerID == 0 && tidPlus1 != 0 && t265 >= 32 && t265 <= 34 {
				h265PS = true
			}
		}
		// In an H.265 base-layer stream the SPS/PPS headers look like H.264
		// VCL or data-partition NAL types. Stop before those can masquerade
		// as H.264 PPS/IDR units; parameter sets always precede the first
		// H.264 VCL NAL in a valid keyframe access unit.
		if t264 >= 1 && t264 <= 5 {
			break
		}
	}
	switch {
	case h264PS && !h265PS:
		return CodecH264, nil
	case h265PS && !h264PS:
		return CodecH265, nil
	case h264PS && h265PS:
		return CodecUnknown, fmt.Errorf("%w: stream contains both H.264 and H.265 parameter sets", ErrInvalidStream)
	default:
		return CodecUnknown, fmt.Errorf("%w: no H.264 SPS/PPS or H.265 VPS/SPS/PPS found; cannot determine codec", ErrInvalidStream)
	}
}
