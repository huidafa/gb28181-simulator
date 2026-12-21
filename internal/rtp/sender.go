package rtp

import (
	"context"
	"fmt"
	"log"
	"net"
	"runtime"
	"sync"
	"time"

	"gb28181-camera-simulator/internal/config"
	"gb28181-camera-simulator/pkg/rtpdump"
)

// Sender RTP发送器
type Sender struct {
	config config.RTPConfig
	logger *log.Logger

	conn       *net.UDPConn
	targetAddr *net.UDPAddr

	rtpDump *rtpdump.RTPDumpFile

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	mu     sync.RWMutex

	isStreaming bool
	callbacks   Callbacks

	sessionSSRC uint32 // 当前会话协商的 SSRC，必须与 SDP 中的 y= 一致

	rawPacketCount int // 归一化前的原始抓包包数（用于统计对比）

	sourceFile string // 当前播放的 rtpdump 源文件路径

	// 时序控制
	startTime   time.Time
	baseOffset  uint32
	packetIndex int

	// 循环播放统计
	loopCount int       // 已完成的循环轮数
	totalSent int       // 总发送包数
	startedAt time.Time // 开始发送时间
}

// Callbacks RTP事件回调
type Callbacks struct {
	OnStreamStart func()
	OnStreamStop  func()
	OnError       func(error)
}

// playbackSource 当前循环播放的媒体源及其时序参数
type playbackSource struct {
	filePath        string
	dump            *rtpdump.RTPDumpFile
	rawPacketCount  int
	packets         []rtpdump.RTPPacketRecord
	firstPacketUsec uint32
	actualDuration  time.Duration
	tsSpan          uint32
}

// New 创建新的RTP发送器
func New(rtpConfig config.RTPConfig, logger *log.Logger) (*Sender, error) {
	sender := &Sender{
		config: rtpConfig,
		logger: logger,
	}

	return sender, nil
}

// SetCallbacks 设置回调函数
func (s *Sender) SetCallbacks(callbacks Callbacks) {
	s.callbacks = callbacks
}

// UpdateConfig 更新配置
func (s *Sender) UpdateConfig(rtpConfig config.RTPConfig) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.logger.Println("更新RTP配置...")
	s.config = rtpConfig

	// 如果正在发送流，需要重启
	if s.isStreaming {
		s.logger.Println("检测到流正在发送，将重启流以应用新配置")
		// 这里可以添加重启逻辑
	}

	s.logger.Println("RTP配置更新成功")
	return nil
}

// StartStream 开始发送RTP流，ssrc 为 SDP 中协商的媒体流 SSRC
func (s *Sender) StartStream(rtpdumpFile, targetIP string, targetPort int, ssrc uint32) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.isStreaming {
		return fmt.Errorf("RTP流已在发送中")
	}

	// SSRC 必须与 SDP 中协商的 y= 一致，不能为 0
	if ssrc == 0 {
		ssrc = s.config.SSRC
	}
	if ssrc == 0 {
		return fmt.Errorf("无效的SSRC: 平台未在INVITE中指定y=，且未配置缺省SSRC")
	}
	s.sessionSSRC = ssrc

	s.logger.Printf("开始发送RTP流，文件: %s, 目标: %s:%d, SSRC: %d\n", rtpdumpFile, targetIP, targetPort, ssrc)

	// 加载rtpdump文件并归一化为主视频流
	dump, rawCount, err := s.loadNormalizedDump(rtpdumpFile, ssrc)
	if err != nil {
		return err
	}
	s.rtpDump = dump
	s.rawPacketCount = rawCount
	s.sourceFile = rtpdumpFile

	// 解析目标地址
	targetAddr, err := net.ResolveUDPAddr("udp", fmt.Sprintf("%s:%d", targetIP, targetPort))
	if err != nil {
		return fmt.Errorf("解析目标地址失败: %v", err)
	}
	s.targetAddr = targetAddr

	// 创建UDP连接
	localAddr, err := net.ResolveUDPAddr("udp", fmt.Sprintf(":%d", s.config.LocalPort))
	if err != nil {
		return fmt.Errorf("解析本地地址失败: %v", err)
	}

	conn, err := net.ListenUDP("udp", localAddr)
	if err != nil {
		return fmt.Errorf("创建UDP连接失败: %v", err)
	}
	s.conn = conn

	// 初始化时序控制参数
	s.startTime = time.Now()
	s.baseOffset = 0
	s.packetIndex = 0
	s.loopCount = 0
	s.totalSent = 0
	s.startedAt = time.Now()

	if len(s.rtpDump.GetPackets()) > 0 {
		s.baseOffset = s.rtpDump.GetPackets()[0].PacketUsec
	}

	// 启动发送goroutine
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.wg.Add(1)
	go s.streamingLoop()

	s.isStreaming = true

	if s.callbacks.OnStreamStart != nil {
		s.callbacks.OnStreamStart()
	}

	s.logger.Println("RTP流发送已启动")
	return nil
}

