// Package yuv converts 8-bit planar YUV 4:2:0 pictures into RGBA images.
package yuv

import "image"

// Matrix identifies the YCbCr conversion matrix from the stream's VUI.
type Matrix uint16

const (
	// MatrixUnspecified lets the converter pick BT.601 or BT.709 from height.
	MatrixUnspecified Matrix = 0
	MatrixBT709       Matrix = 1
	MatrixBT601       Matrix = 5 // BT.470BG / SMPTE 170M share the 601 coefficients for 8-bit
	MatrixBT601Alt    Matrix = 6
	MatrixBT2020      Matrix = 9
)

// Info carries the display-independent metadata needed for conversion.
type Info struct {
	Width, Height int
	Matrix        Matrix
	FullRange     bool
}

type coefficients struct {
	rCr int64 // 2*(1-Kr)
	gCb int64 // -2*(1-Kb)*Kb/(1-Kr-Kb)
	gCr int64 // -2*(1-Kr)*Kr/(1-Kr-Kb)
	bCb int64 // 2*(1-Kb)
}

const fracBits = 16

func fixed(v float64) int64 {
	if v >= 0 {
		return int64(v*(1<<fracBits) + 0.5)
	}
	return -int64(-v*(1<<fracBits) + 0.5)
}

var (
	coefBT601 = coefficients{
		rCr: fixed(1.402), gCb: fixed(-0.344136), gCr: fixed(-0.714136), bCb: fixed(1.772),
	}
	coefBT709 = coefficients{
		rCr: fixed(1.5748), gCb: fixed(-0.187324), gCr: fixed(-0.468124), bCb: fixed(1.8556),
	}
	coefBT2020 = coefficients{
		rCr: fixed(1.4746), gCb: fixed(-0.164553), gCr: fixed(-0.571353), bCb: fixed(1.8814),
	}
)

func pickCoefficients(info Info) coefficients {
	switch info.Matrix {
	case MatrixBT709:
		return coefBT709
	case MatrixBT601, MatrixBT601Alt:
		return coefBT601
	case MatrixBT2020:
		return coefBT2020
	}
	// Unspecified: the usual convention is 601 for SD and 709 for HD.
	if info.Height >= 720 {
		return coefBT709
	}
	return coefBT601
}

type tap struct {
	i0, i1 int
	w      int32 // weight of i1, 0..16
}

// makeTaps maps each output coordinate to two source coordinates using
// 4x4 fixed-point bilinear weights with centred sample positions and edge
// clamping. Output coordinate x maps to source position (2*x-1)/4, i.e. the
// chroma sample is centred inside its 2x2 luma footprint.
func makeTaps(dst, src int) []tap {
	t := make([]tap, dst)
	for x := 0; x < dst; x++ {
		pos := 2*x - 1
		i0 := floorDiv(pos, 4)
		frac := pos - 4*i0 // 0..3
		i1 := i0 + 1
		if i0 < 0 {
			i0 = 0
		}
		if i1 < 0 {
			i1 = 0
		}
		if i0 >= src {
			i0 = src - 1
		}
		if i1 >= src {
			i1 = src - 1
		}
		t[x] = tap{i0: i0, i1: i1, w: int32(frac * 4)}
	}
	return t
}

func floorDiv(a, b int) int {
	q := a / b
	if a%b != 0 && (a < 0) != (b < 0) {
		q--
	}
	return q
}

func clamp8(v int64) uint8 {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return uint8(v)
}

// ToRGBA converts cropped 8-bit YUV 4:2:0 planes to an opaque *image.RGBA.
// y has dimensions info.Width x info.Height; cb and cr have dimensions
// cw x ch, where cw=(W+1)/2 and ch=(H+1)/2. The planes must be tightly packed.
func ToRGBA(y, cb, cr []byte, info Info) *image.RGBA {
	w, h := info.Width, info.Height
	cw, ch := (w+1)/2, (h+1)/2
	if w <= 0 || h <= 0 || len(y) < w*h || len(cb) < cw*ch || len(cr) < cw*ch {
		return image.NewRGBA(image.Rect(0, 0, 0, 0))
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	coef := pickCoefficients(info)
	xt := makeTaps(w, cw)
	yt := makeTaps(h, ch)

	// Luma is converted once into 16.16 fixed point. The products need 64 bits:
	// a full-scale coefficient times a shifted 8-bit sample is well above 2^31.
	var yLUT [256]int64
	for i := 0; i < 256; i++ {
		if info.FullRange {
			yLUT[i] = int64(i) << fracBits
		} else {
			yLUT[i] = int64(i-16) * (255 << fracBits) / 219
		}
	}

	scaleChroma := func(v int32) int64 {
		if info.FullRange {
			return int64(v) << fracBits
		}
		return int64(v) * (255 << fracBits) / 224
	}

	for row := 0; row < h; row++ {
		ty := yt[row]
		rowY := y[row*w : row*w+w]
		cb0 := cb[ty.i0*cw : ty.i0*cw+cw]
		cb1 := cb[ty.i1*cw : ty.i1*cw+cw]
		cr0 := cr[ty.i0*cw : ty.i0*cw+cw]
		cr1 := cr[ty.i1*cw : ty.i1*cw+cw]
		wy := ty.w
		dst := img.Pix[row*img.Stride:]

		for x := 0; x < w; x++ {
			tx := xt[x]
			wx := tx.w
			// Bilinear interpolation with 0..16 weights (total weight 256).
			cbi := (int32(cb0[tx.i0])*(16-wx)+int32(cb0[tx.i1])*wx)*(16-wy) +
				(int32(cb1[tx.i0])*(16-wx)+int32(cb1[tx.i1])*wx)*wy
			cri := (int32(cr0[tx.i0])*(16-wx)+int32(cr0[tx.i1])*wx)*(16-wy) +
				(int32(cr1[tx.i0])*(16-wx)+int32(cr1[tx.i1])*wx)*wy
			// Rounded division by 256, then centre around 128 and scale.
			cbv := scaleChroma(((cbi + 128) >> 8) - 128)
			crv := scaleChroma(((cri + 128) >> 8) - 128)
			yv := yLUT[rowY[x]]

			// yv/cbv/crv carry 16 fractional bits (pixel * 2^16) and each
			// coefficient also carries 16 fractional bits, so products are in
			// pixel * 2^32 units and the final shift is 32 bits.
			const half = int64(1) << (2*fracBits - 1)
			const shift = 2 * fracBits
			r := ((yv << fracBits) + coef.rCr*crv + half) >> shift
			g := ((yv << fracBits) + coef.gCb*cbv + coef.gCr*crv + half) >> shift
			b := ((yv << fracBits) + coef.bCb*cbv + half) >> shift

			o := x * 4
			dst[o] = clamp8(r)
			dst[o+1] = clamp8(g)
			dst[o+2] = clamp8(b)
			dst[o+3] = 0xff
		}
	}
	return img
}
