package rtpdump

import (
	"bytes"
	"encoding/binary"
	"testing"
)

// newTestPacket 构造一个最小 RTP 包：12 字节头 + 4 字节载荷。
// psStart=true 时载荷为 PS pack 起始码，否则为普通续包数据。
func newTestPacket(ssrc uint32, seq uint16, psStart bool, marker bool) []byte {
	data := make([]byte, 16)
	data[0] = 0x80 // RTP v2
	data[1] = 96   // PT
	if marker {
		data[1] |= 0x80
	}
	binary.BigEndian.PutUint16(data[2:], seq)
	binary.BigEndian.PutUint32(data[8:], ssrc)
	if psStart {
		copy(data[12:], []byte{0x00, 0x00, 0x01, 0xba})
	} else {
		data[12] = 0xaa
	}
	return data
}

// newTestPacketWithCsrcExt 构造带 CSRC 与 RTP 扩展头的 RTP 包。
func newTestPacketWithCsrcExt(ssrc uint32, seq uint16, psStart bool, marker bool, csrcCount int, extWords int) []byte {
	headerLen := 12 + csrcCount*4 + 4 + extWords*4
	data := make([]byte, headerLen+4)
	data[0] = 0x80 | 0x10 | byte(csrcCount) // X=1, CC=csrcCount
	data[1] = 96
	if marker {
		data[1] |= 0x80
	}
	binary.BigEndian.PutUint16(data[2:], seq)
	binary.BigEndian.PutUint32(data[8:], ssrc)
	extOffset := 12 + csrcCount*4
	binary.BigEndian.PutUint16(data[extOffset+2:], uint16(extWords))
	if psStart {
		copy(data[headerLen:], []byte{0x00, 0x00, 0x01, 0xba})
	} else {
		data[headerLen] = 0xaa
	}
	return data
}

func testRecord(data []byte) RTPPacketRecord {
	return RTPPacketRecord{Length: uint16(len(data)), LenBody: uint16(len(data)), Data: data}
}

// TestNormalizeSingleSource 覆盖：多 SSRC 过滤、残缺帧丢弃、末帧截断丢弃、
// 剩余包保持原始序列号/时间戳/载荷不重排、Length/LenBody 保留。
func TestNormalizeSingleSource(t *testing.T) {
	primary := uint32(0x11223344)
	other := uint32(0x55667788)
	records := []RTPPacketRecord{
		testRecord(newTestPacket(primary, 100, true, false)),
		testRecord(newTestPacket(other, 5000, true, false)),  // 非主 SSRC
		testRecord(newTestPacket(primary, 101, false, true)), // 帧1完
		testRecord(newTestPacket(primary, 102, true, false)),
		testRecord(newTestPacket(primary, 103, false, true)), // 帧2完
		// 帧3：序列号 104 -> 106 缺包，整帧残缺
		testRecord(newTestPacket(primary, 104, true, false)),
		testRecord(newTestPacket(primary, 106, false, true)),
		testRecord(newTestPacket(primary, 107, true, false)),
		testRecord(newTestPacket(primary, 108, false, true)), // 帧4完
		// 末帧截断（无 marker）
		testRecord(newTestPacket(primary, 109, true, false)),
	}

	dump := &RTPDumpFile{packets: records}
	stats := dump.NormalizeSingleSource(0)
	if stats.Original != 10 || stats.Kept != 6 {
		t.Fatalf("期望原始10包保留6包，实际 Original=%d Kept=%d", stats.Original, stats.Kept)
	}
	if stats.SsrcDropped != 1 || stats.FrameDropped != 3 || stats.HeadDropped != 0 {
		t.Fatalf("丢弃统计不符: ssrc=%d frame=%d head=%d", stats.SsrcDropped, stats.FrameDropped, stats.HeadDropped)
	}
	if stats.Reverted {
		t.Fatalf("不应触发回退")
	}
	packets := dump.GetPackets()
	if len(packets) != 6 {
		t.Fatalf("归一化后包数量错误: %d", len(packets))
	}
	expectedSeqs := []uint16{100, 101, 102, 103, 107, 108}
	for i, record := range packets {
		if ssrc, ok := packetSSRC(record.Data); !ok || ssrc != primary {
			t.Fatalf("归一化后仍存在非主 SSRC 包: %x", ssrc)
		}
		seq, ok := rtpSequence(record.Data)
		if !ok {
			t.Fatalf("第%d个包无法解析序列号", i)
		}
		if seq != expectedSeqs[i] {
			t.Fatalf("第%d个包应保持原始序列号 %d，实际 %d（不应重排）", i, expectedSeqs[i], seq)
		}
		if record.Length != uint16(len(record.Data)) || record.LenBody != uint16(len(record.Data)) {
			t.Fatalf("Length/LenBody 未保留: %d/%d", record.Length, record.LenBody)
		}
	}
	// 被保留的包应直接复用原始数据切片，保证字节级还原（含时间戳）
	if &packets[0].Data[0] != &records[0].Data[0] || &packets[4].Data[0] != &records[7].Data[0] {
		t.Fatalf("剩余包应原样复用抓包数据，不应复制或改写")
	}
}

