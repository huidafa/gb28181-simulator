package rtpdump

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// RTPDumpHeader rtpdump文件头结构
type RTPDumpHeader struct {
	Magic      string // "#!rtpplay1.0"
	SourceAddr string // 源地址和端口 "IP/PORT"
	StartSec   uint32 // 开始时间(秒)
	StartUsec  uint32 // 开始时间(微秒)
	SourceIP   uint32 // 源IP地址(二进制)
	SourcePort uint16 // 源端口号
	Padding    uint16 // 填充字节
}

// RTPPacketRecord RTP包记录结构
type RTPPacketRecord struct {
	Length     uint16 // 包记录总长度(包括记录头)
	LenBody    uint16 // RTP包数据长度
	PacketUsec uint32 // 相对于开始时间的微秒偏移
	Data       []byte // RTP包数据
}

// RTPDumpFile rtpdump文件解析器
type RTPDumpFile struct {
	filePath string
	header   RTPDumpHeader
	packets  []RTPPacketRecord
}

// New 创建新的rtpdump文件解析器
func New(filePath string) (*RTPDumpFile, error) {
	dump := &RTPDumpFile{
		filePath: filePath,
	}

	if err := dump.parse(); err != nil {
		return nil, fmt.Errorf("解析rtpdump文件失败: %v", err)
	}

	return dump, nil
}

// parse 解析rtpdump文件
func (r *RTPDumpFile) parse() error {
	file, err := os.Open(r.filePath)
	if err != nil {
		return fmt.Errorf("打开文件失败: %v", err)
	}
	defer file.Close()

	// 创建统一的reader
	reader := bufio.NewReader(file)

	// 读取文件头
	if err := r.parseHeaderWithReader(reader); err != nil {
		return fmt.Errorf("解析文件头失败: %v", err)
	}

	// 读取RTP包记录
	if err := r.parsePacketsWithReader(reader); err != nil {
		return fmt.Errorf("解析RTP包记录失败: %v", err)
	}

	return nil
}

// parseHeaderWithReader 解析文件头
func (r *RTPDumpFile) parseHeaderWithReader(reader *bufio.Reader) error {
	// 读取文本头部(第一行)
	firstLine, err := reader.ReadString('\n')
	if err != nil {
		return fmt.Errorf("读取文件头失败: %v", err)
	}

	// 解析第一行: "#!rtpplay1.0 IP/PORT\n"
	firstLine = strings.TrimSpace(firstLine)
	parts := strings.Split(firstLine, " ")
	if len(parts) != 2 {
		return fmt.Errorf("无效的rtpdump文件格式，第一行: %s", firstLine)
	}

	r.header.Magic = parts[0]
	r.header.SourceAddr = parts[1]

	// 验证魔术数字
	if r.header.Magic != "#!rtpplay1.0" {
		return fmt.Errorf("无效的rtpdump文件格式，魔术数字: %s", r.header.Magic)
	}

	// 读取二进制头部 - 使用buffered reader来确保正确读取
	var binaryHeader struct {
		StartSec   uint32
		StartUsec  uint32
		SourceIP   uint32
		SourcePort uint16
		Padding    uint16
	}

	if err := binary.Read(reader, binary.BigEndian, &binaryHeader); err != nil {
		return fmt.Errorf("读取二进制头部失败: %v", err)
	}

	r.header.StartSec = binaryHeader.StartSec
	r.header.StartUsec = binaryHeader.StartUsec
	r.header.SourceIP = binaryHeader.SourceIP
	r.header.SourcePort = binaryHeader.SourcePort
	r.header.Padding = binaryHeader.Padding

	return nil
}

