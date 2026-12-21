package file

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"gb28181-camera-simulator/internal/config"
	"gb28181-camera-simulator/pkg/rtpdump"
)

// Manager 文件管理器
type Manager struct {
	config config.FilesConfig
	logger *log.Logger

	files       map[string]*FileInfo
	currentFile string
	mu          sync.RWMutex
}

// FileInfo 文件信息
type FileInfo struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Path        string    `json:"path"`
	Size        int64     `json:"size"`
	UploadTime  time.Time `json:"upload_time"`
	PacketCount int       `json:"packet_count"`
	Duration    string    `json:"duration"`
	// 网络指标
	PacketLossCount int     `json:"packet_loss_count"` // 丢包数
	PacketLossRate  float64 `json:"packet_loss_rate"`  // 丢包率
	AvgJitter       float64 `json:"avg_jitter"`        // 平均抖动 (ms)
	MinJitter       float64 `json:"min_jitter"`        // 最小抖动 (ms)
	MaxJitter       float64 `json:"max_jitter"`        // 最大抖动 (ms)
	AvgDelay        float64 `json:"avg_delay"`         // 平均延迟 (ms)
	MinDelay        float64 `json:"min_delay"`         // 最小延迟 (ms)
	MaxDelay        float64 `json:"max_delay"`         // 最大延迟 (ms)
	OutOfOrderRate  float64 `json:"out_of_order_rate"` // 乱序率
	DuplicateRate   float64 `json:"duplicate_rate"`    // 重复包率
}

// MetadataFile represents the structure of metadata.json
type MetadataFile struct {
	Files       []*FileInfo `json:"files"`
	CurrentFile string      `json:"current_file"`
	LastUpdate  time.Time   `json:"last_update"`
}

// New 创建新的文件管理器
func New(filesConfig config.FilesConfig, logger *log.Logger) (*Manager, error) {
	manager := &Manager{
		config: filesConfig,
		logger: logger,
		files:  make(map[string]*FileInfo),
	}

	// 确保上传目录存在
	if err := os.MkdirAll(filesConfig.UploadDir, 0755); err != nil {
		return nil, fmt.Errorf("创建上传目录失败: %v", err)
	}

	// 尝试从metadata.json加载现有文件信息
	if err := manager.loadMetadata(); err != nil {
		manager.logger.Printf("加载metadata.json失败: %v\n", err)
		// 如果加载失败，扫描现有文件
		if err := manager.scanExistingFiles(); err != nil {
			logger.Printf("扫描现有文件失败: %v\n", err)
		}
	}

	logger.Println("文件管理器初始化成功")
	return manager, nil
}

// loadMetadata 从metadata.json加载文件信息
func (m *Manager) loadMetadata() error {
	metadataPath := filepath.Join(m.config.UploadDir, "metadata.json")

	// 检查metadata.json是否存在
	if _, err := os.Stat(metadataPath); os.IsNotExist(err) {
		return fmt.Errorf("metadata.json文件不存在")
	}

	// 读取metadata.json文件
	data, err := os.ReadFile(metadataPath)
	if err != nil {
		return fmt.Errorf("读取metadata.json失败: %v", err)
	}

	// 解析JSON
	var metadata MetadataFile
	if err := json.Unmarshal(data, &metadata); err != nil {
		return fmt.Errorf("解析metadata.json失败: %v", err)
	}

	// 将文件信息加载到内存中
	for _, file := range metadata.Files {
		// 检查文件是否真实存在
		if _, err := os.Stat(file.Path); err == nil {
			m.files[file.ID] = file
		} else {
			m.logger.Printf("文件不存在，跳过: %s\n", file.Path)
		}
	}

	m.currentFile = metadata.CurrentFile

	m.logger.Printf("从metadata.json加载了 %d 个文件\n", len(m.files))
	return nil
}

