package web

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"

	"gb28181-camera-simulator/internal/config"

	"github.com/gin-gonic/gin"
)

// CameraSimulator 接口定义
type CameraSimulator interface {
	GetStatus() interface{}
	GetConfig() *config.Config
	Restart() error
	GetFileManager() FileManager
	GetSIPAgent() interface{}
	UpdateConfig(*config.Config) error
	SwitchFile(string) error
	GetCurrentFile() string
}

// FileManager 接口定义
type FileManager interface {
	GetFileList() interface{}
	UploadFile(filename string, data interface{}) (interface{}, error)
	DeleteFile(fileID string) error
	SwitchFile(fileID string) error
	GetFileInfo(fileID string) (interface{}, error)
	GetFileThumbnail(fileID string) ([]byte, error)
}

// SIPAgent 接口定义
type SIPAgent interface {
	// SIP相关方法
}

// RTPSender 接口定义
type RTPSender interface {
	GetStatistics() interface{}
	IsStreaming() bool
}

// Server Web服务器
type Server struct {
	config        config.ServerConfig
	simulator     CameraSimulator
	configManager *config.Manager // 添加配置管理器
	logger        *log.Logger

	engine *gin.Engine
	server *http.Server

	shutdownMu   sync.RWMutex
	shutdownFunc func()
}

// New 创建新的Web服务器
func New(serverConfig config.ServerConfig, simulator CameraSimulator, configManager *config.Manager, logger *log.Logger) (*Server, error) {
	// 设置Gin模式
	if serverConfig.LogLevel == "debug" {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}

	s := &Server{
		config:        serverConfig,
		simulator:     simulator,
		configManager: configManager,
		logger:        logger,
		engine:        gin.New(),
	}

	s.setupMiddlewares()
	s.setupRoutes()

	return s, nil
}

// setupMiddlewares 设置中间件
func (s *Server) setupMiddlewares() {
	// 日志中间件：访问日志和 panic 恢复信息统一写入日志器输出（后台为轮转日志文件）
	logWriter := s.logger.Writer()
	s.engine.Use(gin.LoggerWithConfig(gin.LoggerConfig{
		Output: logWriter,
	}))

	// 恢复中间件
	s.engine.Use(gin.RecoveryWithWriter(logWriter))

	// CORS中间件
	s.engine.Use(func(c *gin.Context) {
		c.Header("Access-Control-Allow-Origin", "*")
		c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		c.Header("Access-Control-Allow-Headers", "Origin, Content-Type, Content-Length, Accept-Encoding, X-CSRF-Token, Authorization")

		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(204)
			return
		}

		c.Next()
	})
}

// setupRoutes 设置路由
func (s *Server) setupRoutes() {
	// 静态文件服务
	s.engine.Static("/static", "./web/static")
	s.engine.LoadHTMLGlob("web/templates/*")

	// 主页
	s.engine.GET("/", s.handleIndex)

	// API路由组
	api := s.engine.Group("/api")
	{
		// 设备管理
		device := api.Group("/device")
		{
			device.GET("/status", s.handleGetDeviceStatus)
			device.GET("/sip-status", s.handleGetSIPStatus) // 新增SIP状态接口
			device.POST("/restart", s.handleRestartDevice)
		}

		// 配置管理
		config := api.Group("/config")
		{
			config.GET("/sip", s.handleGetSIPConfig)
			config.PUT("/sip", s.handleUpdateSIPConfig)
			config.GET("/device", s.handleGetDeviceConfig)
			config.PUT("/device", s.handleUpdateDeviceConfig)
			config.GET("/channels", s.handleGetChannelsConfig)
			config.PUT("/channels", s.handleUpdateChannelsConfig)
			config.GET("/rtp", s.handleGetRTPConfig)
			config.PUT("/rtp", s.handleUpdateRTPConfig)
		}

		// 文件管理
		files := api.Group("/files")
		{
			files.GET("", s.handleGetFiles)
			files.POST("/upload", s.handleUploadFile)
			files.DELETE("/:id", s.handleDeleteFile)
			files.GET("/:id", s.handleGetFile)
			files.GET("/:id/thumbnail", s.handleGetFileThumbnail)
			files.POST("/switch", s.handleSwitchFile)
			files.GET("/current", s.handleGetCurrentFile) // 添加获取当前文件的接口
		}

		// 统计信息
		stats := api.Group("/stats")
		{
			stats.GET("/rtp", s.handleGetRTPStats)
		}

		// 本机管理控制（供命令行 stop/restart 使用）
		api.POST("/admin/stop", s.handleAdminStop)
	}
}

