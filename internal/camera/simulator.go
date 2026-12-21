package camera

import (
	"context"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"gb28181-camera-simulator/internal/config"
	"gb28181-camera-simulator/internal/file"
	"gb28181-camera-simulator/internal/rtp"
	"gb28181-camera-simulator/internal/sip"
	"gb28181-camera-simulator/internal/web"
)

// CameraSimulator 摄像头模拟器核心组件
type CameraSimulator struct {
	config        *config.Config
	configManager *config.Manager
	sipAgent      *sip.Agent
	webServer     *web.Server
	fileManager   *file.Manager

	streams map[string]*channelStream // Call-ID -> 对应通道的 RTP 推流会话

	ctx    context.Context // 根上下文：控制 Web 服务器与整体进程生命周期
	cancel context.CancelFunc
	wg     sync.WaitGroup // Web 服务器 goroutine

	deviceCtx    context.Context // SIP 设备服务上下文（重启设备时单独取消重建）
	deviceCancel context.CancelFunc
	deviceWg     sync.WaitGroup

	lifecycleMu sync.Mutex // 串行化启动/停止/重启
	mu          sync.RWMutex

	thumbMu    sync.Mutex
	thumbCache map[string]*thumbnailCacheEntry
	thumbSem   chan struct{}

	status Status
	logger *log.Logger
}

// channelStream 单路通道推流会话
type channelStream struct {
	callID     string
	channelID  string
	sourceFile string
	localPort  int
	sender     *rtp.Sender
}

// Status 设备状态
type Status struct {
	IsRunning        bool      `json:"is_running"`
	SIPRegistered    bool      `json:"sip_registered"` // SIP注册状态
	SIPConnected     bool      `json:"sip_connected"`  // SIP连接状态（兼容字段）
	StreamActive     bool      `json:"stream_active"`
	StreamCount      int       `json:"stream_count"`       // 当前活跃推流数量
	ActiveChannelIDs []string  `json:"active_channel_ids"` // 当前正在推流的通道ID列表
	CurrentFile      string    `json:"current_file"`
	StartTime        time.Time `json:"start_time"`
	LastHeartbeat    time.Time `json:"last_heartbeat"`
	SIPServerInfo    string    `json:"sip_server_info"` // SIP服务器信息
	DeviceID         string    `json:"device_id"`       // 设备ID
	PlatformID       string    `json:"platform_id"`     // 平台ID
}

// ChannelRTPStatistics 单通道推流统计（含通道与视频源信息，供仪表盘逐路展示）
type ChannelRTPStatistics struct {
	ChannelID   string `json:"channel_id"`
	ChannelName string `json:"channel_name"`
	SourceFile  string `json:"source_file"`
	LocalPort   int    `json:"local_port"`
	rtp.Statistics
}

// AggregatedRTPStatistics 多通道 RTP 聚合统计（保持与单路统计相同的字段供界面显示）
type AggregatedRTPStatistics struct {
	IsActive            bool                   `json:"is_active"`
	StreamCount         int                    `json:"stream_count"`
	PacketsPerLoop      int                    `json:"packets_per_loop"`
	PacketsPerLoopRaw   int                    `json:"packets_per_loop_raw"`
	CurrentLoopPackets  int                    `json:"current_loop_packets"`
	CurrentLoopProgress float64                `json:"current_loop_progress"`
	LoopCount           int                    `json:"loop_count"`
	TotalPacketsSent    int                    `json:"total_packets_sent"`
	TotalRuntime        time.Duration          `json:"total_runtime"`
	SendRate            float64                `json:"send_rate"`
	Channels            []ChannelRTPStatistics `json:"channels,omitempty"`
}

// New 创建新的摄像头模拟器实例
func New(cfg *config.Config, configManager *config.Manager, logger *log.Logger) (*CameraSimulator, error) {
	ctx, cancel := context.WithCancel(context.Background())

	simulator := &CameraSimulator{
		config:        cfg,
		configManager: configManager,
		ctx:           ctx,
		cancel:        cancel,
		logger:        logger,
		streams:       make(map[string]*channelStream),
		status: Status{
			IsRunning:     false,
			SIPRegistered: false,
			SIPConnected:  false,
			StartTime:     time.Now(),
			SIPServerInfo: fmt.Sprintf("%s:%d", cfg.SIP.ServerIP, cfg.SIP.ServerPort),
			DeviceID:      cfg.SIP.DeviceID,
			PlatformID:    cfg.SIP.PlatformID,
		},
	}

	// 初始化各个组件
	if err := simulator.initComponents(); err != nil {
		cancel()
		return nil, fmt.Errorf("初始化组件失败: %v", err)
	}

	return simulator, nil
}

