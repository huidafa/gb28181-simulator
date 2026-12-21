package thumbnail

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sort"

	"gb28181-camera-simulator/pkg/rtpdump"
)

var (
	psPackStart    = []byte{0x00, 0x00, 0x01, 0xBA}
	nalStartPrefix = []byte{0x00, 0x00, 0x01}
)

func loadFilteredRTPPackets(filePath string) ([]rtpdump.RTPPacketRecord, error) {
	dump, err := rtpdump.New(filePath)
	if err != nil {
		return nil, fmt.Errorf("加载 rtpdump 失败: %w", err)
	}
	packets := filterPrimarySSRC(dump.GetPackets())
	packets = dedupeRTPPackets(packets)
	if len(packets) == 0 {
		return nil, fmt.Errorf("rtpdump 中没有 RTP 包")
	}
	return packets, nil
}

// visitKeyframesInFile 按帧顺序遍历关键帧候选，fn 返回 true 时提前结束。
// 返回 visited 表示是否至少发现过一个关键帧候选。
func visitKeyframesInFile(filePath string, fn func(codec string, annexB []byte) bool) (bool, error) {
	packets, err := loadFilteredRTPPackets(filePath)
	if err != nil {
		return false, err
	}
	visited := false
	visitGroups := func(groups [][]rtpdump.RTPPacketRecord) bool {
		return visitKeyframeCandidates(groups, func(codec string, annexB []byte) bool {
			visited = true
			return fn(codec, annexB)
		})
	}
	// 优先按 RTP 时间戳划分访问单元：同一帧可能被多个 RTP marker 拆成多段，
	// 也可能完全没有 marker，时间戳比 marker 更可靠。
	if tsGroups := groupByRTPTimestamp(packets); len(tsGroups) > 1 || (len(tsGroups) == 1 && countRTPMarkers(packets) > 1) {
		if visitGroups(tsGroups) {
			return visited, nil
		}
	}
	if hasRTPMarker(packets) {
		if visitGroups(groupByRTPMarker(packets)) {
			return visited, nil
		}
	}
	if visitGroups(groupByPSPack(packets)) {
		return visited, nil
	}
	return visited, nil
}

// extractKeyframeFromRTPDump 返回首个关键帧候选（兼容旧接口）。
func extractKeyframeFromRTPDump(filePath string) (string, []byte, error) {
	var codec string
	var annexB []byte
	_, err := visitKeyframesInFile(filePath, func(c string, a []byte) bool {
		codec, annexB = c, a
		return true
	})
	if err != nil {
		return "", nil, err
	}
	if annexB == nil {
		return "", nil, fmt.Errorf("未在文件开头找到可解码的关键帧")
	}
	return codec, annexB, nil
}

// visitKeyframeCandidates 从访问单元分组中依次提取关键帧 Annex-B 候选。
func visitKeyframeCandidates(groups [][]rtpdump.RTPPacketRecord, fn func(codec string, annexB []byte) bool) bool {
	var paramPrefix []byte
	for _, group := range groups {
		raw := concatRTPPayloadsInOrder(group)
		if idx := bytes.Index(raw, psPackStart); idx >= 0 {
			raw = raw[idx:]
		} else {
			continue
		}
		es := extractVideoES(raw)
		if len(es) == 0 {
			continue
		}
		info := analyzeElementaryStream(es)
		if !info.hasVCL && info.hasParamSet {
			paramPrefix = append(paramPrefix[:0], es...)
			continue
		}
		if !info.hasKeyframe {
			continue
		}
		// 同一时间戳组可能包含多个访问单元（例如多帧 timestamp 均为 0），
		// 按 AUD 拆分为独立访问单元，避免多帧拼接导致解码器报多张图像。
		for _, au := range splitAccessUnitsByAUD(es) {
			auInfo := analyzeElementaryStream(au)
			if !auInfo.hasKeyframe {
				continue
			}
			candidate := au
			if !auInfo.hasParamSet && len(paramPrefix) > 0 {
				candidate = append(append([]byte{}, paramPrefix...), au...)
			}
			codec, ok := detectKeyframe(candidate)
			if !ok {
				continue
			}
			if fn(codec, trimToFirstParameterSet(codec, candidate)) {
				return true
			}
		}
	}
	return false
}