// parsePacketsWithReader 解析RTP包记录
func (r *RTPDumpFile) parsePacketsWithReader(reader *bufio.Reader) error {
	r.packets = make([]RTPPacketRecord, 0)

	packetIndex := 0
	for {
		var record RTPPacketRecord

		// 读取包记录头(8字节)
		var recordHeader struct {
			Length     uint16 // 包记录总长度(包括记录头)
			LenBody    uint16 // RTP包数据长度
			PacketUsec uint32 // 相对时间戳(微秒)
		}

		if err := binary.Read(reader, binary.BigEndian, &recordHeader); err != nil {
			if err == io.EOF {
				break // 正常文件结束
			}
			return fmt.Errorf("读取第%d个包的记录头失败: %v", packetIndex, err)
		}

		record.Length = recordHeader.Length
		record.LenBody = recordHeader.LenBody
		record.PacketUsec = recordHeader.PacketUsec

		// 验证包长度的合理性
		if record.LenBody == 0 {
			return fmt.Errorf("第%d个包的数据长度为0，这是无效的", packetIndex)
		}

		// 检查包长度是否过大（防止内存溢出）
		if record.LenBody > 32768 { // 32KB应该足够大了
			return fmt.Errorf("第%d个包的数据长度过大: %d字节，可能文件损坏", packetIndex, record.LenBody)
		}

		// 验证记录长度一致性
		expectedLength := 8 + record.LenBody // 8字节记录头 + 数据长度
		if record.Length != expectedLength {
			return fmt.Errorf("第%d个包的记录长度不一致，期望%d，实际%d", packetIndex, expectedLength, record.Length)
		}

		// 读取RTP包数据
		record.Data = make([]byte, record.LenBody)
		n, err := io.ReadFull(reader, record.Data)
		if err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return fmt.Errorf("文件在第%d个包的数据部分意外结束，期望读取%d字节，实际只读取了%d字节", packetIndex, record.LenBody, n)
			}
			return fmt.Errorf("读取第%d个包的数据失败: %v", packetIndex, err)
		}

		// 基本的RTP包验证
		if len(record.Data) >= 12 { // RTP头至少12字节
			if err := ValidateRTPPacket(record.Data); err != nil {
				// 警告但继续处理
				fmt.Printf("警告: 第%d个包RTP格式验证失败: %v\n", packetIndex, err)
			}
		} else {
			fmt.Printf("警告: 第%d个包长度不足，不是有效的RTP包\n", packetIndex)
		}

		r.packets = append(r.packets, record)
		packetIndex++

		// 防止无限循环（如果文件格式严重错误）
		if packetIndex > 1000000 {
			return fmt.Errorf("包数量过多(%d)，可能文件格式错误", packetIndex)
		}
	}

	if len(r.packets) == 0 {
		return fmt.Errorf("文件中没有找到有效的RTP包")
	}

	return nil
}

// packetSSRC 读取 RTP 包中的 SSRC（校验最小 RTP 头）
func packetSSRC(data []byte) (uint32, bool) {
	if len(data) < 12 || (data[0]>>6) != 2 {
		return 0, false
	}
	ssrc := uint32(data[8])<<24 | uint32(data[9])<<16 | uint32(data[10])<<8 | uint32(data[11])
	return ssrc, ssrc != 0
}

// NormalizeStats 归一化结果统计
type NormalizeStats struct {
	Original     int  // 原始包数
	Kept         int  // 归一化后实际发送包数
	SsrcDropped  int  // 非主 SSRC 丢弃的包数
	HeadDropped  int  // 首个完整帧之前丢弃的包数
	FrameDropped int  // 残缺/截断帧丢弃的包数
	Reverted     bool // 归一化后无可用帧，已回退为原始数据
}

// Dropped 返回归一化丢弃的包总数
func (s NormalizeStats) Dropped() int {
	return s.Original - s.Kept
}