// SetShutdownFunc 设置收到本机停止请求时的回调
func (s *Server) SetShutdownFunc(fn func()) {
	s.shutdownMu.Lock()
	s.shutdownFunc = fn
	s.shutdownMu.Unlock()
}

// Start 启动Web服务器
func (s *Server) Start(ctx context.Context) error {
	// 使用配置中的绑定地址，如果未设置则默认为所有接口
	bindAddr := s.config.BindAddr
	if bindAddr == "" {
		bindAddr = "0.0.0.0"
	}

	s.server = &http.Server{
		Addr:    fmt.Sprintf("%s:%d", bindAddr, s.config.WebPort),
		Handler: s.engine,
	}

	s.logger.Printf("启动Web服务器，监听地址: %s:%d\n", bindAddr, s.config.WebPort)

	// 在goroutine中启动服务器
	go func() {
		if err := s.server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			s.logger.Printf("Web服务器启动失败: %v\n", err)
		}
	}()

	// 等待上下文取消
	<-ctx.Done()

	// 优雅关闭
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	s.logger.Println("正在关闭Web服务器...")
	return s.server.Shutdown(shutdownCtx)
}

// API处理函数

// handleIndex 处理主页
func (s *Server) handleIndex(c *gin.Context) {
	c.HTML(http.StatusOK, "index.html", gin.H{
		"title": "GB28181模拟摄像头管理界面",
	})
}

// handleGetSIPStatus 获取SIP注册状态详情
func (s *Server) handleGetSIPStatus(c *gin.Context) {
	sipAgent := s.simulator.GetSIPAgent()

	// 获取实际的注册状态
	isRegistered := false
	if sipAgent != nil {
		// 类型断言以调用IsRegistered方法
		if agent, ok := sipAgent.(interface{ IsRegistered() bool }); ok {
			isRegistered = agent.IsRegistered()
		}
	}

	// 从设备状态获取信息
	deviceStatus := s.simulator.GetStatus()

	// 构造SIP状态信息
	sipStatus := gin.H{
		"registered":        isRegistered,
		"server_info":       "",
		"device_id":         "",
		"platform_id":       "",
		"last_heartbeat":    nil,
		"registration_time": nil,
		"error_message":     "",
	}

	// 使用反射从设备状态获取LastHeartbeat信息
	if deviceStatus != nil {
		statusValue := reflect.ValueOf(deviceStatus)
		// 如果是接口类型，获取其实际值
		if statusValue.Kind() == reflect.Interface {
			statusValue = statusValue.Elem()
		}

		// 检查是否可以获取到LastHeartbeat字段
		if statusValue.Kind() == reflect.Struct {
			lastHeartbeatField := statusValue.FieldByName("LastHeartbeat")
			if lastHeartbeatField.IsValid() && lastHeartbeatField.CanInterface() {
				if timeVal, ok := lastHeartbeatField.Interface().(time.Time); ok {
					sipStatus["last_heartbeat"] = timeVal
				}
			}
		}
	}

	// 从配置获取其他信息
	cfg := s.simulator.GetConfig()
	if cfg != nil {
		sipStatus["device_id"] = cfg.SIP.DeviceID
		sipStatus["platform_id"] = cfg.SIP.PlatformID
		sipStatus["server_info"] = fmt.Sprintf("%s:%d", cfg.SIP.ServerIP, cfg.SIP.ServerPort)
	}

	// 尝试从设备状态中获取更多信息
	// 如果SIP代理支持获取详细状态，可以添加更多信息
	type SIPAgentInterface interface {
		GetRegistrationTime() *time.Time
		GetLastError() string
	}

	if agent, ok := sipAgent.(SIPAgentInterface); ok {
		if regTime := agent.GetRegistrationTime(); regTime != nil {
			sipStatus["registration_time"] = *regTime
		}
		if errMsg := agent.GetLastError(); errMsg != "" {
			sipStatus["error_message"] = errMsg
		}
	}

	s.respondSuccess(c, sipStatus)
}

// handleGetDeviceStatus 获取设备状态
func (s *Server) handleGetDeviceStatus(c *gin.Context) {
	status := s.simulator.GetStatus()
	s.respondSuccess(c, status)
}

// handleRestartDevice 重启设备
func (s *Server) handleRestartDevice(c *gin.Context) {
	s.logger.Println("收到设备重启请求")

	if err := s.simulator.Restart(); err != nil {
		s.logger.Printf("设备重启失败: %v\n", err)
		s.respondError(c, http.StatusInternalServerError, "设备重启失败", err.Error())
		return
	}

	s.respondSuccess(c, gin.H{"message": "设备重启成功"})
}

