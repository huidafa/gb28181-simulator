package rtpdump

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func makeTestRTPPacket(seq uint16, ts uint32, marker bool, payload []byte) []byte {
	data := make([]byte, 12+len(payload))
	data[0] = 0x80
	data[1] = 96
	if marker {
		data[1] |= 0x80
	}
	binary.BigEndian.PutUint16(data[2:4], seq)
	binary.BigEndian.PutUint32(data[4:8], ts)
	binary.BigEndian.PutUint32(data[8:12], 0x01020304)
	copy(data[12:], payload)
	return data
}

func psPayload(parts ...[]byte) []byte {
	out := []byte{0x00, 0x00, 0x01, 0xba, 0x44, 0x00, 0x04, 0x00, 0x00}
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

// TestAlignToKeyframeTrimsLeadingPFrames 验证会丢弃首个 SPS/PPS/IDR 帧之前的非关键帧数据
func TestAlignToKeyframeTrimsLeadingPFrames(t *testing.T) {
	frame0 := makeTestRTPPacket(1, 90000, false, psPayload([]byte{0x00, 0x00, 0x00, 0x01, 0x61, 0xaa, 0xbb}))
	keyPart1 := makeTestRTPPacket(2, 93600, false, psPayload([]byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0x00, 0x1f}))
	keyPart2 := makeTestRTPPacket(3, 93600, false, []byte{0x00, 0x00, 0x00, 0x01, 0x68, 0xce, 0x3c, 0x80, 0x00, 0x00, 0x00, 0x01, 0x65, 0x88, 0x84})
	frame2 := makeTestRTPPacket(4, 97200, true, psPayload([]byte{0x00, 0x00, 0x00, 0x01, 0x61, 0xcc}))
	dump := &RTPDumpFile{packets: []RTPPacketRecord{
		{Data: frame0},
		{Data: keyPart1},
		{Data: keyPart2},
		{Data: frame2},
	}}

	removed, found := dump.AlignToKeyframe()
	if !found {
		t.Fatal("应检测到 SPS/PPS/IDR 关键帧")
	}
	if removed != 1 {
		t.Fatalf("应丢弃 1 个开头非关键帧包，实际: %d", removed)
	}
	if len(dump.packets) != 3 {
		t.Fatalf("裁剪后应剩余 3 个包，实际: %d", len(dump.packets))
	}
	firstPayload := dump.packets[0].Data[12:]
	if !bytes.HasPrefix(firstPayload, []byte{0x00, 0x00, 0x01, 0xba}) || !bytes.Contains(firstPayload, []byte{0x67}) {
		t.Fatalf("裁剪后应从包含 SPS 的关键帧包开始: %x", firstPayload[:16])
	}
}

// TestAlignToKeyframeAlreadyAligned 验证已从关键帧开始时不移除数据
func TestAlignToKeyframeAlreadyAligned(t *testing.T) {
	key := makeTestRTPPacket(1, 90000, false, psPayload([]byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0x00, 0x00, 0x00, 0x01, 0x68, 0xce, 0x00, 0x00, 0x00, 0x01, 0x65, 0x88}))
	dump := &RTPDumpFile{packets: []RTPPacketRecord{{Data: key}}}
	removed, found := dump.AlignToKeyframe()
	if !found || removed != 0 || len(dump.packets) != 1 {
		t.Fatalf("已对齐时不应裁剪: found=%v removed=%d len=%d", found, removed, len(dump.packets))
	}
}

// TestAlignToKeyframeNoIDR 验证非 H.264/无 IDR 文件保持原样
func TestAlignToKeyframeNoIDR(t *testing.T) {
	p1 := makeTestRTPPacket(1, 90000, false, psPayload([]byte{0x00, 0x00, 0x00, 0x01, 0x61, 0xaa}))
	p2 := makeTestRTPPacket(2, 93600, true, psPayload([]byte{0x00, 0x00, 0x00, 0x01, 0x61, 0xbb}))
	dump := &RTPDumpFile{packets: []RTPPacketRecord{{Data: p1}, {Data: p2}}}
	removed, found := dump.AlignToKeyframe()
	if found || removed != 0 || len(dump.packets) != 2 {
		t.Fatalf("无关键帧时不应修改包列表: found=%v removed=%d len=%d", found, removed, len(dump.packets))
	}
}