// saveMetadata 保存文件信息到metadata.json
func (m *Manager) saveMetadata() error {
	metadataPath := filepath.Join(m.config.UploadDir, "metadata.json")

	// 构造metadata结构
	files := make([]*FileInfo, 0, len(m.files))
	for _, file := range m.files {
		files = append(files, file)
	}

	metadata := MetadataFile{
		Files:       files,
		CurrentFile: m.currentFile,
		LastUpdate:  time.Now(),
	}

	// 序列化为JSON
	data, err := json.MarshalIndent(metadata, "", "  ")
	if err != nil {
		return fmt.Errorf("序列化metadata失败: %v", err)
	}

	// 写入文件
	if err := os.WriteFile(metadataPath, data, 0644); err != nil {
		return fmt.Errorf("写入metadata.json失败: %v", err)
	}

	return nil
}

// scanExistingFiles 扫描现有文件
func (m *Manager) scanExistingFiles() error {
	m.logger.Println("扫描现有rtpdump文件...")

	// 检查上传目录
	entries, err := os.ReadDir(m.config.UploadDir)
	if err != nil {
		return fmt.Errorf("读取上传目录失败: %v", err)
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		// 检查文件扩展名
		ext := strings.ToLower(filepath.Ext(entry.Name()))
		isRtpFile := ext == ".dump" || ext == ".rtp"
		if !isRtpFile {
			continue
		}

		// 获取文件信息
		filePath := filepath.Join(m.config.UploadDir, entry.Name())
		info, err := entry.Info()
		if err != nil {
			m.logger.Printf("获取文件信息失败 %s: %v\n", entry.Name(), err)
			continue
		}

		// 尝试解析rtpdump文件
		dump, err := rtpdump.New(filePath)
		if err != nil {
			m.logger.Printf("解析rtpdump文件失败 %s: %v\n", entry.Name(), err)
			continue
		}

		// 分析网络指标
		networkMetrics := m.analyzeNetworkMetrics(dump)

		// 创建文件信息
		fileInfo := &FileInfo{
			ID:              generateFileID(),
			Name:            entry.Name(),
			Path:            filePath,
			Size:            info.Size(),
			UploadTime:      info.ModTime(),
			PacketCount:     dump.GetPacketCount(),
			Duration:        dump.GetFileInfo().Duration.String(),
			PacketLossCount: networkMetrics.PacketLossCount,
			PacketLossRate:  networkMetrics.PacketLossRate,
			AvgJitter:       networkMetrics.AvgJitter,
			MinJitter:       networkMetrics.MinJitter,
			MaxJitter:       networkMetrics.MaxJitter,
			AvgDelay:        networkMetrics.AvgDelay,
			MinDelay:        networkMetrics.MinDelay,
			MaxDelay:        networkMetrics.MaxDelay,
			OutOfOrderRate:  networkMetrics.OutOfOrderRate,
			DuplicateRate:   networkMetrics.DuplicateRate,
		}

		m.files[fileInfo.ID] = fileInfo
		m.logger.Printf("发现rtpdump文件: %s (%d包)\n", entry.Name(), fileInfo.PacketCount)

		// 打印网络指标到控制台
		m.logger.Printf("网络指标分析结果:\n"+
			"  丢包数: %d\n"+
			"  丢包率: %.2f%%\n"+
			"  平均抖动: %.2f ms\n"+
			"  最小抖动: %.2f ms\n"+
			"  最大抖动: %.2f ms\n"+
			"  平均延迟: %.2f ms\n"+
			"  最小延迟: %.2f ms\n"+
			"  最大延迟: %.2f ms\n"+
			"  乱序率: %.2f%%\n"+
			"  重复包率: %.2f%%\n",
			networkMetrics.PacketLossCount,
			networkMetrics.PacketLossRate*100,
			networkMetrics.AvgJitter,
			networkMetrics.MinJitter,
			networkMetrics.MaxJitter,
			networkMetrics.AvgDelay,
			networkMetrics.MinDelay,
			networkMetrics.MaxDelay,
			networkMetrics.OutOfOrderRate*100,
			networkMetrics.DuplicateRate*100)

		// 设置第一个文件为当前文件
		if m.currentFile == "" {
			m.currentFile = fileInfo.ID
		}
	}

	// 保存到metadata.json
	if err := m.saveMetadata(); err != nil {
		m.logger.Printf("保存metadata.json失败: %v\n", err)
	}

	m.logger.Printf("扫描完成，共发现 %d 个rtpdump文件\n", len(m.files))
	return nil
}

