package sip

import (
	"context"
	"fmt"
	"gb28181-camera-simulator/internal/config"
	"log"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"
)

// testEndpoint 测试用的平台/设备 UDP 端点
type testEndpoint struct {
	agent    *Agent
	platform *net.UDPConn
	device   *net.UDPConn
}

func TestAgent_ExtractXMLValue(t *testing.T) {
	sipConfig := config.SIPConfig{
		DeviceID:   "34020000001320000001",
		PlatformID: "34020000002000000001",
		ServerIP:   "127.0.0.1",
		ServerPort: 5060,
		Domain:     "3402000000",
	}

	deviceConfig := config.DeviceConfig{
		Name:         "测试摄像头",
		Manufacturer: "TestManufacturer",
		Model:        "TestModel",
	}

	logger := log.New(os.Stdout, "", log.LstdFlags)

	agent, err := New(sipConfig, deviceConfig, config.SDPMediaConfig{}, logger)
	if err != nil {
		t.Fatalf("创建Agent失败: %v", err)
	}

	tests := []struct {
		name     string
		xml      string
		tagName  string
		expected string
	}{
		{
			name:     "提取CmdType",
			xml:      `<Query><CmdType>Catalog</CmdType><SN>12345</SN></Query>`,
			tagName:  "CmdType",
			expected: "Catalog",
		},
		{
			name:     "提取SN",
			xml:      `<Query><CmdType>DeviceInfo</CmdType><SN>67890</SN></Query>`,
			tagName:  "SN",
			expected: "67890",
		},
		{
			name:     "标签不存在",
			xml:      `<Query><CmdType>Catalog</CmdType></Query>`,
			tagName:  "SN",
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := agent.extractXMLValue(tt.xml, tt.tagName)
			if result != tt.expected {
				t.Errorf("extractXMLValue() = %v, want %v", result, tt.expected)
			}
		})
	}
}

func TestAgent_ParseXMLContent(t *testing.T) {
	sipConfig := config.SIPConfig{
		DeviceID:   "34020000001320000001",
		PlatformID: "34020000002000000001",
		ServerIP:   "127.0.0.1",
		ServerPort: 5060,
		Domain:     "3402000000",
	}

	deviceConfig := config.DeviceConfig{}
	logger := log.New(os.Stdout, "", log.LstdFlags)

	agent, err := New(sipConfig, deviceConfig, config.SDPMediaConfig{}, logger)
	if err != nil {
		t.Fatalf("创建Agent失败: %v", err)
	}

	message := `MESSAGE sip:34020000002000000001@3402000000 SIP/2.0
Via: SIP/2.0/UDP 192.168.1.100:5060;branch=z9hG4bK123456
From: <sip:34020000002000000001@3402000000>;tag=tag123
To: <sip:34020000001320000001@3402000000>
Call-ID: call123@platform
CSeq: 1 MESSAGE
Content-Type: Application/MANSCDP+xml
Content-Length: 158

<?xml version="1.0" encoding="UTF-8"?>
<Query>
<CmdType>Catalog</CmdType>
<SN>12345</SN>
<DeviceID>34020000001320000001</DeviceID>
</Query>`

	result := agent.parseXMLContent(message)
	t.Logf("解析结果: %s", result)

	if !contains(result, "<CmdType>Catalog</CmdType>") {
		t.Errorf("解析XML内容失败，应该包含CmdType标签")
	}

	if !contains(result, "<SN>12345</SN>") {
		t.Errorf("解析XML内容失败，应该包含SN标签")
	}
}

// 辅助函数
func contains(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}

// TestAgent_CatalogQueryFlow 验证目录查询按 GB/T 28181 应答：
// 先回不带 body 的 200 OK，再以新的 MESSAGE 事务发送 Catalog 应答
func TestAgent_CatalogQueryFlow(t *testing.T) {
	sipConfig := config.SIPConfig{
		DeviceID:   "34020000001320000001",
		ChannelID:  "34020000001320000001",
		PlatformID: "34020000002000000001",
		ServerIP:   "127.0.0.1",
		ServerPort: 5060,
		Domain:     "3402000000",
	}

	deviceConfig := config.DeviceConfig{
		Name:         "测试摄像头",
		Manufacturer: "TestManufacturer",
		Model:        "TestModel",
	}

	logger := log.New(os.Stdout, "", log.LstdFlags)
	agent, err := New(sipConfig, deviceConfig, config.SDPMediaConfig{}, logger)
	if err != nil {
		t.Fatalf("创建Agent失败: %v", err)
	}

	// 模拟平台侧监听地址
	platformConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("创建平台监听失败: %v", err)
	}
	defer platformConn.Close()
	platformAddr := platformConn.LocalAddr().(*net.UDPAddr)

	// 模拟设备侧 UDP 连接
	deviceConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("创建设备监听失败: %v", err)
	}
	defer deviceConn.Close()

	agent.conn = deviceConn
	agent.localAddr = deviceConn.LocalAddr().(*net.UDPAddr)
	agent.serverAddr = platformAddr

	query := "MESSAGE sip:34020000001320000001@3402000000 SIP/2.0\r\n" +
		"Via: SIP/2.0/UDP 127.0.0.1:5060;branch=z9hG4bK123456\r\n" +
		"From: <sip:34020000002000000001@3402000000>;tag=platformtag\r\n" +
		"To: <sip:34020000001320000001@3402000000>\r\n" +
		"Call-ID: catalog-query@platform\r\n" +
		"CSeq: 20 MESSAGE\r\n" +
		"Content-Type: Application/MANSCDP+xml\r\n" +
		"Content-Length: 128\r\n" +
		"\r\n" +
		"<?xml version=\"1.0\" encoding=\"UTF-8\"?>\r\n" +
		"<Query>\r\n" +
		"<CmdType>Catalog</CmdType>\r\n" +
		"<SN>1749</SN>\r\n" +
		"<DeviceID>34020000001320000001</DeviceID>\r\n" +
		"</Query>"

	go agent.handleMessage(query, platformAddr)

	readPacket := func() string {
		buf := make([]byte, 4096)
		platformConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, _, err := platformConn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("接收设备报文失败: %v", err)
		}
		return string(buf[:n])
	}

	// 第一个报文必须是不带 body 的 200 OK
	okResponse := readPacket()
	if !strings.HasPrefix(okResponse, "SIP/2.0 200 OK") {
		t.Fatalf("首个报文应为 200 OK，实际: %s", okResponse)
	}
	if !strings.Contains(okResponse, "Content-Length: 0") {
		t.Errorf("200 OK 不应携带 body，实际: %s", okResponse)
	}
	if strings.Contains(okResponse, "<Response>") {
		t.Errorf("Catalog XML 不应出现在 200 OK 的 body 中: %s", okResponse)
	}

	// 第二个报文必须是独立的 MESSAGE 请求，携带 Catalog 应答
	catalogMessage := readPacket()
	if !strings.HasPrefix(catalogMessage, "MESSAGE ") {
		t.Fatalf("第二个报文应为 MESSAGE 请求，实际: %s", catalogMessage)
	}
	if !strings.Contains(catalogMessage, "Content-Type: Application/MANSCDP+xml") {
		t.Errorf("应答 MESSAGE 缺少 MANSCDP 内容类型: %s", catalogMessage)
	}
	if !strings.Contains(catalogMessage, "<CmdType>Catalog</CmdType>") {
		t.Errorf("应答 MESSAGE 缺少 Catalog 应答 XML: %s", catalogMessage)
	}
	if !strings.Contains(catalogMessage, "<SN>1749</SN>") {
		t.Errorf("应答 MESSAGE 的 SN 未被正确提取: %s", catalogMessage)
	}
	if !strings.Contains(catalogMessage, "To: <sip:34020000002000000001@3402000000>") {
		t.Errorf("应答 MESSAGE 的 To 头应为平台 URI: %s", catalogMessage)
	}
}

// ssrcTestAgent 创建用于 SSRC 相关测试的 Agent
func ssrcTestAgent(t *testing.T) *Agent {
	t.Helper()

	sipConfig := config.SIPConfig{
		DeviceID:   "34020000001320000001",
		ChannelID:  "34020000001320000001",
		PlatformID: "34020000002000000001",
		ServerIP:   "127.0.0.1",
		ServerPort: 5060,
		Domain:     "3402000000",
	}

	agent, err := New(sipConfig, config.DeviceConfig{}, config.SDPMediaConfig{}, log.New(os.Stdout, "", log.LstdFlags))
	if err != nil {
		t.Fatalf("创建Agent失败: %v", err)
	}

	return agent
}

// TestAgent_ParseSDPFromInviteSSRC 验证从 INVITE 的 SDP 中解析平台分配的 y=
func TestAgent_ParseSDPFromInviteSSRC(t *testing.T) {
	agent := ssrcTestAgent(t)

	invite := "INVITE sip:34020000001320000001@3402000000 SIP/2.0\r\n" +
		"From: <sip:34020000002000000001@3402000000>;tag=1\r\n" +
		"To: <sip:34020000001320000001@3402000000>\r\n" +
		"Call-ID: invite-ssrc@platform\r\n" +
		"CSeq: 1 INVITE\r\n" +
		"Content-Type: application/sdp\r\n" +
		"Content-Length: 200\r\n" +
		"\r\n" +
		"v=0\r\n" +
		"o=34020000002000000001 0 0 IN IP4 192.168.1.50\r\n" +
		"s=Play\r\n" +
		"c=IN IP4 192.168.1.50\r\n" +
		"t=0 0\r\n" +
		"m=video 9000 RTP/AVP 96\r\n" +
		"a=recvonly\r\n" +
		"y=0123456789\r\n"

	ip, port, ssrc := agent.parseSDPFromInvite(invite)
	if ip != "192.168.1.50" || port != 9000 {
		t.Errorf("SDP 地址解析错误: ip=%s, port=%d", ip, port)
	}
	if ssrc != 123456789 {
		t.Errorf("SDP y= 解析错误: got=%d, want=123456789", ssrc)
	}
}

// TestAgent_GenerateSSRC 验证自动生成的 SSRC 符合 GB/T 28181 附录 F 的 10 位格式
func TestAgent_GenerateSSRC(t *testing.T) {
	agent := ssrcTestAgent(t)

	for i := 0; i < 5; i++ {
		value := fmt.Sprintf("%010d", agent.generateSSRC())
		if len(value) != 10 {
			t.Fatalf("SSRC 应为 10 位十进制: %s", value)
		}
		if value[0] != '0' {
			t.Errorf("SSRC 首位应为 0（实时流）: %s", value)
		}
		if value[1:6] != "20000" {
			t.Errorf("SSRC 第 2~6 位应取监控域 ID 第 4~8 位: %s", value)
		}
	}
}

