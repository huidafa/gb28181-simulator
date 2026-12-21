// Package thumbnail 提供从 rtpdump 抓包中提取关键帧并生成 JPEG 缩略图的能力。
// 解码部分使用纯 Go 的 keyframe2img 包，不依赖 cgo 或外部工具。
package thumbnail

import (
	"bytes"
	"fmt"
	"image"
	"image/jpeg"
	"math"

	"gb28181-camera-simulator/pkg/keyframe2img"
)

const (
	DefaultMaxWidth    = 320
	DefaultMaxHeight   = 180
	DefaultJPEGQuality = 82
	// 限制单帧解码像素数，避免异常大分辨率码流占用过多内存（40MP 可覆盖 8K UHD）。
	maxDecodePixels = 40 << 20
)

// ExtractKeyframe 从 rtpdump 文件中提取首个 H.264/H.265 关键帧访问单元（Annex-B 格式）。
func ExtractKeyframe(filePath string) (codec string, annexB []byte, err error) {
	return extractKeyframeFromRTPDump(filePath)
}

// DecodeKeyframeToJPEG 将 Annex-B 关键帧二进制解码、按比例缩放并编码为 JPEG 数据。
// maxWidth/maxHeight 小于等于 0 时使用默认缩略图尺寸；quality 需在 1-100 之间。
func DecodeKeyframeToJPEG(annexB []byte, maxWidth, maxHeight, quality int) ([]byte, error) {
	if len(annexB) == 0 {
		return nil, fmt.Errorf("关键帧数据为空")
	}
	if maxWidth <= 0 {
		maxWidth = DefaultMaxWidth
	}
	if maxHeight <= 0 {
		maxHeight = DefaultMaxHeight
	}
	if quality < 1 || quality > 100 {
		quality = DefaultJPEGQuality
	}

	img, err := keyframe2img.Decode(annexB, keyframe2img.WithMaxPixels(maxDecodePixels))
	if err != nil {
		return nil, fmt.Errorf("关键帧解码失败: %w", err)
	}

	out := image.Image(img)
	if img.Bounds().Dx() > maxWidth || img.Bounds().Dy() > maxHeight {
		out = resizeToFit(img, maxWidth, maxHeight)
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, out, &jpeg.Options{Quality: quality}); err != nil {
		return nil, fmt.Errorf("JPEG 编码失败: %w", err)
	}
	return buf.Bytes(), nil
}

// GenerateFromRTPDump 从 rtpdump 文件生成 JPEG 缩略图。
// 文件包含多个 GOP 时，若首个关键帧因丢包/损坏解码失败，会继续尝试后续关键帧。
func GenerateFromRTPDump(filePath string, maxWidth, maxHeight, quality int) ([]byte, error) {
	var jpg []byte
	var firstErr error
	visited, err := visitKeyframesInFile(filePath, func(codec string, annexB []byte) bool {
		out, decodeErr := DecodeKeyframeToJPEG(annexB, maxWidth, maxHeight, quality)
		if decodeErr == nil {
			jpg = out
			return true
		}
		if firstErr == nil {
			firstErr = decodeErr
		}
		return false
	})
	if jpg != nil {
		return jpg, nil
	}
	if err != nil {
		return nil, err
	}
	if visited && firstErr != nil {
		return nil, firstErr
	}
	return nil, fmt.Errorf("未在文件开头找到可解码的关键帧")
}

// resizeToFit 使用双线性插值将图片按比例缩小到不超过 maxWidth x maxHeight。
func resizeToFit(src *image.RGBA, maxWidth, maxHeight int) *image.RGBA {
	bounds := src.Bounds()
	sw, sh := bounds.Dx(), bounds.Dy()
	if sw <= 0 || sh <= 0 {
		return src
	}
	scale := math.Min(float64(maxWidth)/float64(sw), float64(maxHeight)/float64(sh))
	dw := int(math.Round(float64(sw) * scale))
	dh := int(math.Round(float64(sh) * scale))
	if dw < 1 {
		dw = 1
	}
	if dh < 1 {
		dh = 1
	}

	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	scaleX := float64(sw) / float64(dw)
	scaleY := float64(sh) / float64(dh)
	for y := 0; y < dh; y++ {
		fy := (float64(y)+0.5)*scaleY - 0.5
		if fy < 0 {
			fy = 0
		}
		if fy > float64(sh-1) {
			fy = float64(sh - 1)
		}
		y0 := int(fy)
		y1 := y0 + 1
		if y1 >= sh {
			y1 = sh - 1
		}
		wy := fy - float64(y0)

		for x := 0; x < dw; x++ {
			fx := (float64(x)+0.5)*scaleX - 0.5
			if fx < 0 {
				fx = 0
			}
			if fx > float64(sw-1) {
				fx = float64(sw - 1)
			}
			x0 := int(fx)
			x1 := x0 + 1
			if x1 >= sw {
				x1 = sw - 1
			}
			wx := fx - float64(x0)

			o00 := src.PixOffset(bounds.Min.X+x0, bounds.Min.Y+y0)
			o10 := src.PixOffset(bounds.Min.X+x1, bounds.Min.Y+y0)
			o01 := src.PixOffset(bounds.Min.X+x0, bounds.Min.Y+y1)
			o11 := src.PixOffset(bounds.Min.X+x1, bounds.Min.Y+y1)
			do := dst.PixOffset(x, y)
			for c := 0; c < 4; c++ {
				top := float64(src.Pix[o00+c])*(1-wx) + float64(src.Pix[o10+c])*wx
				bottom := float64(src.Pix[o01+c])*(1-wx) + float64(src.Pix[o11+c])*wx
				val := top*(1-wy) + bottom*wy
				dst.Pix[do+c] = uint8(math.Round(val))
			}
		}
	}
	return dst
}
