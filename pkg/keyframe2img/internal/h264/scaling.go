package h264

import "gb28181-camera-simulator/pkg/keyframe2img/internal/h264/bitstream"

// Default scaling matrices from H.264 Table 7-3, stored in raster scan order
// (row-major within each 4x4/8x8 block).
var (
	defaultScaling4 = [2][16]uint8{
		{6, 13, 20, 28, 13, 20, 28, 32, 20, 28, 32, 37, 28, 32, 37, 42},
		{10, 14, 20, 24, 14, 20, 24, 27, 20, 24, 27, 30, 24, 27, 30, 34},
	}
	defaultScaling8 = [2][64]uint8{
		{
			6, 10, 13, 16, 18, 23, 25, 27,
			10, 11, 16, 18, 23, 25, 27, 29,
			13, 16, 18, 23, 25, 27, 29, 31,
			16, 18, 23, 25, 27, 29, 31, 33,
			18, 23, 25, 27, 29, 31, 33, 36,
			23, 25, 27, 29, 31, 33, 36, 38,
			25, 27, 29, 31, 33, 36, 38, 40,
			27, 29, 31, 33, 36, 38, 40, 42,
		},
		{
			9, 13, 15, 17, 19, 21, 22, 24,
			13, 13, 17, 19, 21, 22, 24, 25,
			15, 17, 19, 21, 22, 24, 25, 27,
			17, 19, 21, 22, 24, 25, 27, 28,
			19, 21, 22, 24, 25, 27, 28, 30,
			21, 22, 24, 25, 27, 28, 30, 32,
			22, 24, 25, 27, 28, 30, 32, 33,
			24, 25, 27, 28, 30, 32, 33, 35,
		},
	}
)

// parseScalingList reads scaling_list(size) from the bitstream and returns
// the values in raster scan order. jvtDefault is used when the bitstream
// signals useDefaultScalingMatrixFlag (delta at position 0 makes nextScale=0).
func parseScalingList(r *bitstream.Reader, size int, jvtDefault []uint8) [64]uint8 {
	var out [64]uint8
	zigzag := zigzag8x8[:]
	if size == 16 {
		zigzag = zigzag4x4[:]
	}
	lastScale, nextScale := 8, 8
	for j := 0; j < size; j++ {
		if nextScale != 0 {
			delta := int(r.SE())
			nextScale = (lastScale + delta + 256) % 256
		}
		if j == 0 && nextScale == 0 {
			copy(out[:size], jvtDefault[:size])
			return out
		}
		if nextScale != 0 {
			lastScale = nextScale
		}
		out[zigzag[j]] = uint8(lastScale)
	}
	return out
}

// resolveScalingLists returns the active 4x4/8x8 scaling matrices (raster
// order) applying SPS and PPS selection rules. When no scaling matrix syntax
// is present in either parameter set, flat matrices of value 16 are returned.
func resolveScalingLists(s *SPS, p *PPS) (s4 [6][16]uint8, s8 [2][64]uint8) {
	var flat4 [16]uint8
	for i := range flat4 {
		flat4[i] = 16
	}
	var flat8 [64]uint8
	for i := range flat8 {
		flat8[i] = 16
	}
	for i := 0; i < 6; i++ {
		s4[i] = flat4
	}
	for i := 0; i < 2; i++ {
		s8[i] = flat8
	}
	if s == nil || p == nil {
		return s4, s8
	}
	if !s.ScalingListsPresent && !p.PicScalingMatrixPresent {
		return s4, s8
	}
	if !p.PicScalingMatrixPresent && s.ScalingListsPresent {
		return s.Scaling4x4, s.Scaling8x8
	}

	// PPS scaling matrix present: absent lists fall back to SPS matrices (or
	// the default JVT matrices when the SPS carries no scaling matrix syntax).
	fb4Y, fb4ChromaInter := defaultScaling4[0], defaultScaling4[1]
	fb8Intra, fb8Inter := defaultScaling8[0], defaultScaling8[1]
	if s.ScalingListsPresent {
		fb4Y = s.Scaling4x4[0]
		fb4ChromaInter = s.Scaling4x4[3]
		fb8Intra = s.Scaling8x8[0]
		fb8Inter = s.Scaling8x8[1]
	}
	if p.picScaling4Present&(1<<0) != 0 {
		s4[0] = p.PicScaling4x4[0]
	} else {
		s4[0] = fb4Y
	}
	if p.picScaling4Present&(1<<1) != 0 {
		s4[1] = p.PicScaling4x4[1]
	} else {
		s4[1] = s4[0]
	}
	if p.picScaling4Present&(1<<2) != 0 {
		s4[2] = p.PicScaling4x4[2]
	} else {
		s4[2] = s4[1]
	}
	if p.picScaling4Present&(1<<3) != 0 {
		s4[3] = p.PicScaling4x4[3]
	} else {
		s4[3] = fb4ChromaInter
	}
	if p.picScaling4Present&(1<<4) != 0 {
		s4[4] = p.PicScaling4x4[4]
	} else {
		s4[4] = s4[3]
	}
	if p.picScaling4Present&(1<<5) != 0 {
		s4[5] = p.PicScaling4x4[5]
	} else {
		s4[5] = s4[4]
	}
	if p.Transform8x8Mode {
		if p.picScaling8Present&(1<<0) != 0 {
			s8[0] = p.PicScaling8x8[0]
		} else {
			s8[0] = fb8Intra
		}
		if p.picScaling8Present&(1<<1) != 0 {
			s8[1] = p.PicScaling8x8[1]
		} else {
			s8[1] = fb8Inter
		}
	}
	return s4, s8
}