// UploadFile 上传文件
func (m *Manager) UploadFile(filename string, data io.Reader) (*FileInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.logger.Printf("开始上传文件: %s\n", filename)

	// 检查文件扩展名
	if !m.isAllowedExtension(filename) {
		return nil, fmt.Errorf("不支持的文件扩展名，允许的扩展名: %v", m.config.AllowedExtensions)
	}

	// 生成唯一的文件ID和路径
	fileID := generateFileID()
	filePath := filepath.Join(m.config.UploadDir, filename)

	// 检查文件是否已存在
	if _, err := os.Stat(filePath); !os.IsNotExist(err) {
		return nil, fmt.Errorf("文件 %s 已存在", filename)
	}

	// 创建文件
	file, err := os.Create(filePath)
	if err != nil {
		return nil, fmt.Errorf("创建文件失败: %v", err)
	}

	// 复制数据到文件，同时计算文件大小和校验和
	hasher := sha256.New()
	writer := io.MultiWriter(file, hasher)

	written, err := io.Copy(writer, data)
	file.Close()

	if err != nil {
		os.Remove(filePath) // 清理失败的文件
		return nil, fmt.Errorf("写入文件失败: %v", err)
	}

	// 检查文件大小限制
	if err := m.checkFileSizeLimit(written); err != nil {
		os.Remove(filePath) // 清理过大的文件
		return nil, err
	}

	// 分析文件内容
	fileInfo, err := m.analyzeFile(filePath)
	if err != nil {
		m.logger.Printf("分析文件失败，但保留文件: %v\n", err)
		fileInfo = &FileInfo{
			ID:         fileID,
			Name:       filename,
			Path:       filePath,
			UploadTime: time.Now(),
			Size:       written,
		}
	} else {
		fileInfo.ID = fileID
	}

	// 添加到元数据
	m.files[fileInfo.ID] = fileInfo

	// 如果这是第一个有效文件，设为当前文件
	if m.currentFile == "" {
		m.currentFile = fileID
	}

	// 保存到metadata.json
	if err := m.saveMetadata(); err != nil {
		m.logger.Printf("保存metadata.json失败: %v\n", err)
	}

	m.logger.Printf("文件上传成功: %s (ID: %s)\n", filename, fileID)
	return fileInfo, nil
}

// DeleteFile 删除文件
func (m *Manager) DeleteFile(fileID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.logger.Printf("删除文件: %s\n", fileID)

	file, exists := m.files[fileID]
	if !exists {
		return fmt.Errorf("文件不存在: %s", fileID)
	}

	// 检查文件是否正在被使用（发送RTP流）
	// 这需要外部传入检查函数来确定文件是否正在使用
	// 为了简单起见，我们假设调用者已经确保文件未被使用

	// 如果是当前文件，需要切换到其他文件
	if m.currentFile == fileID {
		m.switchToAlternativeFile(fileID)
	}

	// 删除物理文件
	if err := os.Remove(file.Path); err != nil {
		m.logger.Printf("删除物理文件失败: %v\n", err)
		// 继续删除元数据，即使物理文件删除失败
	}

	// 删除元数据
	delete(m.files, fileID)

	// 保存到metadata.json
	if err := m.saveMetadata(); err != nil {
		m.logger.Printf("保存metadata.json失败: %v\n", err)
	}

	m.logger.Printf("文件删除成功: %s\n", fileID)
	return nil
}

