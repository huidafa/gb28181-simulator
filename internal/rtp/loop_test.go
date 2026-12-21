package rtp

import (
	"io"
	"log"
	"net"
	"path/filepath"
	"testing"
	"time"

	"gb28181-camera-simulator/internal/config"
	"gb28181-camera-simulator/pkg/rtpdump"
)

// buildLoopTestPacket 构造测试用 RTP 包：12 字节 RTP 头 + 5 字节载荷（末字节为源标识 tag）
func buildLoopTestPacket(seq uint16, ts uint32, marker, psStart bool, tag byte) []byte {
	data := make([]byte, 17)
	data[0] = 0x80
	data[1] = 96
	if marker {
		data[1] |= 0x80
	}
	data[2] = byte(seq >> 8)
	data[3] = byte(seq)
	data[4] = byte(ts >> 24)
	data[5] = byte(ts >> 16)
	data[6] = byte(ts >> 8)
	data[7] = byte(ts)
	data[8] = 0x11
	data[9] = 0x22
	data[10] = 0x33
	data[11] = 0x44
	if psStart {
		copy(data[12:], []byte{0x00, 0x00, 0x01, 0xba})
	} else {
		data[12] = 0xaa
	}
	data[16] = tag
	return data
}

// writeLoopTestDump 生成一个合法的两帧 dump（每帧两包，首包 PS 起始、末包 marker，包间隔 20ms）
func writeLoopTestDump(t *testing.T, dir, name string, baseSeq uint16, baseTs uint32, tag byte) string {
	t.Helper()

	path := filepath.Join(dir, name)
	packets := []rtpdump.RTPPacketRecord{
		{Data: buildLoopTestPacket(baseSeq, baseTs, false, true, tag), PacketUsec: 0},
		{Data: buildLoopTestPacket(baseSeq+1, baseTs, true, false, tag), PacketUsec: 0},
		{Data: buildLoopTestPacket(baseSeq+2, baseTs+360, false, true, tag), PacketUsec: 20},
		{Data: buildLoopTestPacket(baseSeq+3, baseTs+360, true, false, tag), PacketUsec: 20},
	}
	if err := rtpdump.CreateRTPDump(path, packets); err != nil {
		t.Fatalf("创建测试 dump 失败: %v", err)
	}
	return path
}

// TestFirstLoopOriginalThenSecondLoopRewritten 验证第一轮严格保持抓包原始序号/时间戳，
// 第二轮从第一轮末包连续续写序号和时间戳。
func TestFirstLoopOriginalThenSecondLoopRewritten(t *testing.T) {
	dir := t.TempDir()
	path := writeLoopTestDump(t, dir, "loop.dump", 10, 1000, 0xA1)

	targetConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("创建目标监听失败: %v", err)
	}
	defer targetConn.Close()
	targetPort := targetConn.LocalAddr().(*net.UDPAddr).Port

	sender, err := New(config.RTPConfig{LocalPort: 0, PayloadType: 96}, log.New(io.Discard, "", 0))
	if err != nil {
		t.Fatalf("创建发送器失败: %v", err)
	}

	const sessionSSRC = uint32(0x11223344)
	if err := sender.StartStream(path, "127.0.0.1", targetPort, sessionSSRC); err != nil {
		t.Fatalf("StartStream 失败: %v", err)
	}
	defer sender.Stop()

	wantSeqs := []uint16{10, 11, 12, 13, 14, 15, 16, 17}
	wantTs := []uint32{1000, 1000, 1360, 1360, 1720, 1720, 2080, 2080}

	buf := make([]byte, 2048)
	for i := 0; i < len(wantSeqs); i++ {
		targetConn.SetReadDeadline(time.Now().Add(3 * time.Second))
		n, _, err := targetConn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("读取第 %d 个 RTP 包失败: %v", i+1, err)
		}
		if n < 17 {
			t.Fatalf("RTP 包长度不足: %d", n)
		}
		seq := uint16(buf[2])<<8 | uint16(buf[3])
		ts := uint32(buf[4])<<24 | uint32(buf[5])<<16 | uint32(buf[6])<<8 | uint32(buf[7])
		ssrc := uint32(buf[8])<<24 | uint32(buf[9])<<16 | uint32(buf[10])<<8 | uint32(buf[11])
		if seq != wantSeqs[i] {
			t.Fatalf("第 %d 个包(轮次%d)序号错误: 期望 %d，实际 %d", i+1, i/4+1, wantSeqs[i], seq)
		}
		if ts != wantTs[i] {
			t.Fatalf("第 %d 个包(轮次%d)时间戳错误: 期望 %d，实际 %d", i+1, i/4+1, wantTs[i], ts)
		}
		if ssrc != sessionSSRC {
			t.Fatalf("SSRC 应为会话协商值 %d，实际 %d", sessionSSRC, ssrc)
		}
	}
}