// initComponents 初始化所有组件
func (c *CameraSimulator) initComponents() error {
	var err error

	// 初始化文件管理器
	c.fileManager, err = file.New(c.config.Files, c.logger)
	if err != nil {
		return fmt.Errorf("初始化文件管理器失败: %v", err)
	}

	// 初始化SIP代理
	c.sipAgent, err = sip.New(c.config.SIP, c.config.Device, c.config.SDP, c.logger)
	if err != nil {
		return fmt.Errorf("初始化SIP代理失败: %v", err)
	}
	c.sipAgent.UpdateChannels(c.config.Channels)

	// 平台未在 INVITE 中指定 y= 时使用配置的缺省 SSRC
	c.sipAgent.SetDefaultSSRC(c.config.RTP.SSRC)

	// 初始化Web服务器
	c.webServer, err = web.New(c.config.Server, c, c.configManager, c.logger)
	if err != nil {
		return fmt.Errorf("初始化Web服务器失败: %v", err)
	}

	// 设置组件间的回调
	c.setupCallbacks()

	return nil
}

// setupCallbacks 设置组件间的回调函数
func (c *CameraSimulator) setupCallbacks() {
	c.sipAgent.SetCallbacks(sip.Callbacks{
		OnRegistered:   c.onSIPRegistered,
		OnUnregistered: c.onSIPUnregistered,
		OnInvite:       c.onSIPInvite,
		OnBye:          c.onSIPBye,
		OnSessionEnd:   c.onSIPSessionEnd,
		OnHeartbeat:    c.onSIPHeartbeat,
	})
}

// Start 启动摄像头模拟器
func (c *CameraSimulator) Start() error {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()

	c.mu.Lock()
	if c.status.IsRunning {
		c.mu.Unlock()
		return fmt.Errorf("设备已在运行中")
	}

	// 若上次已完整停止（根上下文已取消），重新创建根上下文以支持再次启动
	if c.ctx == nil || c.ctx.Err() != nil {
		c.ctx, c.cancel = context.WithCancel(context.Background())
	}
	rootCtx := c.ctx
	c.mu.Unlock()

	c.logger.Println("启动摄像头模拟器...")

	// 启动Web服务器（随根上下文运行，重启设备时不重启Web）
	c.wg.Add(1)
	go func() {
		defer c.wg.Done()
		if err := c.webServer.Start(rootCtx); err != nil {
			c.logger.Printf("Web服务器启动失败: %v\n", err)
		}
	}()

	// 启动SIP代理与设备服务
	c.startDeviceLocked()

	c.logger.Println("摄像头模拟器启动成功")
	return nil
}

// startDeviceLocked 启动 SIP 设备服务（调用方需持有 lifecycleMu）
func (c *CameraSimulator) startDeviceLocked() {
	c.mu.RLock()
	rootCtx := c.ctx
	c.mu.RUnlock()
	if rootCtx == nil {
		rootCtx = context.Background()
	}
	deviceCtx, deviceCancel := context.WithCancel(rootCtx)

	c.mu.Lock()
	c.deviceCtx = deviceCtx
	c.deviceCancel = deviceCancel
	c.status.IsRunning = true
	c.status.StartTime = time.Now()
	c.status.SIPRegistered = false
	c.status.SIPConnected = false
	c.mu.Unlock()

	c.deviceWg.Add(1)
	go func() {
		defer c.deviceWg.Done()
		if err := c.sipAgent.Start(deviceCtx); err != nil {
			c.logger.Printf("SIP代理启动失败: %v\n", err)
		}
	}()
}