// splitAccessUnitsByAUD 按访问单元分隔符（H.264 AUD type 9 / H.265 AUD type 35）
// 把 Annex-B 码流拆成多个访问单元；没有 AUD 时原样返回整段数据。
func splitAccessUnitsByAUD(data []byte) [][]byte {
	var cuts []int
	for i := 0; i+2 < len(data); {
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 {
			start := i
			if start > 0 && data[start-1] == 0 {
				start--
			}
			nalStart := i + 3
			if nalStart < len(data) && isAUDNAL(data[nalStart:]) {
				cuts = append(cuts, start)
			}
			i = nalStart
			continue
		}
		i++
	}
	if len(cuts) == 0 {
		return [][]byte{data}
	}
	var units [][]byte
	prev := 0
	for _, cut := range cuts {
		if cut > prev {
			units = append(units, data[prev:cut])
		}
		prev = cut
	}
	if prev < len(data) {
		units = append(units, data[prev:])
	}
	return units
}

func isAUDNAL(nal []byte) bool {
	if len(nal) == 0 || nal[0]&0x80 != 0 {
		return false
	}
	if len(nal) >= 2 {
		t265 := (nal[0] >> 1) & 0x3f
		layerID := (nal[0]&0x01)<<5 | nal[1]>>3
		tid := nal[1] & 0x07
		if layerID == 0 && tid != 0 && t265 == 35 {
			return true
		}
	}
	return nal[0]&0x1f == 9
}

func groupByRTPTimestamp(packets []rtpdump.RTPPacketRecord) [][]rtpdump.RTPPacketRecord {
	indexByTS := make(map[uint32]int)
	var groups [][]rtpdump.RTPPacketRecord
	for _, rec := range packets {
		if len(rec.Data) < 8 {
			continue
		}
		ts := binary.BigEndian.Uint32(rec.Data[4:8])
		if idx, ok := indexByTS[ts]; ok {
			groups[idx] = append(groups[idx], rec)
			continue
		}
		indexByTS[ts] = len(groups)
		groups = append(groups, []rtpdump.RTPPacketRecord{rec})
	}
	return groups
}

func groupByRTPMarker(packets []rtpdump.RTPPacketRecord) [][]rtpdump.RTPPacketRecord {
	var groups [][]rtpdump.RTPPacketRecord
	var cur []rtpdump.RTPPacketRecord
	for _, rec := range packets {
		if len(rec.Data) < 12 {
			continue
		}
		cur = append(cur, rec)
		if rec.Data[1]&0x80 != 0 {
			groups = append(groups, cur)
			cur = nil
		}
	}
	if len(cur) > 0 {
		groups = append(groups, cur)
	}
	return groups
}

func groupByPSPack(packets []rtpdump.RTPPacketRecord) [][]rtpdump.RTPPacketRecord {
	var groups [][]rtpdump.RTPPacketRecord
	for i := 0; i < len(packets); {
		if !isPSPackStart(packets[i].Data) {
			i++
			continue
		}
		j := i + 1
		for j < len(packets) && !isPSPackStart(packets[j].Data) {
			j++
		}
		groups = append(groups, packets[i:j])
		i = j
	}
	return groups
}

