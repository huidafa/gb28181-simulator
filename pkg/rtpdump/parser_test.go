package rtpdump

import (
	"bytes"
	"path/filepath"
	"testing"
)

func TestRTPDumpFile_Parse(t *testing.T) {
	// 创建测试rtpdump文件
	tmpDir := t.TempDir()
	testFile := filepath.Join(tmpDir, "test.dump")

	// 创建测试数据 - 修正字段名称
	packets := []RTPPacketRecord{
		{
			PacketUsec: 0,
			Data:       []byte{0x80, 0x60, 0x00, 0x01, 0x00, 0x00, 0x00, 0x00, 0x12, 0x34, 0x56, 0x78},
		},
		{
			PacketUsec: 1000, // 1ms后
			Data:       []byte{0x80, 0x60, 0x00, 0x02, 0x00, 0x00, 0x16, 0x80, 0x12, 0x34, 0x56, 0x78},
		},
	}

	if err := CreateRTPDump(testFile, packets); err != nil {
		t.Fatalf("创建测试rtpdump文件失败: %v", err)
	}

	// 测试解析
	dump, err := New(testFile)
	if err != nil {
		t.Fatalf("解析rtpdump文件失败: %v", err)
	}

	// 验证结果
	parsedPackets := dump.GetPackets()
	if len(parsedPackets) != len(packets) {
		t.Errorf("期望包数量为%d，实际为%d", len(packets), len(parsedPackets))
	}

	for i, packet := range parsedPackets {
		expected := packets[i]
		if packet.PacketUsec != expected.PacketUsec {
			t.Errorf("包%d时间偏移不匹配，期望%d，实际%d", i, expected.PacketUsec, packet.PacketUsec)
		}

		if uint16(len(packet.Data)) != packet.LenBody {
			t.Errorf("包%d数据长度不匹配，期望%d，实际%d", i, packet.LenBody, len(packet.Data))
		}

		if !bytes.Equal(packet.Data, expected.Data) {
			t.Errorf("包%d数据不匹配", i)
		}
	}
}

func TestParseRTPHeader(t *testing.T) {
	tests := []struct {
		name        string
		data        []byte
		expected    *RTPHeader
		expectError bool
	}{
		{
			name: "有效的RTP包头",
			data: []byte{
				0x80,       // V=2, P=0, X=0, CC=0
				0x60,       // M=0, PT=96
				0x00, 0x01, // Sequence = 1
				0x00, 0x00, 0x00, 0x00, // Timestamp = 0
				0x12, 0x34, 0x56, 0x78, // SSRC = 0x12345678
			},
			expected: &RTPHeader{
				Version:     2,
				Padding:     false,
				Extension:   false,
				CSRCCount:   0,
				Marker:      false,
				PayloadType: 96,
				Sequence:    1,
				Timestamp:   0,
				SSRC:        0x12345678,
			},
			expectError: false,
		},
		{
			name:        "包头长度不足",
			data:        []byte{0x80, 0x60, 0x00, 0x01}, // 只有4字节
			expected:    nil,
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			header, err := ParseRTPHeader(tt.data)

			if tt.expectError {
				if err == nil {
					t.Error("期望出现错误，但没有错误")
				}
				return
			}

			if err != nil {
				t.Errorf("不期望出现错误，但出现了错误: %v", err)
				return
			}

			if header.Version != tt.expected.Version {
				t.Errorf("Version不匹配，期望%d，实际%d", tt.expected.Version, header.Version)
			}
		})
	}
}
