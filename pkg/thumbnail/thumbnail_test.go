package thumbnail

import (
	"bytes"
	"encoding/binary"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"

	"gb28181-camera-simulator/pkg/rtpdump"
)

func TestExtractKeyframeSameTimestampMultipleMarkers(t *testing.T) {
	fixture := readKeyframeFixture(t, "h264_baseline.264")
	ps := append([]byte{
		0x00, 0x00, 0x01, 0xBA, 0x44, 0x00, 0x04, 0x00, 0x04, 0x01, 0x01, 0x89, 0xC3, 0xF8,
		0x00, 0x00, 0x01, 0xE0, 0x00, 0x00, 0x80, 0x00, 0x00,
	}, fixture...)
	const chunkSize = 1200
	var records []rtpdump.RTPPacketRecord
	seq := uint16(1)
	chunks := (len(ps) + chunkSize - 1) / chunkSize
	for i := 0; i < chunks; i++ {
		end := (i + 1) * chunkSize
		if end > len(ps) {
			end = len(ps)
		}
		// 同一帧被多个 RTP marker 拆分（中间和末尾都置 marker）。
		rec := makeRTPRecordAt(seq, 0x11223344, 90000, i == 1 || i == chunks-1, ps[i*chunkSize:end])
		records = append(records, rec)
		seq++
	}
	path := filepath.Join(t.TempDir(), "multi_marker.rtp")
	if err := rtpdump.CreateRTPDump(path, records); err != nil {
		t.Fatalf("创建测试 rtpdump 失败: %v", err)
	}
	_, annexB, err := ExtractKeyframe(path)
	if err != nil {
		t.Fatalf("提取关键帧失败: %v", err)
	}
	if !bytes.Equal(annexB, fixture) {
		t.Fatalf("同一时间戳跨多个 marker 时应完整提取: got %d want %d", len(annexB), len(fixture))
	}
}

func TestGenerateSkipsBrokenFirstKeyframe(t *testing.T) {
	fixture := readKeyframeFixture(t, "h264_baseline.264")
	psHeader := []byte{
		0x00, 0x00, 0x01, 0xBA, 0x44, 0x00, 0x04, 0x00, 0x04, 0x01, 0x01, 0x89, 0xC3, 0xF8,
		0x00, 0x00, 0x01, 0xE0, 0x00, 0x00, 0x80, 0x00, 0x00,
	}
	frames := [][]byte{
		append(append([]byte{}, psHeader...), fixture[:len(fixture)/2]...), // 首个关键帧截断损坏
		append(append([]byte{}, psHeader...), fixture...),                  // 后续 GOP 关键帧完整
	}
	var records []rtpdump.RTPPacketRecord
	seq := uint16(1)
	for i, ps := range frames {
		for offset := 0; offset < len(ps); offset += 1200 {
			end := offset + 1200
			if end > len(ps) {
				end = len(ps)
			}
			rec := makeRTPRecordAt(seq, 0x11223344, uint32(90000+i*3600), end == len(ps), ps[offset:end])
			records = append(records, rec)
			seq++
		}
	}
	path := filepath.Join(t.TempDir(), "broken_then_ok.rtp")
	if err := rtpdump.CreateRTPDump(path, records); err != nil {
		t.Fatalf("创建测试 rtpdump 失败: %v", err)
	}
	jpg, err := GenerateFromRTPDump(path, DefaultMaxWidth, DefaultMaxHeight, DefaultJPEGQuality)
	if err != nil {
		t.Fatalf("应跳过损坏的首个关键帧并解码后续关键帧: %v", err)
	}
	if len(jpg) < 2 || jpg[0] != 0xFF || jpg[1] != 0xD8 {
		t.Fatalf("输出不是有效 JPEG 数据")
	}
}

func makeRTPRecordAt(seq uint16, ssrc, ts uint32, marker bool, payload []byte) rtpdump.RTPPacketRecord {
	rec := makeRTPRecord(seq, ssrc, payload)
	binary.BigEndian.PutUint32(rec.Data[4:8], ts)
	if marker {
		rec.Data[1] |= 0x80
	}
	return rec
}

