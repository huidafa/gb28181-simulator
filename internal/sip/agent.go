package sip

import (
	"context"
	"crypto/md5"
	"fmt"
	"log"
	"math/rand"
	"net"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gb28181-camera-simulator/internal/config"
)

// 注册状态常量
const (
	RegisterStateUnregistered = iota
	RegisterStateRegistering
	RegisterStateRegistered
	RegisterStateFailed
)

// 注册超时和重试配置
const (
	RegisterTimeout       = 10 * time.Second // 注册超时时间
	RegisterRetryInterval = 60 * time.Second // 重试间隔：GB/T 28181-2016 9.1.1 要求注册失败后不短于 60s 再重发
	MinRegisterExpires    = 3600             // 注册有效期下限（秒）：标准要求注册过期时间不应短于 3600s
	UnregisterTimeout     = 3 * time.Second  // 等待注销确认的超时时间
	maxAuthChallenges     = 3                // 单个 REGISTER 事务允许的最大 401 认证重试次数
)

// SIP 事务定时器与 Session-Expires 参数
const (
	sipT1                 = 500 * time.Millisecond // RFC 3261 默认 T1（Timer H = 64*T1 = 32s）
	sipT2                 = 4 * time.Second        // RFC 3261 重传间隔上限 T2
	defaultSessionExpires = 1800                   // RFC 4028 默认会话间隔（秒）
	minSessionExpires     = 90                     // RFC 4028 会话间隔下限（秒），小于该值按 90 处理
)

// Agent SIP代理
type Agent struct {
	sipConfig    config.SIPConfig
	deviceConfig config.DeviceConfig
	sdpConfig    config.SDPMediaConfig // SDP 应答中 f= 媒体描述参数
	logger       *log.Logger

	conn       *net.UDPConn
	localAddr  *net.UDPAddr
	serverAddr *net.UDPAddr

	callID string
	branch string
	tag    string
	cseq   int
	cseqMu sync.Mutex

	registered       bool
	registrationTime *time.Time
	lastError        string
	callbacks        Callbacks
	defaultSSRC      uint32 // 平台未在 INVITE 中指定 y= 时使用的缺省 SSRC，0 表示按标准自动生成

	// 通道列表（Catalog 与 INVITE 通道路由）
	channels []config.ChannelConfig

	// 多通道会话状态：按 Call-ID 管理的活跃会话
	sessions map[string]*session
	ackT1    time.Duration // 测试用：覆盖默认 T1（0 表示使用 sipT1）

	// sessionOpMu 串行化会话相关请求（INVITE/BYE）及会话终止类定时器回调，
	// 避免“读快照→释放锁执行耗时回调→回写状态”交错导致会话错乱。
	// 加锁顺序固定：sessionOpMu → mu。
	sessionOpMu sync.Mutex

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	mu     sync.RWMutex

	// 在Agent结构体中添加注册相关字段
	registerState      int         // 注册状态
	registerTimer      *time.Timer // 注册超时定时器
	registerRetryTimer *time.Timer // 注册失败/超时后的重试定时器（同一时刻只保留一个）
	registerAttemptID  uint64      // 注册尝试代际，用于丢弃过期的重试回调
	registerRetryCount int         // 注册重试计数
	registerMutex      sync.Mutex  // 注册操作互斥锁

	refreshTimer     *time.Timer // 注册刷新定时器
	registerExpires  int         // 平台确认的注册有效期（秒）
	lastResponseTime time.Time   // 最近一次收到平台响应的时刻

	unregistering  bool          // 正在注销（等待平台 200 OK）
	unregisteredCh chan struct{} // 注销确认通知

	// REGISTER 应答按 Call-ID + CSeq 匹配，避免把其它注册事务（刷新、迟到重传）的应答误判为本次结果
	pendingRegisterCSeq   int // 待确认的注册事务 CSeq，0 表示无
	pendingUnregisterCSeq int // 待确认的注销事务 CSeq，0 表示无
	authChallenges        int // 当前事务已收到的 401 挑战次数

	stopping bool // 已进入停止流程：禁止自动重试与重新注册
	ready    bool // conn/localAddr 已就绪，可收发 SIP 报文
}

// Callbacks SIP事件回调
type Callbacks struct {
	OnRegistered   func()
	OnUnregistered func()
	// OnInvite 收到某通道的点播请求，按 Call-ID 启动该路媒体流
	OnInvite func(callID, channelID, targetIP string, targetPort int, ssrc uint32) error
	// OnBye 平台主动 BYE，按 Call-ID 停止对应媒体流
	OnBye func(callID string) error
	// OnSessionEnd 非 BYE 原因需要结束会话时调用（ACK 超时、Session-Expires 到期、
	// 被同通道新点播替换、re-INVITE 变更媒体目标），用于停止对应 Call-ID 的媒体流
	OnSessionEnd func(callID, channelID, reason string) error
	OnHeartbeat  func()
}

// New 创建新的SIP代理
func New(sipConfig config.SIPConfig, deviceConfig config.DeviceConfig, sdpConfig config.SDPMediaConfig, logger *log.Logger) (*Agent, error) {
	agent := &Agent{
		sipConfig:    sipConfig,
		deviceConfig: deviceConfig,
		sdpConfig:    sdpConfig,
		logger:       logger,
		callID:       generateCallID(),
		branch:       generateBranch(),
		tag:          generateTag(),
		cseq:         1,
		sessions:     make(map[string]*session),
	}

	// 解析服务器地址
	serverAddr, err := net.ResolveUDPAddr("udp", fmt.Sprintf("%s:%d", sipConfig.ServerIP, sipConfig.ServerPort))
	if err != nil {
		return nil, fmt.Errorf("解析SIP服务器地址失败: %v", err)
	}
	agent.serverAddr = serverAddr

	return agent, nil
}

// getLocalIPToServer 获取到SIP服务器的本地IP地址
func (a *Agent) getLocalIPToServer() (string, error) {
	a.mu.RLock()
	serverIP := a.sipConfig.ServerIP
	serverPort := a.sipConfig.ServerPort
	a.mu.RUnlock()

	// 通过连接SIP服务器来获取本地IP地址
	conn, err := net.Dial("udp", fmt.Sprintf("%s:%d", serverIP, serverPort))
	if err != nil {
		return "", fmt.Errorf("连接SIP服务器失败: %v", err)
	}
	defer conn.Close()

	localAddr := conn.LocalAddr().(*net.UDPAddr)
	return localAddr.IP.String(), nil
}

// SetCallbacks 设置回调函数
func (a *Agent) SetCallbacks(callbacks Callbacks) {
	a.callbacks = callbacks
}

// SetDefaultSSRC 设置平台未指定 SSRC 时使用的缺省值（0 表示按标准自动生成）
func (a *Agent) SetDefaultSSRC(ssrc uint32) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.defaultSSRC = ssrc
}

// Start 启动SIP代理
func (a *Agent) Start(ctx context.Context) error {
	agentCtx, cancel := context.WithCancel(ctx)

	// 初始化响应时间基准，供心跳失联检测使用；同时清除上一次停止流程留下的状态
	a.mu.Lock()
	a.ctx = agentCtx
	a.cancel = cancel
	a.lastResponseTime = time.Now()
	a.stopping = false
	a.ready = false
	a.registered = false
	a.registerState = RegisterStateUnregistered
	a.registerExpires = 0
	a.authChallenges = 0
	a.pendingRegisterCSeq = 0
	a.pendingUnregisterCSeq = 0
	a.stopRegisterRetryLocked()
	if a.registerTimer != nil {
		a.registerTimer.Stop()
		a.registerTimer = nil
	}
	if a.refreshTimer != nil {
		a.refreshTimer.Stop()
		a.refreshTimer = nil
	}
	a.clearAllSessionsLocked()
	a.mu.Unlock()

	a.logger.Println("启动SIP代理...")

	// 获取到SIP服务器的连接使用的本地IP地址
	localIP, err := a.getLocalIPToServer()
	if err != nil {
		a.logger.Printf("获取本地IP地址失败: %v\n", err)
		localIP = "127.0.0.1" // 降级到localhost
	}
	a.logger.Printf("检测到本地IP地址: %s\n", localIP)

	// 使用检测到的IP地址创建UDP连接
	localAddr := &net.UDPAddr{IP: net.ParseIP(localIP), Port: 0}
	conn, err := net.ListenUDP("udp4", localAddr)
	if err != nil {
		cancel()
		return fmt.Errorf("创建UDP连接失败: %v", err)
	}
	a.mu.Lock()
	a.conn = conn
	a.localAddr = conn.LocalAddr().(*net.UDPAddr)
	a.ready = true
	listenAddr := a.localAddr.String()
	a.mu.Unlock()

	a.logger.Printf("SIP代理监听地址: %s\n", listenAddr)

	// 启动消息接收goroutine
	a.wg.Add(1)
	go a.receiveMessages()

	// 启动心跳goroutine
	a.wg.Add(1)
	go a.heartbeatLoop()

	// 进行SIP注册
	if err := a.register(); err != nil {
		a.logger.Printf("SIP注册失败: %v\n", err)
		return err
	}

	a.logger.Println("SIP代理启动成功")
	return nil
}

// isStopped 判断代理是否已进入停止流程或上下文已取消
func (a *Agent) isStopped() bool {
	a.mu.RLock()
	stopping := a.stopping
	ctx := a.ctx
	a.mu.RUnlock()

	if stopping {
		return true
	}
	return ctx == nil || ctx.Err() != nil
}

// isReady 判断 SIP 连接是否已完成初始化（conn/localAddr 可用）
func (a *Agent) isReady() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.ready && a.conn != nil && a.localAddr != nil
}

// stopRegisterRetryLocked 停用待执行的重试定时器并使旧回调失效（调用方需持有 a.mu）
func (a *Agent) stopRegisterRetryLocked() {
	if a.registerRetryTimer != nil {
		a.registerRetryTimer.Stop()
		a.registerRetryTimer = nil
	}
	a.registerAttemptID++
}

// scheduleRegisterRetryLocked 安排在 RegisterRetryInterval 后重试注册，覆盖未到期的旧定时器（调用方需持有 a.mu）
func (a *Agent) scheduleRegisterRetryLocked() {
	a.stopRegisterRetryLocked()
	attemptID := a.registerAttemptID
	a.registerRetryTimer = time.AfterFunc(RegisterRetryInterval, func() {
		a.retryRegisterIfCurrent(attemptID)
	})
}

// invalidateRegistrationLocked 作废当前注册事务与相关定时器并置为未注册（调用方需持有 a.mu）
func (a *Agent) invalidateRegistrationLocked() {
	if a.refreshTimer != nil {
		a.refreshTimer.Stop()
		a.refreshTimer = nil
	}
	a.registered = false
	a.registerState = RegisterStateUnregistered
	a.pendingRegisterCSeq = 0
	a.pendingUnregisterCSeq = 0
	a.stopRegisterRetryLocked()
	if a.registerTimer != nil {
		a.registerTimer.Stop()
		a.registerTimer = nil
	}
}

// Stop 停止SIP代理
func (a *Agent) Stop() error {
	a.logger.Println("停止SIP代理...")

	// 先置停止标志：注销等待期间心跳与自动重试仍在运行，必须阻止其把设备重新注册上线
	a.mu.Lock()
	a.stopping = true
	a.mu.Unlock()

	// 注销SIP
	if a.IsRegistered() {
		a.unregister()
	}

	if a.cancel != nil {
		a.cancel()
	}

	// 统一收口定时器与注册状态，避免停止后仍按重试间隔反复注册
	a.mu.Lock()
	a.ready = false
	a.stopRegisterRetryLocked()
	if a.registerTimer != nil {
		a.registerTimer.Stop()
		a.registerTimer = nil
	}
	if a.refreshTimer != nil {
		a.refreshTimer.Stop()
		a.refreshTimer = nil
	}
	a.clearAllSessionsLocked()
	a.registered = false
	a.registerState = RegisterStateUnregistered
	a.pendingRegisterCSeq = 0
	a.pendingUnregisterCSeq = 0
	a.mu.Unlock()

	if a.conn != nil {
		a.conn.Close()
	}

	a.wg.Wait()

	a.logger.Println("SIP代理已停止")
	return nil
}

// UpdateConfig 更新配置
func (a *Agent) UpdateConfig(sipConfig config.SIPConfig, deviceConfig config.DeviceConfig, sdpConfig config.SDPMediaConfig) error {
	a.logger.Println("更新SIP配置...")

	a.mu.RLock()
	oldSIP := a.sipConfig
	oldDevice := a.deviceConfig
	a.mu.RUnlock()

	// SDP 媒体描述只影响 INVITE 应答，不涉注册状态机：仅身份/服务端参数变化时才重新注册
	needReregister := !sipConfig.Equals(oldSIP) || !deviceConfig.Equals(oldDevice)

	// 先解析新服务器地址，失败时不改变现有注册（避免设备莫名掉线）
	var newServerAddr *net.UDPAddr
	if sipConfig.ServerIP != oldSIP.ServerIP || sipConfig.ServerPort != oldSIP.ServerPort {
		addr, err := net.ResolveUDPAddr("udp", fmt.Sprintf("%s:%d", sipConfig.ServerIP, sipConfig.ServerPort))
		if err != nil {
			return fmt.Errorf("解析新SIP服务器地址失败: %v", err)
		}
		newServerAddr = addr
	}

	if !needReregister {
		a.mu.Lock()
		a.sdpConfig = sdpConfig
		a.mu.Unlock()
		a.logger.Println("SIP配置更新成功")
		return nil
	}

	// 身份/服务端参数变化：串行化“检查注册状态→注销旧绑定→切换配置→重新注册”，
	// 避免在途 REGISTER 应答在快照后把设备改成已注册、从而绕过旧身份注销。
	a.registerMutex.Lock()
	defer a.registerMutex.Unlock()

	a.mu.Lock()
	registered := a.registered
	canRegister := !a.stopping && a.ready && a.ctx != nil && a.ctx.Err() == nil
	if canRegister && !registered {
		// 未注册时直接作废旧身份的注册事务/定时器，避免旧 200 OK 在切换配置后生效
		a.invalidateRegistrationLocked()
	}
	a.mu.Unlock()

	// 已注册且身份/服务端参数变化时，必须先用旧配置注销，否则平台会残留旧身份的绑定
	if canRegister && registered {
		if err := a.unregisterLocked(); err != nil {
			a.logger.Printf("注销旧注册失败: %v\n", err)
		}
		a.mu.Lock()
		a.invalidateRegistrationLocked()
		a.mu.Unlock()
	}

	a.mu.Lock()
	if newServerAddr != nil {
		a.serverAddr = newServerAddr
	}
	a.sipConfig = sipConfig
	a.deviceConfig = deviceConfig
	a.sdpConfig = sdpConfig
	a.mu.Unlock()

	if canRegister {
		if err := a.registerLocked(); err != nil {
			return fmt.Errorf("使用新配置重新注册失败: %v", err)
		}
	}

	a.logger.Println("SIP配置更新成功")
	return nil
}