// SwitchFile 切换当前文件
func (m *Manager) SwitchFile(fileID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.logger.Printf("切换当前文件: %s\n", fileID)

	if _, exists := m.files[fileID]; !exists {
		return fmt.Errorf("文件不存在: %s", fileID)
	}

	m.currentFile = fileID

	// 保存到metadata.json
	if err := m.saveMetadata(); err != nil {
		m.logger.Printf("保存metadata.json失败: %v\n", err)
	}

	m.logger.Printf("文件切换成功: %s\n", fileID)
	return nil
}

// UpdateConfig 更新配置
func (m *Manager) UpdateConfig(filesConfig config.FilesConfig) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.logger.Println("更新文件配置...")

	// 保存旧配置
	oldConfig := m.config
	m.config = filesConfig

	// 确保新的上传目录存在
	if err := os.MkdirAll(filesConfig.UploadDir, 0755); err != nil {
		m.config = oldConfig // 回滚
		return fmt.Errorf("创建上传目录失败: %v", err)
	}

	// 保存到metadata.json
	if err := m.saveMetadata(); err != nil {
		m.logger.Printf("保存metadata.json失败: %v\n", err)
	}

	m.logger.Println("文件配置更新成功")
	return nil
}

// GetFileList 获取文件列表
func (m *Manager) GetFileList() interface{} {
	m.mu.RLock()
	defer m.mu.RUnlock()

	files := make([]FileInfo, 0, len(m.files))
	for _, file := range m.files {
		files = append(files, *file)
	}

	return files
}

// GetCurrentFile 获取当前文件路径
func (m *Manager) GetCurrentFile() string {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.currentFile == "" {
		return ""
	}

	fileInfo, ok := m.files[m.currentFile]
	if !ok {
		return ""
	}

	return fileInfo.Path
}

// ResolveSource 解析通道视频源（文件名/文件ID/路径），为空时返回当前默认文件路径
func (m *Manager) ResolveSource(source string) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	source = strings.TrimSpace(source)
	if source == "" {
		if m.currentFile == "" {
			return "", fmt.Errorf("没有可用的rtpdump文件")
		}
		fileInfo, ok := m.files[m.currentFile]
		if !ok {
			return "", fmt.Errorf("当前文件不存在: %s", m.currentFile)
		}
		return fileInfo.Path, nil
	}

	if fileInfo, ok := m.files[source]; ok {
		return fileInfo.Path, nil
	}
	for _, fileInfo := range m.files {
		if fileInfo.Name == source || filepath.Base(fileInfo.Name) == filepath.Base(source) || fileInfo.Path == source {
			return fileInfo.Path, nil
		}
	}

	// 允许直接指定存在的外部文件路径
	if info, err := os.Stat(source); err == nil && !info.IsDir() {
		if abs, absErr := filepath.Abs(source); absErr == nil {
			return abs, nil
		}
		return source, nil
	}

	return "", fmt.Errorf("视频源文件不存在: %s", source)
}

// GetFileInfo 获取指定文件信息
func (m *Manager) GetFileInfo(fileID string) (*FileInfo, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()

	fileInfo, ok := m.files[fileID]
	if !ok {
		return nil, fmt.Errorf("文件不存在: %s", fileID)
	}

	fileCopy := *fileInfo
	return &fileCopy, nil
}

// 辅助方法

// isAllowedExtension 检查文件扩展名是否允许
func (m *Manager) isAllowedExtension(filename string) bool {
	ext := strings.ToLower(filepath.Ext(filename))
	for _, allowed := range m.config.AllowedExtensions {
		if ext == strings.ToLower(allowed) {
			return true
		}
	}
	return false
}

// checkFileSizeLimit 检查文件大小限制
func (m *Manager) checkFileSizeLimit(size int64) error {
	// 如果配置为无限制，只检查rtpdump格式符合性
	if m.config.MaxFileSize == "unlimited" || m.config.MaxFileSize == "no-limit" {
		m.logger.Println("文件大小限制已禁用，只检查rtpdump格式符合性")
		return nil
	}

	// 解析大小限制
	limit, err := parseSizeLimit(m.config.MaxFileSize)
	if err != nil {
		return fmt.Errorf("解析文件大小限制失败: %v", err)
	}

	if size > limit {
		return fmt.Errorf("文件大小超出限制: %d bytes > %d bytes", size, limit)
	}

	return nil
}