// loadNormalizedDump 加载 rtpdump 文件并归一化为主视频流，返回 dump 与原始包数
func (s *Sender) loadNormalizedDump(rtpdumpFile string, ssrc uint32) (*rtpdump.RTPDumpFile, int, error) {
	dump, err := rtpdump.New(rtpdumpFile)
	if err != nil {
		return nil, 0, fmt.Errorf("加载rtpdump文件失败: %v", err)
	}

	// 现场抓包可能包含多路 SSRC 交织（例如同一设备先后/并行两个会话被抓进
	// 同一个文件）。平台侧只按 INVITE 协商的单个 SSRC 接收并维护单序列号空间，
	// 交织包会导致第二路被丢弃、PS 流不完整（表现为无法播放/取流无数据）。
	// 这里统一归一化为主视频流，保证发送给平台的是一条连续的单源 PS/RTP 流。
	// 平台协商的 ssrc 优先作为主视频流；归一化后若没有完整帧会自动回退原始包。
	normalizeStats := dump.NormalizeSingleSource(ssrc)
	if normalizeStats.Reverted {
		s.logger.Printf("警告: 归一化后没有可用的完整帧（原始 %d 包），已回退为原始 RTP 包发送", normalizeStats.Original)
	} else if dropped := normalizeStats.Dropped(); dropped > 0 {
		s.logger.Printf("抓包归一化: 原始 %d 包 -> 发送 %d 包（非主SSRC丢弃=%d，首段丢弃=%d，残缺帧丢弃=%d）",
			normalizeStats.Original, normalizeStats.Kept,
			normalizeStats.SsrcDropped, normalizeStats.HeadDropped, normalizeStats.FrameDropped)
	}
	if normalizeStats.Kept == 0 {
		return nil, 0, fmt.Errorf("rtpdump文件没有可发送的RTP包: %s", rtpdumpFile)
	}

	// 关键帧对齐：丢弃首个 H.264 IDR 或 H.265 IRAP 关键帧之前的残留非关键帧数据，
	// 保证循环播放每一轮都从关键帧开始，避免第二轮回到文件头时解出花屏。
	if removed, aligned := dump.AlignToKeyframe(); aligned {
		if removed > 0 {
			s.logger.Printf("关键帧对齐: 丢弃文件开头 %d 个非关键帧包，从首个关键帧（IDR/IRAP）开始循环播放（剩余 %d 包）",
				removed, dump.GetPacketCount())
		}
	} else {
		s.logger.Printf("警告: 未检测到 H.264/H.265 关键帧，仍按文件原始起点循环播放")
	}

	return dump, normalizeStats.Original, nil
}

// Stop 停止发送RTP流
func (s *Sender) Stop() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.isStreaming {
		s.logger.Println("RTP流未在发送，跳过停止操作")
		return nil // 不返回错误，因为这是正常情况
	}

	s.logger.Println("停止发送RTP流...")

	// 立即设置停止标志，防止新包发送
	s.isStreaming = false

	// 取消上下文，通知goroutine停止
	if s.cancel != nil {
		s.cancel()
		s.logger.Println("RTP停止信号已发送")
	}

	// 释放锁以允许goroutine正常退出
	s.mu.Unlock()

	// 等待goroutine结束，但设置超时
	done := make(chan struct{})
	go func() {
		s.wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		s.logger.Println("RTP发送goroutine已正常结束")
	case <-time.After(3 * time.Second):
		s.logger.Println("RTP发送goroutine停止超时，强制继续")
	}

	// 重新获取锁来清理资源
	s.mu.Lock()

	// 关闭连接
	if s.conn != nil {
		s.conn.Close()
		s.conn = nil
		s.logger.Println("UDP连接已关闭")
	}

	// 清理状态
	s.rtpDump = nil
	s.targetAddr = nil
	s.sourceFile = ""
	s.packetIndex = 0
	s.loopCount = 0
	s.totalSent = 0
	s.sessionSSRC = 0
	s.rawPacketCount = 0

	if s.callbacks.OnStreamStop != nil {
		s.callbacks.OnStreamStop()
	}

	s.logger.Println("RTP流发送已停止")
	return nil
}