// NormalizeSingleSource 把抓包归一化为一条可直接播放的单源 PS/RTP 流。
//
// 现场抓包可能把同一设备的多个 RTP 会话（不同 SSRC、不同序列号/时间戳
// 空间）交错记录在同一个 rtpdump 文件里。GB28181 平台侧按 INVITE 协商的
// 单个 SSRC 接收，RTP 重排器也只维护一个序列号空间；若把交织包原样发出，
// 第二路包会因序列号跳变被丢弃，PS 流不完整（表现为取流无数据/无 SPS PPS）。
//
// 处理步骤：
//  1. 选择主视频流（优先使用平台协商的 preferredSSRC，否则取包数最多的流，
//     包数并列时取 SSRC 较小者，保证结果可复现），丢弃其他 SSRC；
//  2. 以 PS pack（00 00 01 BA）为帧边界，丢弃序列号不连续或缺少 marker 的
//     残缺帧（真实丢包会让 PS 数据缺块，下游解析器会反复重同步并可能断流）；
//  3. 不做任何 RTP 头改写：保留剩余包的原始序列号、时间戳与载荷，便于还原抓包现场。
//
// 安全兜底：归一化后若没有任何完整帧，会回退为原始包列表并置 Reverted=true，
// 避免把原本可用的抓包清理成空；原始包非空时保证 Kept>0。
func (r *RTPDumpFile) NormalizeSingleSource(preferredSSRC uint32) NormalizeStats {
	stats := NormalizeStats{Original: len(r.packets), Kept: len(r.packets)}
	if len(r.packets) == 0 {
		return stats
	}
	original := r.packets

	counts := make(map[uint32]int)
	for _, record := range r.packets {
		if ssrc, ok := packetSSRC(record.Data); ok {
			counts[ssrc]++
		}
	}

	// 1) 选择主 SSRC 并过滤交织包
	if len(counts) > 1 {
		primary, ok := choosePrimarySSRC(counts, preferredSSRC)
		if !ok {
			return stats
		}
		filtered := make([]RTPPacketRecord, 0, counts[primary])
		for _, record := range r.packets {
			ssrc, ok := packetSSRC(record.Data)
			if !ok || ssrc != primary {
				stats.SsrcDropped++
				continue
			}
			filtered = append(filtered, record)
		}
		r.packets = filtered
	}

	// 2) 只读预判：定位 PS 帧边界、统计要丢弃的包、检查序列号连续性。
	// 本阶段不复制任何 RTP 包，内存开销只有帧起始下标数组（int）。
	frameStarts := make([]int, 0, 256)
	for i, record := range r.packets {
		if isPSPackStart(record.Data) {
			frameStarts = append(frameStarts, i)
		}
	}
	if len(frameStarts) == 0 {
		stats.HeadDropped = len(r.packets)
	} else {
		stats.HeadDropped = frameStarts[0]
	}

	rework := stats.SsrcDropped > 0 || stats.HeadDropped > 0
	for frameIndex, start := range frameStarts {
		end := len(r.packets)
		if frameIndex+1 < len(frameStarts) {
			end = frameStarts[frameIndex+1]
		}
		if _, _, complete := analyzeFrame(r.packets, start, end); !complete {
			stats.FrameDropped += end - start
			rework = true
		}
	}

	// 无需任何改动时直接返回：不复制包、不替换切片（结果与原始文件完全一致）
	if !rework {
		stats.Kept = len(r.packets)
		r.packets = original
		return stats
	}

	// 3) 仅过滤丢弃包；剩余包原样保留（原始序列号/时间戳/载荷均不改写）
	normalized := make([]RTPPacketRecord, 0, len(r.packets))
	for frameIndex, start := range frameStarts {
		end := len(r.packets)
		if frameIndex+1 < len(frameStarts) {
			end = frameStarts[frameIndex+1]
		}
		if _, _, complete := analyzeFrame(r.packets, start, end); !complete {
			continue
		}
		normalized = append(normalized, r.packets[start:end]...)
	}

	// 没有任何完整帧：回退原始数据，保持改动前“有包就发”的行为
	if len(normalized) == 0 {
		r.packets = original
		stats.Reverted = true
		stats.Kept = len(original)
		return stats
	}

	r.packets = normalized
	stats.Kept = len(normalized)
	return stats
}

// analyzeFrame 只读检查帧区间 [start,end) 是否完整：
// 帧内序列号连续、末包带 marker，返回首末序列号。
func analyzeFrame(packets []RTPPacketRecord, start, end int) (firstSeq, lastSeq uint16, complete bool) {
	if start < 0 || end <= start || end > len(packets) {
		return 0, 0, false
	}
	prevValid := false
	for i := start; i < end; i++ {
		seq, ok := rtpSequence(packets[i].Data)
		if !ok {
			return 0, 0, false
		}
		if !prevValid {
			firstSeq = seq
		} else if uint16(seq-lastSeq) != 1 {
			return 0, 0, false
		}
		lastSeq = seq
		prevValid = true
	}
	if !markerSet(packets[end-1].Data) {
		return 0, 0, false
	}
	return firstSeq, lastSeq, true
}

// 关键帧检测辅助：H.264 / H.265 NAL 类型
const (
	h264NalTypeIDR = 5
	h264NalTypeSPS = 7
	h264NalTypePPS = 8

	h265NalTypeBLA_W_LP   = 16
	h265NalTypeBLA_W_RADL = 17
	h265NalTypeBLA_N_LP   = 18
	h265NalTypeIDR_W_RADL = 19
	h265NalTypeIDR_N_LP   = 20
	h265NalTypeCRA_NUT    = 21
	h265NalTypeVPS        = 32
	h265NalTypeSPS        = 33
	h265NalTypePPS        = 34
)