// register 进行SIP注册
func (a *Agent) register() error {
	if a.isStopped() {
		return fmt.Errorf("SIP代理已停止，取消注册")
	}

	a.registerMutex.Lock()
	defer a.registerMutex.Unlock()

	return a.registerLocked()
}

// registerLocked 发起一次新的 REGISTER 事务（调用方需持有 registerMutex）
func (a *Agent) registerLocked() error {
	if a.isStopped() {
		return fmt.Errorf("SIP代理已停止，取消注册")
	}
	if !a.isReady() {
		return fmt.Errorf("SIP代理尚未就绪，取消注册")
	}

	a.logger.Println("开始SIP注册...")

	// 重置注册状态；有效期必须重新从平台应答获取，避免沿用上一次（或上一个平台）的旧值。
	// 新事务必须更换 Via branch（RFC 3261 8.1.1.7），避免平台按旧事务回放缓存的 403。
	a.mu.Lock()
	a.stopRegisterRetryLocked()
	a.registered = false
	a.registerState = RegisterStateRegistering
	a.branch = generateBranch()
	a.registerRetryCount = 0
	a.registerExpires = 0
	a.authChallenges = 0
	a.mu.Unlock()

	// 启动注册超时定时器
	a.startRegisterTimeoutTimer()

	// 构造REGISTER请求（Call-ID + CSeq 登记为待确认事务，供应答匹配）
	cseq := a.beginRegisterTransaction(false)
	request := a.buildRegisterRequest(cseq, "")

	// 发送请求
	if err := a.sendMessage(request); err != nil {
		a.handleRegisterFailure(fmt.Errorf("发送REGISTER请求失败: %v", err))
		return err
	}

	return nil
}

// beginRegisterTransaction 分配 REGISTER 事务的 CSeq，并登记为当前待确认事务
func (a *Agent) beginRegisterTransaction(unregister bool) int {
	cseq := a.nextCSeq()

	a.mu.Lock()
	if unregister {
		a.pendingUnregisterCSeq = cseq
	} else {
		a.pendingRegisterCSeq = cseq
	}
	a.mu.Unlock()

	return cseq
}

// matchRegisterTransaction 判断响应是否属于当前待确认的 REGISTER 事务
func (a *Agent) matchRegisterTransaction(callID string, cseq int) (unregister, register bool) {
	a.mu.RLock()
	defer a.mu.RUnlock()

	if callID == "" || callID != a.callID || cseq == 0 {
		return false, false
	}
	if a.unregistering && a.pendingUnregisterCSeq != 0 && cseq == a.pendingUnregisterCSeq {
		return true, false
	}
	if a.pendingRegisterCSeq != 0 && cseq == a.pendingRegisterCSeq {
		return false, true
	}
	return false, false
}

// startRegisterTimeoutTimer 启动注册超时定时器
func (a *Agent) startRegisterTimeoutTimer() {
	a.mu.Lock()
	defer a.mu.Unlock()

	// 停止之前的定时器（如果存在）
	if a.registerTimer != nil {
		a.registerTimer.Stop()
	}

	// 创建新的超时定时器
	a.registerTimer = time.AfterFunc(RegisterTimeout, func() {
		a.handleRegisterTimeout()
	})
}

// parseExpires 从 SIP 响应中解析 Expires 头（秒），未找到返回 0
func (a *Agent) parseExpires(message string) int {
	for _, line := range strings.Split(message, "\r\n") {
		if !strings.HasPrefix(strings.ToLower(line), "expires:") {
			continue
		}

		value := strings.TrimSpace(line[len("expires:"):])
		if expires, err := strconv.Atoi(value); err == nil && expires > 0 {
			return expires
		}
	}
	return 0
}

// scheduleRegisterRefresh 按注册有效期的 4/5 安排下一次刷新注册
func (a *Agent) scheduleRegisterRefresh() {
	a.mu.Lock()
	defer a.mu.Unlock()

	expires := a.registerExpires
	if expires <= 0 {
		expires = a.sipConfig.Expires
	}

	interval := refreshInterval(expires)
	if interval <= 0 {
		return
	}

	if a.refreshTimer != nil {
		a.refreshTimer.Stop()
	}

	a.refreshTimer = time.AfterFunc(interval, a.refreshRegister)
	a.logger.Printf("注册有效期 %d 秒，将在 %v 后刷新注册", expires, interval)
}

// refreshInterval 计算刷新注册间隔：取注册有效期的 4/5（GB/T 28181-2016 9.1.2）
func refreshInterval(expires int) time.Duration {
	if expires <= 0 {
		return 0
	}
	return time.Duration(expires) * time.Second * 4 / 5
}

// refreshRegister 在注册有效期到期前发送刷新注册
func (a *Agent) refreshRegister() {
	a.registerMutex.Lock()
	defer a.registerMutex.Unlock()

	if a.isStopped() {
		return
	}

	a.mu.Lock()
	if a.registerState != RegisterStateRegistered {
		a.mu.Unlock()
		return
	}
	a.stopRegisterRetryLocked()
	a.registerState = RegisterStateRegistering
	a.branch = generateBranch()
	a.authChallenges = 0
	a.mu.Unlock()

	a.logger.Println("注册有效期即将到期，发送刷新注册")
	a.startRegisterTimeoutTimer()

	cseq := a.beginRegisterTransaction(false)
	request := a.buildRegisterRequest(cseq, "")
	if err := a.sendMessage(request); err != nil {
		a.handleRegisterFailure(fmt.Errorf("发送刷新注册请求失败: %v", err))
	}
}

// checkPlatformAlive 心跳连续无响应时主动重新注册，覆盖平台重启或注册记录丢失
func (a *Agent) checkPlatformAlive() {
	a.mu.RLock()
	last := a.lastResponseTime
	state := a.registerState
	interval := a.sipConfig.HeartbeatInterval
	a.mu.RUnlock()

	if state != RegisterStateRegistered || last.IsZero() || interval <= 0 {
		return
	}

	timeout := time.Duration(interval*3) * time.Second
	if time.Since(last) <= timeout {
		return
	}

	a.logger.Printf("已超过 %v 未收到平台响应，主动重新注册", timeout)
	a.reRegister()
}

// reRegister 丢弃旧的注册状态并重新发起完整注册（含认证）
func (a *Agent) reRegister() {
	if a.isStopped() {
		return
	}

	a.registerMutex.Lock()
	a.mu.Lock()
	a.stopRegisterRetryLocked()
	a.registered = false
	a.registerState = RegisterStateUnregistered
	a.callID = generateCallID()
	a.branch = generateBranch()
	a.authChallenges = 0
	a.pendingRegisterCSeq = 0
	if a.registerTimer != nil {
		a.registerTimer.Stop()
		a.registerTimer = nil
	}
	if a.refreshTimer != nil {
		a.refreshTimer.Stop()
		a.refreshTimer = nil
	}
	a.mu.Unlock()
	a.registerMutex.Unlock()

	// 排到 registerMutex 期间可能已进入停止流程（例如注销刚完成），不能再把设备注册上线
	if a.isStopped() {
		return
	}

	if err := a.register(); err != nil {
		a.logger.Printf("重新注册失败: %v", err)
	}
}

// handleRegisterTimeout 处理注册超时
func (a *Agent) handleRegisterTimeout() {
	if a.isStopped() {
		return
	}

	a.registerMutex.Lock()
	defer a.registerMutex.Unlock()

	a.mu.Lock()
	// 只有在注册中状态才处理超时；由可取消的重试定时器统一调度（同一时刻只保留一个）
	scheduled := false
	if a.registerState == RegisterStateRegistering && !a.stopping && a.ctx != nil && a.ctx.Err() == nil {
		a.scheduleRegisterRetryLocked()
		scheduled = true
	}
	a.mu.Unlock()

	if scheduled {
		a.logger.Println("SIP注册超时，将进行重试")
		a.logger.Printf("注册超时，%v后进行重试", RegisterRetryInterval)
	}
}

// retryRegisterIfCurrent 仅当重试代际仍为当前尝试时才执行重试，丢弃已作废的定时器回调
func (a *Agent) retryRegisterIfCurrent(attemptID uint64) {
	a.retryRegisterForAttempt(attemptID)
}

// retryRegister 重试注册
func (a *Agent) retryRegister() {
	a.retryRegisterForAttempt(0)
}

// retryRegisterForAttempt 执行注册重试；attemptID 非 0 时需在 registerMutex 内校验代际仍为当前尝试
func (a *Agent) retryRegisterForAttempt(attemptID uint64) {
	if a.isStopped() {
		return
	}

	a.registerMutex.Lock()
	defer a.registerMutex.Unlock()

	if a.isStopped() {
		return
	}

	a.mu.Lock()
	if attemptID != 0 && a.registerAttemptID != attemptID {
		a.mu.Unlock()
		return
	}
	// 超时重试时状态仍是 Registering；认证被拒(403/404 等)失败后状态为 Failed，也必须继续重试
	shouldRetry := (a.registerState == RegisterStateRegistering || a.registerState == RegisterStateFailed) && !a.unregistering
	if shouldRetry {
		a.stopRegisterRetryLocked()
		a.registerState = RegisterStateRegistering
		// 刷新注册重试沿用同一 Call-ID（RFC 3261 10.2），只换 branch、CSeq 递增，
		// 避免部分平台把新 Call-ID 当成第二条绑定
		a.branch = generateBranch()
		a.authChallenges = 0 // 新一轮尝试重新计数
		a.registerRetryCount++
	}
	a.mu.Unlock()

	if shouldRetry {
		a.logger.Println("开始注册重试")

		// 重新发送注册请求
		cseq := a.beginRegisterTransaction(false)
		request := a.buildRegisterRequest(cseq, "")
		if err := a.sendMessage(request); err != nil {
			a.logger.Printf("重试注册发送请求失败: %v", err)
			a.handleRegisterFailure(fmt.Errorf("重试注册发送请求失败: %v", err))
		} else {
			// 重新启动超时定时器
			a.startRegisterTimeoutTimer()
		}
	}
}

// handleRegisterFailure 处理注册失败
func (a *Agent) handleRegisterFailure(err error) {
	a.mu.Lock()
	wasRegistered := a.registered
	a.registered = false
	a.registerState = RegisterStateFailed
	a.lastError = err.Error()
	// 停止超时定时器，并作废当前事务的待确认应答（重试会重新登记）
	if a.registerTimer != nil {
		a.registerTimer.Stop()
		a.registerTimer = nil
	}
	a.pendingRegisterCSeq = 0
	scheduled := false
	if !a.stopping && a.ctx != nil && a.ctx.Err() == nil {
		a.scheduleRegisterRetryLocked()
		scheduled = true
	}
	a.mu.Unlock()

	a.logger.Printf("SIP注册失败: %v", err)
	if scheduled {
		a.logger.Printf("注册失败，%v后进行重试", RegisterRetryInterval)
	}
	if wasRegistered && a.callbacks.OnUnregistered != nil {
		a.callbacks.OnUnregistered()
	}
}

// resolveExpires 计算实际发送的注册有效期（注销为 0，正常注册不低于国标下限 3600s）
func (a *Agent) resolveExpires(expires string) string {
	if expires == "" {
		a.mu.RLock()
		configured := a.sipConfig.Expires
		a.mu.RUnlock()

		if configured > 0 {
			expires = strconv.Itoa(configured)
		} else {
			expires = strconv.Itoa(MinRegisterExpires)
		}
	}

	if expires != "0" {
		if value, err := strconv.Atoi(expires); err == nil && value < MinRegisterExpires {
			a.logger.Printf("注册有效期 %d 秒低于国标下限 %d 秒，已按 %d 秒发送", value, MinRegisterExpires, MinRegisterExpires)
			expires = strconv.Itoa(MinRegisterExpires)
		}
	}

	return expires
}

// buildRegisterRequest 构造REGISTER请求，cseq 为本次事务的 CSeq
func (a *Agent) buildRegisterRequest(cseq int, expires string) string {
	expires = a.resolveExpires(expires)

	a.mu.RLock()
	callID := a.callID
	branch := a.branch
	tag := a.tag
	platformID := a.sipConfig.PlatformID
	domain := a.sipConfig.Domain
	deviceID := a.sipConfig.DeviceID
	localIP := a.localAddr.IP.String()
	localPort := a.localAddr.Port
	a.mu.RUnlock()

	// 注意：REGISTER的URI应该是平台ID，不是设备ID
	uri := fmt.Sprintf("sip:%s@%s", platformID, domain)
	fromURI := fmt.Sprintf("sip:%s@%s", deviceID, domain)
	toURI := fromURI
	contactURI := fmt.Sprintf("sip:%s@%s:%d", deviceID, localIP, localPort)

	request := fmt.Sprintf("REGISTER %s SIP/2.0\r\n", uri)
	request += fmt.Sprintf("Via: SIP/2.0/UDP %s:%d;rport;branch=%s\r\n", localIP, localPort, branch)
	request += fmt.Sprintf("From: <%s>;tag=%s\r\n", fromURI, tag)
	request += fmt.Sprintf("To: <%s>\r\n", toURI)
	request += fmt.Sprintf("Contact: <%s>\r\n", contactURI)
	request += fmt.Sprintf("Call-ID: %s\r\n", callID)
	request += fmt.Sprintf("CSeq: %d REGISTER\r\n", cseq)
	request += fmt.Sprintf("Max-Forwards: 70\r\n")
	request += fmt.Sprintf("Expires: %s\r\n", expires)
	request += fmt.Sprintf("X-GB-Ver: 2.0\r\n")
	request += fmt.Sprintf("User-Agent: GB28181-Simulator/1.0\r\n")
	request += fmt.Sprintf("Content-Length: 0\r\n")
	request += "\r\n"

	return request
}