// IsStreaming 检查是否正在发送流
func (s *Sender) IsStreaming() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.isStreaming
}

// GetStreamInfo 获取流信息
func (s *Sender) GetStreamInfo() StreamInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()

	info := StreamInfo{
		IsStreaming: s.isStreaming,
	}

	if s.rtpDump != nil {
		fileInfo := s.rtpDump.GetFileInfo()
		info.FileName = fileInfo.FilePath
		info.TotalPackets = fileInfo.PacketCount
		info.Duration = fileInfo.Duration
		info.PacketsSent = s.packetIndex
	}

	if s.targetAddr != nil {
		info.TargetAddress = s.targetAddr.String()
	}

	if s.isStreaming {
		info.ElapsedTime = time.Since(s.startTime)
	}

	return info
}

// StreamInfo 流信息结构
type StreamInfo struct {
	IsStreaming   bool          `json:"is_streaming"`
	FileName      string        `json:"file_name"`
	TargetAddress string        `json:"target_address"`
	TotalPackets  int           `json:"total_packets"`
	PacketsSent   int           `json:"packets_sent"`
	Duration      time.Duration `json:"duration"`
	ElapsedTime   time.Duration `json:"elapsed_time"`
}

// analyzeRTPDumpTiming 分析rtpdump文件时序特征（rtpplay -T模式）
func (s *Sender) analyzeRTPDumpTiming(packets []rtpdump.RTPPacketRecord, originalDuration time.Duration) time.Duration {
	if len(packets) == 0 {
		return originalDuration
	}

	// 分析时序特征
	firstTime := packets[0].PacketUsec
	lastTime := packets[len(packets)-1].PacketUsec
	actualSpan := lastTime - firstTime

	// 如果第一个包的时间戳为0，则总时长就是最后一个包的时间戳
	if firstTime == 0 {
		actualSpan = lastTime
	}

	// 计算包间隔统计（用于日志显示）
	zeroIntervals := 0
	totalIntervals := 0
	for i := 1; i < len(packets); i++ {
		interval := packets[i].PacketUsec - packets[i-1].PacketUsec
		if interval == 0 {
			zeroIntervals++
		}
		totalIntervals++
	}

	zeroRatio := float64(zeroIntervals) / float64(totalIntervals) * 100
	avgInterval := float64(actualSpan) / float64(len(packets)-1)

	s.logger.Printf("rtpplay -T模式时序分析: 包数=%d, 时间跨度=%d微秒(%.3f秒)",
		len(packets), actualSpan, float64(actualSpan)/1000000.0)
	s.logger.Printf("包间隔分布: 零间隔比例=%.1f%%, 平均间隔=%.2f微秒", zeroRatio, avgInterval)

	// 按照rtpplay -T模式，严格使用PacketUsec时序
	// 重要发现：PacketUsec记录的是毫秒，不是微秒！
	// 这解释了为什么10721 -> 10.721秒，不是10.721毫秒
	fileDurationMillis := time.Duration(actualSpan) * time.Millisecond
	s.logger.Printf("rtpplay -T模式: 严格按照抓包时序播放，文件时长=%.3f秒", fileDurationMillis.Seconds())

	return fileDurationMillis
}