// NetworkMetrics 网络指标结构
type NetworkMetrics struct {
	PacketLossCount int     // 丢包数
	PacketLossRate  float64 // 丢包率
	AvgJitter       float64 // 平均抖动 (ms)
	MinJitter       float64 // 最小抖动 (ms)
	MaxJitter       float64 // 最大抖动 (ms)
	AvgDelay        float64 // 平均延迟 (ms)
	MinDelay        float64 // 最小延迟 (ms)
	MaxDelay        float64 // 最大延迟 (ms)
	OutOfOrderRate  float64 // 乱序率
	DuplicateRate   float64 // 重复包率
}

// analyzeNetworkMetrics 分析网络指标
func (m *Manager) analyzeNetworkMetrics(dump *rtpdump.RTPDumpFile) NetworkMetrics {
	packets := dump.GetPackets()
	metrics := NetworkMetrics{}

	if len(packets) == 0 {
		return metrics
	}

	// 初始化抖动和延迟计算相关变量
	var totalJitter, totalDelay float64
	var minJitter, maxJitter float64 = -1, -1
	var minDelay, maxDelay float64 = -1, -1
	jitterCount, delayCount := 0, 0

	// 用于检测乱序和重复包
	type SequenceInfo struct {
		Count     int
		LastIndex int
		Timestamp uint32
	}
	sequenceTracker := make(map[uint16]*SequenceInfo)
	outOfOrderCount := 0

	// 用于RFC 3550标准丢包率计算
	var (
		baseSeq     uint16 // 基准序列号（第一个包）
		maxSeq      uint16 // 最大序列号
		cycles      uint32 // 序列号翻转周期计数
		received    int    // 接收到的包数（去重）
		expected    int    // 期望的包数
		firstPacket = true
	)

	// 遍历所有包计算指标
	for i, packet := range packets {
		// 解析RTP包头获取序列号
		if len(packet.Data) < 12 {
			continue // 跳过无效包
		}

		// 序列号在字节2-3 (big endian)
		sequence := uint16(packet.Data[2])<<8 | uint16(packet.Data[3])

		// 初始化序列号跟踪
		if firstPacket {
			baseSeq = sequence
			maxSeq = sequence
			received = 1
			firstPacket = false
		} else {
			// RFC 3550标准序列号差异计算
			udiff := (sequence - maxSeq) & 0xffff // 无符号差异，处理翻转

			// 检测序列号翻转 (RFC 3550 A.1)
			if udiff < 0x8000 { // 正常递增或小范围乱序
				if sequence > maxSeq { // 新的最大序列号
					maxSeq = sequence
				}
			} else { // 序列号翻转
				// 检测到翻转 (如 65535->0)
				cycles += 0x10000 // 增加一个完整周期 (2^16)
				m.logger.Printf("检测到序列号翻转: 从 %d 到 %d", maxSeq, sequence)
				maxSeq = sequence
			}

			// 更新接收计数（去重）
			if seqInfo, exists := sequenceTracker[sequence]; !exists ||
				(exists && int64(packet.PacketUsec)-int64(seqInfo.Timestamp) > 500) {
				// 新序列号或时间间隔足够大的相同序列号
				received++
			}
		}

		// 检查重复包
		if seqInfo, exists := sequenceTracker[sequence]; exists {
			// 检查时间窗口：同一序列号在合理时间间隔内出现才认为是重复
			timeGap := int64(packet.PacketUsec) - int64(seqInfo.Timestamp)

			// 500毫秒内出现的相同序列号认为是重复
			if timeGap < 500 && timeGap >= 0 {
				seqInfo.Count++
				m.logger.Printf("检测到重复包：序列号 %d，时间间隔 %dms", sequence, timeGap)
			} else {
				// 时间间隔太大，可能是新的包或回绕后的相同序列号，重置计数
				seqInfo.Count = 1
				seqInfo.Timestamp = packet.PacketUsec
			}
			seqInfo.LastIndex = i
		} else {
			// 新序列号，记录信息
			sequenceTracker[sequence] = &SequenceInfo{
				Count:     1,
				LastIndex: i,
				Timestamp: packet.PacketUsec,
			}
		}

		// 检查乱序
		if i > 0 {
			// 获取前一个包的序列号
			prevSeq := uint16(packets[i-1].Data[2])<<8 | uint16(packets[i-1].Data[3])

			// 检测乱序：当前序列号小于前一个序列号，且差异不是由于翻转
			diff := int32(sequence) - int32(prevSeq)
			if diff < 0 && diff > -30000 { // 不是由于翻转导致的差异
				// 检查时间戳确认是否为真正的乱序
				timeDiff := int64(packet.PacketUsec) - int64(packets[i-1].PacketUsec)

				// 如果时间戳也是逆序的，才是真正的乱序
				if timeDiff < 0 {
					outOfOrderCount++
					m.logger.Printf("检测到乱序包：序列号 %d→%d，时间戳差异 %dms",
						prevSeq, sequence, timeDiff)
				}
			}
		}

		// 计算抖动 (相邻包的时间差)
		if i > 0 {
			// PacketUsec字段存储的是毫秒
			timeDiff := float64(packet.PacketUsec - packets[i-1].PacketUsec)
			jitter := math.Abs(timeDiff)

			totalJitter += jitter
			jitterCount++

			// 更新最小/最大抖动
			if minJitter == -1 || jitter < minJitter {
				minJitter = jitter
			}
			if maxJitter == -1 || jitter > maxJitter {
				maxJitter = jitter
			}
		}

		// 计算延迟 (相对于第一个包的时间)
		if i > 0 {
			delay := float64(packet.PacketUsec - packets[0].PacketUsec)

			totalDelay += delay
			delayCount++

			// 更新最小/最大延迟
			if minDelay == -1 || delay < minDelay {
				minDelay = delay
			}
			if maxDelay == -1 || delay > maxDelay {
				maxDelay = delay
			}
		}
	}

	// 计算平均抖动
	if jitterCount > 0 {
		metrics.AvgJitter = totalJitter / float64(jitterCount)
	}

	// 设置最小/最大抖动
	if minJitter != -1 {
		metrics.MinJitter = minJitter
	}
	if maxJitter != -1 {
		metrics.MaxJitter = maxJitter
	}

	// 计算平均延迟
	if delayCount > 0 {
		metrics.AvgDelay = totalDelay / float64(delayCount)
	}

	// 设置最小/最大延迟
	if minDelay != -1 {
		metrics.MinDelay = minDelay
	}
	if maxDelay != -1 {
		metrics.MaxDelay = maxDelay
	}

	// 计算乱序率
	if len(packets) > 1 {
		metrics.OutOfOrderRate = float64(outOfOrderCount) / float64(len(packets))
	}

	// 计算重复包率
	totalDuplicates := 0
	for _, seqInfo := range sequenceTracker {
		if seqInfo.Count > 1 {
			totalDuplicates += seqInfo.Count - 1 // 减1是因为第一个包不算重复
		}
	}
	if len(packets) > 0 {
		metrics.DuplicateRate = float64(totalDuplicates) / float64(len(packets))
		m.logger.Printf("重复包统计: 总重复包数=%d, 重复包率=%.2f%%",
			totalDuplicates, metrics.DuplicateRate*100)
	}

	// 计算丢包率 - 使用RFC 3550标准算法
	if !firstPacket { // 确保至少有一个包
		// 计算期望的包数 (RFC 3550 A.3)
		// expected = extended highest sequence - initial sequence + 1
		extended_max := uint32(cycles) + uint32(maxSeq)
		expected = int(extended_max - uint32(baseSeq) + 1)

		// 计算丢包数和丢包率
		if expected > received {
			metrics.PacketLossCount = expected - received
			metrics.PacketLossRate = float64(metrics.PacketLossCount) / float64(expected)
		} else {
			// 没有丢包或由于重复包导致received > expected
			metrics.PacketLossCount = 0
			metrics.PacketLossRate = 0
		}

		// 记录调试信息
		m.logger.Printf("RFC 3550丢包统计: 基准序列号=%d, 最大序列号=%d, 翻转周期=%d, "+
			"期望包数=%d, 实际接收包数=%d, 丢包数=%d, 丢包率=%.2f%%",
			baseSeq, maxSeq, cycles/0x10000, expected, received,
			metrics.PacketLossCount, metrics.PacketLossRate*100)
	}

	return metrics
}

