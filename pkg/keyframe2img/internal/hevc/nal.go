package hevc

import "bytes"

// NALType is the nal_unit_type field of a NAL unit header.
type NALType uint8

// NAL unit types used by the decoder (ITU-T H.265 Table 7-1).
const (
	NALRadlN NALType = 6
	NALRadlR NALType = 7
	NALRaslN NALType = 8
	NALRaslR NALType = 9

	NALBlaWLP   NALType = 16
	NALBlaNLP   NALType = 18
	NALIdrWRadl NALType = 19
	NALIdrNLP   NALType = 20
	NALCra      NALType = 21

	NALVPS NALType = 32
	NALSPS NALType = 33
	NALPPS NALType = 34
	NALEOS NALType = 36
	NALEOB NALType = 37
)

// IsVCL reports whether the unit carries a coded slice segment.
func (t NALType) IsVCL() bool {
	return t < 32
}

// IsIDR reports whether the unit starts an instantaneous decoding refresh picture.
func (t NALType) IsIDR() bool {
	return t == NALIdrWRadl || t == NALIdrNLP
}

// IsIRAP reports whether the unit starts an intra random access point picture.
func (t NALType) IsIRAP() bool {
	return t >= NALBlaWLP && t <= NALCra
}

// NALUnit is one parsed NAL unit.
type NALUnit struct {
	Type       NALType
	LayerID    uint8
	TemporalID uint8
	RBSP       []byte

	EPB []uint32

	// Raw is the unit as it was in the stream, with its header.
	Raw []byte

	// Tag is the caller's own label, carried from the first slice of a
	// picture to Picture.Tag through any reordering.
	Tag uint64
}

// ParseNAL parses a single NAL unit with a two-byte header and no framing.
func ParseNAL(data []byte) (NALUnit, bool) {
	nal, ok := parseHeader(data)
	if !ok {
		return NALUnit{}, false
	}

	nal.RBSP, nal.EPB = unescape(data[2:])
	nal.Raw = data

	return nal, true
}

func parseHeader(data []byte) (NALUnit, bool) {
	if len(data) < 2 {
		return NALUnit{}, false
	}

	b0, b1 := data[0], data[1]
	if b0&0x80 != 0 {
		return NALUnit{}, false
	}

	tidPlus1 := b1 & 0x07
	if tidPlus1 == 0 {
		return NALUnit{}, false
	}

	return NALUnit{
		Type:       NALType(b0 >> 1 & 0x3f),
		LayerID:    b0&0x01<<5 | b1>>3,
		TemporalID: tidPlus1 - 1,
	}, true
}

func unescape(data []byte) ([]byte, []uint32) {
	if !bytes.Contains(data, []byte{0, 0, 3}) {
		return data, nil
	}

	return unescapeTo(make([]byte, 0, len(data)), nil, data)
}

func unescapeTo(rbsp []byte, epb []uint32, data []byte) ([]byte, []uint32) {
	rbsp, epb = rbsp[:0], epb[:0]

	for i := 0; i < len(data); {
		if i+2 < len(data) && data[i] == 0 && data[i+1] == 0 && data[i+2] == 3 {
			rbsp = append(rbsp, 0, 0)
			epb = append(epb, uint32(i+2))
			i += 3

			continue
		}

		rbsp = append(rbsp, data[i])
		i++
	}

	return rbsp, epb
}

// RBSPOffset converts a payload-relative byte position, as entry point offsets
// count them, into an index into RBSP.
func (n NALUnit) RBSPOffset(off int) int {
	rbsp := off

	for _, p := range n.EPB {
		if int(p) >= off {
			break
		}

		rbsp--
	}

	return rbsp
}

// NALOffset is the inverse of RBSPOffset.
func (n NALUnit) NALOffset(off int) int {
	for _, p := range n.EPB {
		if int(p) <= off {
			off++

			continue
		}

		break
	}

	return off
}