// stopDeviceLocked 停止 SIP 设备服务与所有通道 RTP 流，不停止 Web 服务器（调用方需持有 lifecycleMu）
func (c *CameraSimulator) stopDeviceLocked() {
	// 停止所有通道的RTP流
	c.stopAllStreams()

	// 注销SIP：发送 REGISTER(Expires: 0) 并等待平台确认
	// 注意：不能在持有 c.mu 时调用，注销回调 onSIPUnregistered 需要加锁
	if err := c.sipAgent.Stop(); err != nil {
		c.logger.Printf("停止SIP代理失败: %v\n", err)
	}

	c.mu.RLock()
	cancel := c.deviceCancel
	c.mu.RUnlock()
	if cancel != nil {
		cancel()
	}
	c.deviceWg.Wait()

	c.mu.Lock()
	c.deviceCtx = nil
	c.deviceCancel = nil
	c.status.IsRunning = false
	c.status.SIPRegistered = false
	c.status.SIPConnected = false
	c.status.StreamActive = false
	c.status.StreamCount = 0
	c.status.ActiveChannelIDs = nil
	c.mu.Unlock()
}

// Stop 停止摄像头模拟器（停止设备服务与 Web 服务器，用于进程退出）
func (c *CameraSimulator) Stop() error {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()

	c.mu.RLock()
	running := c.status.IsRunning
	cancel := c.cancel
	c.mu.RUnlock()
	if !running {
		return fmt.Errorf("设备未在运行")
	}

	c.logger.Println("停止摄像头模拟器...")

	c.stopDeviceLocked()

	// 取消根上下文，停止 Web 服务器
	if cancel != nil {
		cancel()
	}
	c.wg.Wait()

	c.logger.Println("摄像头模拟器已停止")
	return nil
}

// Restart 重启设备服务（SIP 注册与 RTP 推流），Web 管理服务器保持运行。
// 管理页面的“重启设备”与命令行 restart 的设备级重启均走此路径，
// 避免关闭 Web 服务器时等待当前 HTTP 请求返回造成自锁。
func (c *CameraSimulator) Restart() error {
	c.lifecycleMu.Lock()
	defer c.lifecycleMu.Unlock()

	c.mu.RLock()
	running := c.status.IsRunning
	rootCtx := c.ctx
	c.mu.RUnlock()
	if !running {
		return fmt.Errorf("设备未在运行")
	}
	if rootCtx == nil || rootCtx.Err() != nil {
		return fmt.Errorf("模拟器已停止，无法重启设备")
	}

	c.logger.Println("重启摄像头模拟器设备服务...")
	c.stopDeviceLocked()
	c.startDeviceLocked()
	c.logger.Println("摄像头模拟器重启成功")
	return nil
}

// GetConfig 获取当前配置
func (c *CameraSimulator) GetConfig() *config.Config {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.config
}

// SetShutdownFunc 设置本机停止服务的回调（供命令行控制接口使用）
func (c *CameraSimulator) SetShutdownFunc(fn func()) {
	if c.webServer != nil {
		c.webServer.SetShutdownFunc(fn)
	}
}

// UpdateConfig 更新配置
func (c *CameraSimulator) UpdateConfig(newConfig *config.Config) error {
	c.logger.Println("更新设备配置...")

	// 只在锁内更新配置快照，组件重初始化必须在锁外进行：
	// SIP 重注册会同步触发 OnUnregistered/OnRegistered 回调，回调内部需要再次加锁
	c.mu.Lock()
	oldConfig := c.config
	c.config = newConfig
	c.mu.Unlock()

	// 重新初始化需要更新的组件
	if err := c.reinitializeComponents(oldConfig); err != nil {
		c.mu.Lock()
		c.config = oldConfig // 回滚配置
		c.mu.Unlock()
		c.logger.Println("配置已回滚，但组件可能已按部分新配置生效，请检查 SIP/RTP 运行状态")
		return fmt.Errorf("更新配置失败: %v", err)
	}

	// 通道视频源变化时结束该通道现有会话，等待平台重新点播后按新视频源推流
	for _, channelID := range changedChannelSources(oldConfig.Channels, newConfig.Channels) {
		if !c.hasActiveChannel(channelID) {
			continue
		}
		c.logger.Printf("通道 %s 视频源变更，结束现有会话等待平台重新点播\n", channelID)
		if err := c.sipAgent.TerminateChannelSessionsBye(channelID, "通道视频源变更，重建会话"); err != nil {
			c.logger.Printf("结束通道 %s 会话失败: %v，直接停止该通道RTP流\n", channelID, err)
			c.stopStreamsByChannel(channelID)
		}
	}

	c.logger.Println("设备配置更新成功")
	return nil
}