// trimToFirstParameterSet 丢弃关键帧前无法解析的前导 NAL（例如部分摄像头写入的
// 未做防竞争字节转义、会干扰 Annex-B 切分的 SEI），从首个 SPS/VPS 开始保留。
func trimToFirstParameterSet(codec string, data []byte) []byte {
	for i := 0; i+3 < len(data); {
		if data[i] != 0 || data[i+1] != 0 || data[i+2] != 1 {
			i++
			continue
		}
		b := data[i+3]
		if b&0x80 == 0 {
			matched := false
			switch codec {
			case "h264":
				matched = b&0x1f == 7 // SPS
			case "h265":
				if i+4 < len(data) {
					typ := (b >> 1) & 0x3f
					layerID := (b&0x01)<<5 | data[i+4]>>3
					tid := data[i+4] & 0x07
					matched = layerID == 0 && tid != 0 && typ >= 32 && typ <= 34
				}
			}
			if matched {
				start := i
				if start > 0 && data[start-1] == 0 {
					start--
				}
				return data[start:]
			}
		}
		i += 3
	}
	return data
}

// filterPrimarySSRC 过滤多 SSRC 交织抓包，仅保留包数最多的主视频流（并列取较小 SSRC）。
func filterPrimarySSRC(packets []rtpdump.RTPPacketRecord) []rtpdump.RTPPacketRecord {
	counts := make(map[uint32]int)
	for _, rec := range packets {
		if ssrc, ok := rtpSSRC(rec.Data); ok {
			counts[ssrc]++
		}
	}
	if len(counts) <= 1 {
		return packets
	}
	var primary uint32
	maxCount := -1
	for ssrc, count := range counts {
		if count > maxCount || (count == maxCount && ssrc < primary) {
			primary, maxCount = ssrc, count
		}
	}
	filtered := make([]rtpdump.RTPPacketRecord, 0, maxCount)
	for _, rec := range packets {
		if ssrc, ok := rtpSSRC(rec.Data); ok && ssrc == primary {
			filtered = append(filtered, rec)
		}
	}
	return filtered
}

// dedupeRTPPackets 去除相邻的完全重复 RTP 包（同 SSRC/序列号/时间戳/载荷），
// 某些镜像抓包会连续记录两份相同包，不去重会破坏 PS/NAL 数据连续性。
func dedupeRTPPackets(packets []rtpdump.RTPPacketRecord) []rtpdump.RTPPacketRecord {
	if len(packets) < 2 {
		return packets
	}
	out := make([]rtpdump.RTPPacketRecord, 0, len(packets))
	out = append(out, packets[0])
	prev := packets[0].Data
	prevStart, prevEnd, prevOK := rtpPayloadRange(prev)
	for _, rec := range packets[1:] {
		curStart, curEnd, curOK := rtpPayloadRange(rec.Data)
		if prevOK && curOK && len(prev) >= 12 && len(rec.Data) >= 12 &&
			prev[2] == rec.Data[2] && prev[3] == rec.Data[3] &&
			prev[4] == rec.Data[4] && prev[5] == rec.Data[5] &&
			prev[6] == rec.Data[6] && prev[7] == rec.Data[7] &&
			bytes.Equal(prev[prevStart:prevEnd], rec.Data[curStart:curEnd]) {
			continue
		}
		out = append(out, rec)
		prev = rec.Data
		prevStart, prevEnd, prevOK = curStart, curEnd, curOK
	}
	return out
}

// hasRTPMarker 判断批次中是否存在 RTP marker 标记。
func hasRTPMarker(packets []rtpdump.RTPPacketRecord) bool {
	return countRTPMarkers(packets) > 0
}

func countRTPMarkers(packets []rtpdump.RTPPacketRecord) int {
	count := 0
	for _, rec := range packets {
		if len(rec.Data) >= 2 && rec.Data[1]&0x80 != 0 {
			count++
		}
	}
	return count
}