// newPlaybackSource 基于已加载/归一化的 dump 构建播放源参数（时序、时长、时间戳跨度等）
func (s *Sender) newPlaybackSource(filePath string, dump *rtpdump.RTPDumpFile, rawPacketCount int) (*playbackSource, error) {
	if dump == nil {
		return nil, fmt.Errorf("rtpdump未加载")
	}

	packets := dump.GetPackets()
	if len(packets) == 0 {
		return nil, fmt.Errorf("rtpdump文件中没有RTP包")
	}
	s.logger.Printf("共有 %d 个RTP包需要发送", len(packets))

	// 获取文件信息
	fileInfo := dump.GetFileInfo()
	s.logger.Printf("文件信息: %s, 原始时长: %v", filePath, fileInfo.Duration)

	// 分析rtpdump时序特征（rtpplay -T模式）
	actualDuration := s.analyzeRTPDumpTiming(packets, fileInfo.Duration)

	// 获取第一个包的时间基准
	firstPacketUsec := packets[0].PacketUsec
	s.logger.Printf("第一个包时间戳: %d微秒, 最后一个包时间戳: %d微秒",
		firstPacketUsec, packets[len(packets)-1].PacketUsec)

	// 计算后续轮次续写时间戳所需的参数：
	// 第一轮保持原始 RTP 时间戳；第二轮起按 tsSpan 叠加偏移，
	// 使第二轮首包时间戳 = 第一轮末包时间戳 + 末帧间隔。
	firstTs, tsOK := rtpTimestamp(packets[0].Data)
	lastTs, lastOK := rtpTimestamp(packets[len(packets)-1].Data)
	var frameDelta uint32
	if lastOK {
		for i := len(packets) - 2; i >= 0; i-- {
			ts, ok := rtpTimestamp(packets[i].Data)
			if !ok {
				continue
			}
			if ts != lastTs {
				if lastTs > ts {
					frameDelta = lastTs - ts
				}
				break
			}
		}
	}
	var tsSpan uint32
	if tsOK && lastOK && len(packets) > 1 && lastTs >= firstTs {
		tsSpan = lastTs - firstTs
		if frameDelta > 0 {
			tsSpan += frameDelta
		}
	}
	if tsSpan == 0 {
		// 单包或全部时间戳相同（静态画面）时兜底为 90kHz 下 25fps 一帧，
		// 避免后续轮次时间戳完全不推进导致平台判定画面静止。
		tsSpan = 3600
		if frameDelta == 0 {
			frameDelta = 3600
		}
		s.logger.Printf("警告: 无法从文件推导循环时间戳跨度，使用兜底值 %d（90kHz/25fps）", tsSpan)
	}

	return &playbackSource{
		filePath:        filePath,
		dump:            dump,
		rawPacketCount:  rawPacketCount,
		packets:         packets,
		firstPacketUsec: firstPacketUsec,
		actualDuration:  actualDuration,
		tsSpan:          tsSpan,
	}, nil
}

// waitForSend 等待到计划发送时间，期间保持对停止信号的响应。
// 返回值 stopped=true 表示收到停止信号。
func (s *Sender) waitForSend(duration time.Duration) bool {
	if duration <= 0 {
		return false
	}
	if duration < 10*time.Millisecond {
		s.rtpplayPrecisionWait(duration)
		select {
		case <-s.ctx.Done():
			return true
		default:
			return false
		}
	}

	timer := time.NewTimer(duration)
	defer timer.Stop()
	select {
	case <-s.ctx.Done():
		return true
	case <-timer.C:
		return false
	}
}