// reinitializeComponents 重新初始化需要更新的组件（不得在持有 c.mu 时调用）
func (c *CameraSimulator) reinitializeComponents(oldConfig *config.Config) error {
	// 取配置快照，避免在持锁状态下调用可能同步回调本结构体的组件方法
	c.mu.RLock()
	current := c.config
	c.mu.RUnlock()

	// 检查SIP/SDP配置是否有变化（SDP 媒体描述参数随应答下发）
	if !current.SIP.Equals(oldConfig.SIP) || !current.Device.Equals(oldConfig.Device) || !current.SDP.Equals(oldConfig.SDP) {
		if err := c.sipAgent.UpdateConfig(current.SIP, current.Device, current.SDP); err != nil {
			return fmt.Errorf("更新SIP配置失败: %v", err)
		}
	}

	// 通道列表变化（ID/名称/视频源）同步给SIP代理用于目录应答与通道路由
	if !config.ChannelsEqual(current.Channels, oldConfig.Channels) {
		c.sipAgent.UpdateChannels(current.Channels)
	}

	// 检查RTP配置是否有变化（新会话生效；已有会话保持原端口与SSRC配置）
	if !current.RTP.Equals(oldConfig.RTP) {
		c.sipAgent.SetDefaultSSRC(current.RTP.SSRC)
		if count := c.activeStreamCount(); count > 0 {
			c.logger.Printf("RTP配置已更新，当前 %d 路活跃流保持原配置，后续新建会话生效\n", count)
		}
	}

	// 检查文件配置是否有变化
	if !current.Files.Equals(oldConfig.Files) {
		if err := c.fileManager.UpdateConfig(current.Files); err != nil {
			return fmt.Errorf("更新文件配置失败: %v", err)
		}
	}

	return nil
}

// GetStatus 获取设备状态
func (c *CameraSimulator) GetStatus() interface{} {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.status
}

// SIP事件回调函数

func (c *CameraSimulator) onSIPRegistered() {
	c.mu.Lock()
	c.status.SIPRegistered = true
	c.status.SIPConnected = true // 兼容字段
	c.mu.Unlock()
	c.logger.Println("SIP注册成功 - 设备上线")
}

func (c *CameraSimulator) onSIPUnregistered() {
	c.mu.Lock()
	c.status.SIPRegistered = false
	c.status.SIPConnected = false // 兼容字段
	c.mu.Unlock()
	c.logger.Println("SIP注销成功 - 设备下线")
}

// resolveChannelConfig 根据 INVITE 中的通道编码查找通道配置；未知通道回退到默认/单通道
func resolveChannelConfig(cfg *config.Config, channelID string) (config.ChannelConfig, int) {
	for i, ch := range cfg.Channels {
		if ch.ID == channelID {
			return ch, i
		}
	}
	if len(cfg.Channels) == 1 {
		return cfg.Channels[0], 0
	}
	if len(cfg.Channels) > 0 && (channelID == "" || channelID == cfg.SIP.DeviceID) {
		return cfg.Channels[0], 0
	}
	return config.ChannelConfig{ID: channelID, Name: channelID}, -1
}

// onSIPInvite 收到某通道的点播请求，按通道配置选择视频源并启动独立 RTP 推流会话
func (c *CameraSimulator) onSIPInvite(callID, channelID, targetIP string, targetPort int, ssrc uint32) error {
	c.logger.Printf("收到INVITE请求: Call-ID=%s, 通道=%s, 目标地址: %s:%d, SSRC: %d\n",
		callID, channelID, targetIP, targetPort, ssrc)

	cfg := c.GetConfig()
	ch, channelIndex := resolveChannelConfig(cfg, channelID)
	sourceFile, err := c.fileManager.ResolveSource(ch.Source)
	if err != nil {
		return fmt.Errorf("通道 %s 未找到可用视频源: %v", ch.ID, err)
	}

	c.mu.Lock()
	port := c.allocateRTPPortLocked(channelIndex)
	old := c.streams[callID]
	if old != nil {
		delete(c.streams, callID)
		c.refreshStreamStatusLocked()
	}
	c.mu.Unlock()
	if old != nil && old.sender != nil {
		if err := old.sender.Stop(); err != nil {
			c.logger.Printf("停止旧RTP流失败: %v\n", err)
		}
	}

	rtpCfg := cfg.RTP
	rtpCfg.LocalPort = port
	sender, err := rtp.New(rtpCfg, c.logger)
	if err != nil {
		return fmt.Errorf("初始化RTP发送器失败: %v", err)
	}
	sender.SetCallbacks(rtp.Callbacks{
		OnStreamStart: func() {
			c.logger.Printf("通道 %s RTP流开始发送 (Call-ID=%s, 本地端口=%d)\n", ch.ID, callID, port)
		},
		OnStreamStop: func() {
			c.logger.Printf("通道 %s RTP流停止发送 (Call-ID=%s)\n", ch.ID, callID)
		},
		OnError: c.onStreamError,
	})

	entry := &channelStream{
		callID:     callID,
		channelID:  ch.ID,
		sourceFile: sourceFile,
		localPort:  port,
		sender:     sender,
	}
	c.mu.Lock()
	c.streams[callID] = entry
	c.refreshStreamStatusLocked()
	c.mu.Unlock()

	if err := sender.StartStream(sourceFile, targetIP, targetPort, ssrc); err != nil {
		c.mu.Lock()
		if c.streams[callID] == entry {
			delete(c.streams, callID)
			c.refreshStreamStatusLocked()
		}
		c.mu.Unlock()
		return err
	}

	c.logger.Printf("通道 %s 开始RTP推流: 视频源=%s, 目标=%s:%d, SSRC=%d\n",
		ch.ID, sourceFile, targetIP, targetPort, ssrc)
	return nil
}