// analyzeFile 分析文件内容
func (m *Manager) analyzeFile(filePath string) (*FileInfo, error) {
	// 获取文件信息
	info, err := os.Stat(filePath)
	if err != nil {
		return nil, fmt.Errorf("获取文件信息失败: %v", err)
	}

	// 尝试解析为rtpdump格式
	dump, err := rtpdump.New(filePath)
	if err != nil {
		m.logger.Printf("文件 %s 解析失败: %v\n", filePath, err)
		return nil, fmt.Errorf("不是有效的rtpdump文件: %v", err)
	}

	// 检查是否有RTP包
	if dump.GetPacketCount() == 0 {
		m.logger.Printf("文件 %s 中没有RTP包\n", filePath)
		return nil, fmt.Errorf("文件中没有RTP包")
	}

	// 分析网络指标
	networkMetrics := m.analyzeNetworkMetrics(dump)

	fileInfo := &FileInfo{
		Name:            filepath.Base(filePath),
		Path:            filePath,
		Size:            info.Size(),
		UploadTime:      info.ModTime(),
		PacketCount:     dump.GetPacketCount(),
		Duration:        dump.GetFileInfo().Duration.String(),
		PacketLossCount: networkMetrics.PacketLossCount,
		PacketLossRate:  networkMetrics.PacketLossRate,
		AvgJitter:       networkMetrics.AvgJitter,
		MinJitter:       networkMetrics.MinJitter,
		MaxJitter:       networkMetrics.MaxJitter,
		AvgDelay:        networkMetrics.AvgDelay,
		MinDelay:        networkMetrics.MinDelay,
		MaxDelay:        networkMetrics.MaxDelay,
		OutOfOrderRate:  networkMetrics.OutOfOrderRate,
		DuplicateRate:   networkMetrics.DuplicateRate,
	}

	m.logger.Printf("解析rtpdump文件成功: %s, 包数: %d, 时长: %v\n",
		filePath, fileInfo.PacketCount, fileInfo.Duration)

	// 打印网络指标到控制台
	m.logger.Printf("网络指标分析结果:\n"+
		"  丢包数: %d\n"+
		"  丢包率: %.2f%%\n"+
		"  平均抖动: %.2f ms\n"+
		"  最小抖动: %.2f ms\n"+
		"  最大抖动: %.2f ms\n"+
		"  平均延迟: %.2f ms\n"+
		"  最小延迟: %.2f ms\n"+
		"  最大延迟: %.2f ms\n"+
		"  乱序率: %.2f%%\n"+
		"  重复包率: %.2f%%\n",
		networkMetrics.PacketLossCount,
		networkMetrics.PacketLossRate*100,
		networkMetrics.AvgJitter,
		networkMetrics.MinJitter,
		networkMetrics.MaxJitter,
		networkMetrics.AvgDelay,
		networkMetrics.MinDelay,
		networkMetrics.MaxDelay,
		networkMetrics.OutOfOrderRate*100,
		networkMetrics.DuplicateRate*100)

	return fileInfo, nil
}