// buildRegisterRequestWithAuth 构造带认证信息的REGISTER请求，expires 为 0 时表示注销
func (a *Agent) buildRegisterRequestWithAuth(cseq int, nonce, realm, expires string) string {
	expires = a.resolveExpires(expires)

	a.mu.RLock()
	callID := a.callID
	branch := a.branch
	tag := a.tag
	platformID := a.sipConfig.PlatformID
	domain := a.sipConfig.Domain
	deviceID := a.sipConfig.DeviceID
	localIP := a.localAddr.IP.String()
	localPort := a.localAddr.Port
	a.mu.RUnlock()

	// 注意：REGISTER的URI应该是平台ID，不是设备ID
	uri := fmt.Sprintf("sip:%s@%s", platformID, domain)
	fromURI := fmt.Sprintf("sip:%s@%s", deviceID, domain)
	toURI := fromURI
	contactURI := fmt.Sprintf("sip:%s@%s:%d", deviceID, localIP, localPort)

	// 计算认证信息
	auth := a.calculateDigestAuth("REGISTER", uri, nonce, realm)

	request := fmt.Sprintf("REGISTER %s SIP/2.0\r\n", uri)
	request += fmt.Sprintf("Via: SIP/2.0/UDP %s:%d;rport;branch=%s\r\n", localIP, localPort, branch)
	request += fmt.Sprintf("From: <%s>;tag=%s\r\n", fromURI, tag)
	request += fmt.Sprintf("To: <%s>\r\n", toURI)
	request += fmt.Sprintf("Contact: <%s>\r\n", contactURI)
	request += fmt.Sprintf("Call-ID: %s\r\n", callID)
	request += fmt.Sprintf("CSeq: %d REGISTER\r\n", cseq)
	request += fmt.Sprintf("Max-Forwards: 70\r\n")
	request += fmt.Sprintf("Expires: %s\r\n", expires)
	request += fmt.Sprintf("X-GB-Ver: 2.0\r\n")
	request += fmt.Sprintf("User-Agent: GB28181-Simulator/1.0\r\n")
	request += fmt.Sprintf("Authorization: %s\r\n", auth)
	request += fmt.Sprintf("Content-Length: 0\r\n")
	request += "\r\n"

	return request
}

// calculateDigestAuth 计算Digest认证
func (a *Agent) calculateDigestAuth(method, uri, nonce, realm string) string {
	a.mu.RLock()
	username := a.sipConfig.Username
	password := a.sipConfig.Password
	a.mu.RUnlock()

	// 生成cnonce和nc
	cnonce := fmt.Sprintf("%X", time.Now().UnixNano())
	nc := "00000001"
	qop := "auth"

	// 计算HA1
	ha1 := fmt.Sprintf("%x", md5.Sum([]byte(fmt.Sprintf("%s:%s:%s", username, realm, password))))

	// 计算HA2
	ha2 := fmt.Sprintf("%x", md5.Sum([]byte(fmt.Sprintf("%s:%s", method, uri))))

	// 计算response，包含qop参数
	responseStr := fmt.Sprintf("%s:%s:%s:%s:%s:%s", ha1, nonce, nc, cnonce, qop, ha2)
	response := fmt.Sprintf("%x", md5.Sum([]byte(responseStr)))

	// 构造完整的Authorization头
	return fmt.Sprintf(`Digest username="%s",realm="%s",nonce="%s",response="%s",uri="%s",qop="%s",cnonce="%s",nc=%s`,
		username, realm, nonce, response, uri, qop, cnonce, nc)
}

// receiveMessages 接收SIP消息
func (a *Agent) receiveMessages() {
	defer a.wg.Done()

	buffer := make([]byte, 4096)
	for {
		select {
		case <-a.ctx.Done():
			return
		default:
			a.conn.SetReadDeadline(time.Now().Add(1 * time.Second))
			n, remoteAddr, err := a.conn.ReadFromUDP(buffer)
			if err != nil {
				if netErr, ok := err.(net.Error); ok && netErr.Timeout() {
					continue
				}
				a.logger.Printf("接收SIP消息失败: %v\n", err)
				continue
			}

			message := string(buffer[:n])
			a.logger.Printf("收到SIP消息:\n%s\n", message)

			go a.handleMessage(message, remoteAddr)
		}
	}
}

// handleMessage 处理接收到的SIP消息
func (a *Agent) handleMessage(message string, remoteAddr *net.UDPAddr) {
	lines := strings.Split(message, "\r\n")
	if len(lines) == 0 {
		return
	}

	firstLine := lines[0]

	// 处理响应消息
	if strings.HasPrefix(firstLine, "SIP/2.0") {
		a.handleResponse(message, lines)
	} else {
		// 处理请求消息
		a.handleRequest(message, lines, remoteAddr)
	}
}

// handleResponse 处理SIP响应
func (a *Agent) handleResponse(message string, lines []string) {
	// 记录平台响应时间，供心跳失联检测使用
	a.mu.Lock()
	a.lastResponseTime = time.Now()
	a.mu.Unlock()

	firstLine := lines[0]
	parts := strings.SplitN(firstLine, " ", 3)
	if len(parts) < 2 {
		return
	}

	statusCode := parts[1]
	a.logger.Printf("收到SIP响应: %s\n", statusCode)

	// REGISTER 应答必须按 Call-ID + CSeq 匹配，避免把其它注册事务（刷新、迟到重传）的应答误判为本次结果
	callID, cseq, isRegisterResponse := a.parseRegisterResponse(message)
	var unregisterTxn, registerTxn bool
	if isRegisterResponse {
		unregisterTxn, registerTxn = a.matchRegisterTransaction(callID, cseq)
	}

	switch statusCode {
	case "200":
		if !isRegisterResponse {
			return
		}

		switch {
		case unregisterTxn:
			a.logger.Println("收到平台注销确认")
			a.finishUnregisterTransaction()
		case registerTxn:
			a.confirmRegistration(callID, cseq, message)
		default:
			a.logger.Printf("忽略非当前事务的REGISTER 200 OK: Call-ID=%s, CSeq=%d\n", callID, cseq)
		}
	case "401":
		if !isRegisterResponse {
			return
		}
		if !registerTxn && !unregisterTxn {
			a.logger.Printf("忽略非当前事务的REGISTER 401: Call-ID=%s, CSeq=%d\n", callID, cseq)
			return
		}
		a.handleRegisterChallenge(message, unregisterTxn)
	case "403", "404":
		if isRegisterResponse {
			a.handleRegisterError(statusCode, callID, cseq, unregisterTxn, registerTxn)
		} else {
			a.logger.Printf("收到SIP响应: %s\n", statusCode)
		}
	default:
		a.logger.Printf("收到SIP响应: %s\n", statusCode)
		if isRegisterResponse {
			a.handleRegisterError(statusCode, callID, cseq, unregisterTxn, registerTxn)
		}
	}
}

// parseRegisterResponse 解析 SIP 响应中的 Call-ID 与 REGISTER 事务的 CSeq
func (a *Agent) parseRegisterResponse(message string) (callID string, cseq int, ok bool) {
	hasCSeq := false

	for _, line := range strings.Split(message, "\r\n") {
		lower := strings.ToLower(line)
		switch {
		case strings.HasPrefix(lower, "call-id:"):
			callID = strings.TrimSpace(line[len("Call-ID:"):])
		case strings.HasPrefix(lower, "cseq:"):
			fields := strings.Fields(strings.TrimSpace(line[len("CSeq:"):]))
			if len(fields) < 2 || !strings.EqualFold(fields[1], "REGISTER") {
				return "", 0, false
			}
			value, err := strconv.Atoi(fields[0])
			if err != nil {
				return "", 0, false
			}
			cseq = value
			hasCSeq = true
		}
	}

	if !hasCSeq {
		return "", 0, false
	}
	return callID, cseq, true
}

// confirmRegistration 处理注册成功应答：更新状态并按注册有效期安排刷新
func (a *Agent) confirmRegistration(callID string, cseq int, message string) {
	expires := a.parseExpires(message)

	a.mu.Lock()
	// 匹配后到落状态之间可能发生配置更新/作废事务，落状态前必须在同一把锁内复核事务仍有效
	if a.callID != callID || a.pendingRegisterCSeq != cseq || a.unregistering {
		a.mu.Unlock()
		a.logger.Printf("忽略已失效事务的REGISTER 200 OK: Call-ID=%s, CSeq=%d\n", callID, cseq)
		return
	}
	a.stopRegisterRetryLocked()
	if a.registerTimer != nil {
		a.registerTimer.Stop()
		a.registerTimer = nil
	}
	wasRegistered := a.registered
	a.registered = true
	a.registerState = RegisterStateRegistered
	a.pendingRegisterCSeq = 0
	a.pendingUnregisterCSeq = 0
	if expires > 0 {
		a.registerExpires = expires
	}
	now := time.Now()
	a.registrationTime = &now
	a.lastError = "" // 清除错误信息
	a.mu.Unlock()

	// 按注册有效期定时刷新，否则到期后被平台判为过期
	a.scheduleRegisterRefresh()

	if wasRegistered {
		a.logger.Println("SIP注册刷新成功")
		return
	}

	a.logger.Println("SIP注册成功")
	if a.callbacks.OnRegistered != nil {
		a.callbacks.OnRegistered()
	}
}

// finishUnregisterTransaction 收口注销事务：清理待确认标记并唤醒等待方
func (a *Agent) finishUnregisterTransaction() {
	a.mu.Lock()
	a.stopRegisterRetryLocked()
	if a.registerTimer != nil {
		a.registerTimer.Stop()
		a.registerTimer = nil
	}
	a.unregistering = false
	a.registered = false
	a.registerState = RegisterStateUnregistered
	a.registerExpires = 0
	a.pendingUnregisterCSeq = 0
	ch := a.unregisteredCh
	a.unregisteredCh = nil
	a.mu.Unlock()

	if ch != nil {
		close(ch)
	}
}

// handleRegisterChallenge 处理 401 认证挑战：重发带认证的 REGISTER（注销保持 Expires: 0）
func (a *Agent) handleRegisterChallenge(message string, unregistering bool) {
	a.mu.Lock()
	if a.registerTimer != nil {
		a.registerTimer.Stop()
		a.registerTimer = nil
	}
	a.authChallenges++
	attempts := a.authChallenges
	a.mu.Unlock()

	if attempts > maxAuthChallenges {
		a.logger.Printf("REGISTER 认证重试超过 %d 次，放弃本次事务\n", maxAuthChallenges)
		if unregistering {
			a.finishUnregisterTransaction()
			return
		}
		a.handleRegisterFailure(fmt.Errorf("REGISTER 认证失败次数过多"))
		return
	}

	nonce, realm := a.parseWWWAuthenticate(message)
	if nonce == "" || realm == "" {
		a.logger.Println("无法解析WWW-Authenticate头")
		if unregistering {
			// 注销无法完成认证：直接收口，避免阻塞停止流程
			a.finishUnregisterTransaction()
			return
		}
		a.mu.Lock()
		a.lastError = "无法解析认证信息"
		a.mu.Unlock()
		a.handleRegisterFailure(fmt.Errorf("无法解析认证信息"))
		return
	}

	a.logger.Printf("收到认证挑战，realm=%s, nonce=%s\n", realm, nonce)
	a.logger.Println("重新发送带认证的REGISTER")

	// 注销必须保持 Expires: 0，否则会变成重新注册
	expires := ""
	if unregistering {
		expires = "0"
	}

	// 认证重试换 branch、CSeq 递增，并登记为新事务（旧 CSeq 随之失效）
	a.mu.Lock()
	a.branch = generateBranch()
	a.mu.Unlock()

	cseq := a.beginRegisterTransaction(unregistering)
	authRequest := a.buildRegisterRequestWithAuth(cseq, nonce, realm, expires)

	// 注销不需要注册超时重试
	if !unregistering {
		a.startRegisterTimeoutTimer()
	}

	if err := a.sendMessage(authRequest); err != nil {
		a.logger.Printf("发送带认证的REGISTER失败: %v\n", err)
		if unregistering {
			a.finishUnregisterTransaction()
			return
		}
		a.handleRegisterFailure(fmt.Errorf("发送认证REGISTER请求失败: %v", err))
	}
}

// handleRegisterError 处理平台拒绝注册/注销的应答（403/404/其它非 2xx）
func (a *Agent) handleRegisterError(statusCode, callID string, cseq int, unregisterTxn, registerTxn bool) {
	if unregisterTxn {
		a.logger.Printf("平台拒绝注销请求(%s) (Call-ID=%s, CSeq=%d)，结束注销事务\n", statusCode, callID, cseq)
		a.finishUnregisterTransaction()
		return
	}

	if !registerTxn {
		a.logger.Printf("忽略非当前事务的REGISTER应答: Call-ID=%s, CSeq=%d, 状态 %s\n", callID, cseq, statusCode)
		return
	}

	if statusCode == "403" {
		a.logger.Printf("SIP注册被拒绝: 403 Forbidden (Call-ID=%s, CSeq=%d)\n", callID, cseq)
	} else {
		a.logger.Printf("SIP注册失败: %s (Call-ID=%s, CSeq=%d)\n", statusCode, callID, cseq)
	}

	a.mu.Lock()
	a.lastError = fmt.Sprintf("SIP注册失败: %s", statusCode)
	a.mu.Unlock()
	a.handleRegisterFailure(fmt.Errorf("SIP注册失败: %s", statusCode))
}

// handleRequest 处理SIP请求
func (a *Agent) handleRequest(message string, lines []string, remoteAddr *net.UDPAddr) {
	firstLine := lines[0]

	if strings.HasPrefix(firstLine, "INVITE") {
		a.handleInviteRequest(message, lines, remoteAddr)
	} else if strings.HasPrefix(firstLine, "ACK") {
		a.handleAckRequest(message, lines, remoteAddr)
	} else if strings.HasPrefix(firstLine, "BYE") {
		a.handleByeRequest(message, lines, remoteAddr)
	} else if strings.HasPrefix(firstLine, "MESSAGE") {
		a.handleMessageRequest(message, lines, remoteAddr)
	}
}