// concatRTPPayloadsInOrder 按 RTP 序列号顺序拼接载荷，修复抓包内的乱序包。
func concatRTPPayloadsInOrder(records []rtpdump.RTPPacketRecord) []byte {
	type item struct {
		seq     uint16
		payload []byte
	}
	items := make([]item, 0, len(records))
	for _, rec := range records {
		start, end, ok := rtpPayloadRange(rec.Data)
		if !ok || start >= end {
			continue
		}
		seq := uint16(rec.Data[2])<<8 | uint16(rec.Data[3])
		items = append(items, item{seq: seq, payload: rec.Data[start:end]})
	}
	if len(items) == 0 {
		return nil
	}
	baseSeq := items[0].seq
	// 抓包起始包可能处于乱序位置，优先以 PS pack 起始包作为基准，
	// 避免按首个捕获包排序时把关键帧前的包排到末尾。
	for _, it := range items {
		if bytes.HasPrefix(it.payload, psPackStart) {
			baseSeq = it.seq
			break
		}
	}
	sort.SliceStable(items, func(i, j int) bool {
		return uint16(items[i].seq-baseSeq) < uint16(items[j].seq-baseSeq)
	})
	total := 0
	for _, it := range items {
		total += len(it.payload)
	}
	out := make([]byte, 0, total)
	for _, it := range items {
		out = append(out, it.payload...)
	}
	return out
}

// isPSPackStart 判断 RTP 载荷是否以 PS pack 起始码开头。
func isPSPackStart(data []byte) bool {
	start, end, ok := rtpPayloadRange(data)
	if !ok || start+len(psPackStart) > end {
		return false
	}
	return bytes.HasPrefix(data[start:end], psPackStart)
}

func rtpSSRC(data []byte) (uint32, bool) {
	if len(data) < 12 {
		return 0, false
	}
	return uint32(data[8])<<24 | uint32(data[9])<<16 | uint32(data[10])<<8 | uint32(data[11]), true
}

// rtpPayloadRange 返回 RTP 有效载荷区间 [start, end)，考虑 CSRC、扩展头与 padding。
// 部分摄像头会启用 RTP padding（P 位），末尾 padding 字节不属于 PS 数据，
// 不裁剪会在每个 RTP 包末尾混入垃圾字节并破坏码流。
func rtpPayloadRange(data []byte) (start, end int, ok bool) {
	offset, ok := rtpPayloadOffset(data)
	if !ok || offset > len(data) {
		return 0, 0, false
	}
	end = len(data)
	if data[0]&0x20 != 0 && end > offset {
		padLen := int(data[end-1])
		if padLen > end-offset {
			return offset, offset, true
		}
		end -= padLen
	}
	return offset, end, true
}