// switchToAlternativeFile 切换到替代文件
func (m *Manager) switchToAlternativeFile(excludeFileID string) {
	for fileID := range m.files {
		if fileID != excludeFileID {
			m.currentFile = fileID
			m.logger.Printf("自动切换到文件: %s\n", fileID)

			// 保存到metadata.json
			if err := m.saveMetadata(); err != nil {
				m.logger.Printf("保存metadata.json失败: %v\n", err)
			}

			return
		}
	}

	m.logger.Println("没有可用的替代文件")
	m.currentFile = ""

	// 保存到metadata.json
	if err := m.saveMetadata(); err != nil {
		m.logger.Printf("保存metadata.json失败: %v\n", err)
	}
}

// MigrateFiles 迁移文件到新目录
func (m *Manager) MigrateFiles(newDir string) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	oldDir := m.config.UploadDir
	m.logger.Printf("迁移文件从 %s 到 %s\n", oldDir, newDir)

	// 确保新目录存在
	if err := os.MkdirAll(newDir, 0755); err != nil {
		return fmt.Errorf("创建新目录失败: %v", err)
	}

	// 迁移每个文件
	for _, fileInfo := range m.files {
		oldPath := fileInfo.Path
		newPath := filepath.Join(newDir, fileInfo.Name)

		if err := os.Rename(oldPath, newPath); err != nil {
			return fmt.Errorf("迁移文件 %s 失败: %v", oldPath, err)
		}

		fileInfo.Path = newPath
	}

	// 更新配置
	m.config.UploadDir = newDir

	// 保存到metadata.json
	if err := m.saveMetadata(); err != nil {
		m.logger.Printf("保存metadata.json失败: %v\n", err)
	}

	m.logger.Printf("文件迁移完成\n")
	return nil
}