// TestAgent_InviteSSRCNegotiation 验证 200 OK 的 SDP y= 与会话 SSRC 一致，且优先使用 INVITE 分配值
func TestAgent_InviteSSRCNegotiation(t *testing.T) {
	agent := ssrcTestAgent(t)

	var gotSSRC uint32
	agent.SetCallbacks(Callbacks{
		OnInvite: func(_, _ string, targetIP string, targetPort int, ssrc uint32) error {
			gotSSRC = ssrc
			return nil
		},
	})

	platformConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("创建平台监听失败: %v", err)
	}
	defer platformConn.Close()
	platformAddr := platformConn.LocalAddr().(*net.UDPAddr)

	deviceConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("创建设备监听失败: %v", err)
	}
	defer deviceConn.Close()

	agent.conn = deviceConn
	agent.localAddr = deviceConn.LocalAddr().(*net.UDPAddr)
	agent.serverAddr = platformAddr

	t.Cleanup(func() {
		agent.mu.Lock()
		agent.clearAllSessionsLocked()
		agent.mu.Unlock()
	})

	invite := "INVITE sip:34020000001320000001@3402000000 SIP/2.0\r\n" +
		"Via: SIP/2.0/UDP 127.0.0.1:5060;branch=z9hG4bKinvite\r\n" +
		"From: <sip:34020000002000000001@3402000000>;tag=platformtag\r\n" +
		"To: <sip:34020000001320000001@3402000000>\r\n" +
		"Call-ID: invite-ssrc@platform\r\n" +
		"CSeq: 1 INVITE\r\n" +
		"Content-Type: application/sdp\r\n" +
		"Content-Length: 200\r\n" +
		"\r\n" +
		"v=0\r\n" +
		"o=34020000002000000001 0 0 IN IP4 127.0.0.1\r\n" +
		"s=Play\r\n" +
		"c=IN IP4 127.0.0.1\r\n" +
		"t=0 0\r\n" +
		"m=video 9000 RTP/AVP 96\r\n" +
		"a=recvonly\r\n" +
		"y=0123456789\r\n"

	go agent.handleMessage(invite, platformAddr)

	buf := make([]byte, 4096)
	platformConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, _, err := platformConn.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("接收设备响应失败: %v", err)
	}
	response := string(buf[:n])

	if !strings.HasPrefix(response, "SIP/2.0 200 OK") {
		t.Fatalf("INVITE 响应应为 200 OK，实际: %s", response)
	}
	if !strings.Contains(response, "y=0123456789") {
		t.Errorf("SDP y= 应沿用 INVITE 分配的 SSRC: %s", response)
	}
	if gotSSRC != 123456789 {
		t.Errorf("回调 SSRC 应与 SDP 一致: got=%d, want=123456789", gotSSRC)
	}
}

// TestAgent_InviteRetryReusesSSRC 验证同一 Call-ID 的 INVITE 重试沿用首次 SSRC，
// 且 RTP 流已在发送时不返回 500
func TestAgent_InviteRetryReusesSSRC(t *testing.T) {
	agent := ssrcTestAgent(t)

	attempt := 0
	agent.SetCallbacks(Callbacks{
		OnInvite: func(_, _ string, targetIP string, targetPort int, ssrc uint32) error {
			attempt++
			return nil
		},
	})

	platformConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("创建平台监听失败: %v", err)
	}
	defer platformConn.Close()
	platformAddr := platformConn.LocalAddr().(*net.UDPAddr)

	deviceConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("创建设备监听失败: %v", err)
	}
	defer deviceConn.Close()

	agent.conn = deviceConn
	agent.localAddr = deviceConn.LocalAddr().(*net.UDPAddr)
	agent.serverAddr = platformAddr

	t.Cleanup(func() {
		agent.mu.Lock()
		agent.clearAllSessionsLocked()
		agent.mu.Unlock()
	})

	invite := "INVITE sip:34020000001320000001@3402000000 SIP/2.0\r\n" +
		"Via: SIP/2.0/UDP 127.0.0.1:5060;branch=z9hG4bKinvite\r\n" +
		"From: <sip:34020000002000000001@3402000000>;tag=platformtag\r\n" +
		"To: <sip:34020000001320000001@3402000000>\r\n" +
		"Call-ID: invite-retry@platform\r\n" +
		"CSeq: 1 INVITE\r\n" +
		"Content-Type: application/sdp\r\n" +
		"Content-Length: 200\r\n" +
		"\r\n" +
		"v=0\r\n" +
		"o=34020000002000000001 0 0 IN IP4 127.0.0.1\r\n" +
		"s=Play\r\n" +
		"c=IN IP4 127.0.0.1\r\n" +
		"t=0 0\r\n" +
		"m=video 9000 RTP/AVP 96\r\n" +
		"a=recvonly\r\n" +
		"y=0123456789\r\n"

	readResponse := func() string {
		buf := make([]byte, 4096)
		platformConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, _, err := platformConn.ReadFromUDP(buf)
		if err != nil {
			t.Fatalf("接收设备响应失败: %v", err)
		}
		return string(buf[:n])
	}

	go agent.handleMessage(invite, platformAddr)
	first := readResponse()
	if !strings.HasPrefix(first, "SIP/2.0 200 OK") {
		t.Fatalf("首次 INVITE 应返回 200 OK，实际: %s", first)
	}
	if !strings.Contains(first, "y=0123456789") {
		t.Fatalf("首次响应 y= 错误: %s", first)
	}

	// 同一 Call-ID + 同一 CSeq 的 INVITE 重传：按 RFC 3261 逐字节重发首次 200 OK，
	// 不再重复触发 OnInvite
	go agent.handleMessage(invite, platformAddr)
	second := readResponse()
	if second != first {
		t.Fatalf("INVITE 重传应逐字节重发首次 200 OK:\nfirst=%s\nsecond=%s", first, second)
	}
	if attempt != 1 {
		t.Errorf("INVITE 事务重传不应再次触发 OnInvite，实际调用 %d 次", attempt)
	}

	// 平台 ACK 确认后，再收到重复 INVITE 仍应得到 200 OK（按会话状态重建）
	agent.handleMessage(buildAckMessage("invite-retry@platform", 1), platformAddr)
	drainPlatform(platformConn)
	go agent.handleMessage(invite, platformAddr)
	third := readResponse()
	if !strings.HasPrefix(third, "SIP/2.0 200 OK") || !strings.Contains(third, "y=0123456789") {
		t.Fatalf("ACK 后的重复 INVITE 应重建 200 OK 并沿用 SSRC，实际: %s", third)
	}
}

// TestAgent_ParseExpires 验证解析平台返回的注册有效期
func TestAgent_ParseExpires(t *testing.T) {
	agent := ssrcTestAgent(t)

	response := "SIP/2.0 200 OK\r\n" +
		"Expires: 600\r\n" +
		"Content-Length: 0\r\n"

	if got := agent.parseExpires(response); got != 600 {
		t.Errorf("parseExpires() = %d, want 600", got)
	}

	if got := agent.parseExpires("SIP/2.0 200 OK\r\nContent-Length: 0\r\n"); got != 0 {
		t.Errorf("parseExpires() = %d, want 0", got)
	}
}

// testEndpoint 搭建一对本地 UDP 端点（模拟平台侧/设备侧）并绑定到 Agent
func newTestEndpoint(t *testing.T) *testEndpoint {
	t.Helper()

	agent := ssrcTestAgent(t)

	platformConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("创建平台监听失败: %v", err)
	}
	deviceConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		platformConn.Close()
		t.Fatalf("创建设备监听失败: %v", err)
	}

	agent.conn = deviceConn
	agent.localAddr = deviceConn.LocalAddr().(*net.UDPAddr)
	agent.serverAddr = platformConn.LocalAddr().(*net.UDPAddr)
	agent.ready = true

	// 模拟已启动的运行上下文，使 isStopped() 与生产环境一致
	agent.ctx, agent.cancel = context.WithCancel(context.Background())

	t.Cleanup(func() {
		agent.mu.Lock()
		agent.stopRegisterRetryLocked()
		if agent.registerTimer != nil {
			agent.registerTimer.Stop()
		}
		if agent.refreshTimer != nil {
			agent.refreshTimer.Stop()
		}
		agent.clearAllSessionsLocked()
		agent.mu.Unlock()

		agent.cancel()
		deviceConn.Close()
		platformConn.Close()
	})

	return &testEndpoint{agent: agent, platform: platformConn, device: deviceConn}
}

// readRequest 读取设备发出的 SIP 报文
func (e *testEndpoint) readRequest(t *testing.T, timeout time.Duration) string {
	t.Helper()

	buf := make([]byte, 4096)
	e.platform.SetReadDeadline(time.Now().Add(timeout))
	n, _, err := e.platform.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("未收到设备报文: %v", err)
	}
	return string(buf[:n])
}

// sendResponse 把平台应答交给 Agent 处理
func (e *testEndpoint) sendResponse(t *testing.T, response string) {
	t.Helper()
	e.agent.handleMessage(response, e.platform.LocalAddr().(*net.UDPAddr))
}

// headerValue 提取 SIP 报文中指定头的值（头名不区分大小写）
func headerValue(message, name string) string {
	prefix := strings.ToLower(name) + ":"
	for _, line := range strings.Split(message, "\r\n") {
		if strings.HasPrefix(strings.ToLower(line), prefix) {
			return strings.TrimSpace(line[len(prefix):])
		}
	}
	return ""
}

// requestCSeq 解析请求中的 CSeq 数值
func requestCSeq(t *testing.T, message string) int {
	t.Helper()

	fields := strings.Fields(headerValue(message, "CSeq"))
	if len(fields) == 0 {
		t.Fatalf("请求缺少 CSeq: %s", message)
	}
	value, err := strconv.Atoi(fields[0])
	if err != nil {
		t.Fatalf("解析 CSeq 失败: %v", err)
	}
	return value
}

// buildResponse 按请求中真实的 Call-ID/CSeq 构造应答（模拟合规平台）
func buildResponse(request, statusLine string, extraHeaders ...string) string {
	response := "SIP/2.0 " + statusLine + "\r\n" +
		"Call-ID: " + headerValue(request, "Call-ID") + "\r\n" +
		"CSeq: " + headerValue(request, "CSeq") + "\r\n"
	for _, header := range extraHeaders {
		response += header + "\r\n"
	}
	response += "Content-Length: 0\r\n\r\n"
	return response
}

// TestAgent_RefreshInterval 验证刷新间隔严格按有效期的 4/5 计算
func TestAgent_RefreshInterval(t *testing.T) {
	tests := []struct {
		expires int
		want    time.Duration
	}{
		{0, 0},
		{-1, 0},
		{1, 800 * time.Millisecond},
		{5, 4 * time.Second},
		{3600, 48 * time.Minute},
	}

	for _, tt := range tests {
		if got := refreshInterval(tt.expires); got != tt.want {
			t.Errorf("refreshInterval(%d) = %v, want %v", tt.expires, got, tt.want)
		}
	}
}