// allocateRTPPortLocked 为通道分配本地 RTP 端口（通道索引偏移，避免多路冲突；调用方需持有 c.mu）
func (c *CameraSimulator) allocateRTPPortLocked(channelIndex int) int {
	base := c.config.RTP.LocalPort
	if base <= 0 || base > 65535 {
		base = 6000
	}
	used := make(map[int]bool, len(c.streams))
	for _, s := range c.streams {
		used[s.localPort] = true
	}
	port := base
	if channelIndex >= 0 {
		port = base + channelIndex
	}
	if port < 1 || port > 65535 {
		port = base
	}
	for used[port] {
		port++
		if port > 65535 {
			port = base
		}
	}
	return port
}

// refreshStreamStatusLocked 根据活跃流重新计算推流状态（调用方需持有 c.mu）
func (c *CameraSimulator) refreshStreamStatusLocked() {
	c.status.StreamActive = len(c.streams) > 0
	c.status.StreamCount = len(c.streams)
	ids := make([]string, 0, len(c.streams))
	for _, s := range c.streams {
		ids = append(ids, s.channelID)
	}
	sort.Strings(ids)
	c.status.ActiveChannelIDs = ids
	if c.fileManager != nil {
		c.status.CurrentFile = c.fileManager.GetCurrentFile()
	}
}

// onSIPBye 平台 BYE 结束对应会话的媒体流
func (c *CameraSimulator) onSIPBye(callID string) error {
	return c.stopStreamByCallID(callID, "收到BYE请求，结束会话")
}

// onSIPSessionEnd 非 BYE 原因结束会话（ACK 超时、Session-Expires 到期、同通道替换等）
func (c *CameraSimulator) onSIPSessionEnd(callID, channelID, reason string) error {
	return c.stopStreamByCallID(callID, reason)
}

// stopStreamByCallID 按 Call-ID 停止对应通道的 RTP 流并移除会话
func (c *CameraSimulator) stopStreamByCallID(callID, reason string) error {
	c.logger.Printf("结束媒体会话: Call-ID=%s, 原因: %s\n", callID, reason)

	c.mu.Lock()
	entry, ok := c.streams[callID]
	if ok {
		delete(c.streams, callID)
		c.refreshStreamStatusLocked()
	}
	c.mu.Unlock()

	if !ok {
		c.logger.Printf("未找到 Call-ID=%s 对应的RTP流，可能已停止\n", callID)
		return nil
	}
	if entry.sender != nil {
		if err := entry.sender.Stop(); err != nil {
			c.logger.Printf("通道 %s 停止RTP流失败: %v\n", entry.channelID, err)
			return err
		}
	}
	c.logger.Printf("通道 %s RTP流已停止 (Call-ID=%s)\n", entry.channelID, callID)
	return nil
}

// stopAllStreams 停止全部活跃 RTP 流
func (c *CameraSimulator) stopAllStreams() {
	c.mu.Lock()
	entries := make([]*channelStream, 0, len(c.streams))
	for callID, entry := range c.streams {
		entries = append(entries, entry)
		delete(c.streams, callID)
	}
	c.refreshStreamStatusLocked()
	c.mu.Unlock()

	for _, entry := range entries {
		if entry.sender == nil {
			continue
		}
		if err := entry.sender.Stop(); err != nil {
			c.logger.Printf("通道 %s 停止RTP流失败: %v\n", entry.channelID, err)
		}
	}
}