// TestAlignToKeyframeH265 验证 H.265 流按 VPS/SPS/PPS + IRAP 关键帧对齐
func TestAlignToKeyframeH265(t *testing.T) {
	h265NonKey := []byte{0x00, 0x00, 0x00, 0x01, 0x02, 0x01, 0xaa}
	h265VPS := []byte{0x00, 0x00, 0x00, 0x01, 0x40, 0x01, 0x0c}
	h265SPS := []byte{0x00, 0x00, 0x00, 0x01, 0x42, 0x01, 0x01}
	h265PPS := []byte{0x00, 0x00, 0x00, 0x01, 0x44, 0x01, 0xc1}
	h265IDR := []byte{0x00, 0x00, 0x00, 0x01, 0x26, 0x01, 0xaf}

	leadingP := makeTestRTPPacket(1, 90000, false, psPayload(h265NonKey))
	keyPart1 := makeTestRTPPacket(2, 93600, false, psPayload(h265VPS, h265SPS))
	keyPart2 := makeTestRTPPacket(3, 93600, false, append(append([]byte{}, h265PPS...), h265IDR...))
	tail := makeTestRTPPacket(4, 97200, true, psPayload(h265NonKey))
	dump := &RTPDumpFile{packets: []RTPPacketRecord{{Data: leadingP}, {Data: keyPart1}, {Data: keyPart2}, {Data: tail}}}

	removed, found := dump.AlignToKeyframe()
	if !found || removed != 1 || len(dump.packets) != 3 {
		t.Fatalf("H.265 关键帧对齐错误: found=%v removed=%d len=%d", found, removed, len(dump.packets))
	}
	if got := dump.packets[0].Data[12:]; !bytes.HasPrefix(got, []byte{0x00, 0x00, 0x01, 0xba}) || !bytes.Contains(got, []byte{0x40, 0x01}) {
		t.Fatalf("H.265 裁剪后首包应从 VPS 配置帧开始: %x", got[:16])
	}
}

// TestAlignToKeyframeH265ConfigBeforeIRAP 验证 H.265 配置帧与 IRAP 分处相邻帧时保留配置帧
func TestAlignToKeyframeH265ConfigBeforeIRAP(t *testing.T) {
	h265NonKey := []byte{0x00, 0x00, 0x00, 0x01, 0x02, 0x01, 0xaa}
	h265VPS := []byte{0x00, 0x00, 0x00, 0x01, 0x40, 0x01, 0x0c}
	h265SPS := []byte{0x00, 0x00, 0x00, 0x01, 0x42, 0x01, 0x01}
	h265PPS := []byte{0x00, 0x00, 0x00, 0x01, 0x44, 0x01, 0xc1}
	h265IRAP := []byte{0x00, 0x00, 0x00, 0x01, 0x2a, 0x01, 0x80} // CRA_NUT

	leadingP := makeTestRTPPacket(1, 90000, false, psPayload(h265NonKey))
	config := makeTestRTPPacket(2, 93600, false, psPayload(h265VPS, h265SPS, h265PPS))
	idr := makeTestRTPPacket(3, 97200, true, psPayload(h265IRAP))
	dump := &RTPDumpFile{packets: []RTPPacketRecord{{Data: leadingP}, {Data: config}, {Data: idr}}}

	removed, found := dump.AlignToKeyframe()
	if !found || removed != 1 || len(dump.packets) != 2 {
		t.Fatalf("H.265 应从配置帧开始保留: found=%v removed=%d len=%d", found, removed, len(dump.packets))
	}
	if got := dump.packets[0].Data[12:]; !bytes.Contains(got, []byte{0x40, 0x01}) {
		t.Fatalf("H.265 裁剪后首包应为配置帧: %x", got[:16])
	}
}

// TestAlignToKeyframeConfigBeforeIDR 验证 SPS/PPS 与 IDR 分处相邻帧时保留配置帧
func TestAlignToKeyframeConfigBeforeIDR(t *testing.T) {
	leadingP := makeTestRTPPacket(1, 90000, false, psPayload([]byte{0x00, 0x00, 0x00, 0x01, 0x61, 0xaa}))
	config := makeTestRTPPacket(2, 93600, false, psPayload([]byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0x00, 0x00, 0x00, 0x01, 0x68, 0xce}))
	idr := makeTestRTPPacket(3, 97200, true, psPayload([]byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88}))
	dump := &RTPDumpFile{packets: []RTPPacketRecord{{Data: leadingP}, {Data: config}, {Data: idr}}}
	removed, found := dump.AlignToKeyframe()
	if !found || removed != 1 || len(dump.packets) != 2 {
		t.Fatalf("应从配置帧开始保留: found=%v removed=%d len=%d", found, removed, len(dump.packets))
	}
	if got := dump.packets[0].Data[12:]; !bytes.HasPrefix(got, []byte{0x00, 0x00, 0x01, 0xba}) || !bytes.Contains(got, []byte{0x67}) {
		t.Fatalf("裁剪后首包应为包含 SPS 的配置帧: %x", got[:16])
	}
}