// TestAgent_RegisterRefresh 验证注册成功后自动发出刷新注册，且有效期按国标下限发送
func TestAgent_RegisterRefresh(t *testing.T) {
	e := newTestEndpoint(t)

	e.agent.mu.Lock()
	e.agent.registered = true
	e.agent.registerState = RegisterStateRegistered
	e.agent.registerExpires = 1 // 1 秒有效期：应在 800ms 后刷新
	e.agent.mu.Unlock()

	e.agent.scheduleRegisterRefresh()

	request := e.readRequest(t, 2*time.Second)
	if !strings.HasPrefix(request, "REGISTER ") {
		t.Fatalf("预期收到刷新 REGISTER，实际: %s", request)
	}
	// 配置未设置有效期时必须按国标下限发送，而不是不带 Expires 或沿用平台旧值
	if !strings.Contains(request, "Expires: 3600\r\n") {
		t.Errorf("刷新注册应携带 Expires: 3600: %s", request)
	}
	if headerValue(request, "Call-ID") == "" {
		t.Errorf("刷新注册缺少 Call-ID: %s", request)
	}
}

// TestAgent_RegisterExpiresFloor 验证注册有效期不低于国标下限，且注销保持 Expires: 0
func TestAgent_RegisterExpiresFloor(t *testing.T) {
	agent := ssrcTestAgent(t)
	agent.localAddr = &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 5060}
	agent.sipConfig.Expires = 600

	request := agent.buildRegisterRequest(agent.nextCSeq(), "")
	if !strings.Contains(request, "Expires: 3600") {
		t.Errorf("低于下限的注册有效期应按 3600 秒发送: %s", request)
	}

	unregisterRequest := agent.buildRegisterRequest(agent.nextCSeq(), "0")
	if !strings.Contains(unregisterRequest, "Expires: 0") {
		t.Errorf("注销请求应保持 Expires: 0: %s", unregisterRequest)
	}
}

// TestAgent_IgnoreStaleRegisterResponse 验证只有 Call-ID + CSeq 都匹配的 200 OK 才能完成注册
func TestAgent_IgnoreStaleRegisterResponse(t *testing.T) {
	e := newTestEndpoint(t)

	cseq := e.agent.beginRegisterTransaction(false)
	callID := e.agent.callID

	// CSeq 不匹配（例如上一个事务的迟到应答）不得把设备标记为已注册
	staleResponse := fmt.Sprintf("SIP/2.0 200 OK\r\nCall-ID: %s\r\nCSeq: %d REGISTER\r\nContent-Length: 0\r\n\r\n", callID, cseq+1)
	e.sendResponse(t, staleResponse)
	if e.agent.IsRegistered() {
		t.Error("CSeq 不匹配的 200 OK 不应把设备标记为已注册")
	}

	// Call-ID 不匹配同样不得完成注册
	wrongCallID := fmt.Sprintf("SIP/2.0 200 OK\r\nCall-ID: other@simulator\r\nCSeq: %d REGISTER\r\nContent-Length: 0\r\n\r\n", cseq)
	e.sendResponse(t, wrongCallID)
	if e.agent.IsRegistered() {
		t.Error("Call-ID 不匹配的 200 OK 不应把设备标记为已注册")
	}

	// 匹配的应答才生效，并采用平台返回的有效期
	matched := fmt.Sprintf("SIP/2.0 200 OK\r\nCall-ID: %s\r\nCSeq: %d REGISTER\r\nExpires: 600\r\nContent-Length: 0\r\n\r\n", callID, cseq)
	e.sendResponse(t, matched)
	if !e.agent.IsRegistered() {
		t.Fatal("匹配的 200 OK 应完成注册")
	}

	e.agent.mu.RLock()
	expires := e.agent.registerExpires
	e.agent.mu.RUnlock()
	if expires != 600 {
		t.Errorf("注册有效期应取平台返回值 600，实际: %d", expires)
	}
}

// TestAgent_UnregisterFlow 验证注销使用 Expires: 0 并等待平台 200 OK 确认
func TestAgent_UnregisterFlow(t *testing.T) {
	e := newTestEndpoint(t)

	e.agent.mu.Lock()
	e.agent.registered = true
	e.agent.registerState = RegisterStateRegistered
	e.agent.mu.Unlock()

	callbackCalled := make(chan struct{}, 1)
	e.agent.SetCallbacks(Callbacks{
		OnUnregistered: func() { callbackCalled <- struct{}{} },
	})

	done := make(chan error, 1)
	go func() { done <- e.agent.unregister() }()

	request := e.readRequest(t, 2*time.Second)
	if !strings.HasPrefix(request, "REGISTER ") {
		t.Fatalf("注销应使用 REGISTER 请求: %s", request)
	}
	if !strings.Contains(request, "Expires: 0") {
		t.Errorf("注销请求必须携带 Expires: 0: %s", request)
	}
	if !strings.Contains(request, "Contact:") {
		t.Errorf("注销请求应携带 Contact 绑定: %s", request)
	}

	// 模拟平台注销确认：必须回显请求的真实 Call-ID/CSeq
	e.sendResponse(t, buildResponse(request, "200 OK"))

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("unregister() 返回错误: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("unregister() 未在收到确认后及时返回")
	}

	if e.agent.IsRegistered() {
		t.Error("注销后 registered 应为 false")
	}
	select {
	case <-callbackCalled:
	case <-time.After(time.Second):
		t.Error("注销完成后应触发 OnUnregistered 回调")
	}
}

// TestAgent_UnregisterRequiresMatchingTransaction 验证非当前注销事务的 200 OK 不能冒充注销确认
func TestAgent_UnregisterRequiresMatchingTransaction(t *testing.T) {
	e := newTestEndpoint(t)

	e.agent.mu.Lock()
	e.agent.registered = true
	e.agent.registerState = RegisterStateRegistered
	e.agent.mu.Unlock()

	done := make(chan error, 1)
	go func() { done <- e.agent.unregister() }()

	request := e.readRequest(t, 2*time.Second)

	// 1. Call-ID 不匹配（旧实现会误判为注销成功）
	wrongCallID := fmt.Sprintf("SIP/2.0 200 OK\r\nCall-ID: unregister@simulator\r\nCSeq: %s\r\nContent-Length: 0\r\n\r\n",
		headerValue(request, "CSeq"))
	e.sendResponse(t, wrongCallID)

	select {
	case <-done:
		t.Fatal("Call-ID 不匹配的 200 OK 不应结束注销事务")
	case <-time.After(300 * time.Millisecond):
	}

	// 2. CSeq 不匹配（例如刷新注册的应答）同样不得终结注销
	wrongCSeq := fmt.Sprintf("SIP/2.0 200 OK\r\nCall-ID: %s\r\nCSeq: %d REGISTER\r\nContent-Length: 0\r\n\r\n",
		headerValue(request, "Call-ID"), requestCSeq(t, request)+1)
	e.sendResponse(t, wrongCSeq)

	select {
	case <-done:
		t.Fatal("CSeq 不匹配的 200 OK 不应结束注销事务")
	case <-time.After(300 * time.Millisecond):
	}

	if !e.agent.IsRegistered() {
		t.Error("注销事务未被确认前，registered 应保持不变")
	}

	// 3. 真实事务的应答才结束注销
	e.sendResponse(t, buildResponse(request, "200 OK"))
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("unregister() 返回错误: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("匹配的注销确认未能结束注销事务")
	}
}

// TestAgent_UnregisterAuthKeepsExpiresZero 验证注销收到 401 后重发的认证 REGISTER 仍为 Expires: 0
func TestAgent_UnregisterAuthKeepsExpiresZero(t *testing.T) {
	e := newTestEndpoint(t)

	e.agent.mu.Lock()
	e.agent.registered = true
	e.agent.registerState = RegisterStateRegistered
	e.agent.mu.Unlock()

	done := make(chan error, 1)
	go func() { done <- e.agent.unregister() }()

	request := e.readRequest(t, 2*time.Second)
	e.sendResponse(t, buildResponse(request, "401 Unauthorized",
		`WWW-Authenticate: Digest realm="3402000000",nonce="0123456789"`))

	authRequest := e.readRequest(t, 2*time.Second)
	if !strings.HasPrefix(authRequest, "REGISTER ") {
		t.Fatalf("认证重试应为 REGISTER 请求: %s", authRequest)
	}
	if !strings.Contains(authRequest, "Expires: 0") {
		t.Errorf("注销的认证重试必须保持 Expires: 0: %s", authRequest)
	}
	if !strings.Contains(authRequest, "Authorization: Digest") {
		t.Errorf("认证重试应携带 Authorization 头: %s", authRequest)
	}
	if headerValue(authRequest, "Call-ID") != headerValue(request, "Call-ID") {
		t.Errorf("注销认证重试应沿用同一 Call-ID: %s", authRequest)
	}
	if requestCSeq(t, authRequest) <= requestCSeq(t, request) {
		t.Errorf("认证重试的 CSeq 应递增: %s", authRequest)
	}

	e.sendResponse(t, buildResponse(authRequest, "200 OK"))

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("unregister() 返回错误: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("带认证的注销确认未能结束注销事务")
	}
	if e.agent.IsRegistered() {
		t.Error("注销完成后 registered 应为 false")
	}
}

// TestAgent_LateUnregisterResponseIgnored 验证注销结束后重传的 200 OK 不会把设备重新标记为在线
func TestAgent_LateUnregisterResponseIgnored(t *testing.T) {
	e := newTestEndpoint(t)

	e.agent.mu.Lock()
	e.agent.registered = true
	e.agent.registerState = RegisterStateRegistered
	e.agent.mu.Unlock()

	done := make(chan error, 1)
	go func() { done <- e.agent.unregister() }()

	request := e.readRequest(t, 2*time.Second)
	e.sendResponse(t, buildResponse(request, "200 OK"))

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("unregister() 未及时返回")
	}

	// 平台重传同一条注销应答（或其它注册事务的 200 OK）
	e.sendResponse(t, buildResponse(request, "200 OK"))

	if e.agent.IsRegistered() {
		t.Error("注销事务的迟到 200 OK 不应把设备改成已注册")
	}
	if state := e.agent.GetRegisterState(); state != RegisterStateUnregistered {
		t.Errorf("注销后注册状态应为 Unregistered，实际: %d", state)
	}
}

// TestAgent_StopStopsRegistrationRetry 验证 Stop 会停定时器、重置状态并阻断残留的重试
func TestAgent_StopStopsRegistrationRetry(t *testing.T) {
	e := newTestEndpoint(t)

	e.agent.mu.Lock()
	e.agent.registerState = RegisterStateRegistering
	e.agent.stopping = false
	e.agent.mu.Unlock()

	if err := e.agent.Stop(); err != nil {
		t.Fatalf("Stop() 返回错误: %v", err)
	}

	e.agent.mu.RLock()
	state := e.agent.registerState
	registerTimer := e.agent.registerTimer
	refreshTimer := e.agent.refreshTimer
	retryTimer := e.agent.registerRetryTimer
	e.agent.mu.RUnlock()

	if state != RegisterStateUnregistered {
		t.Errorf("Stop 后注册状态应重置为 Unregistered，实际: %d", state)
	}
	if registerTimer != nil {
		t.Error("Stop 后不应残留注册超时定时器")
	}
	if refreshTimer != nil {
		t.Error("Stop 后不应残留注册刷新定时器")
	}
	if retryTimer != nil {
		t.Error("Stop 后不应残留注册重试定时器")
	}

	// 模拟停止后残留的 60s 重试 goroutine 到点执行
	e.agent.mu.Lock()
	e.agent.registerState = RegisterStateRegistering
	e.agent.mu.Unlock()
	e.agent.retryRegister()

	buf := make([]byte, 4096)
	e.platform.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if n, _, err := e.platform.ReadFromUDP(buf); err == nil {
		t.Errorf("Stop 之后不应再发送注册报文: %s", string(buf[:n]))
	}
}