// TestNormalizeSingleSourceFallback 抓包完全无法识别 PS 帧时应回退原始数据。
func TestNormalizeSingleSourceFallback(t *testing.T) {
	packets := []RTPPacketRecord{
		testRecord(newTestPacket(0x11223344, 1, false, false)),
		testRecord(newTestPacket(0x11223344, 2, false, true)),
	}
	originalFirst := &packets[0].Data[0]
	dump := &RTPDumpFile{packets: packets}
	stats := dump.NormalizeSingleSource(0)
	if !stats.Reverted {
		t.Fatalf("期望触发回退")
	}
	if stats.Kept != stats.Original || len(dump.GetPackets()) != len(packets) {
		t.Fatalf("回退后包数不符: kept=%d len=%d", stats.Kept, len(dump.GetPackets()))
	}
	if &dump.GetPackets()[0].Data[0] != originalFirst {
		t.Fatalf("回退后不应复制原始包")
	}
}

// TestNormalizeSingleSourceEmpty 空抓包不应 panic，也不应触发回退。
func TestNormalizeSingleSourceEmpty(t *testing.T) {
	dump := &RTPDumpFile{}
	stats := dump.NormalizeSingleSource(0)
	if stats.Original != 0 || stats.Kept != 0 || stats.Reverted {
		t.Fatalf("空抓包统计不符: %+v", stats)
	}
}

// TestNormalizeSingleSourceHeadDropped 首个 PS 帧之前的数据应计入 HeadDropped。
func TestNormalizeSingleSourceHeadDropped(t *testing.T) {
	packets := []RTPPacketRecord{
		testRecord(newTestPacket(0x11223344, 10, false, false)),
		testRecord(newTestPacket(0x11223344, 11, false, false)),
		testRecord(newTestPacket(0x11223344, 12, true, false)),
		testRecord(newTestPacket(0x11223344, 13, false, true)),
	}
	dump := &RTPDumpFile{packets: packets}
	stats := dump.NormalizeSingleSource(0)
	if stats.HeadDropped != 2 || stats.Kept != 2 || stats.FrameDropped != 0 {
		t.Fatalf("首段丢弃统计不符: %+v", stats)
	}
	if seq, _ := rtpSequence(dump.GetPackets()[0].Data); seq != 12 {
		t.Fatalf("序列号重排起点错误: %d", seq)
	}
}