// stopStreamsByChannel 直接停止某通道的全部活跃流（SIP BYE 发送失败时兜底）
func (c *CameraSimulator) stopStreamsByChannel(channelID string) {
	c.mu.Lock()
	entries := make([]*channelStream, 0)
	for callID, entry := range c.streams {
		if entry.channelID == channelID {
			entries = append(entries, entry)
			delete(c.streams, callID)
		}
	}
	c.refreshStreamStatusLocked()
	c.mu.Unlock()

	for _, entry := range entries {
		if entry.sender != nil {
			if err := entry.sender.Stop(); err != nil {
				c.logger.Printf("通道 %s 停止RTP流失败: %v\n", entry.channelID, err)
			}
		}
	}
}

// activeStreamCount 返回当前活跃推流数量
func (c *CameraSimulator) activeStreamCount() int {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return len(c.streams)
}

// hasActiveChannel 检查指定通道是否有活跃推流
func (c *CameraSimulator) hasActiveChannel(channelID string) bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, entry := range c.streams {
		if entry.channelID == channelID {
			return true
		}
	}
	return false
}

// changedChannelSources 返回视频源或存在性发生变化的通道 ID 列表
func changedChannelSources(oldChannels, newChannels []config.ChannelConfig) []string {
	oldSources := make(map[string]string, len(oldChannels))
	for _, ch := range oldChannels {
		oldSources[ch.ID] = strings.TrimSpace(ch.Source)
	}
	newSources := make(map[string]string, len(newChannels))
	for _, ch := range newChannels {
		newSources[ch.ID] = strings.TrimSpace(ch.Source)
	}
	changed := make([]string, 0)
	for id, oldSource := range oldSources {
		newSource, exists := newSources[id]
		if !exists || newSource != oldSource {
			changed = append(changed, id)
		}
	}
	sort.Strings(changed)
	return changed
}

func (c *CameraSimulator) onSIPHeartbeat() {
	c.mu.Lock()
	c.status.LastHeartbeat = time.Now()
	c.mu.Unlock()
}

func (c *CameraSimulator) onStreamError(err error) {
	c.logger.Printf("RTP流发送错误: %v\n", err)
}

// 对外接口方法

// GetFileManager 获取文件管理器
func (c *CameraSimulator) GetFileManager() web.FileManager {
	return &FileManagerAdapter{manager: c.fileManager, simulator: c}
}

// GetSIPAgent 获取SIP代理
func (c *CameraSimulator) GetSIPAgent() interface{} {
	return c.sipAgent
}

// GetRTPStatistics 获取所有活跃通道的聚合 RTP 统计
func (c *CameraSimulator) GetRTPStatistics() interface{} {
	c.mu.RLock()
	entries := make([]*channelStream, 0, len(c.streams))
	for _, entry := range c.streams {
		entries = append(entries, entry)
	}
	cfg := c.config
	c.mu.RUnlock()

	channelNames := make(map[string]string)
	if cfg != nil {
		for _, ch := range cfg.Channels {
			name := strings.TrimSpace(ch.Name)
			if name == "" {
				name = ch.ID
			}
			channelNames[ch.ID] = name
		}
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].channelID < entries[j].channelID
	})

	agg := AggregatedRTPStatistics{
		IsActive:    len(entries) > 0,
		StreamCount: len(entries),
		Channels:    make([]ChannelRTPStatistics, 0, len(entries)),
	}
	var maxRuntime time.Duration
	var progressSum float64
	progressCount := 0
	for _, entry := range entries {
		if entry.sender == nil {
			continue
		}
		stats, ok := entry.sender.GetStatistics().(rtp.Statistics)
		if !ok {
			continue
		}
		name := channelNames[entry.channelID]
		if name == "" {
			name = entry.channelID
		}
		agg.Channels = append(agg.Channels, ChannelRTPStatistics{
			ChannelID:   entry.channelID,
			ChannelName: name,
			SourceFile:  entry.sourceFile,
			LocalPort:   entry.localPort,
			Statistics:  stats,
		})
		agg.PacketsPerLoop += stats.PacketsPerLoop
		agg.PacketsPerLoopRaw += stats.PacketsPerLoopRaw
		agg.CurrentLoopPackets += stats.CurrentLoopPackets
		agg.TotalPacketsSent += stats.TotalPacketsSent
		agg.LoopCount = maxInt(agg.LoopCount, stats.LoopCount)
		agg.SendRate += stats.SendRate
		if stats.TotalRuntime > maxRuntime {
			maxRuntime = stats.TotalRuntime
		}
		if stats.IsActive {
			progressSum += stats.CurrentLoopProgress
			progressCount++
		}
	}
	agg.TotalRuntime = maxRuntime
	if progressCount > 0 {
		agg.CurrentLoopProgress = progressSum / float64(progressCount)
	}
	return agg
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// GetCurrentFile 获取当前选中的默认文件路径
func (c *CameraSimulator) GetCurrentFile() string {
	return c.fileManager.GetCurrentFile()
}