func TestExtractKeyframeMarkerlessAfterManyPFrames(t *testing.T) {
	fixture := readKeyframeFixture(t, "h264_baseline.264")
	psHeader := []byte{
		0x00, 0x00, 0x01, 0xBA, 0x44, 0x00, 0x04, 0x00, 0x04, 0x01, 0x01, 0x89, 0xC3, 0xF8,
		0x00, 0x00, 0x01, 0xE0, 0x00, 0x00, 0x80, 0x00, 0x00,
	}
	var records []rtpdump.RTPPacketRecord
	seq := uint16(1)
	// 前 40 个 PS pack 为无 IDR 的 P 帧，且 RTP marker 全为 0。
	for i := 0; i < 40; i++ {
		ps := append(append([]byte{}, psHeader...), 0x00, 0x00, 0x00, 0x01, 0x41, 0x9A, 0x00)
		rec := makeRTPRecord(seq, 0x11223344, ps)
		rec.Data[1] = 96 // 不清 marker
		records = append(records, rec)
		seq++
	}
	// 关键帧 PS pack 按 RTP 分片发送，同样不带 marker。
	psKey := append(append([]byte{}, psHeader...), fixture...)
	const chunkSize = 1200
	for offset := 0; offset < len(psKey); offset += chunkSize {
		end := offset + chunkSize
		if end > len(psKey) {
			end = len(psKey)
		}
		rec := makeRTPRecord(seq, 0x11223344, psKey[offset:end])
		rec.Data[1] = 96
		records = append(records, rec)
		seq++
	}
	path := filepath.Join(t.TempDir(), "markerless.rtp")
	if err := rtpdump.CreateRTPDump(path, records); err != nil {
		t.Fatalf("创建测试 rtpdump 失败: %v", err)
	}
	codec, annexB, err := ExtractKeyframe(path)
	if err != nil {
		t.Fatalf("提取关键帧失败: %v", err)
	}
	if codec != "h264" {
		t.Fatalf("编码识别错误: got %q want h264", codec)
	}
	if !bytes.Equal(annexB, fixture) {
		t.Fatalf("应只返回关键帧数据: got %d bytes want %d bytes", len(annexB), len(fixture))
	}
}

func readKeyframeFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "keyframe2img", "testdata", name))
	if err != nil {
		t.Fatalf("读取测试关键帧失败: %v", err)
	}
	return data
}

// buildSyntheticRTPDump 将 Annex-B 关键帧封装成 PS/PES + RTP 的 rtpdump 文件。
func buildSyntheticRTPDump(t *testing.T, annexB []byte) string {
	t.Helper()
	// 最小 PS pack 头（仅需以 00 00 01 BA 开头）+ 视频 PES 头（长度 0，无可选头）
	ps := []byte{
		0x00, 0x00, 0x01, 0xBA, 0x44, 0x00, 0x04, 0x00, 0x04, 0x01, 0x01, 0x89, 0xC3, 0xF8,
		0x00, 0x00, 0x01, 0xE0, 0x00, 0x00, 0x80, 0x00, 0x00,
	}
	ps = append(ps, annexB...)

	const chunkSize = 1200
	var records []rtpdump.RTPPacketRecord
	seq := uint16(1)
	for offset := 0; offset < len(ps); offset += chunkSize {
		end := offset + chunkSize
		if end > len(ps) {
			end = len(ps)
		}
		payload := ps[offset:end]
		rtp := make([]byte, 12+len(payload))
		rtp[0] = 0x80
		rtp[1] = 96
		if end == len(ps) {
			rtp[1] |= 0x80 // marker
		}
		binary.BigEndian.PutUint16(rtp[2:4], seq)
		binary.BigEndian.PutUint32(rtp[4:8], 90000)
		binary.BigEndian.PutUint32(rtp[8:12], 0x11223344)
		copy(rtp[12:], payload)
		records = append(records, rtpdump.RTPPacketRecord{PacketUsec: 0, Data: rtp})
		seq++
	}

	path := filepath.Join(t.TempDir(), "keyframe.rtp")
	if err := rtpdump.CreateRTPDump(path, records); err != nil {
		t.Fatalf("创建测试 rtpdump 失败: %v", err)
	}
	return path
}

