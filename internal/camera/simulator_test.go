package camera

import (
	"context"
	"io"
	"log"
	"net"
	"strings"
	"testing"
	"time"

	"gb28181-camera-simulator/internal/config"
	"gb28181-camera-simulator/internal/sip"
)

// headerOf 提取 SIP 报文中指定头的值（头名不区分大小写）
func headerOf(message, name string) string {
	prefix := strings.ToLower(name) + ":"
	for _, line := range strings.Split(message, "\r\n") {
		if strings.HasPrefix(strings.ToLower(line), prefix) {
			return strings.TrimSpace(line[len(prefix):])
		}
	}
	return ""
}

// TestUpdateConfigWhileRegisteredDoesNotDeadlock 回归：设备已注册时保存配置不得自锁。
// UpdateConfig 期间会经 SIP 重注册同步触发 OnUnregistered/OnRegistered，回调内部需要再次获取 c.mu，
// 因此组件重初始化必须在释放 c.mu 之后进行。
func TestUpdateConfigWhileRegisteredDoesNotDeadlock(t *testing.T) {
	platform, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("创建模拟平台失败: %v", err)
	}
	defer platform.Close()

	platformAddr := platform.LocalAddr().(*net.UDPAddr)
	logger := log.New(io.Discard, "", 0)

	cfg := &config.Config{
		SIP: config.SIPConfig{
			DeviceID:          "34020000001320000001",
			ChannelID:         "34020000001320000011",
			PlatformID:        "34020000002000000001",
			ServerIP:          platformAddr.IP.String(),
			ServerPort:        platformAddr.Port,
			Domain:            "3402000000",
			Expires:           3600,
			HeartbeatInterval: 60,
		},
		Device: config.DeviceConfig{Name: "模拟器"},
	}

	agent, err := sip.New(cfg.SIP, cfg.Device, cfg.SDP, logger)
	if err != nil {
		t.Fatalf("创建SIP代理失败: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	simulator := &CameraSimulator{
		config:   cfg,
		sipAgent: agent,
		ctx:      ctx,
		cancel:   cancel,
		logger:   logger,
	}

	// 注册/注销回调会重新获取 c.mu，是本次回归的关键路径
	agent.SetCallbacks(sip.Callbacks{
		OnRegistered:   simulator.onSIPRegistered,
		OnUnregistered: simulator.onSIPUnregistered,
	})

	// 模拟平台：对 REGISTER 按 Call-ID/CSeq 回 200 OK
	go func() {
		buf := make([]byte, 4096)
		for {
			n, addr, err := platform.ReadFromUDP(buf)
			if err != nil {
				return
			}
			request := string(buf[:n])
			if !strings.HasPrefix(request, "REGISTER ") {
				continue
			}

			response := "SIP/2.0 200 OK\r\n" +
				"Call-ID: " + headerOf(request, "Call-ID") + "\r\n" +
				"CSeq: " + headerOf(request, "CSeq") + "\r\n" +
				"Expires: 3600\r\n" +
				"Content-Length: 0\r\n\r\n"
			if _, err := platform.WriteToUDP([]byte(response), addr); err != nil {
				return
			}
		}
	}()

	if err := agent.Start(ctx); err != nil {
		t.Fatalf("启动SIP代理失败: %v", err)
	}
	defer func() {
		// Stop 会触发注销回调；若 c.mu 被死锁占用则不能无限期阻塞退出
		stopped := make(chan struct{})
		go func() {
			agent.Stop()
			close(stopped)
		}()
		select {
		case <-stopped:
		case <-time.After(2 * time.Second):
		}
	}()

	waitUntil := func(condition func() bool) bool {
		deadline := time.Now().Add(3 * time.Second)
		for !condition() && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		return condition()
	}

	if !waitUntil(agent.IsRegistered) {
		t.Fatal("设备未在预期时间内完成注册")
	}

	// 修改设备信息：已注册状态下触发 SIP 注销 + 重新注册
	newConfig := *cfg
	newConfig.Device.Name = "改名后的模拟器"

	done := make(chan error, 1)
	go func() { done <- simulator.UpdateConfig(&newConfig) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("UpdateConfig 返回错误: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("已注册状态下 UpdateConfig 阻塞：c.mu 自锁死锁")
	}

	if !waitUntil(agent.IsRegistered) {
		t.Error("更新配置后设备应使用新配置重新注册")
	}

	// 死锁会永久占用 c.mu：状态查询必须立即返回
	statusDone := make(chan struct{})
	go func() {
		simulator.GetStatus()
		close(statusDone)
	}()

	select {
	case <-statusDone:
	case <-time.After(time.Second):
		t.Fatal("GetStatus 被阻塞：c.mu 未释放")
	}
}