// SwitchFile 切换默认使用的 rtpdump 文件。
// 仅影响使用默认视频源（通道 source 为空）的通道；正在推流的默认源通道会主动 BYE 重建会话，
// 平台重新 INVITE 后按新默认文件推流。指定了独立视频源的通道不受影响。
func (c *CameraSimulator) SwitchFile(fileID string) error {
	c.logger.Printf("切换默认rtpdump文件: %s\n", fileID)

	if _, err := c.fileManager.GetFileInfo(fileID); err != nil {
		return fmt.Errorf("切换文件失败: %v", err)
	}
	if err := c.fileManager.SwitchFile(fileID); err != nil {
		return fmt.Errorf("切换文件失败: %v", err)
	}

	cfg := c.GetConfig()
	channels := make(map[string]config.ChannelConfig, len(cfg.Channels))
	for _, ch := range cfg.Channels {
		channels[ch.ID] = ch
	}

	c.mu.RLock()
	affected := make([]string, 0)
	for _, entry := range c.streams {
		ch, ok := channels[entry.channelID]
		if !ok || strings.TrimSpace(ch.Source) == "" {
			affected = append(affected, entry.channelID)
		}
	}
	c.mu.RUnlock()
	sort.Strings(affected)

	seen := make(map[string]bool, len(affected))
	for _, channelID := range affected {
		if seen[channelID] {
			continue
		}
		seen[channelID] = true
		c.logger.Printf("通道 %s 使用默认视频源，结束现有会话以重建\n", channelID)
		if err := c.sipAgent.TerminateChannelSessionsBye(channelID, "切换默认视频源，重建会话"); err != nil {
			c.logger.Printf("结束通道 %s 会话失败: %v，直接停止该通道RTP流\n", channelID, err)
			c.stopStreamsByChannel(channelID)
		}
	}

	c.mu.Lock()
	c.status.CurrentFile = c.fileManager.GetCurrentFile()
	c.mu.Unlock()

	c.logger.Println("文件切换成功")
	return nil
}

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return filepath.Clean(a) == filepath.Clean(b)
}

// FileChannelUsage 文件被通道使用情况（用于文件列表展示）
type FileChannelUsage struct {
	ChannelID     string `json:"channel_id"`
	ChannelName   string `json:"channel_name"`
	Active        bool   `json:"active"`         // 当前是否正在推流使用
	DefaultSource bool   `json:"default_source"` // 是否通过“默认视频源”（source 为空）使用
}

// FileListItem 文件列表项（在文件信息基础上附带通道使用情况）
type FileListItem struct {
	file.FileInfo
	UsedByChannels []FileChannelUsage `json:"used_by_channels"`
}

// FileManagerAdapter 文件管理器适配器
type FileManagerAdapter struct {
	manager   *file.Manager
	simulator *CameraSimulator
}

// GetFileList 获取文件列表
func (f *FileManagerAdapter) GetFileList() interface{} {
	raw := f.manager.GetFileList()
	files, ok := raw.([]file.FileInfo)
	if !ok {
		return raw
	}
	items := make([]FileListItem, 0, len(files))
	for _, info := range files {
		items = append(items, FileListItem{
			FileInfo:       info,
			UsedByChannels: f.simulator.fileUsageChannels(info.Path),
		})
	}
	return items
}