// handleInviteRequest 处理INVITE请求
//
// 多通道会话策略：
//   - 同一 Call-ID、同一 CSeq 的 INVITE 重传：按 RFC 3261 重发已发出的 200 OK 原文；
//   - 同一 Call-ID、更高 CSeq 的 re-INVITE：作为会话刷新，媒体目标未变化时不重启 RTP 流；
//   - 同一通道的新 Call-ID：替换该通道旧会话（不影响其它通道）；
//   - 不同通道的新 Call-ID：并发建立独立会话，分别按通道配置的视频源推流；
//   - 每个会话独立维护 ACK 重传/超时与 Session-Expires。
func (a *Agent) handleInviteRequest(message string, lines []string, remoteAddr *net.UDPAddr) {
	// 串行化会话请求：期间耗时回调（停旧流/启动新流）不会与重传的 INVITE、BYE、超时定时器交错
	a.sessionOpMu.Lock()
	defer a.sessionOpMu.Unlock()

	a.logger.Println("收到INVITE请求")

	// 解析SDP信息获取目标地址、端口和平台分配的SSRC
	targetIP, targetPort, inviteSSRC := a.parseSDPFromInvite(message)
	if targetIP == "" || targetPort == 0 {
		a.logger.Println("INVITE请求中未找到有效的SDP信息")
		a.sendResponse(message, "400 Bad Request", "", remoteAddr)
		return
	}

	// 解析Call-ID
	callID := a.extractCallIDFromMessage(message)
	if callID == "" {
		a.logger.Println("INVITE请求中未找到Call-ID")
		a.sendResponse(message, "400 Bad Request", "", remoteAddr)
		return
	}
	inviteCSeq := extractCSeqNumber(message)
	seDelta, sePresent := parseSessionExpires(message)
	channelID := a.resolveInviteChannelID(message)

	// 同一 Call-ID 的请求：事务重传或 re-INVITE
	if current, ok := a.sessionSnapshot(callID); ok {
		// 同 CSeq 视为 INVITE 事务重传（RFC 3261 13.3.1.4：重传必须得到相同应答）
		if inviteCSeq == 0 || current.inviteCSeq == 0 || inviteCSeq == current.inviteCSeq {
			a.resendInviteOK(message, current, remoteAddr)
			return
		}
		if inviteCSeq < current.inviteCSeq {
			// RFC 3261 12.2.2：乱序的低 CSeq 请求应返回 500，并可携带 Retry-After
			a.logger.Printf("收到乱序的低 CSeq INVITE: Call-ID=%s, CSeq=%d < %d，返回500\n", callID, inviteCSeq, current.inviteCSeq)
			response := a.buildResponse(message, "500 Server Internal Error", "", []string{"Retry-After: 1"})
			if err := a.sendRawResponse(response, remoteAddr); err != nil {
				a.logger.Printf("发送500响应失败: %v\n", err)
			}
			return
		}
		a.handleReInvite(message, current, inviteCSeq, channelID, targetIP, targetPort, inviteSSRC, seDelta, sePresent, remoteAddr)
		return
	}

	// 确定本次会话使用的 SSRC（INVITE 的 y= 优先）
	sessionSSRC := a.resolveSSRC(inviteSSRC)
	expires := 0
	if sePresent {
		expires = seDelta
	}
	dialog := a.applySessionDialogDefaults(extractSessionDialogRaw(message, remoteAddr))
	sess := &session{
		callID:       callID,
		channelID:    channelID,
		ssrc:         sessionSSRC,
		startTime:    time.Now(),
		inviteCSeq:   inviteCSeq,
		targetIP:     targetIP,
		targetPort:   targetPort,
		remoteTag:    dialog.remoteTag,
		remoteURI:    dialog.remoteURI,
		remoteTarget: dialog.remoteTarget,
		localURI:     dialog.localURI,
		remoteAddr:   dialog.remoteAddr,
		expires:      expires,
	}

	// 同通道旧会话被替换，不同通道会话保留，实现多通道并发点播
	a.mu.Lock()
	replaced := a.installSessionLocked(sess)
	a.mu.Unlock()
	for _, old := range replaced {
		a.logger.Printf("通道 %s 收到新的点播请求(Call-ID=%s)，结束并替换现有会话(Call-ID=%s)\n", channelID, callID, old.callID)
		a.notifySessionEnd(old.callID, old.channelID, "被同通道新的点播请求替换")
	}

	a.logger.Printf("开始会话: Call-ID=%s, 通道=%s, 目标地址: %s:%d, SSRC: %d\n", callID, channelID, targetIP, targetPort, sessionSSRC)

	// 调用回调启动该会话对应的 RTP 流
	var err error
	if a.callbacks.OnInvite != nil {
		err = a.callbacks.OnInvite(callID, channelID, targetIP, targetPort, sessionSSRC)
	}
	if err != nil {
		a.logger.Printf("处理INVITE请求失败: %v\n", err)

		a.mu.Lock()
		a.clearSessionIfLocked(callID)
		a.mu.Unlock()

		// 根据错误类型返回不同的响应
		if strings.Contains(err.Error(), "RTP流已在发送中") {
			a.sendResponse(message, "486 Busy Here", "", remoteAddr)
			a.logger.Println("RTP流忙，已发送486 Busy Here响应")
		} else {
			a.sendResponse(message, "500 Internal Server Error", "", remoteAddr)
			a.logger.Println("已发送500 Internal Server Error响应")
		}
		return
	}

	// 构造SDP响应
	sdpResponse := a.buildSDPResponse(callID, sessionSSRC)

	// 发送 200 OK（同时登记 ACK 等待/重传状态）
	var extra []string
	if sePresent {
		extra = append(extra, sessionExpiresHeaders(seDelta)...)
	}
	if _, err := a.sendInviteOK(message, sdpResponse, extra, remoteAddr); err != nil {
		a.logger.Printf("发送INVITE 200 OK失败: %v\n", err)
		a.mu.Lock()
		a.clearSessionIfLocked(callID)
		a.mu.Unlock()
		a.notifySessionEnd(callID, channelID, "INVITE 200 OK 发送失败")
		return
	}

	// 平台携带/要求 Session-Expires 时启动会话保活计时
	a.mu.Lock()
	if s, ok := a.sessions[callID]; ok && s.expires > 0 {
		a.armSessionExpireTimerLocked(s)
	}
	a.mu.Unlock()

	a.logger.Printf("已发送INVITE 200 OK响应: Call-ID=%s, 通道=%s, SSRC=%d\n", callID, channelID, sessionSSRC)
}

// resendInviteOK 处理同一事务的 INVITE 重传：原样重发已发出的 200 OK；
// 若该应答已被 ACK 确认（待确认报文已清理），则按当前会话状态重建后重发。
// 调用方已持有 sessionOpMu。
func (a *Agent) resendInviteOK(request string, current session, remoteAddr *net.UDPAddr) {
	callID := current.callID
	cseq := extractCSeqNumber(request)

	a.mu.RLock()
	if s, ok := a.sessions[callID]; ok {
		current = *s
	}
	a.mu.RUnlock()

	// 仅当待确认报文确实属于本次重传的 INVITE 时才原样重发，避免错配其它事务的应答
	if current.pendingAckResp != "" &&
		(current.pendingAckCSeq == 0 || cseq == 0 || current.pendingAckCSeq == cseq) {
		a.logger.Printf("收到 INVITE 重传，重发已发送的 200 OK（逐字节一致）: Call-ID=%s\n", callID)
		if err := a.sendRawResponse(current.pendingAckResp, remoteAddr); err != nil {
			a.logger.Printf("重发INVITE 200 OK失败: %v\n", err)
		}
		return
	}

	var extra []string
	if current.expires > 0 {
		extra = append(extra, sessionExpiresHeaders(current.expires)...)
	}
	response := a.buildResponse(request, "200 OK", a.buildSDPResponse(callID, current.ssrc), extra)
	if err := a.sendRawResponse(response, remoteAddr); err != nil {
		a.logger.Printf("重发INVITE 200 OK失败: %v\n", err)
	}
}

// handleReInvite 处理同一会话内更高 CSeq 的 re-INVITE（如 Session-Expires 保活刷新）。
// 调用方已持有 sessionOpMu。
func (a *Agent) handleReInvite(message string, current session, inviteCSeq int, channelID string,
	targetIP string, targetPort int, inviteSSRC uint32, seDelta int, sePresent bool, remoteAddr *net.UDPAddr) {

	callID := current.callID
	effectiveChannel := current.channelID
	if channelID != "" {
		effectiveChannel = channelID
	}
	dialog := extractSessionDialogRaw(message, remoteAddr)
	newSSRC := current.ssrc
	if inviteSSRC != 0 {
		newSSRC = inviteSSRC
	}
	targetChanged := targetIP != current.targetIP || targetPort != current.targetPort ||
		newSSRC != current.ssrc || effectiveChannel != current.channelID
	a.logger.Printf("收到会话内 re-INVITE: Call-ID=%s, CSeq=%d, 通道=%s, 目标=%s:%d, SSRC=%d\n",
		callID, inviteCSeq, effectiveChannel, targetIP, targetPort, newSSRC)

	// 先原子推进会话 CSeq：后续重传的同一 re-INVITE 会按“同 CSeq 重传”重发本次 200 OK
	a.mu.Lock()
	if s, ok := a.sessions[callID]; ok {
		s.inviteCSeq = inviteCSeq
	}
	a.mu.Unlock()

	if targetChanged {
		// 媒体目标/SSRC/通道变化：需要先停该会话旧流，再按新参数重启
		a.logger.Printf("re-INVITE 媒体参数变化（%s:%d/%d 通道=%s -> %s:%d/%d 通道=%s），重启 RTP 流\n",
			current.targetIP, current.targetPort, current.ssrc, current.channelID,
			targetIP, targetPort, newSSRC, effectiveChannel)
		a.notifySessionEnd(callID, current.channelID, "re-INVITE 变更媒体参数，重启 RTP 流")
		if a.callbacks.OnInvite != nil {
			if err := a.callbacks.OnInvite(callID, effectiveChannel, targetIP, targetPort, newSSRC); err != nil {
				a.logger.Printf("re-INVITE 重启RTP流失败: %v\n", err)
				a.mu.Lock()
				a.clearSessionIfLocked(callID)
				a.mu.Unlock()
				a.sendResponse(message, "500 Internal Server Error", "", remoteAddr)
				return
			}
		}
	}

	// 更新会话状态并续期 Session-Expires（未携带 Session-Expires 时沿用原协商值）
	a.mu.Lock()
	expires := current.expires
	if s, ok := a.sessions[callID]; ok {
		s.channelID = effectiveChannel
		s.ssrc = newSSRC
		s.targetIP = targetIP
		s.targetPort = targetPort
		if sePresent {
			s.expires = seDelta
		}
		if dialog.remoteTag != "" {
			s.remoteTag = dialog.remoteTag
		}
		if dialog.remoteURI != "" {
			s.remoteURI = dialog.remoteURI
		}
		if dialog.remoteTarget != "" {
			s.remoteTarget = dialog.remoteTarget
		}
		if dialog.localURI != "" {
			s.localURI = dialog.localURI
		}
		if dialog.remoteAddr != nil {
			s.remoteAddr = dialog.remoteAddr
		}
		expires = s.expires
	}
	a.mu.Unlock()

	var extra []string
	if expires > 0 {
		extra = append(extra, sessionExpiresHeaders(expires)...)
	}
	sdpResponse := a.buildSDPResponse(callID, newSSRC)
	if _, err := a.sendInviteOK(message, sdpResponse, extra, remoteAddr); err != nil {
		a.logger.Printf("发送 re-INVITE 200 OK失败: %v\n", err)
		a.mu.Lock()
		a.clearSessionIfLocked(callID)
		a.mu.Unlock()
		a.notifySessionEnd(callID, effectiveChannel, "re-INVITE 200 OK 发送失败")
		return
	}
	a.mu.Lock()
	if s, ok := a.sessions[callID]; ok && s.expires > 0 {
		a.armSessionExpireTimerLocked(s)
	}
	a.mu.Unlock()
	a.logger.Printf("已发送 re-INVITE 200 OK响应: Call-ID=%s, 通道=%s, SSRC=%d\n", callID, effectiveChannel, newSSRC)
}

// handleAckRequest 处理平台对 INVITE 200 OK 的 ACK，确认会话建立并停止重传
func (a *Agent) handleAckRequest(message string, lines []string, remoteAddr *net.UDPAddr) {
	callID := a.extractCallIDFromMessage(message)
	cseq := extractCSeqNumber(message)

	a.mu.Lock()
	matched := false
	if s, ok := a.sessions[callID]; ok && s.pendingAckResp != "" &&
		(s.pendingAckCSeq == 0 || cseq == 0 || s.pendingAckCSeq == cseq) {
		a.stopAckWaitLocked(s)
		matched = true
	}
	a.mu.Unlock()

	if matched {
		a.logger.Printf("收到 ACK，会话已确认: Call-ID=%s\n", callID)
	}
}

// resolveSSRC 确定会话使用的 SSRC：优先平台在 INVITE 中分配的 y=，其次配置缺省值，最后按标准生成
func (a *Agent) resolveSSRC(inviteSSRC uint32) uint32 {
	if inviteSSRC != 0 {
		return inviteSSRC
	}

	a.mu.RLock()
	fallback := a.defaultSSRC
	a.mu.RUnlock()

	if fallback != 0 {
		return fallback
	}

	if ssrc := a.generateSSRC(); ssrc != 0 {
		return ssrc
	}

	return 100001314
}

// sessionDialogInfo 会话对话上下文，用于设备侧主动发送 in-dialog 请求（如 BYE）
type sessionDialogInfo struct {
	remoteTag    string // 平台 From tag
	remoteURI    string // 平台 From URI
	remoteTarget string // 平台 Contact URI（in-dialog 请求的 Request-URI）
	localURI     string // 设备 To URI
	remoteAddr   *net.UDPAddr
}

// extractSessionDialogRaw 从 INVITE 请求中提取对话上下文（不补默认值，缺失字段为空）
func extractSessionDialogRaw(invite string, remoteAddr *net.UDPAddr) sessionDialogInfo {
	return sessionDialogInfo{
		remoteTag:    extractHeaderParam(invite, "From:", "tag"),
		remoteURI:    extractHeaderURI(invite, "From:"),
		remoteTarget: extractHeaderURI(invite, "Contact:"),
		localURI:     extractHeaderURI(invite, "To:"),
		remoteAddr:   remoteAddr,
	}
}

