package rtp

import (
	"encoding/binary"
	"io"
	"log"
	"testing"

	"gb28181-camera-simulator/internal/config"
)

func newTestSender() *Sender {
	return &Sender{
		config: config.RTPConfig{
			PayloadType: 96,
			SSRC:        0x11223344,
		},
		logger: log.New(io.Discard, "", 0),
	}
}

func TestRTPSequenceTimestampRead(t *testing.T) {
	data := make([]byte, 16)
	data[0] = 0x80
	binary.BigEndian.PutUint16(data[2:], 12345)
	binary.BigEndian.PutUint32(data[4:], 90000)

	if seq, ok := rtpSequence(data); !ok || seq != 12345 {
		t.Fatalf("序列号解析错误: %d %v", seq, ok)
	}
	if ts, ok := rtpTimestamp(data); !ok || ts != 90000 {
		t.Fatalf("时间戳解析错误: %d %v", ts, ok)
	}
	if _, ok := rtpSequence(data[:8]); ok {
		t.Fatalf("长度不足时不应解析成功")
	}
	if _, ok := rtpTimestamp(data[:8]); ok {
		t.Fatalf("长度不足时不应解析成功")
	}
}

func TestModifyRTPPacketPreservesSequenceTimestamp(t *testing.T) {
	sender := newTestSender()
	sender.sessionSSRC = 0x55667788

	data := make([]byte, 16)
	data[0] = 0x80
	data[1] = 0x80 | 90 // 原 marker + PT=90
	binary.BigEndian.PutUint16(data[2:], 12345)
	binary.BigEndian.PutUint32(data[4:], 0x00112233)
	binary.BigEndian.PutUint32(data[8:], 0x11223344)

	out := sender.modifyRTPPacket(data)

	if seq, _ := rtpSequence(out); seq != 12345 {
		t.Fatalf("序列号应保持抓包原值 12345，实际: %d", seq)
	}
	if ts, _ := rtpTimestamp(out); ts != 0x00112233 {
		t.Fatalf("时间戳应保持抓包原值 0x00112233，实际: %x", ts)
	}
	if ssrc := binary.BigEndian.Uint32(out[8:12]); ssrc != 0x55667788 {
		t.Fatalf("SSRC 未使用会话协商值: %x", ssrc)
	}
	if out[1]&0x7f != 96 {
		t.Fatalf("PT 未按配置重写: %d", out[1]&0x7f)
	}
	if out[1]&0x80 == 0 {
		t.Fatalf("marker 位不应被清除")
	}
	if &out[0] == &data[0] {
		t.Fatalf("不应原地修改输入包")
	}
}

func TestModifyRTPPacketWithSeqTsRewritesForSubsequentLoop(t *testing.T) {
	sender := newTestSender()
	sender.sessionSSRC = 0x55667788

	data := make([]byte, 16)
	data[0] = 0x80
	data[1] = 0x80 | 90 // 原 marker + PT=90
	binary.BigEndian.PutUint16(data[2:], 1)
	binary.BigEndian.PutUint32(data[4:], 2)
	binary.BigEndian.PutUint32(data[8:], 0x11223344)

	out := sender.modifyRTPPacketWithSeqTs(data, 65535, 0x00ABCDEF)

	if seq, _ := rtpSequence(out); seq != 65535 {
		t.Fatalf("续写序列号未生效: %d", seq)
	}
	if ts, _ := rtpTimestamp(out); ts != 0x00ABCDEF {
		t.Fatalf("续写时间戳未生效: %x", ts)
	}
	if ssrc := binary.BigEndian.Uint32(out[8:12]); ssrc != 0x55667788 {
		t.Fatalf("SSRC 未使用会话协商值: %x", ssrc)
	}
	if out[1]&0x7f != 96 || out[1]&0x80 == 0 {
		t.Fatalf("PT/marker 处理错误: 0x%02x", out[1])
	}
	// 原始包不得被修改
	if seq, _ := rtpSequence(data); seq != 1 {
		t.Fatalf("原始包序列号被意外修改: %d", seq)
	}
	if ts, _ := rtpTimestamp(data); ts != 2 {
		t.Fatalf("原始包时间戳被意外修改: %x", ts)
	}
}

func TestModifyRTPPacketWithoutSSRCKeepsSSRC(t *testing.T) {
	sender := newTestSender()
	sender.config.SSRC = 0
	sender.sessionSSRC = 0

	data := make([]byte, 16)
	data[0] = 0x80
	binary.BigEndian.PutUint32(data[8:], 0xC0FFEE00)

	out := sender.modifyRTPPacket(data)
	if ssrc := binary.BigEndian.Uint32(out[8:12]); ssrc != 0xC0FFEE00 {
		t.Fatalf("无有效 SSRC 时应保持原 SSRC: %x", ssrc)
	}
}

func TestStopResetsRawPacketCount(t *testing.T) {
	sender := newTestSender()
	sender.isStreaming = true
	sender.rawPacketCount = 12345

	if err := sender.Stop(); err != nil {
		t.Fatalf("Stop 返回错误: %v", err)
	}
	if sender.rawPacketCount != 0 {
		t.Fatalf("Stop 后 rawPacketCount 未清零: %d", sender.rawPacketCount)
	}
	if stats, ok := sender.GetStatistics().(Statistics); !ok || stats.PacketsPerLoopRaw != 0 {
		t.Fatalf("停止后统计不应残留原始包数: %+v", sender.GetStatistics())
	}
}
