package h264

import "fmt"

// applyQPDelta applies a macroblock mb_qp_delta to the current luma QP.
// ISO/IEC 14496-10 restricts mb_qp_delta to -26..25; rejecting values outside
// that range keeps malformed streams from producing a negative QP and an
// out-of-range dequantisation table lookup.
func applyQPDelta(qp, delta int) (int, error) {
	if delta < -26 || delta > 25 {
		return 0, fmt.Errorf("h264: mb_qp_delta %d out of range", delta)
	}
	return (qp + delta + 52) % 52, nil
}