// applySessionDialogDefaults 为缺失的对话 URI 补默认值（仅新建会话时使用）
func (a *Agent) applySessionDialogDefaults(info sessionDialogInfo) sessionDialogInfo {
	a.mu.RLock()
	deviceID := a.sipConfig.DeviceID
	platformID := a.sipConfig.PlatformID
	domain := a.sipConfig.Domain
	a.mu.RUnlock()
	if info.localURI == "" {
		info.localURI = fmt.Sprintf("sip:%s@%s", deviceID, domain)
	}
	if info.remoteURI == "" {
		info.remoteURI = fmt.Sprintf("sip:%s@%s", platformID, domain)
	}
	if info.remoteTarget == "" {
		info.remoteTarget = info.remoteURI
	}
	return info
}

// findHeaderLine 查找指定头的首行（头名大小写不敏感）
func findHeaderLine(message, header string) string {
	for _, line := range strings.Split(message, "\r\n") {
		if len(line) >= len(header) && strings.EqualFold(line[:len(header)], header) {
			return line
		}
	}
	return ""
}

// extractHeaderURI 提取头中尖括号内的 URI；无尖括号时取 addr-spec 部分
func extractHeaderURI(message, header string) string {
	line := findHeaderLine(message, header)
	if line == "" {
		return ""
	}
	rest := strings.TrimSpace(line[len(header):])
	if start := strings.Index(rest, "<"); start >= 0 {
		if end := strings.Index(rest[start:], ">"); end > start {
			return strings.TrimSpace(rest[start+1 : start+end])
		}
	}
	if idx := strings.IndexAny(rest, "; \t"); idx >= 0 {
		rest = rest[:idx]
	}
	return strings.TrimSpace(rest)
}

// extractHeaderParam 提取头参数值（如 From 的 tag），从头参数区（尖括号之外）查找
func extractHeaderParam(message, header, param string) string {
	line := findHeaderLine(message, header)
	if line == "" {
		return ""
	}
	searchFrom := 0
	if idx := strings.Index(line, ">"); idx >= 0 {
		searchFrom = idx + 1
	}
	for _, part := range strings.Split(line[searchFrom:], ";") {
		part = strings.TrimSpace(part)
		if len(part) > len(param)+1 && strings.EqualFold(part[:len(param)], param) && part[len(param)] == '=' {
			return strings.TrimSpace(part[len(param)+1:])
		}
	}
	return ""
}

// TerminateSessionBye 由设备侧主动发送 BYE 结束全部活跃会话（兼容旧版单会话调用）。
func (a *Agent) TerminateSessionBye(reason string) error {
	return a.terminateSessionsBye(nil, reason)
}

// TerminateChannelSessionsBye 由设备侧主动发送 BYE 结束指定通道的活跃会话（用于通道视频源切换重建会话）。
func (a *Agent) TerminateChannelSessionsBye(channelID, reason string) error {
	return a.terminateSessionsBye(func(s session) bool { return s.channelID == channelID }, reason)
}

// terminateSessionsBye 发送 BYE 结束匹配的会话；无论 BYE 是否成功送达，都会清理本地会话并回调 OnSessionEnd。
func (a *Agent) terminateSessionsBye(match func(session) bool, reason string) error {
	a.sessionOpMu.Lock()
	defer a.sessionOpMu.Unlock()

	a.mu.Lock()
	targets := make([]session, 0)
	for id, s := range a.sessions {
		if match == nil || match(*s) {
			targets = append(targets, *s)
			s.stopTimers()
			delete(a.sessions, id)
		}
	}
	conn := a.conn
	localAddr := a.localAddr
	serverAddr := a.serverAddr
	deviceID := a.sipConfig.DeviceID
	platformID := a.sipConfig.PlatformID
	domain := a.sipConfig.Domain
	a.mu.Unlock()

	if len(targets) == 0 {
		return fmt.Errorf("当前没有活跃会话")
	}

	var firstErr error
	for _, sess := range targets {
		request, sendErr := a.buildByeRequest(sess, conn, localAddr, serverAddr, deviceID, platformID, domain)
		if sendErr != nil {
			a.logger.Printf("设备主动发送 BYE 失败，已在本地结束会话: Call-ID=%s，错误: %v\n", sess.callID, sendErr)
			if firstErr == nil {
				firstErr = sendErr
			}
		} else {
			a.logger.Printf("设备主动发送 BYE 结束会话: Call-ID=%s, 通道=%s，原因: %s\n", sess.callID, sess.channelID, reason)
			a.logger.Printf("发送SIP请求:\n%s\n", request)
		}
		a.notifySessionEnd(sess.callID, sess.channelID, reason)
	}
	return firstErr
}

// buildByeRequest 根据会话对话上下文构造并发送 BYE 请求
func (a *Agent) buildByeRequest(sess session, conn *net.UDPConn, localAddr, serverAddr *net.UDPAddr, deviceID, platformID, domain string) (string, error) {
	localURI := sess.localURI
	localTag := sess.toTag
	remoteURI := sess.remoteURI
	remoteTag := sess.remoteTag
	remoteTarget := sess.remoteTarget
	remoteAddr := sess.remoteAddr

	if localURI == "" {
		localURI = fmt.Sprintf("sip:%s@%s", deviceID, domain)
	}
	if localTag == "" {
		localTag = generateTag()
	}
	if remoteURI == "" {
		remoteURI = fmt.Sprintf("sip:%s@%s", platformID, domain)
	}
	if remoteTarget == "" {
		remoteTarget = remoteURI
	}
	if remoteAddr == nil {
		remoteAddr = serverAddr
	}

	viaHost := "0.0.0.0"
	viaPort := 0
	if localAddr != nil {
		viaHost = localAddr.IP.String()
		viaPort = localAddr.Port
	}

	toHeader := fmt.Sprintf("To: <%s>", remoteURI)
	if remoteTag != "" {
		toHeader += ";tag=" + remoteTag
	}
	request := fmt.Sprintf("BYE %s SIP/2.0\r\n", remoteTarget)
	request += fmt.Sprintf("Via: SIP/2.0/UDP %s:%d;branch=%s\r\n", viaHost, viaPort, generateBranch())
	request += fmt.Sprintf("From: <%s>;tag=%s\r\n", localURI, localTag)
	request += toHeader + "\r\n"
	request += fmt.Sprintf("Call-ID: %s\r\n", sess.callID)
	request += fmt.Sprintf("CSeq: %d BYE\r\n", a.nextCSeq())
	request += "Max-Forwards: 70\r\n"
	request += "User-Agent: GB28181-Simulator/1.0\r\n"
	request += "Content-Length: 0\r\n\r\n"

	if conn == nil || remoteAddr == nil {
		return request, fmt.Errorf("UDP连接未就绪，无法发送 BYE")
	}
	if _, err := conn.WriteToUDP([]byte(request), remoteAddr); err != nil {
		return request, fmt.Errorf("发送 BYE 失败: %v", err)
	}
	return request, nil
}

// handleByeRequest 处理BYE请求 - 按照GB28181-2016标准和重试规范
func (a *Agent) handleByeRequest(message string, lines []string, remoteAddr *net.UDPAddr) {
	// 与 INVITE 处理串行，避免会话建立/替换过程中被 BYE 并发打断
	a.sessionOpMu.Lock()
	defer a.sessionOpMu.Unlock()

	a.logger.Println("收到BYE请求，准备结束会话")

	// 按 Call-ID 定位会话；不同通道的并发会话互不影响
	callID := a.extractCallIDFromMessage(message)
	a.mu.RLock()
	_, exists := a.sessions[callID]
	a.mu.RUnlock()
	if callID == "" || !exists {
		a.logger.Printf("收到BYE请求，但 Call-ID 不存在: Call-ID=%s\n", callID)
		a.sendResponse(message, "481 Call/Transaction Does Not Exist", "", remoteAddr)
		return
	}

	a.logger.Printf("验证通过，开始结束会话: Call-ID=%s\n", callID)

	// 按照GB28181规范：必须先发送200 OK响应
	a.sendResponse(message, "200 OK", "", remoteAddr)
	a.logger.Println("已发送BYE 200 OK响应")

	// 立即清除会话状态，防止重复处理
	a.mu.Lock()
	sess := a.clearSessionLocked(callID)
	a.mu.Unlock()

	a.logger.Printf("已清除会话状态: Call-ID=%s\n", callID)

	// 调用回调函数停止该会话对应的 RTP 流（包含重试机制）
	if a.callbacks.OnBye != nil {
		var lastErr error
		for attempt := 1; attempt <= 3; attempt++ {
			a.logger.Printf("第%d次尝试处理BYE请求回调\n", attempt)
			if err := a.callbacks.OnBye(callID); err != nil {
				lastErr = err
				a.logger.Printf("第%d次处理BYE请求失败: %v\n", attempt, err)
				if attempt < 3 {
					time.Sleep(time.Duration(attempt*100) * time.Millisecond)
					continue
				}
			} else {
				a.logger.Println("BYE请求处理完成，会话已成功结束")
				lastErr = nil
				break
			}
		}

		if lastErr != nil {
			a.logger.Printf("BYE请求处理最终失败: %v\n", lastErr)
		} else {
			a.logger.Println("BYE请求处理完成，SIP会话已成功结束")
		}
	} else if sess != nil {
		a.notifySessionEnd(sess.callID, sess.channelID, "平台BYE结束会话")
	} else {
		a.logger.Println("没有设置BYE处理回调函数")
	}

	a.logger.Println("SIP BYE处理完成，会话已结束")
}

// handleMessageRequest 处理MESSAGE请求（心跳和查询）
func (a *Agent) handleMessageRequest(message string, lines []string, remoteAddr *net.UDPAddr) {
	// 解析XML内容
	xmlContent := a.parseXMLContent(message)
	if xmlContent != "" {
		a.handleXMLCommand(xmlContent, message, remoteAddr)
	} else {
		// 普通的MESSAGE请求，只发送200 OK响应
		a.sendResponse(message, "200 OK", "", remoteAddr)
	}
}

// sendResponse 发送SIP响应
func (a *Agent) sendResponse(request, status, body string, remoteAddr *net.UDPAddr) error {
	response := a.buildResponse(request, status, body, nil)
	return a.sendRawResponse(response, remoteAddr)
}

// buildResponse 构造SIP响应报文
func (a *Agent) buildResponse(request, status, body string, extraHeaders []string) string {
	// 解析请求头信息
	lines := strings.Split(request, "\r\n")
	via := ""
	from := ""
	to := ""
	callID := ""
	rawCallID := ""
	cseq := ""
	firstLine := ""
	if len(lines) > 0 {
		firstLine = lines[0]
	}

	for _, line := range lines {
		if strings.HasPrefix(line, "Via:") {
			via = line
		} else if strings.HasPrefix(line, "From:") {
			from = line
		} else if strings.HasPrefix(line, "To:") {
			to = line
		} else if strings.HasPrefix(line, "Call-ID:") {
			callID = line
			rawCallID = strings.TrimSpace(line[len("Call-ID:"):])
		} else if strings.HasPrefix(line, "CSeq:") {
			cseq = line
		}
	}

	isInviteOK := strings.Contains(firstLine, "INVITE") && strings.Contains(status, "200")

	// 非 1xx 响应必须由 UAS 生成 To tag（RFC 3261 8.2.6.2）。tag 是 To 头参数，
	// 必须写在尖括号之外（GB/T 28181 J.4.5：To: <sip:...>;tag=xxx）。
	if !strings.HasPrefix(status, "1") && !strings.Contains(to, "tag=") {
		toTag := generateTag()
		if isInviteOK {
			// 同一 INVITE 事务的 200 OK 重传必须带相同 tag，否则平台侧对话状态会错乱
			toTag = a.dialogTag(rawCallID)
		}
		to = appendToTag(to, toTag)
	}

	// 构造响应
	response := fmt.Sprintf("SIP/2.0 %s\r\n", status)
	response += via + "\r\n"
	response += from + "\r\n"
	response += to + "\r\n"

	// INVITE 200 OK 需要携带 Contact 头
	if isInviteOK {
		localIP := a.localAddr.IP.String()
		localPort := a.localAddr.Port
		contactURI := fmt.Sprintf("sip:%s@%s:%d", a.sipConfig.DeviceID, localIP, localPort)
		response += fmt.Sprintf("Contact: <%s>\r\n", contactURI)
	}

	response += callID + "\r\n"
	response += cseq + "\r\n"

	// 添加其他必要的头
	if isInviteOK {
		response += "Max-Forwards: 70\r\n"
		response += "User-Agent: GB28181-Simulator/1.0\r\n"
	}

	// 附加头（如 Session-Expires）
	for _, header := range extraHeaders {
		response += header + "\r\n"
	}

	if body != "" {
		if strings.Contains(body, "<?xml") {
			// XML 内容
			response += fmt.Sprintf("Content-Type: Application/MANSCDP+xml\r\n")
		} else {
			// SDP 内容
			response += fmt.Sprintf("Content-Type: application/sdp\r\n")
		}
		response += fmt.Sprintf("Content-Length: %d\r\n", len(body))
		response += "\r\n"
		response += body
	} else {
		response += "Content-Length: 0\r\n"
		response += "\r\n"
	}

	return response
}

// sendRawResponse 发送已构造好的SIP响应原文
func (a *Agent) sendRawResponse(response string, remoteAddr *net.UDPAddr) error {
	if _, err := a.conn.WriteToUDP([]byte(response), remoteAddr); err != nil {
		return fmt.Errorf("发送SIP响应失败: %v", err)
	}

	a.logger.Printf("发送SIP响应:\n%s\n", response)
	return nil
}

// appendToTag 把 tag 作为 To 头参数追加到尖括号之外（RFC 3261 20.39）。
// 写进 <...> 内部会变成 URI 参数，平台解析不到对话 tag。
func appendToTag(to, toTag string) string {
	to = strings.TrimRight(to, " \t")
	if idx := strings.Index(to, ">"); idx >= 0 {
		return to[:idx+1] + ";tag=" + toTag + to[idx+1:]
	}
	uri := strings.TrimSpace(strings.TrimPrefix(to, "To:"))
	return "To: <" + uri + ">;tag=" + toTag
}

// dialogTag 返回指定 Call-ID 会话的 To tag：首次生成后保存，重传时复用，
// 保证同一事务的 200 OK 重传内容一致（RFC 3261 13.3.1.4）。
func (a *Agent) dialogTag(callID string) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	if s, ok := a.sessions[callID]; ok {
		if s.toTag == "" {
			s.toTag = generateTag()
		}
		return s.toTag
	}
	return generateTag()
}

