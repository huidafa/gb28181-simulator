package h264

import (
	"errors"

	"gb28181-camera-simulator/pkg/keyframe2img/internal/h264/bitstream"
)

// PPS is the Picture Parameter Set (ISO/IEC 14496-10), the fields
// needed to parse the slice header and for subsequent decoding.
type PPS struct {
	ID                uint32
	SPSID             uint32
	EntropyCodingMode bool // false = CAVLC (Baseline), true = CABAC (Main/High)

	BottomFieldPicOrderPresent bool // bottom_field_pic_order_in_frame_present_flag
	NumSliceGroupsMinus1       uint32

	NumRefIdxL0DefaultMinus1 uint32
	NumRefIdxL1DefaultMinus1 uint32

	WeightedPred      bool   // weighted_pred_flag (P/SP)
	WeightedBipredIdc uint32 // weighted_bipred_idc (B)

	PicInitQPMinus26    int32 // base frame QP: SliceQP = 26 + this + slice_qp_delta
	ChromaQPIndexOffset int32

	DeblockingFilterControlPresent bool
	ConstrainedIntraPred           bool
	RedundantPicCntPresent         bool

	Transform8x8Mode          bool         // transform_8x8_mode_flag (High profile)
	PicScalingMatrixPresent   bool         // pic_scaling_matrix_present_flag
	ScalingListsPresent       bool         // pic_scaling_matrix_present_flag
	PicScaling4x4             [6][16]uint8 // raster order lists parsed from PPS
	PicScaling8x8             [2][64]uint8
	picScaling4Present        uint8 // bit i set when pic_scaling_list_present_flag[i]=1
	picScaling8Present        uint8
	SecondChromaQPIndexOffset int32
}

// ErrFMO indicates that slice group partitioning (FMO) is present. It is
// exceedingly rare in practice; full parsing of the group map is not yet
// implemented.
var ErrFMO = errors.New("h264: slice groups (FMO) not supported")

// ParsePPS parses a PPS RBSP. On FMO (num_slice_groups_minus1 > 0) it
// returns ErrFMO 鈥?we don't parse the group map yet.
func ParsePPS(rbsp []byte) (*PPS, error) {
	r := bitstream.NewReader(rbsp)
	p := &PPS{}
	p.ID = r.UE()
	p.SPSID = r.UE()
	p.EntropyCodingMode = r.Flag()
	p.BottomFieldPicOrderPresent = r.Flag()
	p.NumSliceGroupsMinus1 = r.UE()
	if p.NumSliceGroupsMinus1 > 0 {
		return nil, ErrFMO
	}
	p.NumRefIdxL0DefaultMinus1 = r.UE()
	p.NumRefIdxL1DefaultMinus1 = r.UE()
	p.WeightedPred = r.Flag()
	p.WeightedBipredIdc = r.U(2)
	p.PicInitQPMinus26 = r.SE()
	r.SE() // pic_init_qs_minus26
	p.ChromaQPIndexOffset = r.SE()
	p.DeblockingFilterControlPresent = r.Flag()
	p.ConstrainedIntraPred = r.Flag()
	p.RedundantPicCntPresent = r.Flag()
	p.SecondChromaQPIndexOffset = p.ChromaQPIndexOffset

	// Optional High-profile extension.
	if r.MoreRBSPData() {
		p.Transform8x8Mode = r.Flag()
		p.PicScalingMatrixPresent = r.Flag()
		if p.PicScalingMatrixPresent {
			p.ScalingListsPresent = true
			n := 6
			if p.Transform8x8Mode {
				n = 8 // chroma_format_idc == 1 (4:2:0)
			}
			for i := 0; i < n; i++ {
				present := r.Flag() // pic_scaling_list_present_flag[i]
				switch {
				case i < 6:
					if present {
						p.picScaling4Present |= 1 << uint(i)
						jvt := defaultScaling4[0][:]
						if i >= 3 {
							jvt = defaultScaling4[1][:]
						}
						list := parseScalingList(r, 16, jvt)
						copy(p.PicScaling4x4[i][:], list[:16])
					}
				default:
					if present {
						idx := i - 6
						p.picScaling8Present |= 1 << uint(idx)
						jvt := defaultScaling8[idx][:]
						list := parseScalingList(r, 64, jvt)
						copy(p.PicScaling8x8[idx][:], list[:64])
					}
				}
			}
		}
		p.SecondChromaQPIndexOffset = r.SE()
	}
	if err := r.Err(); err != nil {
		return nil, err
	}
	return p, nil
}