// handleGetSIPConfig 获取SIP配置
func (s *Server) handleGetSIPConfig(c *gin.Context) {
	cfg := s.simulator.GetConfig()
	if cfg == nil {
		s.respondError(c, http.StatusInternalServerError, "获取配置失败", "配置为空")
		return
	}

	// 为了安全，隐藏密码
	sipConfig := cfg.SIP
	sipConfig.Password = "******" // 隐藏密码

	s.respondSuccess(c, sipConfig)
}

// handleUpdateSIPConfig 更新SIP配置
func (s *Server) handleUpdateSIPConfig(c *gin.Context) {
	var sipConfig config.SIPConfig
	if err := c.ShouldBindJSON(&sipConfig); err != nil {
		s.respondError(c, http.StatusBadRequest, "无效的JSON数据", err.Error())
		return
	}

	s.logger.Println("收到SIP配置更新请求")

	// 获取当前配置
	currentConfig := s.simulator.GetConfig()
	if currentConfig == nil {
		s.respondError(c, http.StatusInternalServerError, "获取当前配置失败", "")
		return
	}

	// 如果密码为空或为占位符，保持原密码
	if sipConfig.Password == "" || sipConfig.Password == "******" {
		sipConfig.Password = currentConfig.SIP.Password
	}

	// 使用配置管理器更新SIP配置
	if err := s.configManager.UpdateSIPConfig(sipConfig); err != nil {
		s.logger.Printf("更新SIP配置失败: %v\n", err)
		s.respondError(c, http.StatusInternalServerError, "SIP配置更新失败", err.Error())
		return
	}

	// 更新模拟器中的配置
	newConfig := s.configManager.GetConfig()
	if err := s.simulator.UpdateConfig(newConfig); err != nil {
		s.logger.Printf("更新模拟器配置失败: %v", err)
		s.respondError(c, http.StatusInternalServerError, "应用配置失败", err.Error())
		return
	}

	s.logger.Println("SIP配置更新成功")
	s.respondSuccess(c, gin.H{"message": "SIP配置更新成功"})
}

// handleGetDeviceConfig 获取设备配置
func (s *Server) handleGetDeviceConfig(c *gin.Context) {
	cfg := s.simulator.GetConfig()
	if cfg == nil {
		s.respondError(c, http.StatusInternalServerError, "获取配置失败", "配置为空")
		return
	}

	s.respondSuccess(c, cfg.Device)
}

// handleUpdateDeviceConfig 更新设备配置
func (s *Server) handleUpdateDeviceConfig(c *gin.Context) {
	var deviceConfig config.DeviceConfig
	if err := c.ShouldBindJSON(&deviceConfig); err != nil {
		s.respondError(c, http.StatusBadRequest, "无效的JSON数据", err.Error())
		return
	}

	s.logger.Println("收到设备配置更新请求")

	// 使用配置管理器更新设备配置
	if err := s.configManager.UpdateDeviceConfig(deviceConfig); err != nil {
		s.logger.Printf("更新设备配置失败: %v", err)
		s.respondError(c, http.StatusInternalServerError, "设备配置更新失败", err.Error())
		return
	}

	// 更新模拟器中的配置
	newConfig := s.configManager.GetConfig()
	if err := s.simulator.UpdateConfig(newConfig); err != nil {
		s.logger.Printf("更新模拟器配置失败: %v", err)
		s.respondError(c, http.StatusInternalServerError, "应用配置失败", err.Error())
		return
	}

	s.logger.Println("设备配置更新成功")
	s.respondSuccess(c, gin.H{"message": "设备配置更新成功"})
}

// handleGetChannelsConfig 获取通道配置
func (s *Server) handleGetChannelsConfig(c *gin.Context) {
	cfg := s.simulator.GetConfig()
	if cfg == nil {
		s.respondError(c, http.StatusInternalServerError, "获取配置失败", "配置为空")
		return
	}
	s.respondSuccess(c, cfg.Channels)
}