// frameScanInfo 单个 PS 帧的关键帧特征
type frameScanInfo struct {
	start  int
	hasSPS bool
	hasPPS bool
	hasIDR bool

	h265VPS  bool
	h265SPS  bool
	h265PPS  bool
	h265IRAP bool
}

// AlignToKeyframe 丢弃文件开头到首个关键帧（H.264/H.265 随机访问点）帧之前的残留非关键帧数据，
// 使循环播放每一轮都从关键帧开始。找不到关键帧时保持原包不变并返回 (0,false)。
func (r *RTPDumpFile) AlignToKeyframe() (int, bool) {
	if len(r.packets) == 0 {
		return 0, false
	}
	psStart := []byte{0x00, 0x00, 0x01, 0xba}
	frames := make([]frameScanInfo, 0, 64)
	current := -1
	var payload []byte
	flush := func() {
		if current < 0 {
			return
		}
		info := frameScanInfo{start: current}
		scanNalTypes(payload, &info)
		frames = append(frames, info)
	}
	for i, record := range r.packets {
		offset, ok := rtpPayloadOffset(record.Data)
		if !ok || offset >= len(record.Data) {
			continue
		}
		p := record.Data[offset:]
		if bytes.HasPrefix(p, psStart) {
			flush()
			current = i
			payload = payload[:0]
		}
		if current < 0 {
			continue
		}
		payload = append(payload, p...)
	}
	flush()

	idrFrame := -1
	isH265 := false
	// 优先匹配 H.264 IDR，避免 H.265 头部启发式对 H.264 码流产生误判
	for i, frame := range frames {
		if frame.hasIDR {
			idrFrame = i
			break
		}
	}
	if idrFrame < 0 {
		for i, frame := range frames {
			if frame.h265IRAP && (frame.h265VPS || frame.h265SPS || frame.h265PPS) {
				idrFrame = i
				isH265 = true
				break
			}
		}
	}
	// H.265 的 VPS/SPS/PPS 可能在紧邻的前一个 PS 帧中
	if idrFrame < 0 {
		for i := 1; i < len(frames); i++ {
			if frames[i].h265IRAP && (frames[i-1].h265VPS || frames[i-1].h265SPS || frames[i-1].h265PPS) {
				idrFrame = i
				isH265 = true
				break
			}
		}
	}
	if idrFrame < 0 {
		return 0, false
	}

	startFrame := idrFrame
	if !isH265 {
		// H.264：SPS/PPS 与 IDR 分处相邻两个 PS 帧时，从配置帧开始以保留解码参数
		if (!frames[idrFrame].hasSPS || !frames[idrFrame].hasPPS) && idrFrame > 0 {
			prev := frames[idrFrame-1]
			if prev.hasSPS && prev.hasPPS && !prev.hasIDR {
				startFrame = idrFrame - 1
			}
		}
	} else {
		// H.265：VPS/SPS/PPS 与 IRAP 分处相邻两个 PS 帧时，从配置帧开始
		target := frames[idrFrame]
		if (!target.h265VPS || !target.h265SPS || !target.h265PPS) && idrFrame > 0 {
			prev := frames[idrFrame-1]
			if (prev.h265VPS || prev.h265SPS || prev.h265PPS) && !prev.h265IRAP {
				startFrame = idrFrame - 1
			}
		}
	}
	start := frames[startFrame].start
	if start <= 0 {
		return 0, true
	}
	r.packets = r.packets[start:]
	return start, true
}

// scanNalTypes 扫描一帧 PS 载荷中的 H.264 / H.265 NAL 单元类型
func scanNalTypes(payload []byte, info *frameScanInfo) {
	for i := 0; i+3 < len(payload); i++ {
		if payload[i] != 0 || payload[i+1] != 0 || payload[i+2] != 1 {
			continue
		}
		hdr := payload[i+3]

		// H.264 NAL 头（1 字节）
		if hdr&0x80 == 0 {
			switch hdr & 0x1f {
			case h264NalTypeIDR:
				info.hasIDR = true
			case h264NalTypeSPS:
				info.hasSPS = true
			case h264NalTypePPS:
				info.hasPPS = true
			}
		}

		// H.265 NAL 头（2 字节）：forbidden_zero_bit + nal_unit_type(6) + layer_id；
		// 第二字节低 3 位 temporal_id_plus1 必须非 0。
		if hdr&0x80 == 0 && hdr&0x01 == 0 && i+4 < len(payload) {
			temporalIDPlus1 := payload[i+4] & 0x07
			if temporalIDPlus1 != 0 {
				switch (hdr >> 1) & 0x3f {
				case h265NalTypeBLA_W_LP, h265NalTypeBLA_W_RADL, h265NalTypeBLA_N_LP,
					h265NalTypeIDR_W_RADL, h265NalTypeIDR_N_LP, h265NalTypeCRA_NUT:
					info.h265IRAP = true
				case h265NalTypeVPS:
					info.h265VPS = true
				case h265NalTypeSPS:
					info.h265SPS = true
				case h265NalTypePPS:
					info.h265PPS = true
				}
			}
		}
	}
}