// TestAgent_RegisterFailureRetries 验证注册被平台拒绝(403)后不会永久停在 Failed：
// 60s 重试仍会发出新的 REGISTER，且收到匹配的 200 OK 后能恢复注册。
func TestAgent_RegisterFailureRetries(t *testing.T) {
	e := newTestEndpoint(t)

	if err := e.agent.register(); err != nil {
		t.Fatalf("发起注册失败: %v", err)
	}
	first := e.readRequest(t, 2*time.Second)
	if !strings.HasPrefix(first, "REGISTER ") {
		t.Fatalf("预期收到 REGISTER，实际: %s", first)
	}

	e.sendResponse(t, buildResponse(first, "403 Forbidden"))
	if state := e.agent.GetRegisterState(); state != RegisterStateFailed {
		t.Fatalf("403 后注册状态应为 Failed，实际: %d", state)
	}
	e.agent.mu.RLock()
	retryTimer := e.agent.registerRetryTimer
	e.agent.mu.RUnlock()
	if retryTimer == nil {
		t.Fatal("403 后应安排注册重试定时器")
	}

	// 模拟重试定时器到点
	e.agent.retryRegister()

	retry := e.readRequest(t, 2*time.Second)
	if !strings.HasPrefix(retry, "REGISTER ") {
		t.Fatalf("注册失败后的重试应发送 REGISTER，实际: %s", retry)
	}
	if requestCSeq(t, retry) <= requestCSeq(t, first) {
		t.Errorf("重试 REGISTER 的 CSeq 应递增: first=%d retry=%d", requestCSeq(t, first), requestCSeq(t, retry))
	}
	if headerValue(retry, "Call-ID") != headerValue(first, "Call-ID") {
		t.Errorf("重试应沿用同一 Call-ID: first=%s retry=%s", headerValue(first, "Call-ID"), headerValue(retry, "Call-ID"))
	}
	if headerValue(retry, "Via") == headerValue(first, "Via") {
		t.Errorf("重试 REGISTER 应使用新的 Via branch: %s", headerValue(retry, "Via"))
	}

	e.sendResponse(t, buildResponse(retry, "200 OK"))
	if !e.agent.IsRegistered() {
		t.Fatal("重试收到 200 OK 后应恢复为已注册")
	}
	if state := e.agent.GetRegisterState(); state != RegisterStateRegistered {
		t.Errorf("恢复后注册状态应为 Registered，实际: %d", state)
	}

	// 成功后再次触发重试逻辑不得发送重复 REGISTER
	e.agent.retryRegister()
	buf := make([]byte, 4096)
	e.platform.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if n, _, err := e.platform.ReadFromUDP(buf); err == nil {
		t.Errorf("已注册状态下不应发送重复 REGISTER: %s", string(buf[:n]))
	}
}

// TestAgent_UpdateConfigRegistersWhenUnregistered 验证未注册/注册失败状态下更新 SIP 配置也会立即发起注册，
// 且认证使用更新后的用户名。
func TestAgent_UpdateConfigRegistersWhenUnregistered(t *testing.T) {
	e := newTestEndpoint(t)

	e.agent.mu.Lock()
	e.agent.registered = false
	e.agent.registerState = RegisterStateFailed
	e.agent.mu.Unlock()

	e.agent.mu.RLock()
	newSIP := e.agent.sipConfig
	deviceCfg := e.agent.deviceConfig
	sdpCfg := e.agent.sdpConfig
	e.agent.mu.RUnlock()
	newSIP.Username = "34020000001320000001"
	newSIP.Password = "123456"
	oldBranch := e.agent.branch

	if err := e.agent.UpdateConfig(newSIP, deviceCfg, sdpCfg); err != nil {
		t.Fatalf("UpdateConfig() 返回错误: %v", err)
	}

	request := e.readRequest(t, 2*time.Second)
	if !strings.HasPrefix(request, "REGISTER ") {
		t.Fatalf("未注册状态更新配置后应发送 REGISTER，实际: %s", request)
	}
	if strings.Contains(headerValue(request, "Via"), oldBranch) {
		t.Errorf("重新注册应更换 Via branch，不能沿用旧事务: %s", headerValue(request, "Via"))
	}
	e.sendResponse(t, buildResponse(request, "401 Unauthorized",
		`WWW-Authenticate: Digest realm="3402000000",nonce="0123456789"`))

	authRequest := e.readRequest(t, 2*time.Second)
	if !strings.Contains(authRequest, `username="34020000001320000001"`) {
		t.Errorf("认证 REGISTER 应使用更新后的用户名: %s", authRequest)
	}
	e.sendResponse(t, buildResponse(authRequest, "200 OK"))
	if !e.agent.IsRegistered() {
		t.Fatal("更新配置后的注册应成功")
	}
}

// TestAgent_UpdateConfigRegisteredUnregistersThenRegisters 验证已注册时修改身份配置：
// 先用旧配置注销（Expires: 0），再用新配置重新注册。
func TestAgent_UpdateConfigRegisteredUnregistersThenRegisters(t *testing.T) {
	e := newTestEndpoint(t)

	e.agent.mu.Lock()
	e.agent.registered = true
	e.agent.registerState = RegisterStateRegistered
	e.agent.mu.Unlock()

	e.agent.mu.RLock()
	newSIP := e.agent.sipConfig
	deviceCfg := e.agent.deviceConfig
	sdpCfg := e.agent.sdpConfig
	e.agent.mu.RUnlock()
	newSIP.Username = "34020000001320000001"

	done := make(chan error, 1)
	go func() {
		done <- e.agent.UpdateConfig(newSIP, deviceCfg, sdpCfg)
	}()

	unregisterRequest := e.readRequest(t, 2*time.Second)
	if !strings.HasPrefix(unregisterRequest, "REGISTER ") {
		t.Fatalf("身份变化时应先发送注销 REGISTER，实际: %s", unregisterRequest)
	}
	if !strings.Contains(unregisterRequest, "Expires: 0") {
		t.Errorf("注销请求应携带 Expires: 0: %s", unregisterRequest)
	}
	e.sendResponse(t, buildResponse(unregisterRequest, "200 OK"))

	registerRequest := e.readRequest(t, 2*time.Second)
	if !strings.HasPrefix(registerRequest, "REGISTER ") {
		t.Fatalf("注销后应发送新的 REGISTER，实际: %s", registerRequest)
	}
	if strings.Contains(registerRequest, "Expires: 0") {
		t.Errorf("重新注册不应携带 Expires: 0: %s", registerRequest)
	}
	e.sendResponse(t, buildResponse(registerRequest, "401 Unauthorized",
		`WWW-Authenticate: Digest realm="3402000000",nonce="0123456789"`))
	authRequest := e.readRequest(t, 2*time.Second)
	if !strings.Contains(authRequest, `username="34020000001320000001"`) {
		t.Errorf("认证 REGISTER 应使用新用户名: %s", authRequest)
	}
	e.sendResponse(t, buildResponse(authRequest, "200 OK"))

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("UpdateConfig() 返回错误: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("UpdateConfig() 未及时返回")
	}
	if !e.agent.IsRegistered() {
		t.Fatal("已注册路径更新配置后应重新注册成功")
	}
}

// TestAgent_UpdateConfigSkipsRegistrationWhenNotReady 验证 SIP 尚未就绪时更新配置只保存配置，
// 不注册也不因 conn/localAddr 为空而 panic。
func TestAgent_UpdateConfigSkipsRegistrationWhenNotReady(t *testing.T) {
	e := newTestEndpoint(t)

	e.agent.mu.Lock()
	e.agent.ready = false
	e.agent.mu.Unlock()

	e.agent.mu.RLock()
	newSIP := e.agent.sipConfig
	deviceCfg := e.agent.deviceConfig
	sdpCfg := e.agent.sdpConfig
	e.agent.mu.RUnlock()
	newSIP.Username = "34020000001320000001"

	if err := e.agent.UpdateConfig(newSIP, deviceCfg, sdpCfg); err != nil {
		t.Fatalf("未就绪时 UpdateConfig() 返回错误: %v", err)
	}

	e.agent.mu.RLock()
	gotUsername := e.agent.sipConfig.Username
	e.agent.mu.RUnlock()
	if gotUsername != "34020000001320000001" {
		t.Errorf("配置应已保存新用户名，实际: %s", gotUsername)
	}

	buf := make([]byte, 4096)
	e.platform.SetReadDeadline(time.Now().Add(150 * time.Millisecond))
	if n, _, err := e.platform.ReadFromUDP(buf); err == nil {
		t.Errorf("未就绪时不应发送 REGISTER: %s", string(buf[:n]))
	}
}