// ackTimerT1 返回 T1 间隔（RFC 3261 默认 500ms；测试可通过 ackT1 覆盖）
func (a *Agent) ackTimerT1() time.Duration {
	if a.ackT1 > 0 {
		return a.ackT1
	}
	return sipT1
}

// timerH 返回 Timer H（RFC 3261：64*T1）——INVITE 200 OK 发出后等待 ACK 的最长时间
func (a *Agent) timerH() time.Duration {
	return 64 * a.ackTimerT1()
}

// sendInviteOK 构造并发送 INVITE 200 OK，同时登记 ACK 等待状态（RFC 3261 13.3.1.4）。
// 先登记再发包：避免平台 ACK 到达过快时尚未登记待确认状态而被忽略。
func (a *Agent) sendInviteOK(request, body string, extraHeaders []string, remoteAddr *net.UDPAddr) (string, error) {
	response := a.buildResponse(request, "200 OK", body, extraHeaders)
	callID := a.extractCallIDFromMessage(request)
	cseq := extractCSeqNumber(request)
	a.armAckWait(response, callID, cseq, remoteAddr)
	if err := a.sendRawResponse(response, remoteAddr); err != nil {
		a.mu.Lock()
		if s, ok := a.sessions[callID]; ok {
			a.stopAckWaitLocked(s)
		}
		a.mu.Unlock()
		return "", err
	}
	return response, nil
}

// armAckWait 在指定 Call-ID 的会话上记录已发送的 INVITE 200 OK 原文并启动 Timer G 重传 / Timer H 超时
func (a *Agent) armAckWait(response, callID string, cseq int, remoteAddr *net.UDPAddr) {
	t1 := a.ackTimerT1()
	deadline := time.Now().Add(a.timerH())

	a.mu.Lock()
	s, ok := a.sessions[callID]
	if !ok {
		a.mu.Unlock()
		a.logger.Printf("会话已不存在，无法登记 ACK 等待: Call-ID=%s\n", callID)
		return
	}
	a.stopAckWaitLocked(s)
	s.pendingAckCSeq = cseq
	s.pendingAckResp = response
	s.pendingAckAddr = remoteAddr
	s.ackDeadline = deadline
	s.ackTimer = time.AfterFunc(t1, func() { a.handleAckTimer(callID, cseq, t1) })
	a.mu.Unlock()
}

// stopAckWaitLocked 停止指定会话的 ACK 等待/重传并清空待确认应答（调用方需持有 a.mu）
func (a *Agent) stopAckWaitLocked(s *session) {
	if s.ackTimer != nil {
		s.ackTimer.Stop()
		s.ackTimer = nil
	}
	s.pendingAckCSeq = 0
	s.pendingAckResp = ""
	s.pendingAckAddr = nil
	s.ackDeadline = time.Time{}
}

// handleAckTimer 未收到 ACK 时按 RFC 3261 Timer G（间隔翻倍，上限 T2）重传 200 OK；
// 到达 Timer H（64*T1）仍未收到 ACK 则认为会话建立失败，释放会话并停止媒体流。
func (a *Agent) handleAckTimer(callID string, cseq int, interval time.Duration) {
	a.mu.Lock()
	s, ok := a.sessions[callID]
	if !ok || s.pendingAckResp == "" || s.pendingAckCSeq != cseq {
		a.mu.Unlock()
		return
	}
	now := time.Now()
	if !now.Before(s.ackDeadline) {
		a.mu.Unlock()
		a.handleAckTimeout(callID, cseq)
		return
	}
	response := s.pendingAckResp
	addr := s.pendingAckAddr

	// 下一次重传间隔翻倍，上限 T2；不超过 Timer H 截止时间
	t2 := sipT2
	if timeout := a.timerH(); t2 > timeout {
		t2 = timeout
	}
	next := interval * 2
	if next > t2 {
		next = t2
	}
	if now.Add(next).After(s.ackDeadline) {
		next = s.ackDeadline.Sub(now)
	}
	if next <= 0 {
		next = time.Millisecond
	}
	s.ackTimer = time.AfterFunc(next, func() { a.handleAckTimer(callID, cseq, next) })

	// 持锁完成重传写包：ACK 处理必须等这次写包结束，避免 ACK 后仍写出一份“迟到的”重传
	sent := false
	var sendErr error
	if addr != nil && a.conn != nil {
		if _, sendErr = a.conn.WriteToUDP([]byte(response), addr); sendErr == nil {
			sent = true
		}
	}
	a.mu.Unlock()

	if sendErr != nil {
		a.logger.Printf("重传 INVITE 200 OK 失败: %v\n", sendErr)
		return
	}
	if sent {
		a.logger.Printf("未收到 ACK，重传 INVITE 200 OK: Call-ID=%s\n", callID)
	}
}

// handleAckTimeout Timer H 到期仍未收到 ACK：与请求处理串行后确认归属，释放该会话并停止媒体流
func (a *Agent) handleAckTimeout(callID string, cseq int) {
	a.sessionOpMu.Lock()
	defer a.sessionOpMu.Unlock()

	a.mu.Lock()
	s, ok := a.sessions[callID]
	if !ok || s.pendingAckResp == "" || s.pendingAckCSeq != cseq {
		a.mu.Unlock()
		return
	}
	timeout := a.timerH()
	channelID := s.channelID
	a.clearSessionLocked(callID)
	a.mu.Unlock()

	reason := fmt.Sprintf("INVITE 200 OK 发出后 %v 内未收到 ACK，会话建立失败", timeout)
	a.logger.Printf("%s，结束会话并停止媒体流: Call-ID=%s\n", reason, callID)
	a.notifySessionEnd(callID, channelID, reason)
}

// notifySessionEnd 调用上层回调停止指定会话（Call-ID/通道）的媒体流
func (a *Agent) notifySessionEnd(callID, channelID, reason string) {
	if cb := a.callbacks.OnSessionEnd; cb != nil {
		if err := cb(callID, channelID, reason); err != nil {
			a.logger.Printf("结束会话时停止媒体流失败: Call-ID=%s, 错误: %v\n", callID, err)
		}
	}
}

// armSessionExpireTimerLocked 启动/续期指定会话的 Session-Expires 计时（调用方需持有 a.mu）
func (a *Agent) armSessionExpireTimerLocked(s *session) {
	if s.expireTimer != nil {
		s.expireTimer.Stop()
		s.expireTimer = nil
	}
	if s.expires <= 0 {
		return
	}
	callID := s.callID
	deadline := time.Now().Add(time.Duration(s.expires) * time.Second)
	s.expiresAt = deadline
	s.expireTimer = time.AfterFunc(time.Duration(s.expires)*time.Second, func() {
		a.handleSessionExpireTimer(callID, deadline)
	})
}

// handleSessionExpireTimer Session-Expires 到期仍未收到平台 re-INVITE 刷新时释放该会话
func (a *Agent) handleSessionExpireTimer(callID string, deadline time.Time) {
	a.sessionOpMu.Lock()
	defer a.sessionOpMu.Unlock()

	a.mu.Lock()
	s, ok := a.sessions[callID]
	if !ok || !s.expiresAt.Equal(deadline) {
		a.mu.Unlock()
		return
	}
	expires := s.expires
	channelID := s.channelID
	a.clearSessionLocked(callID)
	a.mu.Unlock()

	reason := fmt.Sprintf("Session-Expires 到期（%d 秒内未收到平台 re-INVITE 刷新）", expires)
	a.logger.Printf("%s，自动释放会话: Call-ID=%s\n", reason, callID)
	a.notifySessionEnd(callID, channelID, reason)
}

// parseSessionExpires 解析 INVITE 中的 Session-Expires / Require: timer（RFC 4028）。
// 返回协商的会话间隔（秒）以及平台是否启用会话保活；未启用时返回 (0, false)。
func parseSessionExpires(message string) (int, bool) {
	delta := 0
	present := false
	requireTimer := false
	for _, line := range strings.Split(message, "\r\n") {
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "session-expires:") {
			value := strings.TrimSpace(line[len("Session-Expires:"):])
			first := strings.SplitN(value, ";", 2)[0]
			if fields := strings.Fields(first); len(fields) > 0 {
				if v, err := strconv.Atoi(fields[0]); err == nil {
					delta = v
					present = true
				}
			}
		} else if strings.HasPrefix(lower, "require:") {
			for _, field := range strings.Split(strings.TrimSpace(line[len("Require:"):]), ",") {
				if strings.EqualFold(strings.TrimSpace(field), "timer") {
					requireTimer = true
				}
			}
		}
	}
	if !present && requireTimer {
		// Require: timer 但未携带会话间隔：按 RFC 4028 默认 1800 秒
		delta = defaultSessionExpires
		present = true
	}
	if present && delta < minSessionExpires {
		delta = minSessionExpires
	}
	return delta, present
}

// sessionExpiresHeaders 生成 200 OK 中的 Session-Expires 与 Require: timer 头。
// refresher=uac 由平台负责刷新；RFC 4028 §9 要求 refresher 为 uac 时响应必须携带 Require: timer。
func sessionExpiresHeaders(delta int) []string {
	return []string{
		fmt.Sprintf("Session-Expires: %d;refresher=uac", delta),
		"Require: timer",
	}
}

// parseWWWAuthenticate 解析WWW-Authenticate头
func (a *Agent) parseWWWAuthenticate(message string) (nonce, realm string) {
	lines := strings.Split(message, "\r\n")
	for _, line := range lines {
		if strings.HasPrefix(line, "WWW-Authenticate:") {
			// 简单解析nonce和realm
			if strings.Contains(line, "nonce=") {
				start := strings.Index(line, "nonce=\"") + 7
				end := strings.Index(line[start:], "\"") + start
				nonce = line[start:end]
			}
			if strings.Contains(line, "realm=") {
				start := strings.Index(line, "realm=\"") + 7
				end := strings.Index(line[start:], "\"") + start
				realm = line[start:end]
			}
		}
	}
	return
}

// parseSDPFromInvite 从INVITE请求中解析SDP信息（目标地址、端口和平台分配的SSRC）
func (a *Agent) parseSDPFromInvite(message string) (string, int, uint32) {
	lines := strings.Split(message, "\r\n")
	inSDP := false
	var targetIP string
	var targetPort int
	var targetSSRC uint32

	a.logger.Println("开始解析INVITE中的SDP信息")

	for _, line := range lines {
		if line == "" && !inSDP {
			inSDP = true
			a.logger.Println("进入SDP解析段")
			continue
		}

		if inSDP {
			// 解析连接信息 c=IN IP4 <IP地址>
			if strings.HasPrefix(line, "c=IN IP4 ") {
				targetIP = strings.TrimSpace(strings.TrimPrefix(line, "c=IN IP4 "))
				a.logger.Printf("解析到SDP目标IP: %s\n", targetIP)
			}
			// 解析媒体描述 m=video <端口> RTP/AVP <payload>
			if strings.HasPrefix(line, "m=video ") {
				parts := strings.Fields(line)
				if len(parts) >= 2 {
					if port, err := strconv.Atoi(parts[1]); err == nil {
						targetPort = port
						a.logger.Printf("解析到SDP目标端口: %d\n", targetPort)
					} else {
						a.logger.Printf("解析SDP端口失败: %v, 行内容: %s\n", err, line)
					}
				} else {
					a.logger.Printf("m=video行格式错误: %s\n", line)
				}
			}
			// 解析扩展属性 y=<SSRC>（GB/T 28181-2016 附录 F）
			if strings.HasPrefix(line, "y=") {
				value, err := strconv.ParseUint(strings.TrimSpace(strings.TrimPrefix(line, "y=")), 10, 64)
				if err != nil || value > 0xFFFFFFFF {
					a.logger.Printf("解析SDP SSRC失败: %v, 行内容: %s\n", err, line)
				} else {
					targetSSRC = uint32(value)
					a.logger.Printf("解析到SDP SSRC: %d\n", targetSSRC)
				}
			}
		}
	}

	// 如果没有找到有效的IP和端口，记录错误
	if targetIP == "" || targetPort == 0 {
		a.logger.Printf("SDP解析失败 - IP: '%s', Port: %d\n", targetIP, targetPort)
		a.logger.Printf("完整INVITE消息:\n%s\n", message)
		return "", 0, 0
	}

	a.logger.Printf("成功解析SDP - 目标地址: %s:%d, SSRC: %d\n", targetIP, targetPort, targetSSRC)
	return targetIP, targetPort, targetSSRC
}

// buildSDPResponse 构造SDP响应，ssrc 必须与 RTP 包头一致
func (a *Agent) buildSDPResponse(_ string, ssrc uint32) string {
	a.mu.RLock()
	localIP := a.localAddr.IP.String()
	ownerID := a.sipConfig.DeviceID
	a.mu.RUnlock()

	// 使用默认RTP端口（仅作 SDP 声明，媒体方向为 sendonly）
	rtpPort := 6000

	sdp := fmt.Sprintf("v=0\r\n")
	sdp += fmt.Sprintf("o=%s 0 0 IN IP4 %s\r\n", ownerID, localIP)
	sdp += fmt.Sprintf("s=Play\r\n")
	sdp += fmt.Sprintf("c=IN IP4 %s\r\n", localIP)
	sdp += fmt.Sprintf("t=0 0\r\n")
	sdp += fmt.Sprintf("m=video %d RTP/AVP 96\r\n", rtpPort)
	sdp += fmt.Sprintf("a=rtpmap:96 PS/90000\r\n")
	sdp += fmt.Sprintf("a=sendonly\r\n")
	// y= 为媒体流 SSRC（GB/T 28181-2016 附录 F），必须与 RTP 包头 SSRC 一致
	sdp += fmt.Sprintf("y=%010d\r\n", ssrc)
	// f= 为可选媒体描述（附录 G），按配置下发，未配置时不输出该行
	if media := a.mediaDescription(); media != "" {
		sdp += media + "\r\n"
	}

	a.logger.Printf("构造SDP响应 - 本地地址: %s:%d, SSRC: %d\n", localIP, rtpPort, ssrc)
	a.logger.Printf("SDP内容:\n%s\n", sdp)
	return sdp
}