// streamingLoop 流发送循环：首轮严格保持抓包原始序号/时间戳，
// 第二轮及以后从首轮末包开始连续续写，避免 SRS/平台在轮次边界停流。
func (s *Sender) streamingLoop() {
	defer s.wg.Done()

	s.logger.Println("开始RTP流发送循环 - rtpplay -T模式（首轮保持原始序号/时间戳，后续轮次连续续写）")

	source, err := s.newPlaybackSource(s.sourceFile, s.rtpDump, s.rawPacketCount)
	if err != nil {
		s.logger.Printf("加载播放源失败: %v\n", err)
		s.reportError(err)
		return
	}

	// 当前源每轮播放的排程起点；每轮顺延 actualDuration，保证与原始时序一致
	loopStartBase := time.Now()
	s.logger.Printf("播放会话开始时间: %v", loopStartBase.Format("2006-01-02 15:04:05.000"))
	loopIndex := 0

	// 第一轮保持抓包原始序号/时间戳；后续轮次按连续性续写
	rewrite := false
	var tsOffset uint32
	var lastSentSeq uint16

	for {
		if rewrite {
			s.logger.Printf("开始第%d轮播放，共%d个包（续写序号/时间戳: 起始seq=%d tsOffset=%d）",
				loopIndex+1, len(source.packets), lastSentSeq+1, tsOffset)
		} else {
			s.logger.Printf("开始第%d轮播放，共%d个包（首轮保持原始序号/时间戳）", loopIndex+1, len(source.packets))
		}
		loopStartTime := time.Now()
		nextSeq := lastSentSeq + 1 // 仅续写轮次使用

		for packetIndex := 0; packetIndex < len(source.packets); packetIndex++ {
			// 处理停止信号
			select {
			case <-s.ctx.Done():
				s.logger.Println("收到停止信号，退出流发送循环")
				return
			default:
			}

			packet := source.packets[packetIndex]

			// rtpplay -T模式：严格按照PacketUsec时间戳计算偏移
			// 重要发现：PacketUsec字段存储的是毫秒，不是微秒！
			// 包的时间偏移 = 当前包时间戳 - 第一个包时间戳
			var packetOffset time.Duration
			if source.firstPacketUsec == 0 {
				packetOffset = time.Duration(packet.PacketUsec) * time.Millisecond
			} else {
				relativeUsec := packet.PacketUsec - source.firstPacketUsec
				packetOffset = time.Duration(relativeUsec) * time.Millisecond
			}

			absoluteSendTime := loopStartBase.Add(packetOffset)

			now := time.Now()
			if absoluteSendTime.After(now) {
				if s.waitForSend(absoluteSendTime.Sub(now)) {
					s.logger.Println("收到停止信号，退出流发送循环")
					return
				}
			} else if delay := now.Sub(absoluteSendTime); delay > 10*time.Millisecond && packetIndex%500 == 0 {
				s.logger.Printf("包 %d 发送延迟: %v (轮次%d)", packetIndex+1, delay, loopIndex+1)
			}

			var seq uint16
			if rewrite {
				// 第二轮及以后：序号逐包递增，时间戳在原始值上叠加轮次偏移
				seq = nextSeq
				nextSeq++
				origTs, _ := rtpTimestamp(packet.Data)
				ts := origTs + tsOffset
				if err := s.sendPacketWithSeqTs(packet.Data, seq, ts); err != nil {
					s.logger.Printf("发送RTP包失败: %v", err)
					s.reportError(err)
					return
				}
			} else {
				// 第一轮：保持抓包原始序号与时间戳（用于还原问题现场）
				seq, _ = rtpSequence(packet.Data)
				if err := s.sendPacket(packet.Data); err != nil {
					s.logger.Printf("发送RTP包失败: %v", err)
					s.reportError(err)
					return
				}
			}
			lastSentSeq = seq

			// 更新统计
			s.mu.Lock()
			s.packetIndex = packetIndex + 1
			s.totalSent++
			s.mu.Unlock()
		}

		// 一轮播放完成
		s.mu.Lock()
		s.loopCount = loopIndex + 1
		s.packetIndex = 0 // 重置包索引用于下一轮
		s.mu.Unlock()

		// 记录本轮完成信息
		loopDuration := time.Since(loopStartTime)
		s.logger.Printf("第%d轮播放完成，耗时: %v，文件时长: %v", loopIndex+1, loopDuration, source.actualDuration)

		// 轮次推进：首轮结束后启用续写；后续每轮继续累加时间戳跨度
		if !rewrite {
			tsOffset = source.tsSpan
			rewrite = true
		} else {
			tsOffset += source.tsSpan
		}
		loopStartBase = loopStartBase.Add(source.actualDuration)
		loopIndex++

		// 检查停止信号
		select {
		case <-s.ctx.Done():
			s.logger.Println("收到停止信号，退出流发送循环")
			return
		default:
		}
	}
}