// rtpPayloadOffset 计算 RTP 载荷偏移（考虑 CSRC 与扩展头）。
func rtpPayloadOffset(data []byte) (int, bool) {
	if len(data) < 12 {
		return 0, false
	}
	offset := 12 + int(data[0]&0x0f)*4
	if offset > len(data) {
		return 0, false
	}
	if data[0]&0x10 != 0 {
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

// extractVideoES 从 PS 帧字节中提取视频 PES（stream_id 0xE0~0xEF）的载荷数据。
func extractVideoES(ps []byte) []byte {
	var out []byte
	for i := 0; i+6 <= len(ps); {
		idx := bytes.Index(ps[i:], nalStartPrefix)
		if idx < 0 {
			break
		}
		pos := i + idx
		if pos+4 > len(ps) {
			break
		}
		streamID := ps[pos+3]
		if streamID < 0xE0 || streamID > 0xEF {
			i = pos + 3
			continue
		}
		if pos+9 > len(ps) {
			break
		}
		pesLen := int(ps[pos+4])<<8 | int(ps[pos+5])
		headerLen := int(ps[pos+8])
		payloadStart := pos + 9 + headerLen
		if payloadStart > len(ps) {
			break
		}

		var payloadEnd int
		if pesLen > 0 {
			payloadEnd = pos + 6 + pesLen
			// 有些封装声明的 PES 长度偏大，越过下一个 PS/PES 头；
			// 截断到下一个边界，避免把包头混入视频 ES。
			if next := findNextPSBoundary(ps, payloadStart); next < payloadEnd {
				payloadEnd = next
			}
			if payloadEnd > len(ps) {
				payloadEnd = len(ps)
			}
			if payloadEnd < payloadStart {
				payloadEnd = payloadStart
			}
		} else {
			payloadEnd = findNextPSBoundary(ps, payloadStart)
		}
		if payloadEnd > payloadStart {
			out = append(out, ps[payloadStart:payloadEnd]...)
		}
		i = payloadEnd
	}
	return out
}

// findNextPSBoundary 查找下一个 PS/PES 起始码位置；NAL 头均小于 0x80，因此 >=0xBA 不会误判为 NAL 起始码。
func findNextPSBoundary(data []byte, start int) int {
	for i := start; i+3 < len(data); i++ {
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 && data[i+3] >= 0xBA {
			return i
		}
	}
	return len(data)
}

type elementaryInfo struct {
	hasParamSet bool
	hasVCL      bool
	hasKeyframe bool
}

// analyzeElementaryStream 扫描 Annex-B 码流中的参数集、VCL 与关键帧。
func analyzeElementaryStream(data []byte) elementaryInfo {
	var info elementaryInfo
	scanNALUnits(data, func(nal []byte) {
		if len(nal) < 1 {
			return
		}
		b0 := nal[0]
		if b0&0x80 != 0 {
			return
		}
		t264 := b0 & 0x1f
		if t264 >= 1 && t264 <= 5 {
			info.hasVCL = true
			if t264 == 5 {
				info.hasKeyframe = true
			}
		}
		if t264 == 7 || t264 == 8 {
			info.hasParamSet = true
		}
		if len(nal) >= 2 {
			t265 := (b0 >> 1) & 0x3f
			layerID := (b0&0x01)<<5 | nal[1]>>3
			tidPlus1 := nal[1] & 0x07
			if layerID == 0 && tidPlus1 != 0 {
				if t265 < 32 {
					info.hasVCL = true
				}
				if t265 >= 32 && t265 <= 34 {
					info.hasParamSet = true
				}
				if t265 >= 16 && t265 <= 21 {
					info.hasKeyframe = true
				}
			}
		}
	})
	return info
}

// detectKeyframe 扫描 Annex-B 码流，确定编码格式并判断是否已包含关键帧图像。
func detectKeyframe(data []byte) (string, bool) {
	var h264PS, h264IDR, h265PS, h265IRAP bool
	scanNALUnits(data, func(nal []byte) {
		if len(nal) < 1 {
			return
		}
		b0 := nal[0]
		if b0&0x80 != 0 {
			return
		}
		t264 := b0 & 0x1f
		if t264 == 7 || t264 == 8 {
			h264PS = true
		}
		if t264 == 5 {
			h264IDR = true
		}
		if len(nal) >= 2 {
			t265 := (b0 >> 1) & 0x3f
			layerID := (b0&0x01)<<5 | nal[1]>>3
			tidPlus1 := nal[1] & 0x07
			if layerID == 0 && tidPlus1 != 0 {
				if t265 >= 32 && t265 <= 34 {
					h265PS = true
				}
				if t265 >= 16 && t265 <= 21 {
					h265IRAP = true
				}
			}
		}
	})
	if h265PS {
		return "h265", h265IRAP
	}
	if h264PS {
		return "h264", h264IDR
	}
	return "", false
}

// scanNALUnits 按 Annex-B 起始码切分 NAL 单元（不含起始码，去除尾部补零）。
func scanNALUnits(data []byte, fn func(nal []byte)) {
	nalStart := -1
	for i := 0; i+2 < len(data); {
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 {
			if nalStart >= 0 {
				end := i
				for end > nalStart && data[end-1] == 0 {
					end--
				}
				if end > nalStart {
					fn(data[nalStart:end])
				}
			}
			i += 3
			nalStart = i
			continue
		}
		i++
	}
	if nalStart >= 0 && nalStart < len(data) {
		end := len(data)
		for end > nalStart && data[end-1] == 0 {
			end--
		}
		if end > nalStart {
			fn(data[nalStart:end])
		}
	}
}