// mediaDescription 按 GB/T 28181-2016 附录 G 组装 f= 行：
// f=v/编码格式/分辨率/帧率/码率类型/码率大小a/编码格式/码率大小/采样率
// 返回空字符串表示不下发 f=（标准中 f= 为可选字段）
func (a *Agent) mediaDescription() string {
	a.mu.RLock()
	cfg := a.sdpConfig
	a.mu.RUnlock()

	if cfg.VideoCodec <= 0 && cfg.AudioCodec <= 0 {
		return ""
	}

	// 只有视频/只有音频时，另一段留空但必须保留分隔符（v///// 或 a///）
	video := "v/////"
	if cfg.VideoCodec > 0 {
		video = "v/" + strconv.Itoa(cfg.VideoCodec) + "/" + cfg.Resolution + "/" +
			sdpParam(cfg.FrameRate) + "/" + sdpParam(cfg.BitrateType) + "/" + sdpParam(cfg.BitrateSize)
	}

	audio := "a///"
	if cfg.AudioCodec > 0 {
		audio = "a/" + strconv.Itoa(cfg.AudioCodec) + "/" + sdpParam(cfg.AudioBitrate) + "/" + sdpParam(cfg.AudioSampleRate)
	}

	return "f=" + video + audio
}

// sdpParam 将 0 视为“该参数无值”，但保留分隔符以维持 f= 结构完整
func sdpParam(value int) string {
	if value <= 0 {
		return ""
	}
	return strconv.Itoa(value)
}

// sendMessage 发送SIP消息
func (a *Agent) sendMessage(message string) error {
	_, err := a.conn.WriteToUDP([]byte(message), a.serverAddr)
	if err != nil {
		return fmt.Errorf("发送SIP消息失败: %v", err)
	}

	a.logger.Printf("发送SIP消息:\n%s\n", message)
	return nil
}

// sendManSCDPResponse 以独立的 MESSAGE 事务向平台发送 MANSCDP 应答
// 按 GB/T 28181-2016 要求，设备对查询请求的应答必须以新的 MESSAGE 请求发送，不能放在 200 OK 的 body 中
func (a *Agent) sendManSCDPResponse(toURI, xmlBody string, remoteAddr *net.UDPAddr) error {
	if toURI == "" {
		toURI = fmt.Sprintf("sip:%s@%s", a.sipConfig.PlatformID, a.sipConfig.Domain)
	}
	fromURI := fmt.Sprintf("sip:%s@%s", a.sipConfig.DeviceID, a.sipConfig.Domain)

	request := fmt.Sprintf("MESSAGE %s SIP/2.0\r\n", toURI)
	request += fmt.Sprintf("Via: SIP/2.0/UDP %s:%d;rport;branch=%s\r\n", a.localAddr.IP.String(), a.localAddr.Port, generateBranch())
	// 每个新请求使用独立的 From tag（RFC 3261 8.1.1.3），不再复用注册时的固定 tag
	request += fmt.Sprintf("From: <%s>;tag=%s\r\n", fromURI, generateTag())
	request += fmt.Sprintf("To: <%s>\r\n", toURI)
	request += fmt.Sprintf("Call-ID: %s\r\n", generateCallID())
	request += fmt.Sprintf("CSeq: %d MESSAGE\r\n", a.nextCSeq())
	request += "Max-Forwards: 70\r\n"
	request += "User-Agent: GB28181-Simulator/1.0\r\n"
	request += "Content-Type: Application/MANSCDP+xml\r\n"
	request += fmt.Sprintf("Content-Length: %d\r\n", len(xmlBody))
	request += "\r\n"
	request += xmlBody

	target := remoteAddr
	if target == nil {
		target = a.serverAddr
	}

	if _, err := a.conn.WriteToUDP([]byte(request), target); err != nil {
		return fmt.Errorf("发送MANSCDP应答失败: %v", err)
	}

	a.logger.Printf("发送MANSCDP应答MESSAGE:\n%s\n", request)
	return nil
}

// extractFromURI 从 SIP 请求的 From 头中提取 URI，作为应答 MESSAGE 的目标
func (a *Agent) extractFromURI(message string) string {
	for _, line := range strings.Split(message, "\r\n") {
		if !strings.HasPrefix(line, "From:") {
			continue
		}

		value := strings.TrimSpace(strings.TrimPrefix(line, "From:"))
		if start := strings.Index(value, "<"); start >= 0 {
			if end := strings.Index(value[start:], ">"); end > 0 {
				return value[start+1 : start+end]
			}
		}
		if idx := strings.Index(value, ";"); idx >= 0 {
			value = value[:idx]
		}
		return strings.TrimSpace(value)
	}
	return ""
}

// heartbeatLoop 心跳循环
func (a *Agent) heartbeatLoop() {
	defer a.wg.Done()

	ticker := time.NewTicker(time.Duration(a.sipConfig.HeartbeatInterval) * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-a.ctx.Done():
			return
		case <-ticker.C:
			if !a.IsRegistered() {
				continue
			}
			a.sendHeartbeat()
			a.checkPlatformAlive()
		}
	}
}

// sendHeartbeat 发送心跳消息
func (a *Agent) sendHeartbeat() error {
	a.logger.Println("发送心跳消息")

	// 构造心跳MESSAGE请求 - 发送给平台
	uri := fmt.Sprintf("sip:%s@%s", a.sipConfig.PlatformID, a.sipConfig.Domain)
	fromURI := fmt.Sprintf("sip:%s@%s", a.sipConfig.DeviceID, a.sipConfig.Domain)
	toURI := fmt.Sprintf("sip:%s@%s", a.sipConfig.PlatformID, a.sipConfig.Domain)

	request := fmt.Sprintf("MESSAGE %s SIP/2.0\r\n", uri)
	request += fmt.Sprintf("Via: SIP/2.0/UDP %s:%d;branch=%s\r\n", a.localAddr.IP.String(), a.localAddr.Port, generateBranch())
	// 每个新请求使用独立的 From tag（RFC 3261 8.1.1.3），不再复用注册时的固定 tag
	request += fmt.Sprintf("From: <%s>;tag=%s\r\n", fromURI, generateTag())
	request += fmt.Sprintf("To: <%s>\r\n", toURI)
	request += fmt.Sprintf("Call-ID: %s\r\n", generateCallID())
	request += fmt.Sprintf("CSeq: %d MESSAGE\r\n", a.nextCSeq())
	request += fmt.Sprintf("Max-Forwards: 70\r\n")
	request += fmt.Sprintf("User-Agent: GB28181-Simulator/1.0\r\n")
	request += fmt.Sprintf("Content-Type: Application/MANSCDP+xml\r\n")

	// 心跳XML内容（GB/T 28181-2016 9.6.1 状态信息报送，消息体见附录 A.2.5，仅含 CmdType/SN/DeviceID/Status）
	xmlBody := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<Notify>
<CmdType>Keepalive</CmdType>
<SN>%d</SN>
<DeviceID>%s</DeviceID>
<Status>OK</Status>
</Notify>`,
		time.Now().Unix(),
		a.sipConfig.DeviceID)

	request += fmt.Sprintf("Content-Length: %d\r\n", len(xmlBody))
	request += "\r\n"
	request += xmlBody

	if err := a.sendMessage(request); err != nil {
		a.logger.Printf("发送心跳失败: %v\n", err)
		return err
	}

	if a.callbacks.OnHeartbeat != nil {
		a.callbacks.OnHeartbeat()
	}

	return nil
}

// extractCallIDFromMessage 从SIP消息中提取Call-ID
func (a *Agent) extractCallIDFromMessage(message string) string {
	lines := strings.Split(message, "\r\n")
	for _, line := range lines {
		if strings.HasPrefix(line, "Call-ID:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "Call-ID:"))
		}
	}
	return ""
}

// extractCSeqNumber 从SIP消息中提取 CSeq 序号（失败返回 0）
func extractCSeqNumber(message string) int {
	for _, line := range strings.Split(message, "\r\n") {
		lower := strings.ToLower(line)
		if strings.HasPrefix(lower, "cseq:") {
			fields := strings.Fields(strings.TrimSpace(line[len("CSeq:"):]))
			if len(fields) > 0 {
				if v, err := strconv.Atoi(fields[0]); err == nil {
					return v
				}
			}
			return 0
		}
	}
	return 0
}

// IsSessionActive 检查是否有活跃会话
func (a *Agent) IsSessionActive() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return len(a.sessions) > 0
}

// ActiveSessionCount 返回当前活跃会话数量
func (a *Agent) ActiveSessionCount() int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return len(a.sessions)
}

// GetSessionInfo 获取一个活跃会话的信息（多会话时返回最早建立的会话）
func (a *Agent) GetSessionInfo() (string, *time.Time) {
	a.mu.RLock()
	defer a.mu.RUnlock()
	var picked *session
	for _, s := range a.sessions {
		if picked == nil || s.startTime.Before(picked.startTime) ||
			(s.startTime.Equal(picked.startTime) && s.callID < picked.callID) {
			picked = s
		}
	}
	if picked == nil {
		return "", nil
	}
	t := picked.startTime
	return picked.callID, &t
}

// 辅助函数

func generateCallID() string {
	return fmt.Sprintf("%d@simulator", time.Now().UnixNano())
}

// branchSeq 保证同一时间片内多次生成 branch 也不重复（Windows 时钟精度较低）
var branchSeq uint64

func generateBranch() string {
	return fmt.Sprintf("z9hG4bK%x%04x", time.Now().UnixNano(), atomic.AddUint64(&branchSeq, 1)&0xffff)
}

// nextCSeq 取下一个 CSeq（并发安全）
func (a *Agent) nextCSeq() int {
	a.cseqMu.Lock()
	defer a.cseqMu.Unlock()

	value := a.cseq
	a.cseq++
	return value
}

// tagSeq 保证同一纳秒内多次生成 tag 也不重复
var tagSeq uint64

// generateTag 生成 SIP tag。tag 是 RFC 3261 的 token，这里只用十六进制数字，
// 与国标示例（tag=32128）和真实设备（纯数字）风格一致，也避免出现 "tag=tagxxx"。
func generateTag() string {
	return fmt.Sprintf("%x%04x", time.Now().UnixNano(), atomic.AddUint64(&tagSeq, 1)&0xffff)
}

// generateSSRC 按 GB/T 28181-2016 附录 F 生成媒体流 SSRC：
// 首位 0 表示实时流，第 2~6 位取 SIP 监控域 ID 的第 4~8 位，第 7~10 位为域内不重复的四位整数
func (a *Agent) generateSSRC() uint32 {
	domainID := a.sipConfig.Domain
	if len(domainID) < 8 {
		domainID = a.sipConfig.PlatformID
	}
	if len(domainID) < 8 {
		domainID = a.sipConfig.DeviceID
	}

	domainFlag := "10000"
	if len(domainID) >= 8 {
		if flag := domainID[3:8]; flag != "" {
			if _, err := strconv.Atoi(flag); err == nil {
				domainFlag = flag
			}
		}
	}

	a.mu.Lock()
	defer a.mu.Unlock()

	for {
		seq := rand.Intn(9000) + 1000
		value, err := strconv.ParseUint(fmt.Sprintf("%s%04d", domainFlag, seq), 10, 32)
		if err != nil {
			return 0
		}
		if ssrc := uint32(value); ssrc != a.defaultSSRC && !a.hasSessionSSRCLocked(ssrc) {
			return ssrc
		}
	}
}

// hasSessionSSRCLocked 检查候选 SSRC 是否已被某个活跃会话占用（调用方需持有 a.mu）
func (a *Agent) hasSessionSSRCLocked(ssrc uint32) bool {
	for _, s := range a.sessions {
		if s.ssrc == ssrc {
			return true
		}
	}
	return false
}

// GetRegistrationTime 获取注册时间
func (a *Agent) GetRegistrationTime() *time.Time {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.registrationTime
}

// GetLastError 获取最后的错误信息
func (a *Agent) GetLastError() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.lastError
}

// IsRegistered 检查是否已注册
func (a *Agent) IsRegistered() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.registered
}

// parseXMLContent 从消息中解析XML内容
func (a *Agent) parseXMLContent(message string) string {
	// 支持不同的行分隔符
	lines := strings.Split(strings.ReplaceAll(message, "\r\n", "\n"), "\n")
	inBody := false
	xmlContent := ""

	for _, line := range lines {
		if line == "" && !inBody {
			inBody = true
			continue
		}
		if inBody {
			xmlContent += line + "\n"
		}
	}

	return strings.TrimSpace(xmlContent)
}

// handleXMLCommand 处理XML命令
func (a *Agent) handleXMLCommand(xmlContent, originalMessage string, remoteAddr *net.UDPAddr) {
	a.logger.Printf("处理XML命令: %s\n", xmlContent)

	// 解析命令类型
	cmdType := a.extractXMLValue(xmlContent, "CmdType")
	sn := a.extractXMLValue(xmlContent, "SN")
	deviceID := a.extractXMLValue(xmlContent, "DeviceID")

	switch cmdType {
	case "Catalog":
		a.handleCatalogQuery(sn, deviceID, originalMessage, remoteAddr)
	case "DeviceInfo":
		a.handleDeviceInfoQuery(sn, deviceID, originalMessage, remoteAddr)
	case "DeviceStatus":
		a.handleDeviceStatusQuery(sn, deviceID, originalMessage, remoteAddr)
	case "RecordInfo":
		a.handleRecordInfoQuery(sn, deviceID, originalMessage, remoteAddr)
	default:
		a.logger.Printf("未支持的XML命令类型: %s\n", cmdType)
		a.sendResponse(originalMessage, "200 OK", "", remoteAddr)
	}
}

// extractXMLValue 从 XML 中提取指定标签的值
func (a *Agent) extractXMLValue(xml, tagName string) string {
	startTag := fmt.Sprintf("<%s>", tagName)
	endTag := fmt.Sprintf("</%s>", tagName)

	startIndex := strings.Index(xml, startTag)
	if startIndex == -1 {
		return ""
	}
	startIndex += len(startTag)

	endIndex := strings.Index(xml[startIndex:], endTag)
	if endIndex == -1 {
		return ""
	}

	return xml[startIndex : startIndex+endIndex]
}

// xmlEscape 转义 XML 文本节点/属性值中的特殊字符
var xmlReplacer = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")

func xmlEscape(s string) string {
	return xmlReplacer.Replace(s)
}

// resolveDeviceID 查询请求未携带 DeviceID 时回退为设备自身编码
func (a *Agent) resolveDeviceID(deviceID string) string {
	if deviceID == "" {
		return a.sipConfig.DeviceID
	}
	return deviceID
}

// extractURIUser 从 SIP URI 中提取用户部分（通道编码），如 sip:34020000001320000001@3402000000 -> 34020000001320000001
func extractURIUser(uri string) string {
	uri = strings.TrimSpace(uri)
	lower := strings.ToLower(uri)
	if strings.HasPrefix(lower, "sips:") {
		uri = uri[5:]
	} else if strings.HasPrefix(lower, "sip:") {
		uri = uri[4:]
	}
	if idx := strings.Index(uri, "@"); idx >= 0 {
		uri = uri[:idx]
	}
	if idx := strings.Index(uri, ";"); idx >= 0 {
		uri = uri[:idx]
	}
	return strings.TrimSpace(uri)
}

// extractRequestURIUser 从 SIP 请求行中提取 Request-URI 的用户部分
func extractRequestURIUser(message string) string {
	firstLine := message
	if idx := strings.Index(firstLine, "\r\n"); idx >= 0 {
		firstLine = firstLine[:idx]
	}
	fields := strings.Fields(firstLine)
	if len(fields) < 2 {
		return ""
	}
	return extractURIUser(fields[1])
}

// resolveInviteChannelID 从 INVITE 的 Request-URI / To 头解析并匹配配置的通道 ID
func (a *Agent) resolveInviteChannelID(message string) string {
	channels := a.channelsSnapshot()
	candidates := []string{extractRequestURIUser(message), extractURIUser(extractHeaderURI(message, "To:"))}

	for _, c := range candidates {
		if c == "" {
			continue
		}
		for _, ch := range channels {
			if ch.ID == c {
				return c
			}
		}
	}

	a.mu.RLock()
	deviceID := a.sipConfig.DeviceID
	a.mu.RUnlock()
	// 旧平台可能用设备编码（而不是通道编码）发起点播：单通道或匹配设备编码时回退到首个通道
	if len(channels) > 0 {
		if len(channels) == 1 {
			return channels[0].ID
		}
		for _, c := range candidates {
			if c != "" && c == deviceID {
				return channels[0].ID
			}
		}
	}
	for _, c := range candidates {
		if c != "" {
			return c
		}
	}
	return ""
}

// handleCatalogQuery 处理目录查询
func (a *Agent) handleCatalogQuery(sn, deviceID, originalMessage string, remoteAddr *net.UDPAddr) {
	a.logger.Println("处理目录查询")

	deviceID = a.resolveDeviceID(deviceID)

	a.mu.RLock()
	sipCfg := a.sipConfig
	devCfg := a.deviceConfig
	channels := make([]config.ChannelConfig, len(a.channels))
	copy(channels, a.channels)
	a.mu.RUnlock()
	if len(channels) == 0 {
		channelID := sipCfg.ChannelID
		if channelID == "" {
			channelID = sipCfg.DeviceID
		}
		channels = []config.ChannelConfig{{ID: channelID, Name: devCfg.Name}}
	}

	var items strings.Builder
	for _, ch := range channels {
		name := ch.Name
		if name == "" {
			name = devCfg.Name
		}
		fmt.Fprintf(&items, `<Item>
<DeviceID>%s</DeviceID>
<Name>%s</Name>
<Manufacturer>%s</Manufacturer>
<Model>%s</Model>
<Owner>%s</Owner>
<CivilCode>%s</CivilCode>
<Address>%s</Address>
<ParentID>%s</ParentID>
<Parental>%d</Parental>
<SafetyWay>%d</SafetyWay>
<RegisterWay>%d</RegisterWay>
<Secrecy>%d</Secrecy>
<Status>ON</Status>
</Item>
`, xmlEscape(ch.ID), xmlEscape(name), xmlEscape(devCfg.Manufacturer), xmlEscape(devCfg.Model),
			xmlEscape(devCfg.Owner), xmlEscape(devCfg.CivilCode), xmlEscape(devCfg.Address), xmlEscape(deviceID),
			devCfg.Parental, devCfg.SafetyWay, devCfg.RegisterWay, devCfg.Secrecy)
	}

	// 构造目录响应XML（GB/T 28181-2016 9.5.3 设备目录查询，应答消息体见附录 A.2.6）
	catalogXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<Response>
<CmdType>Catalog</CmdType>
<SN>%s</SN>
<DeviceID>%s</DeviceID>
<SumNum>%d</SumNum>
<DeviceList Num="%d">
%s</DeviceList>
</Response>`,
		xmlEscape(sn), xmlEscape(deviceID), len(channels), len(channels), items.String())

	// 先回复不带 body 的 200 OK
	if err := a.sendResponse(originalMessage, "200 OK", "", remoteAddr); err != nil {
		a.logger.Printf("回复目录查询 200 OK 失败: %v\n", err)
		return
	}

	// 再以新的 MESSAGE 事务发送 Catalog 应答
	if err := a.sendManSCDPResponse(a.extractFromURI(originalMessage), catalogXML, remoteAddr); err != nil {
		a.logger.Printf("发送目录查询应答失败: %v\n", err)
	}
}