// 辅助函数

// generateFileID 生成唯一的文件ID
func generateFileID() string {
	return fmt.Sprintf("file_%d", time.Now().UnixNano())
}

// parseSizeLimit 解析大小字符串（如"100MB"）
func parseSizeLimit(sizeStr string) (int64, error) {
	// 清理输入字符串
	sizeStr = strings.TrimSpace(sizeStr)
	if sizeStr == "" {
		return 0, fmt.Errorf("空的大小字符串")
	}

	// 转换为大写以统一处理
	sizeStr = strings.ToUpper(sizeStr)

	// 定义单位映射
	multipliers := map[string]int64{
		"B":  1,
		"KB": 1024,
		"MB": 1024 * 1024,
		"GB": 1024 * 1024 * 1024,
		"TB": 1024 * 1024 * 1024 * 1024,
		// 支持简写形式
		"K": 1024,
		"M": 1024 * 1024,
		"G": 1024 * 1024 * 1024,
		"T": 1024 * 1024 * 1024 * 1024,
	}

	// 尝试匹配单位
	for suffix, multiplier := range multipliers {
		if strings.HasSuffix(sizeStr, suffix) {
			numStr := strings.TrimSuffix(sizeStr, suffix)
			numStr = strings.TrimSpace(numStr) // 清理可能的空格

			if numStr == "" {
				return 0, fmt.Errorf("无效的数字格式: 缺少数字部分")
			}

			num, err := strconv.ParseFloat(numStr, 64)
			if err != nil {
				return 0, fmt.Errorf("无效的数字格式: %s (原始输入: %s)", numStr, sizeStr)
			}

			if num < 0 {
				return 0, fmt.Errorf("文件大小不能为负数: %f", num)
			}

			result := int64(num * float64(multiplier))
			if result < 0 { // 检查溢出
				return 0, fmt.Errorf("文件大小数值过大: %s", sizeStr)
			}

			return result, nil
		}
	}

	// 没有单位，假设是字节
	num, err := strconv.ParseInt(sizeStr, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("无效的大小格式: %s (期望格式: 数字+单位, 如: 100MB, 1GB, 或 'unlimited')", sizeStr)
	}

	if num < 0 {
		return 0, fmt.Errorf("文件大小不能为负数: %d", num)
	}

	return num, nil
}
