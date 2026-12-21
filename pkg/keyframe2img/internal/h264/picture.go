package h264

import (
	"errors"
	"fmt"

	"gb28181-camera-simulator/pkg/keyframe2img/internal/h264/bitstream"
	"gb28181-camera-simulator/pkg/keyframe2img/internal/h264/nal"
)

// PictureDecoder decodes all slices of one intra-coded picture while keeping
// macroblock neighbour state and deblocking state shared across slices.
// Deblocking runs once, after every slice covering the picture has been
// submitted and Finish is called.
type PictureDecoder struct {
	sps    *SPS
	pps    *PPS
	frame  *Frame
	sd     *sliceDecoder
	first  *SliceHeader
	total  int
	slices int
}

// NewPictureDecoder prepares a decoder for one picture using the active SPS
// and PPS. The caller must submit every slice of the picture in decoding order
// and then call Finish.
func NewPictureDecoder(sps *SPS, pps *PPS) *PictureDecoder {
	return &PictureDecoder{
		sps:   sps,
		pps:   pps,
		frame: NewFrame(sps),
		total: int(sps.WidthMbs) * int(sps.HeightMapUnits),
	}
}

// DecodeSlice parses and decodes one I-slice of the picture.
func (pd *PictureDecoder) DecodeSlice(rbsp []byte, nalType nal.Type, refIDC uint8) (*SliceHeader, error) {
	r := bitstream.NewReader(rbsp)
	h, err := readSliceHeader(r, nalType, refIDC, pd.sps, pd.pps)
	if err != nil {
		return nil, err
	}
	if err := r.Err(); err != nil {
		return h, err
	}
	if h.Type.Base() != SliceI {
		return h, ErrInterSlice
	}
	if h.FieldPic {
		return h, ErrNotImplemented
	}
	if h.DisableDeblock > 2 {
		return h, fmt.Errorf("h264: invalid disable_deblocking_filter_idc %d", h.DisableDeblock)
	}
	if h.SliceQP < 0 || h.SliceQP > 51 {
		return h, fmt.Errorf("h264: slice QP %d out of range", h.SliceQP)
	}

	if pd.sd == nil {
		if h.FirstMB != 0 {
			return h, errors.New("h264: first slice of a picture must start at macroblock 0")
		}
		pd.sd = newSliceDecoder(r, h, pd.sps, pd.pps, pd.frame)
		first := *h
		pd.first = &first
	} else {
		if h.FirstMB != uint32(pd.sd.nextMB) {
			return h, fmt.Errorf("h264: slice starts at macroblock %d, expected %d", h.FirstMB, pd.sd.nextMB)
		}
		if h.FrameNum != pd.first.FrameNum || h.IDRPicID != pd.first.IDRPicID ||
			h.POCLsb != pd.first.POCLsb || h.FieldPic != pd.first.FieldPic ||
			h.BottomField != pd.first.BottomField {
			return h, errors.New("h264: slice header does not belong to the current picture")
		}
		sd := pd.sd
		sd.r = r
		sd.h = h
		sd.qp = int(h.SliceQP)
		// CABAC contexts are re-initialised for every slice.
		sd.cb = nil
		sd.lastQpDeltaNonZero = false
		// Luma intra prediction may not use samples from another slice
		// (6.4.7): forget reconstruction marks so blocks of earlier slices
		// look unavailable. Pixel data itself stays in the frame buffer for
		// deblocking, which is allowed to cross slice boundaries.
		clear(sd.recon4)
	}
	pd.sd.sliceID = pd.slices
	if err := pd.sd.run(); err != nil {
		return h, err
	}
	pd.slices++
	return h, nil
}

// Finish verifies that the slices covered every macroblock and applies
// in-loop deblocking to the complete picture.
func (pd *PictureDecoder) Finish() (*Frame, error) {
	if pd.sd == nil || pd.slices == 0 {
		return nil, errors.New("h264: no slices decoded")
	}
	if pd.sd.nextMB != pd.total {
		return nil, fmt.Errorf("h264: slices cover %d of %d macroblocks", pd.sd.nextMB, pd.total)
	}
	pd.sd.deblock()
	return pd.frame, nil
}
