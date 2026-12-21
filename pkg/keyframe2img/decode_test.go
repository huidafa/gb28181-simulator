package keyframe2img

import (
	"os"
	"testing"
)

func TestDecodeBundledKeyframes(t *testing.T) {
	cases := []struct {
		file  string
		codec Codec
		w, h  int
	}{
		{"testdata/h264_baseline.264", CodecH264, 160, 120},
		{"testdata/x264_cqm_jvt.264", CodecH264, 160, 120},
		{"testdata/h265_main.h265", CodecH265, 160, 120},
	}
	for _, tc := range cases {
		data, err := os.ReadFile(tc.file)
		if err != nil {
			t.Fatalf("read %s: %v", tc.file, err)
		}
		img, err := Decode(data)
		if err != nil {
			t.Fatalf("decode %s: %v", tc.file, err)
		}
		if got := img.Bounds(); got.Dx() != tc.w || got.Dy() != tc.h {
			t.Fatalf("%s: size=%dx%d want %dx%d", tc.file, got.Dx(), got.Dy(), tc.w, tc.h)
		}
	}
}

// TestDecodeH264IgnoresUnspecifiedNAL 验证 H.264 未指定 NAL 类型（如 type 30）会被忽略。
func TestDecodeH264IgnoresUnspecifiedNAL(t *testing.T) {
	data, err := os.ReadFile("testdata/h264_baseline.264")
	if err != nil {
		t.Fatal(err)
	}
	withExtra := append(append([]byte{}, data...), 0x00, 0x00, 0x00, 0x01, 0x3e, 0x00, 0x30, 0x00)
	img, err := DecodeH264(withExtra)
	if err != nil {
		t.Fatalf("decode with extra NAL: %v", err)
	}
	if img.Bounds().Dx() != 160 || img.Bounds().Dy() != 120 {
		t.Fatalf("unexpected size %v", img.Bounds())
	}
}

// TestDecodeH265IgnoresUnknownNonVCLNAL 验证未识别的非 VCL NAL（如部分摄像头附加的 type 62）会被忽略。
func TestDecodeH265IgnoresUnknownNonVCLNAL(t *testing.T) {
	data, err := os.ReadFile("testdata/h265_main.h265")
	if err != nil {
		t.Fatal(err)
	}
	withExtra := append(append([]byte{}, data...), 0x00, 0x00, 0x00, 0x01, 0x7c, 0x01, 0x00, 0x3c)
	img, err := DecodeH265(withExtra)
	if err != nil {
		t.Fatalf("decode with extra NAL: %v", err)
	}
	if img.Bounds().Dx() != 160 || img.Bounds().Dy() != 120 {
		t.Fatalf("unexpected size %v", img.Bounds())
	}
}