// TestNormalizeSingleSourceMiddleFrameNoMarker 中间帧缺 marker 也应整帧丢弃。
func TestNormalizeSingleSourceMiddleFrameNoMarker(t *testing.T) {
	packets := []RTPPacketRecord{
		testRecord(newTestPacket(0x11223344, 100, true, false)),
		testRecord(newTestPacket(0x11223344, 101, false, true)),
		testRecord(newTestPacket(0x11223344, 102, true, false)),
		testRecord(newTestPacket(0x11223344, 103, false, false)), // 帧2缺 marker
		testRecord(newTestPacket(0x11223344, 104, true, false)),
		testRecord(newTestPacket(0x11223344, 105, false, true)),
	}
	dump := &RTPDumpFile{packets: packets}
	stats := dump.NormalizeSingleSource(0)
	if stats.FrameDropped != 2 || stats.Kept != 4 {
		t.Fatalf("缺 marker 帧丢弃统计不符: %+v", stats)
	}
}

// TestNormalizeSingleSourceSingleSsrcGap 单 SSRC 帧内缺包同样应丢弃残帧。
func TestNormalizeSingleSourceSingleSsrcGap(t *testing.T) {
	packets := []RTPPacketRecord{
		testRecord(newTestPacket(0x11223344, 1, true, false)),
		testRecord(newTestPacket(0x11223344, 3, false, true)), // 缺 2
		testRecord(newTestPacket(0x11223344, 4, true, false)),
		testRecord(newTestPacket(0x11223344, 5, false, true)),
	}
	dump := &RTPDumpFile{packets: packets}
	stats := dump.NormalizeSingleSource(0)
	if stats.FrameDropped != 2 || stats.Kept != 2 || stats.Reverted {
		t.Fatalf("单 SSRC 残帧统计不符: %+v", stats)
	}
}

// TestNormalizeSingleSourceNoChange 单 SSRC 且帧完整、序列号连续时不应复制/改包。
func TestNormalizeSingleSourceNoChange(t *testing.T) {
	packets := []RTPPacketRecord{
		testRecord(newTestPacket(0x11223344, 1, true, false)),
		testRecord(newTestPacket(0x11223344, 2, false, true)),
	}
	originalFirst := &packets[0].Data[0]
	before := packets[0].PacketUsec
	dump := &RTPDumpFile{packets: packets}
	stats := dump.NormalizeSingleSource(0)
	if stats.Kept != 2 || stats.Dropped() != 0 || stats.Reverted {
		t.Fatalf("无需归一化的文件统计不符: %+v", stats)
	}
	if &dump.GetPackets()[0].Data[0] != originalFirst {
		t.Fatalf("无需归一化时不应复制包")
	}
	if dump.GetPackets()[0].PacketUsec != before {
		t.Fatalf("无需归一化时不应修改记录")
	}
}

// TestNormalizeSingleSourceNoCopy 无需归一化时不得进入拷贝循环：
// 用分配次数断言只读预判阶段没有逐包深拷贝。
func TestNormalizeSingleSourceNoCopy(t *testing.T) {
	records := make([]RTPPacketRecord, 0, 200)
	seq := uint16(1)
	for frame := 0; frame < 100; frame++ {
		records = append(records, testRecord(newTestPacket(0x11223344, seq, true, false)))
		seq++
		records = append(records, testRecord(newTestPacket(0x11223344, seq, false, true)))
		seq++
	}
	dump := &RTPDumpFile{}
	allocs := testing.AllocsPerRun(10, func() {
		dump.packets = records
		dump.NormalizeSingleSource(0)
	})
	// 只读预判 + 统计 map 的正常分配量；逐包拷贝会是 200+ 次分配
	if allocs > 30 {
		t.Fatalf("无需归一化时分配次数过多（疑似发生了逐包拷贝）: %.1f", allocs)
	}
}