func TestExtractKeyframeAndDecodeJPEG(t *testing.T) {
	cases := []struct {
		name  string
		file  string
		codec string
	}{
		{"h264", "h264_baseline.264", "h264"},
		{"h265", "h265_main.h265", "h265"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fixture := readKeyframeFixture(t, tc.file)
			path := buildSyntheticRTPDump(t, fixture)

			codec, annexB, err := ExtractKeyframe(path)
			if err != nil {
				t.Fatalf("提取关键帧失败: %v", err)
			}
			if codec != tc.codec {
				t.Fatalf("编码识别错误: got %q want %q", codec, tc.codec)
			}
			if !bytes.Equal(annexB, fixture) {
				t.Fatalf("提取的 Annex-B 与原始关键帧不一致: got %d bytes want %d bytes", len(annexB), len(fixture))
			}

			// 生成缩略图（128x96 触发缩放）
			jpegData, err := GenerateFromRTPDump(path, 80, 60, 80)
			if err != nil {
				t.Fatalf("生成缩略图失败: %v", err)
			}
			if len(jpegData) < 2 || jpegData[0] != 0xFF || jpegData[1] != 0xD8 {
				t.Fatalf("输出不是有效 JPEG 数据")
			}
			cfg, err := jpeg.DecodeConfig(bytes.NewReader(jpegData))
			if err != nil {
				t.Fatalf("解析 JPEG 配置失败: %v", err)
			}
			if cfg.Width != 80 || cfg.Height != 60 {
				t.Fatalf("缩略图尺寸错误: got %dx%d want 80x60", cfg.Width, cfg.Height)
			}
		})
	}
}

func TestDecodeKeyframeToJPEGRejectsEmpty(t *testing.T) {
	if _, err := DecodeKeyframeToJPEG(nil, 320, 180, 80); err == nil {
		t.Fatal("空关键帧应返回错误")
	}
	if _, err := DecodeKeyframeToJPEG([]byte{0, 0, 1, 0x67}, 320, 180, 80); err == nil {
		t.Fatal("无效关键帧应返回错误")
	}
}

func makeRTPRecord(seq uint16, ssrc uint32, payload []byte) rtpdump.RTPPacketRecord {
	data := make([]byte, 12+len(payload))
	data[0] = 0x80
	data[1] = 96
	data[2] = byte(seq >> 8)
	data[3] = byte(seq)
	data[8] = byte(ssrc >> 24)
	data[9] = byte(ssrc >> 16)
	data[10] = byte(ssrc >> 8)
	data[11] = byte(ssrc)
	copy(data[12:], payload)
	return rtpdump.RTPPacketRecord{Data: data}
}

func TestFilterPrimarySSRC(t *testing.T) {
	packets := []rtpdump.RTPPacketRecord{
		makeRTPRecord(1, 0x100, []byte{1}),
		makeRTPRecord(1, 0x200, []byte{2}),
		makeRTPRecord(2, 0x200, []byte{3}),
		makeRTPRecord(3, 0x200, []byte{4}),
	}
	got := filterPrimarySSRC(packets)
	if len(got) != 3 {
		t.Fatalf("应保留包数最多的主 SSRC 共 3 包，实际 %d", len(got))
	}
	for _, rec := range got {
		if ssrc, _ := rtpSSRC(rec.Data); ssrc != 0x200 {
			t.Fatalf("过滤后仍存在非主 SSRC: %x", ssrc)
		}
	}
}

func TestDedupeRTPPackets(t *testing.T) {
	rec := makeRTPRecord(10, 0x100, []byte{1, 2, 3})
	other := makeRTPRecord(11, 0x100, []byte{4, 5})
	packets := []rtpdump.RTPPacketRecord{rec, rec, other, other}
	got := dedupeRTPPackets(packets)
	if len(got) != 2 {
		t.Fatalf("相邻重复包应去重为 2 包，实际 %d", len(got))
	}
}