// choosePrimarySSRC 选择主视频流 SSRC：优先平台协商值，否则包数最多者，
// 包数并列时取 SSRC 较小者，保证同一文件每次运行结果一致。
func choosePrimarySSRC(counts map[uint32]int, preferred uint32) (uint32, bool) {
	if preferred != 0 {
		if _, ok := counts[preferred]; ok {
			return preferred, true
		}
	}
	var primary uint32
	maxCount := -1
	for ssrc, count := range counts {
		if count > maxCount || (count == maxCount && ssrc < primary) {
			primary, maxCount = ssrc, count
		}
	}
	return primary, maxCount >= 0
}

// rtpPayloadOffset 计算 RTP 载荷偏移（考虑 CSRC 与扩展头）
func rtpPayloadOffset(data []byte) (int, bool) {
	if len(data) < 12 {
		return 0, false
	}
	offset := 12 + int(data[0]&0x0f)*4
	if offset > len(data) {
		return 0, false
	}
	if data[0]&0x10 != 0 { // 扩展头存在：4 字节头 + 4*length 字节内容
		if offset+4 > len(data) {
			return 0, false
		}
		extLength := int(data[offset+2])<<8 | int(data[offset+3])
		offset += 4 + extLength*4
		if offset > len(data) {
			return 0, false
		}
	}
	return offset, true
}

// isPSPackStart 判断 RTP 载荷是否以 PS pack 起始码（00 00 01 BA）开头
func isPSPackStart(data []byte) bool {
	offset, ok := rtpPayloadOffset(data)
	if !ok || len(data) < offset+4 {
		return false
	}
	return data[offset] == 0 && data[offset+1] == 0 && data[offset+2] == 1 && data[offset+3] == 0xba
}

// markerSet 判断 RTP 结束标记（marker）位
func markerSet(data []byte) bool {
	return len(data) >= 2 && data[1]&0x80 != 0
}

// rtpSequence 读取 RTP 序列号
func rtpSequence(data []byte) (uint16, bool) {
	if len(data) < 12 {
		return 0, false
	}
	return uint16(data[2])<<8 | uint16(data[3]), true
}

// GetHeader 获取文件头信息
func (r *RTPDumpFile) GetHeader() RTPDumpHeader {
	return r.header
}

// GetPackets 获取所有RTP包记录
func (r *RTPDumpFile) GetPackets() []RTPPacketRecord {
	return r.packets
}

// GetPacketCount 获取包总数
func (r *RTPDumpFile) GetPacketCount() int {
	return len(r.packets)
}

// GetDuration 获取总时长（微秒）
func (r *RTPDumpFile) GetDuration() uint32 {
	if len(r.packets) == 0 {
		return 0
	}
	return r.packets[len(r.packets)-1].PacketUsec
}

// GetStartTime 获取开始时间
func (r *RTPDumpFile) GetStartTime() time.Time {
	return time.Unix(int64(r.header.StartSec), int64(r.header.StartUsec)*1000)
}

// GetFileInfo 获取文件信息摘要
func (r *RTPDumpFile) GetFileInfo() FileInfo {
	return FileInfo{
		FilePath:    r.filePath,
		StartTime:   r.GetStartTime(),
		Duration:    time.Duration(r.GetDuration()) * time.Microsecond,
		PacketCount: r.GetPacketCount(),
		SourceIP:    r.header.SourceIP,
		SourcePort:  r.header.SourcePort,
	}
}