// rtpplayPrecisionWait 按照rtpplay标准的高精度等待
func (s *Sender) rtpplayPrecisionWait(duration time.Duration) {
	if duration <= 0 {
		return
	}

	// rtpplay的等待策略：
	// 1. 对于很短的等待（<1ms），使用微秒级精度的循环等待
	// 2. 对于中等等待（1-10ms），使用混合策略
	// 3. 对于较长等待（>10ms），使用传统 Sleep

	if duration < time.Millisecond {
		// 对于小于1ms的等待，使用高精度循环等待
		start := time.Now()
		for time.Since(start) < duration {
			// 每隔几个循环让出CPU，避免100%占用
			if time.Since(start) < duration-50*time.Microsecond {
				runtime.Gosched() // 让出时间片
			}
		}
	} else if duration < 10*time.Millisecond {
		// 对于1-10ms的等待，使用混合策略
		// 先Sleep大部分时间，再用高精度等待最后一点
		coarseDuration := duration - 500*time.Microsecond
		if coarseDuration > 0 {
			time.Sleep(coarseDuration)
		}
		// 最后500微秒用高精度等待
		start := time.Now()
		remainingDuration := duration - coarseDuration
		for time.Since(start) < remainingDuration {
			runtime.Gosched()
		}
	} else {
		// 对于大于10ms的等待，直接使用Sleep
		time.Sleep(duration)
	}
}

// sendPacket 发送单个RTP包（保留原始序列号与时间戳，仅按会话更新 SSRC/PT）
func (s *Sender) sendPacket(data []byte) error {
	return s.writeUDP(s.modifyRTPPacket(data))
}

// sendPacketWithSeqTs 发送单个RTP包，并按参数续写序列号与时间戳（第二轮及以后使用）
func (s *Sender) sendPacketWithSeqTs(data []byte, seq uint16, ts uint32) error {
	return s.writeUDP(s.modifyRTPPacketWithSeqTs(data, seq, ts))
}

func (s *Sender) writeUDP(modifiedData []byte) error {
	if _, err := s.conn.WriteToUDP(modifiedData, s.targetAddr); err != nil {
		return fmt.Errorf("UDP发送失败: %v", err)
	}
	return nil
}

// rtpSequence 读取 RTP 序列号
func rtpSequence(data []byte) (uint16, bool) {
	if len(data) < 12 {
		return 0, false
	}
	return uint16(data[2])<<8 | uint16(data[3]), true
}

// rtpTimestamp 读取 RTP 时间戳
func rtpTimestamp(data []byte) (uint32, bool) {
	if len(data) < 12 {
		return 0, false
	}
	return uint32(data[4])<<24 | uint32(data[5])<<16 | uint32(data[6])<<8 | uint32(data[7]), true
}

// modifyRTPPacket 复制 RTP 包并仅改写会话相关的 SSRC/载荷类型；
// 序列号与时间戳保持抓包原值，用于第一轮还原 rtpdump 现场。
func (s *Sender) modifyRTPPacket(data []byte) []byte {
	return s.buildOutgoingPacket(data, false, 0, 0)
}

// modifyRTPPacketWithSeqTs 复制 RTP 包，按参数续写序列号与时间戳，并同步 SSRC/PT。
func (s *Sender) modifyRTPPacketWithSeqTs(data []byte, seq uint16, ts uint32) []byte {
	return s.buildOutgoingPacket(data, true, seq, ts)
}

func (s *Sender) buildOutgoingPacket(data []byte, rewrite bool, seq uint16, ts uint32) []byte {
	// 创建数据副本以避免修改原始数据
	modifiedData := make([]byte, len(data))
	copy(modifiedData, data)

	if len(modifiedData) >= 12 {
		if rewrite {
			modifiedData[2] = byte(seq >> 8)
			modifiedData[3] = byte(seq)
			modifiedData[4] = byte(ts >> 24)
			modifiedData[5] = byte(ts >> 16)
			modifiedData[6] = byte(ts >> 8)
			modifiedData[7] = byte(ts)
		}

		// 会话协商出的 SSRC 优先，保证与 SDP 中的 y= 一致
		ssrc := s.sessionSSRC
		if ssrc == 0 {
			ssrc = s.config.SSRC
		}
		// 无有效 SSRC 时保持原 SSRC，避免写出 SSRC=0 的非法包
		if ssrc != 0 {
			modifiedData[8] = byte(ssrc >> 24)
			modifiedData[9] = byte(ssrc >> 16)
			modifiedData[10] = byte(ssrc >> 8)
			modifiedData[11] = byte(ssrc)
		}

		// 保留标记位，只修改载荷类型（字节1的低7位）
		if s.config.PayloadType >= 0 && s.config.PayloadType <= 127 {
			modifiedData[1] = (modifiedData[1] & 0x80) | byte(s.config.PayloadType)
		}
	}

	return modifiedData
}