// handleUpdateChannelsConfig 更新通道配置
func (s *Server) handleUpdateChannelsConfig(c *gin.Context) {
	var request struct {
		Channels []config.ChannelConfig `json:"channels" binding:"required"`
	}
	if err := c.ShouldBindJSON(&request); err != nil {
		s.respondError(c, http.StatusBadRequest, "无效的JSON数据", err.Error())
		return
	}

	s.logger.Println("收到通道配置更新请求")
	if err := s.configManager.UpdateChannelsConfig(request.Channels); err != nil {
		s.logger.Printf("更新通道配置失败: %v\n", err)
		s.respondError(c, http.StatusInternalServerError, "通道配置更新失败", err.Error())
		return
	}

	newConfig := s.configManager.GetConfig()
	if err := s.simulator.UpdateConfig(newConfig); err != nil {
		s.logger.Printf("更新模拟器配置失败: %v", err)
		s.respondError(c, http.StatusInternalServerError, "应用配置失败", err.Error())
		return
	}

	s.logger.Println("通道配置更新成功")
	s.respondSuccess(c, gin.H{"message": "通道配置更新成功"})
}

// handleGetRTPConfig 获取RTP配置
func (s *Server) handleGetRTPConfig(c *gin.Context) {
	cfg := s.simulator.GetConfig()
	if cfg == nil {
		s.respondError(c, http.StatusInternalServerError, "获取配置失败", "配置为空")
		return
	}

	s.respondSuccess(c, cfg.RTP)
}

// handleUpdateRTPConfig 更新RTP配置
func (s *Server) handleUpdateRTPConfig(c *gin.Context) {
	var rtpConfig config.RTPConfig
	if err := c.ShouldBindJSON(&rtpConfig); err != nil {
		s.respondError(c, http.StatusBadRequest, "无效的JSON数据", err.Error())
		return
	}

	s.logger.Println("收到RTP配置更新请求")

	if err := s.configManager.UpdateRTPConfig(rtpConfig); err != nil {
		s.logger.Printf("更新RTP配置失败: %v\n", err)
		s.respondError(c, http.StatusInternalServerError, "RTP配置更新失败", err.Error())
		return
	}
	newConfig := s.configManager.GetConfig()
	if err := s.simulator.UpdateConfig(newConfig); err != nil {
		s.logger.Printf("应用RTP配置失败: %v\n", err)
		s.respondError(c, http.StatusInternalServerError, "应用RTP配置失败", err.Error())
		return
	}

	s.logger.Println("RTP配置更新成功")
	s.respondSuccess(c, gin.H{"message": "RTP配置更新成功，新会话生效"})
}

// handleGetFiles 获取文件列表
func (s *Server) handleGetFiles(c *gin.Context) {
	files := s.simulator.GetFileManager().GetFileList()
	s.respondSuccess(c, files)
}

// handleUploadFile 处理文件上传
func (s *Server) handleUploadFile(c *gin.Context) {
	s.logger.Println("收到文件上传请求")

	// 获取上传的文件
	file, err := c.FormFile("file")
	if err != nil {
		s.respondError(c, http.StatusBadRequest, "获取上传文件失败", err.Error())
		return
	}

	// 检查文件扩展名
	ext := strings.ToLower(filepath.Ext(file.Filename))
	allowedExts := []string{".dump", ".rtp"}
	isAllowed := false
	for _, allowed := range allowedExts {
		if ext == allowed {
			isAllowed = true
			break
		}
	}

	if !isAllowed {
		s.respondError(c, http.StatusBadRequest, "不支持的文件类型", fmt.Sprintf("允许的文件类型: %v", allowedExts))
		return
	}

	// 打开文件
	src, err := file.Open()
	if err != nil {
		s.respondError(c, http.StatusInternalServerError, "打开上传文件失败", err.Error())
		return
	}
	defer src.Close()

	// 调用文件管理器上传文件
	fileInfo, err := s.simulator.GetFileManager().UploadFile(file.Filename, src)
	if err != nil {
		s.logger.Printf("文件上传失败: %v", err)
		s.respondError(c, http.StatusInternalServerError, "文件上传失败", err.Error())
		return
	}

	s.logger.Printf("文件上传成功: %s", file.Filename)
	s.respondSuccess(c, fileInfo)
}

// handleDeleteFile 删除文件
func (s *Server) handleDeleteFile(c *gin.Context) {
	fileID := c.Param("id")
	if fileID == "" {
		s.respondError(c, http.StatusBadRequest, "文件ID不能为空", "")
		return
	}

	s.logger.Printf("收到删除文件请求: %s", fileID)

	if err := s.simulator.GetFileManager().DeleteFile(fileID); err != nil {
		s.logger.Printf("删除文件失败: %v", err)
		s.respondError(c, http.StatusInternalServerError, "删除文件失败", err.Error())
		return
	}

	s.respondSuccess(c, gin.H{"message": "文件删除成功"})
}

