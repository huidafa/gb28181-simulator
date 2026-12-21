package camera

import (
	"context"
	"io"
	"log"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gb28181-camera-simulator/internal/config"
	"gb28181-camera-simulator/internal/sip"
)

// TestCameraRestartDeviceService 验证管理页触发的设备重启（Web 保持运行）：
// SIP 注销后重新启动并重新注册成功，不依赖重启 Web 服务器，也不会等待当前 HTTP 请求造成死锁。
func TestCameraRestartDeviceService(t *testing.T) {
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
			ChannelID:         "34020000001320000001",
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
		streams:  make(map[string]*channelStream),
		status:   Status{IsRunning: true},
	}
	agent.SetCallbacks(sip.Callbacks{
		OnRegistered:   simulator.onSIPRegistered,
		OnUnregistered: simulator.onSIPUnregistered,
	})

	var registerCount atomic.Int32
	var unregisterCount atomic.Int32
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
			if strings.Contains(request, "Expires: 0") {
				unregisterCount.Add(1)
			} else {
				registerCount.Add(1)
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
	defer agent.Stop()

	waitUntil := func(condition func() bool) bool {
		deadline := time.Now().Add(3 * time.Second)
		for !condition() && time.Now().Before(deadline) {
			time.Sleep(10 * time.Millisecond)
		}
		return condition()
	}
	if !waitUntil(agent.IsRegistered) {
		t.Fatal("初始注册未成功")
	}

	if err := simulator.Restart(); err != nil {
		t.Fatalf("Restart() 返回错误: %v", err)
	}
	if !waitUntil(agent.IsRegistered) {
		t.Fatal("设备重启后应重新注册成功")
	}
	if !waitUntil(func() bool { return simulator.status.SIPRegistered }) {
		t.Fatal("设备重启后状态应更新为已注册")
	}
	if simulator.ctx.Err() != nil {
		t.Fatal("设备重启不应取消根上下文（Web 应保持运行）")
	}
	if unregisterCount.Load() != 1 {
		t.Fatalf("重启时应先注销旧注册 1 次，实际: %d", unregisterCount.Load())
	}
	if registerCount.Load() < 2 {
		t.Fatalf("重启后应重新发送 REGISTER，总注册次数: %d", registerCount.Load())
	}
}