// FileInfo 文件信息结构
type FileInfo struct {
	FilePath    string        `json:"file_path"`
	StartTime   time.Time     `json:"start_time"`
	Duration    time.Duration `json:"duration"`
	PacketCount int           `json:"packet_count"`
	SourceIP    uint32        `json:"source_ip"`
	SourcePort  uint16        `json:"source_port"`
}

// RTPHeader RTP包头结构
type RTPHeader struct {
	Version     uint8  `json:"version"`
	Padding     bool   `json:"padding"`
	Extension   bool   `json:"extension"`
	CSRCCount   uint8  `json:"csrc_count"`
	Marker      bool   `json:"marker"`
	PayloadType uint8  `json:"payload_type"`
	Sequence    uint16 `json:"sequence"`
	Timestamp   uint32 `json:"timestamp"`
	SSRC        uint32 `json:"ssrc"`
}

// ParseRTPHeader 解析RTP包头
func ParseRTPHeader(data []byte) (*RTPHeader, error) {
	if len(data) < 12 {
		return nil, fmt.Errorf("RTP包头长度不足，至少需要12字节")
	}

	reader := bytes.NewReader(data)

	var firstByte uint8
	binary.Read(reader, binary.BigEndian, &firstByte)

	header := &RTPHeader{
		Version:   (firstByte >> 6) & 0x03,
		Padding:   (firstByte>>5)&0x01 != 0,
		Extension: (firstByte>>4)&0x01 != 0,
		CSRCCount: firstByte & 0x0F,
	}

	var secondByte uint8
	binary.Read(reader, binary.BigEndian, &secondByte)

	header.Marker = (secondByte>>7)&0x01 != 0
	header.PayloadType = secondByte & 0x7F

	binary.Read(reader, binary.BigEndian, &header.Sequence)
	binary.Read(reader, binary.BigEndian, &header.Timestamp)
	binary.Read(reader, binary.BigEndian, &header.SSRC)

	return header, nil
}

// ValidateRTPPacket 验证RTP包的有效性
func ValidateRTPPacket(data []byte) error {
	header, err := ParseRTPHeader(data)
	if err != nil {
		return err
	}

	// 验证RTP版本
	if header.Version != 2 {
		return fmt.Errorf("不支持的RTP版本: %d", header.Version)
	}

	// 计算预期的最小包长度
	minLength := 12 + int(header.CSRCCount)*4
	if header.Extension {
		minLength += 4 // 扩展头最小长度
	}

	if len(data) < minLength {
		return fmt.Errorf("RTP包长度不足，预期至少%d字节，实际%d字节", minLength, len(data))
	}

	return nil
}

// CreateRTPDump 创建新的rtpdump文件（用于测试）
func CreateRTPDump(filePath string, packets []RTPPacketRecord) error {
	file, err := os.Create(filePath)
	if err != nil {
		return fmt.Errorf("创建文件失败: %v", err)
	}
	defer file.Close()

	// 写入文本头部
	headerLine := "#!rtpplay1.0 192.168.1.1/6000\n"
	if _, err := file.WriteString(headerLine); err != nil {
		return fmt.Errorf("写入文本头部失败: %v", err)
	}

	// 写入二进制头部
	header := struct {
		StartSec   uint32
		StartUsec  uint32
		SourceIP   uint32
		SourcePort uint16
		Padding    uint16
	}{
		StartSec:   uint32(time.Now().Unix()),
		StartUsec:  0,
		SourceIP:   0xC0A80101, // 192.168.1.1
		SourcePort: 6000,
		Padding:    0,
	}

	if err := binary.Write(file, binary.BigEndian, &header); err != nil {
		return fmt.Errorf("写入二进制头部失败: %v", err)
	}

	// 写入RTP包记录
	for _, packet := range packets {
		// 计算记录总长度
		recordLength := uint16(8 + len(packet.Data)) // 8字节记录头 + 数据长度
		dataLength := uint16(len(packet.Data))

		// 写入记录头
		recordHeader := struct {
			Length     uint16
			LenBody    uint16
			PacketUsec uint32
		}{
			Length:     recordLength,
			LenBody:    dataLength,
			PacketUsec: packet.PacketUsec,
		}

		if err := binary.Write(file, binary.BigEndian, &recordHeader); err != nil {
			return fmt.Errorf("写入记录头失败: %v", err)
		}

		// 写入RTP包数据
		if _, err := file.Write(packet.Data); err != nil {
			return fmt.Errorf("写入RTP包数据失败: %v", err)
		}
	}

	return nil
}