// handleDeviceInfoQuery 处理设备信息查询
func (a *Agent) handleDeviceInfoQuery(sn, deviceID, originalMessage string, remoteAddr *net.UDPAddr) {
	a.logger.Println("处理设备信息查询")

	deviceID = a.resolveDeviceID(deviceID)

	// 构造设备信息响应XML
	deviceInfoXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<Response>
<CmdType>DeviceInfo</CmdType>
<SN>%s</SN>
<DeviceID>%s</DeviceID>
<Manufacturer>%s</Manufacturer>
<Model>%s</Model>
<Owner>%s</Owner>
<CivilCode>%s</CivilCode>
<Address>%s</Address>
<Parental>%d</Parental>
<SafetyWay>%d</SafetyWay>
<RegisterWay>%d</RegisterWay>
<Secrecy>%d</Secrecy>
</Response>`,
		sn,
		deviceID,
		a.deviceConfig.Manufacturer,
		a.deviceConfig.Model,
		a.deviceConfig.Owner,
		a.deviceConfig.CivilCode,
		a.deviceConfig.Address,
		a.deviceConfig.Parental,
		a.deviceConfig.SafetyWay,
		a.deviceConfig.RegisterWay,
		a.deviceConfig.Secrecy)

	// 先回复不带 body 的 200 OK
	if err := a.sendResponse(originalMessage, "200 OK", "", remoteAddr); err != nil {
		a.logger.Printf("回复设备信息查询 200 OK 失败: %v\n", err)
		return
	}

	// 再以新的 MESSAGE 事务发送 DeviceInfo 应答
	if err := a.sendManSCDPResponse(a.extractFromURI(originalMessage), deviceInfoXML, remoteAddr); err != nil {
		a.logger.Printf("发送设备信息查询应答失败: %v\n", err)
	}
}

// handleDeviceStatusQuery 处理设备状态查询
func (a *Agent) handleDeviceStatusQuery(sn, deviceID, originalMessage string, remoteAddr *net.UDPAddr) {
	a.logger.Println("处理设备状态查询")

	deviceID = a.resolveDeviceID(deviceID)

	// 构造设备状态响应XML
	deviceStatusXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<Response>
<CmdType>DeviceStatus</CmdType>
<SN>%s</SN>
<DeviceID>%s</DeviceID>
<Online>ONLINE</Online>
<Status>OK</Status>
</Response>`,
		sn,
		deviceID)

	// 先回复不带 body 的 200 OK
	if err := a.sendResponse(originalMessage, "200 OK", "", remoteAddr); err != nil {
		a.logger.Printf("回复设备状态查询 200 OK 失败: %v\n", err)
		return
	}

	// 再以新的 MESSAGE 事务发送 DeviceStatus 应答
	if err := a.sendManSCDPResponse(a.extractFromURI(originalMessage), deviceStatusXML, remoteAddr); err != nil {
		a.logger.Printf("发送设备状态查询应答失败: %v\n", err)
	}
}

// handleRecordInfoQuery 处理录像信息查询
func (a *Agent) handleRecordInfoQuery(sn, deviceID, originalMessage string, remoteAddr *net.UDPAddr) {
	a.logger.Println("处理录像信息查询")

	deviceID = a.resolveDeviceID(deviceID)

	// 构造录像信息响应XML
	recordInfoXML := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<Response>
<CmdType>RecordInfo</CmdType>
<SN>%s</SN>
<DeviceID>%s</DeviceID>
<Name>%s</Name>
<SumNum>0</SumNum>
</Response>`,
		sn,
		deviceID,
		a.deviceConfig.Name)

	// 先回复不带 body 的 200 OK
	if err := a.sendResponse(originalMessage, "200 OK", "", remoteAddr); err != nil {
		a.logger.Printf("回复录像查询 200 OK 失败: %v\n", err)
		return
	}

	// 再以新的 MESSAGE 事务发送 RecordInfo 应答
	if err := a.sendManSCDPResponse(a.extractFromURI(originalMessage), recordInfoXML, remoteAddr); err != nil {
		a.logger.Printf("发送录像查询应答失败: %v\n", err)
	}
}

// unregister 注销SIP：Expires 置 0，复用注册的 Call-ID、使用新 branch（RFC 3261 10.3）
func (a *Agent) unregister() error {
	a.registerMutex.Lock()
	defer a.registerMutex.Unlock()

	return a.unregisterLocked()
}

// unregisterLocked 注销SIP（调用方需持有 registerMutex）
func (a *Agent) unregisterLocked() error {
	a.logger.Println("开始SIP注销...")

	a.mu.Lock()
	a.stopRegisterRetryLocked()
	a.unregistering = true
	a.unregisteredCh = make(chan struct{})
	ch := a.unregisteredCh
	// 停止注册相关定时器
	if a.registerTimer != nil {
		a.registerTimer.Stop()
		a.registerTimer = nil
	}
	if a.refreshTimer != nil {
		a.refreshTimer.Stop()
		a.refreshTimer = nil
	}
	// 注销是新事务（RFC 3261 10.3）：新 branch + 递增 CSeq，Call-ID 保持不变以便平台识别同一绑定
	a.branch = generateBranch()
	a.authChallenges = 0
	a.pendingRegisterCSeq = 0
	a.pendingUnregisterCSeq = 0
	a.mu.Unlock()

	// 构造注销REGISTER请求（Expires: 0），CSeq 登记为待确认的注销事务
	cseq := a.beginRegisterTransaction(true)
	request := a.buildRegisterRequest(cseq, "0")

	// 发送请求
	if err := a.sendMessage(request); err != nil {
		a.mu.Lock()
		a.unregistering = false
		a.unregisteredCh = nil
		a.pendingUnregisterCSeq = 0
		a.mu.Unlock()
		return fmt.Errorf("发送注销REGISTER请求失败: %v", err)
	}

	// 等待平台 200 OK 确认，避免 UDP 丢包导致平台侧残留注册
	select {
	case <-ch:
		a.logger.Println("SIP注销成功")
	case <-time.After(UnregisterTimeout):
		a.logger.Println("注销未收到平台确认，继续退出")
	}

	// 无论确认与否，注销事务就地收口：超时后迟到的 200 OK 不能再被当成注册成功
	a.mu.Lock()
	a.unregistering = false
	a.unregisteredCh = nil
	a.registered = false
	a.registerState = RegisterStateUnregistered
	a.registerExpires = 0
	a.pendingRegisterCSeq = 0
	a.pendingUnregisterCSeq = 0
	a.mu.Unlock()

	if a.callbacks.OnUnregistered != nil {
		a.callbacks.OnUnregistered()
	}

	return nil
}

// GetRegisterState 获取注册状态
func (a *Agent) GetRegisterState() int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.registerState
}

// GetRegisterRetryCount 获取注册重试次数
func (a *Agent) GetRegisterRetryCount() int {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.registerRetryCount
}

// GetSessionStatus 获取详细的会话状态信息
func (a *Agent) GetSessionStatus() SessionStatus {
	a.mu.RLock()
	defer a.mu.RUnlock()

	status := SessionStatus{
		IsActive:      len(a.sessions) > 0,
		SessionCount:  len(a.sessions),
		Registered:    a.registered,
		RegisterState: a.registerState,
		LastError:     a.lastError,
	}
	var picked *session
	for _, s := range a.sessions {
		if picked == nil || s.startTime.Before(picked.startTime) ||
			(s.startTime.Equal(picked.startTime) && s.callID < picked.callID) {
			picked = s
		}
	}
	if picked != nil {
		status.SessionCallID = picked.callID
		status.SessionStartTime = picked.startTime
		status.SessionDuration = time.Since(picked.startTime)
	}

	if a.registrationTime != nil {
		status.RegistrationTime = *a.registrationTime
	}

	return status
}

// IsBusy 检查设备是否忙碌（是否有活跃会话）
func (a *Agent) IsBusy() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return len(a.sessions) > 0
}

// CanAcceptNewSession 检查是否可以接受新的会话请求（多通道支持并发点播，仅要求已注册）
func (a *Agent) CanAcceptNewSession() bool {
	a.mu.RLock()
	defer a.mu.RUnlock()
	return a.registered && a.registerState == RegisterStateRegistered
}

// SessionStatus 会话状态信息结构
type SessionStatus struct {
	IsActive         bool          `json:"is_active"`          // 是否有活跃会话
	SessionCount     int           `json:"session_count"`      // 活跃会话数量
	SessionCallID    string        `json:"session_call_id"`    // 当前会话Call-ID
	SessionStartTime time.Time     `json:"session_start_time"` // 会话开始时间
	SessionDuration  time.Duration `json:"session_duration"`   // 会话持续时间
	Registered       bool          `json:"registered"`         // 是否已注册
	RegistrationTime time.Time     `json:"registration_time"`  // 注册时间
	RegisterState    int           `json:"register_state"`     // 注册状态
	LastError        string        `json:"last_error"`         // 最后错误信息
}

// GetRegisterStateText 获取注册状态的文本描述
func (a *Agent) GetRegisterStateText() string {
	a.mu.RLock()
	defer a.mu.RUnlock()

	switch a.registerState {
	case RegisterStateUnregistered:
		return "未注册"
	case RegisterStateRegistering:
		return "注册中"
	case RegisterStateRegistered:
		return "已注册"
	case RegisterStateFailed:
		return "注册失败"
	default:
		return "未知状态"
	}
}
