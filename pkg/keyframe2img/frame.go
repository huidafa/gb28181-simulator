package keyframe2img

import (
	"image"

	"gb28181-camera-simulator/pkg/keyframe2img/internal/yuv"
)

// decodedFrame is the internal, tightly packed 8-bit YUV 4:2:0 result of
// decoding one keyframe. Keeping it separate from RGBA lets tests verify the
// reconstruction against reference YUV planes before colour conversion.
type decodedFrame struct {
	y, cb, cr []byte
	info      yuv.Info
}

func (f *decodedFrame) rgba() *image.RGBA {
	return yuv.ToRGBA(f.y, f.cb, f.cr, f.info)
}