func TestConcatRTPPayloadsInOrder(t *testing.T) {
	packets := []rtpdump.RTPPacketRecord{
		makeRTPRecord(10, 0x100, []byte{1}),
		makeRTPRecord(12, 0x100, []byte{3}),
		makeRTPRecord(11, 0x100, []byte{2}),
	}
	got := concatRTPPayloadsInOrder(packets)
	if !bytes.Equal(got, []byte{1, 2, 3}) {
		t.Fatalf("应按序列号顺序拼接载荷，实际: %v", got)
	}
}

func TestConcatRTPPayloadsInOrderUsesPSPackStartAsBase(t *testing.T) {
	ba := append(append([]byte{}, psPackStart...), 'A')
	packets := []rtpdump.RTPPacketRecord{
		makeRTPRecord(1, 0x100, []byte{'B'}),
		makeRTPRecord(0, 0x100, ba),
		makeRTPRecord(3, 0x100, []byte{'D'}),
		makeRTPRecord(2, 0x100, []byte{'C'}),
	}
	got := concatRTPPayloadsInOrder(packets)
	want := append(append([]byte{}, ba...), 'B', 'C', 'D')
	if !bytes.Equal(got, want) {
		t.Fatalf("应以 PS pack 起始包为基准排序，got=%v want=%v", got, want)
	}
}

func TestTrimToFirstParameterSet(t *testing.T) {
	junk := []byte{0x11, 0x22, 0x00, 0x00, 0x01, 0x06, 0x19, 0xf0, 0x00, 0x00, 0x00, 0x00}
	cases := []struct {
		codec string
		file  string
	}{
		{"h264", "h264_baseline.264"},
		{"h265", "h265_main.h265"},
	}
	for _, tc := range cases {
		fixture := readKeyframeFixture(t, tc.file)
		got := trimToFirstParameterSet(tc.codec, append(append([]byte{}, junk...), fixture...))
		if !bytes.Equal(got, fixture) {
			t.Fatalf("%s: 应裁剪到首个参数集，got %d bytes want %d bytes", tc.codec, len(got), len(fixture))
		}
	}
}

func TestExtractKeyframeWithRTPPadding(t *testing.T) {
	fixture := readKeyframeFixture(t, "h264_baseline.264")
	ps := append([]byte{
		0x00, 0x00, 0x01, 0xBA, 0x44, 0x00, 0x04, 0x00, 0x04, 0x01, 0x01, 0x89, 0xC3, 0xF8,
		0x00, 0x00, 0x01, 0xE0, 0x00, 0x00, 0x80, 0x00, 0x00,
	}, fixture...)
	const chunkSize = 1200
	const padLen = 8
	var records []rtpdump.RTPPacketRecord
	seq := uint16(1)
	for offset := 0; offset < len(ps); offset += chunkSize {
		end := offset + chunkSize
		if end > len(ps) {
			end = len(ps)
		}
		payload := make([]byte, end-offset+padLen)
		copy(payload, ps[offset:end])
		payload[len(payload)-1] = padLen
		rec := makeRTPRecordAt(seq, 0x11223344, 90000, end == len(ps), payload)
		rec.Data[0] |= 0x20 // RTP padding bit
		records = append(records, rec)
		seq++
	}
	path := filepath.Join(t.TempDir(), "padded.rtp")
	if err := rtpdump.CreateRTPDump(path, records); err != nil {
		t.Fatalf("创建测试 rtpdump 失败: %v", err)
	}
	_, annexB, err := ExtractKeyframe(path)
	if err != nil {
		t.Fatalf("提取带 padding 的关键帧失败: %v", err)
	}
	if !bytes.Equal(annexB, fixture) {
		t.Fatalf("应剥离 RTP padding: got %d bytes want %d bytes", len(annexB), len(fixture))
	}
	if _, err := GenerateFromRTPDump(path, DefaultMaxWidth, DefaultMaxHeight, DefaultJPEGQuality); err != nil {
		t.Fatalf("带 padding 的文件应能生成缩略图: %v", err)
	}
}