// TestNormalizeSingleSourceTieDeterministic 包数并列时固定选择 SSRC 较小者。
func TestNormalizeSingleSourceTieDeterministic(t *testing.T) {
	records := []RTPPacketRecord{
		testRecord(newTestPacket(0x55667788, 10, true, false)),
		testRecord(newTestPacket(0x55667788, 11, false, true)),
		testRecord(newTestPacket(0x11223344, 20, true, false)),
		testRecord(newTestPacket(0x11223344, 21, false, true)),
	}
	for i := 0; i < 20; i++ {
		packets := append([]RTPPacketRecord(nil), records...)
		dump := &RTPDumpFile{packets: packets}
		dump.NormalizeSingleSource(0)
		got := dump.GetPackets()
		if len(got) != 2 {
			t.Fatalf("并列时包数错误: %d", len(got))
		}
		if ssrc, _ := packetSSRC(got[0].Data); ssrc != 0x11223344 {
			t.Fatalf("并列时应选择较小 SSRC，实际 %x", ssrc)
		}
	}
}

// TestNormalizeSingleSourcePreferred 平台协商的 SSRC 优先于包数启发式。
func TestNormalizeSingleSourcePreferred(t *testing.T) {
	packets := []RTPPacketRecord{
		testRecord(newTestPacket(0x55667788, 10, true, false)),
		testRecord(newTestPacket(0x55667788, 11, false, true)),
		testRecord(newTestPacket(0x55667788, 12, true, false)),
		testRecord(newTestPacket(0x55667788, 13, false, true)),
		testRecord(newTestPacket(0x11223344, 20, true, false)),
		testRecord(newTestPacket(0x11223344, 21, false, true)),
	}
	dump := &RTPDumpFile{packets: packets}
	dump.NormalizeSingleSource(0x11223344)
	got := dump.GetPackets()
	if len(got) != 2 {
		t.Fatalf("优先 SSRC 过滤后包数错误: %d", len(got))
	}
	if ssrc, _ := packetSSRC(got[0].Data); ssrc != 0x11223344 {
		t.Fatalf("未优先选择平台协商 SSRC: %x", ssrc)
	}
}

// TestIsPSPackStart 覆盖长度边界、CSRC 与扩展头偏移。
func TestIsPSPackStart(t *testing.T) {
	if isPSPackStart(nil) {
		t.Fatalf("空数据不应识别为 PS 起始")
	}
	if isPSPackStart([]byte{0x80, 0x60, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x01}) {
		t.Fatalf("长度不足时不应识别为 PS 起始")
	}
	if !isPSPackStart(newTestPacket(0x11223344, 1, true, false)) {
		t.Fatalf("普通 PS 起始包识别失败")
	}
	if !isPSPackStart(newTestPacketWithCsrcExt(0x11223344, 1, true, false, 2, 3)) {
		t.Fatalf("带 CSRC/扩展头的 PS 起始包识别失败")
	}
	if isPSPackStart(newTestPacketWithCsrcExt(0x11223344, 1, false, false, 1, 1)) {
		t.Fatalf("非 PS 起始包被误识别")
	}
	// 扩展头长度声明超出数据范围
	truncated := newTestPacketWithCsrcExt(0x11223344, 1, true, false, 0, 2)
	truncated = truncated[:len(truncated)-8]
	if offset, ok := rtpPayloadOffset(truncated); ok {
		t.Fatalf("扩展头越界时不应返回有效偏移: %d", offset)
	}
}

// TestNormalizeSingleSourceCsrcExt 带 CSRC/扩展头的抓包也应能识别 PS 帧边界。
func TestNormalizeSingleSourceCsrcExt(t *testing.T) {
	packets := []RTPPacketRecord{
		testRecord(newTestPacketWithCsrcExt(0x11223344, 100, true, false, 1, 2)),
		testRecord(newTestPacketWithCsrcExt(0x11223344, 101, false, true, 1, 2)),
		testRecord(newTestPacket(0x55667788, 5000, true, false)),
	}
	dump := &RTPDumpFile{packets: packets}
	stats := dump.NormalizeSingleSource(0)
	if stats.SsrcDropped != 1 || stats.FrameDropped != 0 || stats.Kept != 2 {
		t.Fatalf("CSRC/扩展头抓包归一化统计不符: %+v", stats)
	}
	if !bytes.Equal(dump.GetPackets()[0].Data, packets[0].Data) {
		t.Fatalf("无丢弃时不应修改包内容")
	}
}