// TestAgent_MediaDescription 验证 f= 行按 GB/T 28181-2016 附录 G 组装
func TestAgent_MediaDescription(t *testing.T) {
	tests := []struct {
		name string
		cfg  config.SDPMediaConfig
		want string
	}{
		{
			name: "未配置时不下发",
			cfg:  config.SDPMediaConfig{},
			want: "",
		},
		{
			name: "完整视频参数",
			cfg:  config.SDPMediaConfig{VideoCodec: 2, Resolution: "6", FrameRate: 25, BitrateType: 2, BitrateSize: 4096},
			want: "f=v/2/6/25/2/4096a///",
		},
		{
			name: "非标准分辨率用 WxH",
			cfg:  config.SDPMediaConfig{VideoCodec: 5, Resolution: "2688x1520", FrameRate: 25, BitrateType: 2, BitrateSize: 8192},
			want: "f=v/5/2688x1520/25/2/8192a///",
		},
		{
			name: "缺省参数保留分隔符",
			cfg:  config.SDPMediaConfig{VideoCodec: 2},
			want: "f=v/2////a///",
		},
		{
			name: "仅音频",
			cfg:  config.SDPMediaConfig{AudioCodec: 1, AudioBitrate: 8, AudioSampleRate: 1},
			want: "f=v/////a/1/8/1",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent := ssrcTestAgent(t)
			agent.sdpConfig = tt.cfg

			if got := agent.mediaDescription(); got != tt.want {
				t.Errorf("mediaDescription() = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestAgent_BuildSDPResponseMedia 验证 INVITE 应答 SDP 中 f=/y= 的下发行为
func TestAgent_BuildSDPResponseMedia(t *testing.T) {
	agent := ssrcTestAgent(t)
	agent.localAddr = &net.UDPAddr{IP: net.ParseIP("192.168.1.100"), Port: 5060}

	// 未配置媒体参数时不输出 f= 行（f= 为可选字段）
	sdp := agent.buildSDPResponse("", 1234567890)
	if strings.Contains(sdp, "\r\nf=") {
		t.Errorf("未配置媒体参数时不应下发 f= 行: %s", sdp)
	}
	if !strings.Contains(sdp, "y=1234567890\r\n") {
		t.Errorf("应答 SDP 缺少 y= SSRC: %s", sdp)
	}

	// 配置后按附录 G 结构下发，且位于 SDP 末尾
	agent.sdpConfig = config.SDPMediaConfig{VideoCodec: 2, Resolution: "6", FrameRate: 25, BitrateType: 2, BitrateSize: 4096}
	sdp = agent.buildSDPResponse("", 1234567890)
	if !strings.Contains(sdp, "f=v/2/6/25/2/4096a///\r\n") {
		t.Errorf("应答 SDP 的 f= 与配置不一致: %s", sdp)
	}
	if !strings.HasSuffix(strings.TrimRight(sdp, "\r\n"), "f=v/2/6/25/2/4096a///") {
		t.Errorf("f= 应为 SDP 的最后一行: %s", sdp)
	}
}

// TestAppendToTagOutsideAngleBrackets 验证 To tag 作为头参数写在尖括号之外（GB/T 28181 J.4.5）
func TestAppendToTagOutsideAngleBrackets(t *testing.T) {
	want := "To: <sip:34020000001320000001@3402000000>;tag=1a2b3c"

	if got := appendToTag("To: <sip:34020000001320000001@3402000000>", "1a2b3c"); got != want {
		t.Fatalf("To tag 位置错误: %q, want %q", got, want)
	}

	// addr-spec 形式应补成 name-addr，tag 仍是头参数
	if got := appendToTag("To: sip:34020000001320000001@3402000000", "1a2b3c"); got != want {
		t.Fatalf("addr-spec 形式的 To 处理错误: %q, want %q", got, want)
	}
}

// TestDialogTagStableForRetransmission 验证同一会话重传复用 To tag，新会话重新生成
func TestDialogTagStableForRetransmission(t *testing.T) {
	agent := ssrcTestAgent(t)
	agent.sessions["tag-session-a@platform"] = &session{callID: "tag-session-a@platform"}

	first := agent.dialogTag("tag-session-a@platform")
	if first == "" {
		t.Fatal("dialogTag 不应为空")
	}
	if strings.HasPrefix(first, "tag") {
		t.Fatalf("tag 值不应再带 tag 前缀: %q", first)
	}
	if again := agent.dialogTag("tag-session-a@platform"); again != first {
		t.Fatalf("同一会话重传应复用 To tag: %q != %q", again, first)
	}

	agent.sessions["tag-session-b@platform"] = &session{callID: "tag-session-b@platform"}
	if next := agent.dialogTag("tag-session-b@platform"); next == first {
		t.Fatalf("新会话应重新生成 To tag: %q", next)
	}
}

// newDirectAgent 创建绑定到本地 UDP 端点对的 Agent（不注册，仅测试 SIP 收发）
func newDirectAgent(t *testing.T) (*Agent, *net.UDPConn, *net.UDPAddr) {
	t.Helper()

	agent := ssrcTestAgent(t)
	platformConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("创建平台监听失败: %v", err)
	}
	deviceConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		platformConn.Close()
		t.Fatalf("创建设备监听失败: %v", err)
	}

	agent.conn = deviceConn
	agent.localAddr = deviceConn.LocalAddr().(*net.UDPAddr)
	platformAddr := platformConn.LocalAddr().(*net.UDPAddr)
	agent.serverAddr = platformAddr

	t.Cleanup(func() {
		agent.mu.Lock()
		agent.clearAllSessionsLocked()
		agent.mu.Unlock()

		deviceConn.Close()
		platformConn.Close()
	})

	return agent, platformConn, platformAddr
}

// readPlatformMessage 读取设备发给平台的 SIP 报文
func readPlatformMessage(t *testing.T, conn *net.UDPConn, timeout time.Duration) string {
	t.Helper()

	buf := make([]byte, 4096)
	conn.SetReadDeadline(time.Now().Add(timeout))
	n, _, err := conn.ReadFromUDP(buf)
	if err != nil {
		t.Fatalf("接收设备报文失败: %v", err)
	}
	return string(buf[:n])
}

// drainPlatform 丢弃已排队在平台 socket 中的报文
func drainPlatform(conn *net.UDPConn) {
	buf := make([]byte, 4096)
	for {
		conn.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
		if _, _, err := conn.ReadFromUDP(buf); err != nil {
			return
		}
	}
}

// buildInviteMessage 构造平台侧 INVITE（含 SDP），extraHeaders 可附加 Session-Expires 等头
func buildInviteMessage(callID string, cseq int, targetPort int, ssrcLine string, extraHeaders ...string) string {
	return buildInviteMessageForChannel(callID, "34020000001320000001", cseq, targetPort, ssrcLine, extraHeaders...)
}

// buildInviteMessageForChannel 构造指定通道的 INVITE（Request-URI/To 均为通道编码）
func buildInviteMessageForChannel(callID, channelID string, cseq int, targetPort int, ssrcLine string, extraHeaders ...string) string {
	msg := "INVITE sip:" + channelID + "@3402000000 SIP/2.0\r\n" +
		"Via: SIP/2.0/UDP 127.0.0.1:5060;branch=z9hG4bK" + callID + "\r\n" +
		"From: <sip:34020000002000000001@3402000000>;tag=platformtag\r\n" +
		"To: <sip:" + channelID + "@3402000000>\r\n" +
		"Call-ID: " + callID + "\r\n" +
		fmt.Sprintf("CSeq: %d INVITE\r\n", cseq) +
		"Content-Type: application/sdp\r\n"
	for _, header := range extraHeaders {
		msg += header + "\r\n"
	}
	msg += "Content-Length: 200\r\n" +
		"\r\n" +
		"v=0\r\n" +
		"o=34020000002000000001 0 0 IN IP4 127.0.0.1\r\n" +
		"s=Play\r\n" +
		"c=IN IP4 127.0.0.1\r\n" +
		"t=0 0\r\n" +
		fmt.Sprintf("m=video %d RTP/AVP 96\r\n", targetPort) +
		"a=recvonly\r\n" + ssrcLine + "\r\n"
	return msg
}

// buildAckMessage 构造平台侧 ACK（对 INVITE 200 OK 的确认）
func buildAckMessage(callID string, cseq int) string {
	return "ACK sip:34020000001320000001@3402000000 SIP/2.0\r\n" +
		"Via: SIP/2.0/UDP 127.0.0.1:5060;branch=z9hG4bKack" + callID + "\r\n" +
		"From: <sip:34020000002000000001@3402000000>;tag=platformtag\r\n" +
		"To: <sip:34020000001320000001@3402000000>;tag=device\r\n" +
		"Call-ID: " + callID + "\r\n" +
		fmt.Sprintf("CSeq: %d ACK\r\n", cseq) +
		"Content-Length: 0\r\n\r\n"
}

// TestAgent_NewInviteReplacesSession 验证不同 Call-ID 的新点播会替换旧会话（不再永久 486）
func TestAgent_NewInviteReplacesSession(t *testing.T) {
	agent, platform, platformAddr := newDirectAgent(t)

	var invites []string
	var endReasons []string
	agent.SetCallbacks(Callbacks{
		OnInvite: func(_, _ string, targetIP string, targetPort int, ssrc uint32) error {
			invites = append(invites, fmt.Sprintf("%s:%d/%d", targetIP, targetPort, ssrc))
			return nil
		},
		OnSessionEnd: func(_, _ string, reason string) error {
			endReasons = append(endReasons, reason)
			return nil
		},
	})

	agent.handleMessage(buildInviteMessage("session-a@platform", 1, 9000, "y=0123456789"), platformAddr)
	firstResp := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(firstResp, "SIP/2.0 200 OK") {
		t.Fatalf("首次 INVITE 应返回 200 OK，实际: %s", firstResp)
	}
	// 平台确认会话 A，避免 A 的 200 OK 重传干扰后续断言
	agent.handleMessage(buildAckMessage("session-a@platform", 1), platformAddr)
	drainPlatform(platform)

	// 不同 Call-ID 的新点播：应替换旧会话而不是返回 486
	agent.handleMessage(buildInviteMessage("session-b@platform", 1, 9001, "y=0987654321"), platformAddr)
	secondResp := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(secondResp, "SIP/2.0 200 OK") {
		t.Fatalf("不同 Call-ID 的新 INVITE 应返回 200 OK，实际: %s", secondResp)
	}
	if len(endReasons) != 1 || !strings.Contains(endReasons[0], "替换") {
		t.Fatalf("替换旧会话应回调 OnSessionEnd，实际: %v", endReasons)
	}
	if len(invites) != 2 || invites[1] != "127.0.0.1:9001/987654321" {
		t.Fatalf("应按新 INVITE 参数启动媒体流，实际: %v", invites)
	}
	if !strings.Contains(secondResp, "y=0987654321") {
		t.Errorf("新会话 200 OK SDP 应携带新 SSRC: %s", secondResp)
	}
	if headerValue(firstResp, "To") == headerValue(secondResp, "To") {
		t.Errorf("替换后的新会话应使用新的 To tag: %s", headerValue(secondResp, "To"))
	}
}

// TestAgent_InviteRetransmissionAndAck 验证 200 OK 未确认时按 Timer G 重传、
// 收到 ACK 后停止重传
func TestAgent_InviteRetransmissionAndAck(t *testing.T) {
	agent, platform, platformAddr := newDirectAgent(t)
	agent.ackT1 = 20 * time.Millisecond

	inviteCount := 0
	agent.SetCallbacks(Callbacks{
		OnInvite: func(_, _ string, targetIP string, targetPort int, ssrc uint32) error {
			inviteCount++
			return nil
		},
	})

	invite := buildInviteMessage("retrans@platform", 1, 9000, "y=0123456789")
	agent.handleMessage(invite, platformAddr)
	first := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(first, "SIP/2.0 200 OK") {
		t.Fatalf("INVITE 应返回 200 OK，实际: %s", first)
	}

	// 未收到 ACK：Timer G 应重传，内容与首次逐字节一致
	retrans := readPlatformMessage(t, platform, time.Second)
	if retrans != first {
		t.Fatalf("200 OK 重传内容应与首次完全一致:\nfirst=%s\nretrans=%s", first, retrans)
	}

	// 平台重传同一 INVITE（模拟 200 OK 丢失）：应重发同一应答，不重新触发 OnInvite
	agent.handleMessage(invite, platformAddr)
	resend := readPlatformMessage(t, platform, time.Second)
	if resend != first {
		t.Fatalf("INVITE 重传应重发相同 200 OK")
	}
	if inviteCount != 1 {
		t.Errorf("INVITE 事务重传不应再次触发 OnInvite，实际: %d 次", inviteCount)
	}

	// 平台 ACK 确认：停止重传
	agent.handleMessage(buildAckMessage("retrans@platform", 1), platformAddr)
	drainPlatform(platform)
	time.Sleep(150 * time.Millisecond)
	buf := make([]byte, 4096)
	platform.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if n, _, err := platform.ReadFromUDP(buf); err == nil {
		t.Fatalf("收到 ACK 后不应再重传 200 OK: %s", string(buf[:n]))
	}

	agent.mu.RLock()
	_, active := agent.sessions["retrans@platform"]
	agent.mu.RUnlock()
	if !active {
		t.Fatal("收到 ACK 后会话应保持活跃")
	}
}

// TestAgent_AckTimeoutReleasesSession 验证 Timer H（64*T1）内未收到 ACK 时
// 自动释放会话并停止媒体流
func TestAgent_AckTimeoutReleasesSession(t *testing.T) {
	agent, platform, platformAddr := newDirectAgent(t)
	agent.ackT1 = 10 * time.Millisecond // Timer H = 64 * T1 = 640ms

	endedCh := make(chan string, 1)
	agent.SetCallbacks(Callbacks{
		OnInvite: func(_, _ string, targetIP string, targetPort int, ssrc uint32) error { return nil },
		OnSessionEnd: func(_, _ string, reason string) error {
			endedCh <- reason
			return nil
		},
	})

	agent.handleMessage(buildInviteMessage("noack@platform", 1, 9000, "y=0123456789"), platformAddr)
	if resp := readPlatformMessage(t, platform, time.Second); !strings.HasPrefix(resp, "SIP/2.0 200 OK") {
		t.Fatalf("INVITE 应返回 200 OK，实际: %s", resp)
	}

	select {
	case reason := <-endedCh:
		if !strings.Contains(reason, "ACK") {
			t.Errorf("ACK 超时回调原因异常: %s", reason)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("未收到 ACK 时应在 Timer H 后释放会话")
	}

	agent.mu.RLock()
	_, active := agent.sessions["noack@platform"]
	agent.mu.RUnlock()
	if active {
		t.Fatal("ACK 超时后会话应已释放")
	}

	// 释放后新 Call-ID 的点播应能正常建立
	drainPlatform(platform)
	agent.handleMessage(buildInviteMessage("next@platform", 1, 9000, "y=0123456789"), platformAddr)
	resp := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(resp, "SIP/2.0 200 OK") || !strings.Contains(resp, "Call-ID: next@platform") {
		t.Fatalf("ACK 超时释放后新 INVITE 应返回 200 OK，实际: %s", resp)
	}
}

// TestAgent_ReInviteSessionRefresh 验证 Session-Expires 协商与 re-INVITE 刷新：
// 媒体目标未变化时不重启 RTP 流，避免打断循环回放的连续性
func TestAgent_ReInviteSessionRefresh(t *testing.T) {
	agent, platform, platformAddr := newDirectAgent(t)
	agent.ackT1 = 200 * time.Millisecond

	inviteCount := 0
	var endReasons []string
	agent.SetCallbacks(Callbacks{
		OnInvite: func(_, _ string, targetIP string, targetPort int, ssrc uint32) error {
			inviteCount++
			return nil
		},
		OnSessionEnd: func(_, _ string, reason string) error {
			endReasons = append(endReasons, reason)
			return nil
		},
	})

	invite := buildInviteMessage("reinvite@platform", 1, 9000, "y=0123456789", "Session-Expires: 120;refresher=uac")
	agent.handleMessage(invite, platformAddr)
	first := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(first, "SIP/2.0 200 OK") {
		t.Fatalf("INVITE 应返回 200 OK，实际: %s", first)
	}
	if got := headerValue(first, "Session-Expires"); got != "120;refresher=uac" {
		t.Errorf("200 OK 应答应为 Session-Expires: 120;refresher=uac，实际: %q", got)
	}
	if got := headerValue(first, "Require"); got != "timer" {
		t.Errorf("refresher=uac 时 200 OK 必须携带 Require: timer（RFC 4028），实际: %q", got)
	}
	agent.handleMessage(buildAckMessage("reinvite@platform", 1), platformAddr)
	drainPlatform(platform)

	// 平台按会话间隔发送 re-INVITE 刷新（同 Call-ID，CSeq+1，媒体目标未变）
	reInvite := buildInviteMessage("reinvite@platform", 2, 9000, "y=0123456789")
	agent.handleMessage(reInvite, platformAddr)
	refresh := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(refresh, "SIP/2.0 200 OK") {
		t.Fatalf("re-INVITE 应返回 200 OK，实际: %s", refresh)
	}
	if got := headerValue(refresh, "Session-Expires"); got != "120;refresher=uac" {
		t.Errorf("re-INVITE 200 OK 应沿用 Session-Expires，实际: %q", got)
	}
	if got := headerValue(refresh, "Require"); got != "timer" {
		t.Errorf("re-INVITE 200 OK 应携带 Require: timer，实际: %q", got)
	}

	// 同一 re-INVITE 重传：应逐字节重发本次 200 OK，不重复处理
	agent.handleMessage(reInvite, platformAddr)
	if resent := readPlatformMessage(t, platform, time.Second); resent != refresh {
		t.Fatalf("re-INVITE 重传应重发相同 200 OK:\nfirst=%s\nresent=%s", refresh, resent)
	}

	if inviteCount != 1 {
		t.Errorf("媒体目标未变化时 re-INVITE 不应重启 RTP 流，OnInvite 应调用 1 次，实际: %d", inviteCount)
	}
	if len(endReasons) != 0 {
		t.Errorf("媒体目标未变化时不应回调 OnSessionEnd: %v", endReasons)
	}
	agent.handleMessage(buildAckMessage("reinvite@platform", 2), platformAddr)

	agent.mu.RLock()
	sess, active := agent.sessions["reinvite@platform"]
	cseq := 0
	if active {
		cseq = sess.inviteCSeq
	}
	agent.mu.RUnlock()
	if !active || cseq != 2 {
		t.Fatalf("re-INVITE 后会话状态异常: active=%v cseq=%d", active, cseq)
	}
}

// TestAgent_ReInviteTargetChangeRestartsMedia 验证 re-INVITE 变更媒体目标或 SSRC 时
// 先停旧流再按新参数重启 RTP 流
func TestAgent_ReInviteTargetChangeRestartsMedia(t *testing.T) {
	agent, platform, platformAddr := newDirectAgent(t)
	agent.ackT1 = 200 * time.Millisecond

	var invites []string
	var endReasons []string
	agent.SetCallbacks(Callbacks{
		OnInvite: func(_, _ string, targetIP string, targetPort int, ssrc uint32) error {
			invites = append(invites, fmt.Sprintf("%s:%d/%d", targetIP, targetPort, ssrc))
			return nil
		},
		OnSessionEnd: func(_, _ string, reason string) error {
			endReasons = append(endReasons, reason)
			return nil
		},
	})

	agent.handleMessage(buildInviteMessage("retarget@platform", 1, 9000, "y=0123456789"), platformAddr)
	if resp := readPlatformMessage(t, platform, time.Second); !strings.HasPrefix(resp, "SIP/2.0 200 OK") {
		t.Fatalf("INVITE 应返回 200 OK，实际: %s", resp)
	}
	agent.handleMessage(buildAckMessage("retarget@platform", 1), platformAddr)

	// re-INVITE 变更目标端口与 SSRC：应先回调 OnSessionEnd 停旧流，再按新参数重启
	agent.handleMessage(buildInviteMessage("retarget@platform", 2, 9002, "y=0111111111"), platformAddr)
	refresh := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(refresh, "SIP/2.0 200 OK") {
		t.Fatalf("re-INVITE 应返回 200 OK，实际: %s", refresh)
	}
	if len(endReasons) != 1 {
		t.Fatalf("媒体目标变化应回调 OnSessionEnd 停旧流，实际: %v", endReasons)
	}
	if len(invites) != 2 || invites[1] != "127.0.0.1:9002/111111111" {
		t.Fatalf("应按新目标重启媒体流，实际: %v", invites)
	}
	if !strings.Contains(refresh, "y=0111111111") {
		t.Errorf("re-INVITE 200 OK SDP 应携带新 SSRC: %s", refresh)
	}
}

// TestAgent_SessionExpiresTimeout 验证 Session-Expires 到期未收到 re-INVITE 刷新时
// 自动释放会话并停止媒体流
func TestAgent_SessionExpiresTimeout(t *testing.T) {
	agent, platform, platformAddr := newDirectAgent(t)
	agent.ackT1 = 200 * time.Millisecond

	endedCh := make(chan string, 1)
	agent.SetCallbacks(Callbacks{
		OnInvite: func(_, _ string, targetIP string, targetPort int, ssrc uint32) error { return nil },
		OnSessionEnd: func(_, _ string, reason string) error {
			endedCh <- reason
			return nil
		},
	})

	agent.handleMessage(buildInviteMessage("expire@platform", 1, 9000, "y=0123456789", "Session-Expires: 120"), platformAddr)
	if resp := readPlatformMessage(t, platform, time.Second); !strings.HasPrefix(resp, "SIP/2.0 200 OK") {
		t.Fatalf("INVITE 应返回 200 OK，实际: %s", resp)
	}
	agent.handleMessage(buildAckMessage("expire@platform", 1), platformAddr)

	// 为缩短测试时间，把已协商的会话间隔改为 1 秒后重新计时
	agent.mu.Lock()
	if sess, ok := agent.sessions["expire@platform"]; ok {
		sess.expires = 1
		agent.armSessionExpireTimerLocked(sess)
	}
	agent.mu.Unlock()

	select {
	case reason := <-endedCh:
		if !strings.Contains(reason, "Session-Expires") {
			t.Errorf("会话保活超时回调原因异常: %s", reason)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Session-Expires 到期未收到 re-INVITE 时应自动释放会话")
	}

	agent.mu.RLock()
	_, active := agent.sessions["expire@platform"]
	agent.mu.RUnlock()
	if active {
		t.Fatal("Session-Expires 到期后会话应已释放")
	}
}

// TestParseSessionExpires 验证 Session-Expires / Require: timer 解析与 RFC 4028 下限处理
func TestParseSessionExpires(t *testing.T) {
	cases := []struct {
		name        string
		msg         string
		wantDelta   int
		wantPresent bool
	}{
		{"未携带", "INVITE sip:a@b SIP/2.0\r\nCSeq: 1 INVITE\r\n", 0, false},
		{"标准携带", "INVITE sip:a@b SIP/2.0\r\nSession-Expires: 1800;refresher=uac\r\n", 1800, true},
		{"大小写不敏感", "invite sip:a@b SIP/2.0\r\nsession-expires: 300\r\n", 300, true},
		{"低于下限按 90", "INVITE sip:a@b SIP/2.0\r\nSession-Expires: 30\r\n", 90, true},
		{"Require timer 无间隔用默认值", "INVITE sip:a@b SIP/2.0\r\nRequire: timer\r\n", 1800, true},
		{"Require 多值含 timer", "INVITE sip:a@b SIP/2.0\r\nRequire: path, timer\r\n", 1800, true},
		{"非法值忽略", "INVITE sip:a@b SIP/2.0\r\nSession-Expires: abc\r\n", 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			delta, present := parseSessionExpires(c.msg)
			if delta != c.wantDelta || present != c.wantPresent {
				t.Fatalf("parseSessionExpires() = (%d, %v), want (%d, %v)", delta, present, c.wantDelta, c.wantPresent)
			}
		})
	}
}

// buildByeMessage 构造平台侧 BYE 请求
func buildByeMessage(callID string, cseq int) string {
	return "BYE sip:34020000001320000001@3402000000 SIP/2.0\r\n" +
		"Via: SIP/2.0/UDP 127.0.0.1:5060;branch=z9hG4bKbye" + callID + "\r\n" +
		"From: <sip:34020000002000000001@3402000000>;tag=platformtag\r\n" +
		"To: <sip:34020000001320000001@3402000000>;tag=device\r\n" +
		"Call-ID: " + callID + "\r\n" +
		fmt.Sprintf("CSeq: %d BYE\r\n", cseq) +
		"Content-Length: 0\r\n\r\n"
}

// TestAgent_ConcurrentInviteSerialized 验证会话处理串行化：
// 替换旧会话的耗时回调期间到达的同 Call-ID INVITE 重传会排队等待，
// 不会被当成新会话并发处理，也不会误回 486
func TestAgent_ConcurrentInviteSerialized(t *testing.T) {
	agent, platform, platformAddr := newDirectAgent(t)
	agent.ackT1 = time.Second

	inviteCh := make(chan string, 10)
	enteredCh := make(chan struct{}, 1)
	releaseCh := make(chan struct{})
	agent.SetCallbacks(Callbacks{
		OnInvite: func(_, _ string, targetIP string, targetPort int, ssrc uint32) error {
			inviteCh <- fmt.Sprintf("%s:%d/%d", targetIP, targetPort, ssrc)
			return nil
		},
		OnSessionEnd: func(_, _ string, reason string) error {
			enteredCh <- struct{}{}
			<-releaseCh
			return nil
		},
	})

	// 建立会话 A 并确认
	agent.handleMessage(buildInviteMessage("conc-a@platform", 1, 9000, "y=0123456789"), platformAddr)
	if resp := readPlatformMessage(t, platform, time.Second); !strings.HasPrefix(resp, "SIP/2.0 200 OK") {
		t.Fatalf("会话 A INVITE 应返回 200 OK，实际: %s", resp)
	}
	agent.handleMessage(buildAckMessage("conc-a@platform", 1), platformAddr)
	drainPlatform(platform)

	// 新点播 B 在替换旧会话时阻塞在 OnSessionEnd
	inviteB := buildInviteMessage("conc-b@platform", 1, 9001, "y=0987654321")
	firstDone := make(chan struct{})
	go func() {
		agent.handleMessage(inviteB, platformAddr)
		close(firstDone)
	}()
	select {
	case <-enteredCh:
	case <-time.After(2 * time.Second):
		t.Fatal("替换旧会话未进入 OnSessionEnd 回调")
	}

	// 此时平台重传同一 INVITE B：必须等待第一次处理完成，而不是并发进入新会话分支
	secondDone := make(chan struct{})
	go func() {
		agent.handleMessage(inviteB, platformAddr)
		close(secondDone)
	}()
	time.Sleep(30 * time.Millisecond)
	select {
	case <-secondDone:
		t.Fatal("INVITE 重传不应在首个请求处理完成前返回")
	default:
	}

	close(releaseCh)
	select {
	case <-firstDone:
	case <-time.After(2 * time.Second):
		t.Fatal("首个 INVITE 处理未在释放回调后完成")
	}
	select {
	case <-secondDone:
	case <-time.After(2 * time.Second):
		t.Fatal("排队的 INVITE 重传未完成")
	}

	// 收到两份 200 OK，均为会话 B 且逐字节一致；不应有 486/500
	first := readPlatformMessage(t, platform, time.Second)
	second := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(first, "SIP/2.0 200 OK") || first != second {
		t.Fatalf("并发重传应返回两份相同的 200 OK:\nfirst=%s\nsecond=%s", first, second)
	}
	if !strings.Contains(first, "y=0987654321") {
		t.Errorf("200 OK 应属于新会话 B: %s", first)
	}

	// OnInvite：会话 A 一次、会话 B 一次，共 2 次
	if len(inviteCh) != 2 {
		t.Fatalf("OnInvite 应只调用 2 次（A/B 各一次），实际: %d", len(inviteCh))
	}

	agent.mu.RLock()
	_, active := agent.sessions["conc-b@platform"]
	count := len(agent.sessions)
	agent.mu.RUnlock()
	if !active || count != 1 {
		t.Fatalf("最终会话应为唯一的 B: active=%v count=%d", active, count)
	}
}

// TestAgent_RequireTimerNegotiation 验证仅携带 Require: timer 时按 RFC 4028 默认 1800 秒应答
func TestAgent_RequireTimerNegotiation(t *testing.T) {
	agent, platform, platformAddr := newDirectAgent(t)
	agent.ackT1 = time.Second
	agent.SetCallbacks(Callbacks{OnInvite: func(_, _ string, targetIP string, targetPort int, ssrc uint32) error { return nil }})

	agent.handleMessage(buildInviteMessage("req-timer@platform", 1, 9000, "y=0123456789", "Require: timer"), platformAddr)
	resp := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(resp, "SIP/2.0 200 OK") {
		t.Fatalf("INVITE 应返回 200 OK，实际: %s", resp)
	}
	if got := headerValue(resp, "Session-Expires"); got != "1800;refresher=uac" {
		t.Errorf("Require: timer 未带间隔时应回默认 1800 秒，实际: %q", got)
	}
	if got := headerValue(resp, "Require"); got != "timer" {
		t.Errorf("200 OK 应携带 Require: timer，实际: %q", got)
	}
}

// TestAgent_StaleInviteCSeqRejected 验证同一会话内低 CSeq 的乱序 INVITE 返回 500（RFC 3261 12.2.2）
func TestAgent_StaleInviteCSeqRejected(t *testing.T) {
	agent, platform, platformAddr := newDirectAgent(t)
	agent.ackT1 = time.Second
	agent.SetCallbacks(Callbacks{OnInvite: func(_, _ string, targetIP string, targetPort int, ssrc uint32) error { return nil }})

	agent.handleMessage(buildInviteMessage("stale@platform", 5, 9000, "y=0123456789"), platformAddr)
	if resp := readPlatformMessage(t, platform, time.Second); !strings.HasPrefix(resp, "SIP/2.0 200 OK") {
		t.Fatalf("初始 INVITE 应返回 200 OK，实际: %s", resp)
	}
	agent.handleMessage(buildAckMessage("stale@platform", 5), platformAddr)
	drainPlatform(platform)

	agent.handleMessage(buildInviteMessage("stale@platform", 3, 9000, "y=0123456789"), platformAddr)
	resp := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(resp, "SIP/2.0 500") {
		t.Fatalf("低 CSeq INVITE 应返回 500，实际: %s", resp)
	}
	if got := headerValue(resp, "Retry-After"); got != "1" {
		t.Errorf("500 响应应携带 Retry-After: 1，实际: %q", got)
	}

	agent.mu.RLock()
	sess, active := agent.sessions["stale@platform"]
	cseq := 0
	if active {
		cseq = sess.inviteCSeq
	}
	agent.mu.RUnlock()
	if !active || cseq != 5 {
		t.Fatalf("低 CSeq 请求不应影响当前会话: active=%v cseq=%d", active, cseq)
	}
}

// TestAgent_ByeStopsRetransmission 验证 BYE 结束会话后停止 200 OK 重传并清理待确认状态
func TestAgent_ByeStopsRetransmission(t *testing.T) {
	agent, platform, platformAddr := newDirectAgent(t)
	agent.ackT1 = 30 * time.Millisecond

	byeCalled := 0
	agent.SetCallbacks(Callbacks{
		OnInvite: func(_, _ string, targetIP string, targetPort int, ssrc uint32) error { return nil },
		OnBye: func(_ string) error {
			byeCalled++
			return nil
		},
	})

	agent.handleMessage(buildInviteMessage("bye-stop@platform", 1, 9000, "y=0123456789"), platformAddr)
	if resp := readPlatformMessage(t, platform, time.Second); !strings.HasPrefix(resp, "SIP/2.0 200 OK") {
		t.Fatalf("INVITE 应返回 200 OK，实际: %s", resp)
	}
	// 收到一次重传，确认 Timer G 已启动
	if retrans := readPlatformMessage(t, platform, time.Second); !strings.HasPrefix(retrans, "SIP/2.0 200 OK") {
		t.Fatalf("预期收到 200 OK 重传，实际: %s", retrans)
	}

	agent.handleMessage(buildByeMessage("bye-stop@platform", 2), platformAddr)
	drainPlatform(platform)
	time.Sleep(200 * time.Millisecond)

	buf := make([]byte, 4096)
	platform.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	if n, _, err := platform.ReadFromUDP(buf); err == nil {
		t.Fatalf("BYE 后不应再重传 200 OK: %s", string(buf[:n]))
	}
	if byeCalled != 1 {
		t.Errorf("OnBye 应被调用 1 次，实际: %d", byeCalled)
	}
	agent.mu.RLock()
	count := len(agent.sessions)
	agent.mu.RUnlock()
	if count != 0 {
		t.Fatalf("BYE 后会话应清空: count=%d", count)
	}
}

// TestAgent_TerminateSessionBye 验证设备侧主动发送 BYE 重建会话：
// BYE 携带正确的对话 Call-ID/tag/CSeq，发送后清理本地会话并回调 OnSessionEnd；
// 平台重新 INVITE 时可按新请求正常建立会话
func TestAgent_TerminateSessionBye(t *testing.T) {
	agent, platform, platformAddr := newDirectAgent(t)
	agent.ackT1 = time.Second

	inviteCount := 0
	var endReason string
	agent.SetCallbacks(Callbacks{
		OnInvite: func(_, _ string, targetIP string, targetPort int, ssrc uint32) error {
			inviteCount++
			return nil
		},
		OnSessionEnd: func(_, _ string, reason string) error {
			endReason = reason
			return nil
		},
	})

	invite := buildInviteMessage("bye-rebuild@platform", 1, 9000, "y=0123456789",
		"Contact: <sip:platform@127.0.0.1:5060>")
	agent.handleMessage(invite, platformAddr)
	okResp := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(okResp, "SIP/2.0 200 OK") {
		t.Fatalf("INVITE 应返回 200 OK，实际: %s", okResp)
	}
	toHeader := headerValue(okResp, "To")
	tagIdx := strings.Index(toHeader, ";tag=")
	if tagIdx < 0 {
		t.Fatalf("200 OK 的 To 头缺少 tag: %s", okResp)
	}
	toTag := strings.TrimSpace(toHeader[tagIdx+len(";tag="):])
	agent.handleMessage(buildAckMessage("bye-rebuild@platform", 1), platformAddr)
	drainPlatform(platform)

	// 平台发送不带 Contact 的 re-INVITE（如会话刷新）：不应覆盖已记录的平台 Contact
	refreshInvite := buildInviteMessage("bye-rebuild@platform", 2, 9000, "y=0123456789")
	agent.handleMessage(refreshInvite, platformAddr)
	refreshResp := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(refreshResp, "SIP/2.0 200 OK") {
		t.Fatalf("re-INVITE 应返回 200 OK，实际: %s", refreshResp)
	}
	agent.handleMessage(buildAckMessage("bye-rebuild@platform", 2), platformAddr)
	drainPlatform(platform)

	if err := agent.TerminateSessionBye("切换视频源，重建会话"); err != nil {
		t.Fatalf("TerminateSessionBye 失败: %v", err)
	}

	bye := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(bye, "BYE sip:platform@127.0.0.1:5060 SIP/2.0") {
		t.Fatalf("BYE 请求行错误（应使用平台 Contact 作为 Request-URI）: %s", bye)
	}
	if got := headerValue(bye, "Call-ID"); got != "bye-rebuild@platform" {
		t.Errorf("BYE Call-ID 错误: %q", got)
	}
	if got := headerValue(bye, "From"); !strings.Contains(got, ";tag="+toTag) {
		t.Errorf("BYE From 应使用设备本地 tag %s，实际: %s", toTag, got)
	}
	if got := headerValue(bye, "To"); !strings.Contains(got, ";tag=platformtag") {
		t.Errorf("BYE To 应携带平台 tag: %s", got)
	}
	if cseq := headerValue(bye, "CSeq"); !strings.HasSuffix(cseq, " BYE") {
		t.Errorf("BYE CSeq 错误: %q", cseq)
	}
	if !strings.Contains(endReason, "重建会话") {
		t.Errorf("应回调 OnSessionEnd 并携带原因，实际: %q", endReason)
	}

	agent.mu.RLock()
	count := len(agent.sessions)
	agent.mu.RUnlock()
	if count != 0 {
		t.Fatalf("主动 BYE 后会话状态应清空: count=%d", count)
	}

	// 平台重新 INVITE：按新会话重新开始推流
	reInvite := buildInviteMessage("rebuilt@platform", 1, 9100, "y=0987654321")
	agent.handleMessage(reInvite, platformAddr)
	rebuildResp := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(rebuildResp, "SIP/2.0 200 OK") || !strings.Contains(rebuildResp, "y=0987654321") {
		t.Fatalf("平台重新 INVITE 应返回 200 OK，实际: %s", rebuildResp)
	}
	if inviteCount != 2 {
		t.Errorf("OnInvite 应调用 2 次（首次+重建），实际: %d", inviteCount)
	}
}

// TestAgent_TerminateSessionByeSendFailureCleansSession 验证 BYE 发送失败时仍清理本地会话并停止媒体流，
// 避免出现 SIP 会话仍活跃但 RTP 已停的状态不一致
func TestAgent_TerminateSessionByeSendFailureCleansSession(t *testing.T) {
	agent, platform, platformAddr := newDirectAgent(t)
	agent.ackT1 = time.Second

	ended := false
	agent.SetCallbacks(Callbacks{
		OnInvite: func(_, _ string, targetIP string, targetPort int, ssrc uint32) error { return nil },
		OnSessionEnd: func(_, _ string, reason string) error {
			ended = true
			return nil
		},
	})

	agent.handleMessage(buildInviteMessage("bye-fail@platform", 1, 9000, "y=0123456789"), platformAddr)
	if resp := readPlatformMessage(t, platform, time.Second); !strings.HasPrefix(resp, "SIP/2.0 200 OK") {
		t.Fatalf("INVITE 应返回 200 OK，实际: %s", resp)
	}
	agent.handleMessage(buildAckMessage("bye-fail@platform", 1), platformAddr)
	drainPlatform(platform)

	// 关闭底层 UDP 连接，模拟 BYE 发送失败
	agent.conn.Close()
	if err := agent.TerminateSessionBye("切换视频源，重建会话"); err == nil {
		t.Fatal("BYE 发送失败时应返回错误")
	}

	agent.mu.RLock()
	count := len(agent.sessions)
	agent.mu.RUnlock()
	if count != 0 {
		t.Fatalf("BYE 发送失败后本地会话也应清理: count=%d", count)
	}
	if !ended {
		t.Fatal("BYE 发送失败后仍应回调 OnSessionEnd 停止媒体流")
	}
}

// TestAgent_TerminateSessionByeWithoutSession 验证无活跃会话时返回错误
func TestAgent_TerminateSessionByeWithoutSession(t *testing.T) {
	agent, _, _ := newDirectAgent(t)
	if err := agent.TerminateSessionBye("切换视频源，重建会话"); err == nil {
		t.Fatal("无活跃会话时 TerminateSessionBye 应返回错误")
	}
}

// TestAgent_MultiChannelConcurrentSessions 验证多通道可并发建立独立会话：
// 不同通道各自保留会话并携带通道编码，BYE/主动结束只影响目标通道。
func TestAgent_MultiChannelConcurrentSessions(t *testing.T) {
	agent, platform, platformAddr := newDirectAgent(t)
	agent.ackT1 = time.Second
	chA := "34020000001320000101"
	chB := "34020000001320000102"
	agent.UpdateChannels([]config.ChannelConfig{
		{ID: chA, Name: "通道1", Source: "a.dump"},
		{ID: chB, Name: "通道2", Source: "b.dump"},
	})

	type inviteCall struct {
		callID    string
		channelID string
		target    string
	}
	var invites []inviteCall
	var ended []string
	var byeCalls []string
	agent.SetCallbacks(Callbacks{
		OnInvite: func(callID, channelID, targetIP string, targetPort int, ssrc uint32) error {
			invites = append(invites, inviteCall{callID: callID, channelID: channelID, target: fmt.Sprintf("%s:%d/%d", targetIP, targetPort, ssrc)})
			return nil
		},
		OnSessionEnd: func(callID, channelID, reason string) error {
			ended = append(ended, callID+":"+channelID)
			return nil
		},
		OnBye: func(callID string) error {
			byeCalls = append(byeCalls, callID)
			return nil
		},
	})

	// 通道A
	agent.handleMessage(buildInviteMessageForChannel("multi-a@platform", chA, 1, 9000, "y=0100000101"), platformAddr)
	respA := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(respA, "SIP/2.0 200 OK") {
		t.Fatalf("通道A INVITE 应返回 200 OK，实际: %s", respA)
	}
	agent.handleMessage(buildAckMessage("multi-a@platform", 1), platformAddr)
	drainPlatform(platform)

	// 通道B（不同 Call-ID、不同通道）：不应替换通道A
	agent.handleMessage(buildInviteMessageForChannel("multi-b@platform", chB, 1, 9001, "y=0100000102"), platformAddr)
	respB := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(respB, "SIP/2.0 200 OK") {
		t.Fatalf("通道B INVITE 应返回 200 OK，实际: %s", respB)
	}
	agent.handleMessage(buildAckMessage("multi-b@platform", 1), platformAddr)
	drainPlatform(platform)

	if len(invites) != 2 || invites[0].channelID != chA || invites[1].channelID != chB ||
		invites[0].callID != "multi-a@platform" || invites[1].callID != "multi-b@platform" {
		t.Fatalf("不同通道应分别触发 OnInvite，实际: %+v", invites)
	}
	if agent.ActiveSessionCount() != 2 {
		t.Fatalf("应有 2 个并发会话，实际: %d", agent.ActiveSessionCount())
	}

	// 平台 BYE 通道A：只结束 A
	agent.handleMessage(buildByeMessage("multi-a@platform", 2), platformAddr)
	byeResp := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(byeResp, "SIP/2.0 200 OK") {
		t.Fatalf("BYE 应答错误: %s", byeResp)
	}
	if len(byeCalls) != 1 || byeCalls[0] != "multi-a@platform" {
		t.Fatalf("OnBye 应只针对通道A，实际: %v", byeCalls)
	}
	agent.mu.RLock()
	_, aExists := agent.sessions["multi-a@platform"]
	_, bExists := agent.sessions["multi-b@platform"]
	agent.mu.RUnlock()
	if aExists || !bExists {
		t.Fatalf("BYE 通道A 后应只保留通道B: a=%v b=%v", aExists, bExists)
	}

	// 设备主动结束通道B会话：只发送通道B的 BYE
	if err := agent.TerminateChannelSessionsBye(chB, "切换通道视频源"); err != nil {
		t.Fatalf("TerminateChannelSessionsBye 失败: %v", err)
	}
	bye := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(bye, "BYE ") || headerValue(bye, "Call-ID") != "multi-b@platform" {
		t.Fatalf("应只发送通道B的 BYE，实际: %s", bye)
	}
	if len(ended) != 1 || ended[0] != "multi-b@platform:"+chB {
		t.Fatalf("应按 Call-ID/通道回调 OnSessionEnd，实际: %v", ended)
	}
	if agent.ActiveSessionCount() != 0 {
		t.Fatalf("所有会话应已结束，实际剩余: %d", agent.ActiveSessionCount())
	}
}

// TestAgent_CatalogQueryMultipleChannels 验证 Catalog 应答应列出全部通道
func TestAgent_CatalogQueryMultipleChannels(t *testing.T) {
	agent, platform, platformAddr := newDirectAgent(t)
	agent.UpdateChannels([]config.ChannelConfig{
		{ID: "34020000001320000101", Name: "前门", Source: "a.dump"},
		{ID: "34020000001320000102", Name: "后门", Source: "b.dump"},
	})

	query := "MESSAGE sip:34020000001320000001@3402000000 SIP/2.0\r\n" +
		"Via: SIP/2.0/UDP 127.0.0.1:5060;branch=z9hG4bKcatalog-multi\r\n" +
		"From: <sip:34020000002000000001@3402000000>;tag=platformtag\r\n" +
		"To: <sip:34020000001320000001@3402000000>\r\n" +
		"Call-ID: catalog-multi@platform\r\n" +
		"CSeq: 1 MESSAGE\r\n" +
		"Content-Type: Application/MANSCDP+xml\r\n" +
		"Content-Length: 128\r\n" +
		"\r\n" +
		"<?xml version=\"1.0\" encoding=\"UTF-8\"?>\r\n" +
		"<Query>\r\n<CmdType>Catalog</CmdType>\r\n<SN>77</SN>\r\n" +
		"<DeviceID>34020000001320000001</DeviceID>\r\n</Query>"
	agent.handleMessage(query, platformAddr)

	okResp := readPlatformMessage(t, platform, time.Second)
	if !strings.HasPrefix(okResp, "SIP/2.0 200 OK") {
		t.Fatalf("首个报文应为 200 OK，实际: %s", okResp)
	}
	catalogMsg := readPlatformMessage(t, platform, time.Second)
	for _, want := range []string{
		"MESSAGE ", "<SumNum>2</SumNum>", `<DeviceList Num="2">`,
		"<DeviceID>34020000001320000101</DeviceID>", "<DeviceID>34020000001320000102</DeviceID>",
		"<Name>前门</Name>", "<Name>后门</Name>", "<ParentID>34020000001320000001</ParentID>",
	} {
		if !strings.Contains(catalogMsg, want) {
			t.Errorf("Catalog 应答应包含 %q: %s", want, catalogMsg)
		}
	}
}