// fileUsageChannels 计算指定文件当前被哪些通道使用（含推流中使用与配置使用，支持多通道）
func (c *CameraSimulator) fileUsageChannels(path string) []FileChannelUsage {
	if path == "" {
		return nil
	}

	c.mu.RLock()
	cfg := c.config
	active := make(map[string]bool, len(c.streams))
	for _, entry := range c.streams {
		if samePath(entry.sourceFile, path) {
			active[entry.channelID] = true
		}
	}
	c.mu.RUnlock()

	names := make(map[string]string)
	sources := make(map[string]string)
	if cfg != nil {
		for _, ch := range cfg.Channels {
			name := strings.TrimSpace(ch.Name)
			if name == "" {
				name = ch.ID
			}
			names[ch.ID] = name
			sources[ch.ID] = strings.TrimSpace(ch.Source)
		}
	}

	currentDefault := ""
	if c.fileManager != nil {
		currentDefault = c.fileManager.GetCurrentFile()
	}

	usage := make(map[string]*FileChannelUsage)
	add := func(channelID string, activeFlag, defaultSource bool) {
		if channelID == "" {
			return
		}
		item, ok := usage[channelID]
		if !ok {
			name := names[channelID]
			if name == "" {
				name = channelID
			}
			item = &FileChannelUsage{ChannelID: channelID, ChannelName: name}
			usage[channelID] = item
		}
		if activeFlag {
			item.Active = true
		}
		if defaultSource {
			item.DefaultSource = true
		}
	}

	// 正在推流的通道（即使不在配置列表中也要显示）
	for channelID := range active {
		add(channelID, true, false)
	}

	// 配置层面使用该文件的通道
	for channelID, source := range sources {
		if source == "" {
			if currentDefault != "" && samePath(currentDefault, path) {
				add(channelID, active[channelID], true)
			}
			continue
		}
		if c.fileManager == nil {
			continue
		}
		resolved, err := c.fileManager.ResolveSource(source)
		if err != nil {
			continue
		}
		if samePath(resolved, path) {
			add(channelID, active[channelID], false)
		}
	}

	result := make([]FileChannelUsage, 0, len(usage))
	for _, item := range usage {
		result = append(result, *item)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Active != result[j].Active {
			return result[i].Active
		}
		return result[i].ChannelID < result[j].ChannelID
	})
	return result
}

// UploadFile 上传文件
func (f *FileManagerAdapter) UploadFile(filename string, data interface{}) (interface{}, error) {
	reader, ok := data.(io.Reader)
	if !ok {
		return nil, fmt.Errorf("数据类型不正确")
	}
	return f.manager.UploadFile(filename, reader)
}

// DeleteFile 删除文件
func (f *FileManagerAdapter) DeleteFile(fileID string) error {
	fileInfo, err := f.manager.GetFileInfo(fileID)
	if err != nil {
		return fmt.Errorf("获取文件信息失败: %v", err)
	}
	var activeChannels, configuredChannels []string
	for _, usage := range f.simulator.fileUsageChannels(fileInfo.Path) {
		if usage.Active {
			activeChannels = append(activeChannels, usage.ChannelName)
		} else if !usage.DefaultSource {
			configuredChannels = append(configuredChannels, usage.ChannelName)
		}
	}
	if len(activeChannels) > 0 {
		return fmt.Errorf("文件正在被通道 %s 使用中，无法删除", strings.Join(activeChannels, "、"))
	}
	if len(configuredChannels) > 0 {
		return fmt.Errorf("文件已被通道 %s 配置为视频源，无法删除", strings.Join(configuredChannels, "、"))
	}
	if err := f.manager.DeleteFile(fileID); err != nil {
		return err
	}
	f.simulator.invalidateFileThumbnail(fileID)
	return nil
}

// GetFileThumbnail 生成或获取指定文件的 JPEG 缩略图（纯 Go 解码首个关键帧）
func (f *FileManagerAdapter) GetFileThumbnail(fileID string) ([]byte, error) {
	fileInfo, err := f.manager.GetFileInfo(fileID)
	if err != nil {
		return nil, fmt.Errorf("获取文件信息失败: %v", err)
	}
	return f.simulator.getFileThumbnail(fileInfo)
}

// SwitchFile 切换默认文件（委托给模拟器）
func (f *FileManagerAdapter) SwitchFile(fileID string) error {
	return f.simulator.SwitchFile(fileID)
}

// GetFileInfo 获取文件信息
func (f *FileManagerAdapter) GetFileInfo(fileID string) (interface{}, error) {
	return f.manager.GetFileInfo(fileID)
}