func TestExtractVideoESClampsPESLengthToNextBoundary(t *testing.T) {
	fixture := readKeyframeFixture(t, "h264_baseline.264")
	// 声明长度（10000）远大于实际视频载荷，后面紧跟音频 PES 起始码。
	pes := []byte{0x00, 0x00, 0x01, 0xE0, 0x27, 0x10, 0x80, 0x80, 0x00}
	pes = append(pes, fixture...)
	pes = append(pes, 0x00, 0x00, 0x01, 0xBD, 0x00, 0x00, 0x80, 0x80, 0x00, 0x11, 0x22)
	got := extractVideoES(pes)
	if !bytes.Equal(got, fixture) {
		t.Fatalf("PES 越界时应截断到下一个 PS/PES 边界: got %d bytes want %d bytes", len(got), len(fixture))
	}
}

func TestSplitAccessUnitsByAUD(t *testing.T) {
	aud264 := []byte{0x00, 0x00, 0x00, 0x01, 0x09, 0xF0}
	aud265 := []byte{0x00, 0x00, 0x00, 0x01, 0x46, 0x01, 0x50}
	slice2 := []byte{0x00, 0x00, 0x00, 0x01, 0x41, 0x9A, 0x00}
	cases := []struct {
		name string
		file string
		aud  []byte
	}{
		{"h264", "h264_baseline.264", aud264},
		{"h265", "h265_main.h265", aud265},
	}
	for _, tc := range cases {
		fixture := readKeyframeFixture(t, tc.file)
		if units := splitAccessUnitsByAUD(fixture); len(units) != 1 || !bytes.Equal(units[0], fixture) {
			t.Fatalf("%s: 无 AUD 时应原样返回一段", tc.name)
		}
		tail := append(append([]byte{}, tc.aud...), slice2...)
		units := splitAccessUnitsByAUD(append(append([]byte{}, fixture...), tail...))
		if len(units) != 2 || !bytes.Equal(units[0], fixture) || !bytes.Equal(units[1], tail) {
			t.Fatalf("%s: 应按 AUD 拆成两个访问单元，实际 %d 段", tc.name, len(units))
		}
	}
}

func TestExtractKeyframeSameTimestampMultipleAccessUnits(t *testing.T) {
	fixture := readKeyframeFixture(t, "h265_main.h265")
	psHeader := []byte{
		0x00, 0x00, 0x01, 0xBA, 0x44, 0x00, 0x04, 0x00, 0x04, 0x01, 0x01, 0x89, 0xC3, 0xF8,
		0x00, 0x00, 0x01, 0xE0, 0x00, 0x00, 0x80, 0x00, 0x00,
	}
	ps1 := append(append([]byte{}, psHeader...), fixture...)
	secondAU := []byte{
		0x00, 0x00, 0x00, 0x01, 0x46, 0x01, 0x50, // AUD
		0x00, 0x00, 0x00, 0x01, 0x02, 0x01, 0xD0, 0x00, // 非 IDR 切片
	}
	ps2 := append(append([]byte{}, psHeader...), secondAU...)
	var records []rtpdump.RTPPacketRecord
	seq := uint16(1)
	records = appendAURecords(records, &seq, 0x11223344, 90000, ps1)
	records = appendAURecords(records, &seq, 0x11223344, 90000, ps2)
	path := filepath.Join(t.TempDir(), "same_ts_multi_au.rtp")
	if err := rtpdump.CreateRTPDump(path, records); err != nil {
		t.Fatalf("创建测试 rtpdump 失败: %v", err)
	}
	codec, annexB, err := ExtractKeyframe(path)
	if err != nil {
		t.Fatalf("提取关键帧失败: %v", err)
	}
	if codec != "h265" || !bytes.Equal(annexB, fixture) {
		t.Fatalf("同时间戳多访问单元应只返回首个关键帧 AU: codec=%s got %d bytes want %d bytes", codec, len(annexB), len(fixture))
	}
}

func appendAURecords(records []rtpdump.RTPPacketRecord, seq *uint16, ssrc, ts uint32, ps []byte) []rtpdump.RTPPacketRecord {
	const chunkSize = 1200
	for offset := 0; offset < len(ps); offset += chunkSize {
		end := offset + chunkSize
		if end > len(ps) {
			end = len(ps)
		}
		rec := makeRTPRecordAt(*seq, ssrc, ts, end == len(ps), ps[offset:end])
		records = append(records, rec)
		*seq = *seq + 1
	}
	return records
}