// reportError 报告错误
func (s *Sender) reportError(err error) {
	if s.callbacks.OnError != nil {
		s.callbacks.OnError(err)
	}
}

// GetStatistics 获取发送统计信息
func (s *Sender) GetStatistics() interface{} {
	s.mu.RLock()
	defer s.mu.RUnlock()

	stats := Statistics{
		IsActive: s.isStreaming,
	}

	if s.rtpDump != nil {
		stats.PacketsPerLoop = s.rtpDump.GetPacketCount()
	}
	// 原始抓包包数（归一化前），便于和文件列表里的统计对照
	stats.PacketsPerLoopRaw = s.rawPacketCount

	// 循环播放统计
	stats.LoopCount = s.loopCount
	stats.TotalPacketsSent = s.totalSent
	stats.CurrentLoopPackets = s.packetIndex

	if s.isStreaming && !s.startedAt.IsZero() {
		stats.TotalRuntime = time.Since(s.startedAt)

		// 计算当前轮进度
		if stats.PacketsPerLoop > 0 {
			stats.CurrentLoopProgress = float64(s.packetIndex) / float64(stats.PacketsPerLoop) * 100
		}

		// 计算发送速率（包/秒）
		if stats.TotalRuntime.Seconds() > 0 {
			stats.SendRate = float64(s.totalSent) / stats.TotalRuntime.Seconds()
		}
	}

	return stats
}

// Statistics 发送统计信息
type Statistics struct {
	IsActive            bool          `json:"is_active"`             // 是否正在发送
	PacketsPerLoop      int           `json:"packets_per_loop"`      // 每轮循环实际发送包数（归一化后）
	PacketsPerLoopRaw   int           `json:"packets_per_loop_raw"`  // 原始抓包包数（归一化前）
	CurrentLoopPackets  int           `json:"current_loop_packets"`  // 当前轮已发送包数
	CurrentLoopProgress float64       `json:"current_loop_progress"` // 当前轮进度（百分比）
	LoopCount           int           `json:"loop_count"`            // 已完成的循环轮数
	TotalPacketsSent    int           `json:"total_packets_sent"`    // 累计发送包数
	TotalRuntime        time.Duration `json:"total_runtime"`         // 总运行时长
	SendRate            float64       `json:"send_rate"`             // 发送速率（包/秒）
}

// Pause 暂停发送（保留状态，可恢复）
func (s *Sender) Pause() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.isStreaming {
		return fmt.Errorf("RTP流未在发送")
	}

	s.logger.Println("暂停RTP流发送")

	if s.cancel != nil {
		s.cancel()
	}

	s.wg.Wait()

	// 不重置isStreaming状态，以便可以恢复
	s.logger.Println("RTP流发送已暂停")
	return nil
}

// Resume 恢复发送
//
// 注意：当前没有调用方。streamingLoop 每次进入都会从当前源首包重新排程，
// 且第一轮重新按抓包原始序号/时间戳发送。
func (s *Sender) Resume() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.isStreaming {
		return fmt.Errorf("RTP流未处于可恢复状态")
	}

	s.logger.Println("恢复RTP流发送")

	// 重新调整启动时间，考虑已发送的包
	if len(s.rtpDump.GetPackets()) > s.packetIndex && s.packetIndex > 0 {
		currentPacket := s.rtpDump.GetPackets()[s.packetIndex]
		elapsed := time.Duration(currentPacket.PacketUsec-s.baseOffset) * time.Microsecond
		s.startTime = time.Now().Add(-elapsed)
	}

	// 重新启动发送goroutine
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.wg.Add(1)
	go s.streamingLoop()

	s.logger.Println("RTP流发送已恢复")
	return nil
}