// handleGetFile 获取文件信息
func (s *Server) handleGetFile(c *gin.Context) {
	fileID := c.Param("id")
	if fileID == "" {
		s.respondError(c, http.StatusBadRequest, "文件ID不能为空", "")
		return
	}

	fileInfo, err := s.simulator.GetFileManager().GetFileInfo(fileID)
	if err != nil {
		s.respondError(c, http.StatusNotFound, "文件不存在", err.Error())
		return
	}

	s.respondSuccess(c, fileInfo)
}

// handleGetFileThumbnail 获取文件首个关键帧的 JPEG 缩略图
func (s *Server) handleGetFileThumbnail(c *gin.Context) {
	fileID := c.Param("id")
	if fileID == "" {
		c.Status(http.StatusBadRequest)
		return
	}
	data, err := s.simulator.GetFileManager().GetFileThumbnail(fileID)
	if err != nil {
		s.logger.Printf("生成文件缩略图失败(%s): %v\n", fileID, err)
		s.respondError(c, http.StatusInternalServerError, "生成缩略图失败", err.Error())
		return
	}
	c.Header("Cache-Control", "public, max-age=3600")
	c.Data(http.StatusOK, "image/jpeg", data)
}

// handleSwitchFile 切换当前文件
func (s *Server) handleSwitchFile(c *gin.Context) {
	var request struct {
		FileID string `json:"file_id" binding:"required"`
	}

	if err := c.ShouldBindJSON(&request); err != nil {
		s.respondError(c, http.StatusBadRequest, "无效的JSON数据", err.Error())
		return
	}

	s.logger.Printf("收到切换文件请求: %s", request.FileID)

	if err := s.simulator.SwitchFile(request.FileID); err != nil {
		s.logger.Printf("切换文件失败: %v", err)
		s.respondError(c, http.StatusInternalServerError, "切换文件失败", err.Error())
		return
	}

	s.respondSuccess(c, gin.H{"message": "文件切换成功"})
}

// handleGetCurrentFile 获取当前选中的文件
func (s *Server) handleGetCurrentFile(c *gin.Context) {
	currentFile := s.simulator.GetCurrentFile()
	s.respondSuccess(c, gin.H{"current_file": currentFile})
}

// handleGetRTPStats 获取RTP统计信息
func (s *Server) handleGetRTPStats(c *gin.Context) {
	type RTPStatsProvider interface {
		GetRTPStatistics() interface{}
	}

	if provider, ok := s.simulator.(RTPStatsProvider); ok {
		s.respondSuccess(c, provider.GetRTPStatistics())
	} else {
		s.respondError(c, http.StatusInternalServerError, "获取RTP统计信息失败", "模拟器不支持统计功能")
	}
}

// isLocalRequest 判断请求是否来自本机（允许本机停止服务，拒绝远程调用）
func isLocalRequest(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return true
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return false
	}
	for _, addr := range addrs {
		if ipnet, ok := addr.(*net.IPNet); ok && ipnet.IP.Equal(ip) {
			return true
		}
	}
	return false
}

// handleAdminStop 本机停止服务请求：先返回应答再异步触发优雅退出，避免与 HTTP Shutdown 互相等待
func (s *Server) handleAdminStop(c *gin.Context) {
	if !isLocalRequest(c.Request) {
		s.respondError(c, http.StatusForbidden, "仅允许本机停止服务", "")
		return
	}
	s.respondSuccess(c, gin.H{"message": "服务正在停止"})

	s.shutdownMu.RLock()
	fn := s.shutdownFunc
	s.shutdownMu.RUnlock()
	if fn != nil {
		go func() {
			time.Sleep(150 * time.Millisecond)
			fn()
		}()
	}
}

// 响应辅助函数

// respondSuccess 返回成功响应
func (s *Server) respondSuccess(c *gin.Context, data interface{}) {
	c.JSON(http.StatusOK, gin.H{
		"success": true,
		"data":    data,
		"message": "操作成功",
	})
}

// respondError 返回错误响应
func (s *Server) respondError(c *gin.Context, status int, message, detail string) {
	response := gin.H{
		"success": false,
		"message": message,
	}

	if detail != "" {
		response["detail"] = detail
	}

	c.JSON(status, response)
}

// APIResponse 标准API响应格式
type APIResponse struct {
	Success bool        `json:"success"`
	Data    interface{} `json:"data,omitempty"`
	Message string      `json:"message"`
	Detail  string      `json:"detail,omitempty"`
}
