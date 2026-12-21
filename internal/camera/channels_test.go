package camera

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"path/filepath"
	"testing"
	"time"

	"gb28181-camera-simulator/internal/config"
	"gb28181-camera-simulator/internal/file"
	"gb28181-camera-simulator/pkg/rtpdump"
)

func testChannelConfig() *config.Config {
	cfg := config.DefaultConfig()
	cfg.Channels = []config.ChannelConfig{
		{ID: "34020000001320000101", Name: "前门", Source: "a.dump"},
		{ID: "34020000001320000102", Name: "后门", Source: "b.dump"},
	}
	return cfg
}

// TestResolveChannelConfigAndChangedSources 验证通道路由与视频源变更检测
func TestResolveChannelConfigAndChangedSources(t *testing.T) {
	cfg := testChannelConfig()

	ch, idx := resolveChannelConfig(cfg, "34020000001320000102")
	if ch.ID != "34020000001320000102" || idx != 1 {
		t.Fatalf("精确通道匹配错误: %+v idx=%d", ch, idx)
	}

	// 未知通道回退到默认（Source 为空）
	unknown, idx := resolveChannelConfig(cfg, "34020000001320009999")
	if unknown.Source != "" || idx != -1 {
		t.Fatalf("未知通道应回退默认视频源: %+v idx=%d", unknown, idx)
	}

	// 单通道时旧平台按设备编码点播也回退到唯一通道
	single := *cfg
	single.Channels = []config.ChannelConfig{{ID: "34020000001320000101", Name: "通道1", Source: "a.dump"}}
	ch, idx = resolveChannelConfig(&single, "34020000001320000001")
	if ch.ID != "34020000001320000101" || idx != 0 {
		t.Fatalf("单通道应回退到唯一通道: %+v idx=%d", ch, idx)
	}

	oldChannels := []config.ChannelConfig{
		{ID: "a", Name: "A", Source: "1.dump"},
		{ID: "b", Name: "B", Source: "2.dump"},
		{ID: "c", Name: "C", Source: ""},
	}
	newChannels := []config.ChannelConfig{
		{ID: "a", Name: "A", Source: "1.dump"}, // 未变
		{ID: "b", Name: "B", Source: "3.dump"}, // 视频源变化
		{ID: "d", Name: "D", Source: ""},       // c 被删除
	}
	changed := changedChannelSources(oldChannels, newChannels)
	if len(changed) != 2 || changed[0] != "b" || changed[1] != "c" {
		t.Fatalf("变更通道检测错误: %v", changed)
	}
}

func writeTestDump(t *testing.T, path string) {
	t.Helper()
	payload := []byte{0x00, 0x00, 0x01, 0xBA, 0x44, 0x00, 0x04, 0x00, 0x00, 0x00, 0x00}
	rtp := make([]byte, 12+len(payload))
	rtp[0] = 0x80      // RTP v2
	rtp[1] = 0x80 | 96 // marker + PT
	rtp[2], rtp[3] = 0x00, 0x01
	rtp[4], rtp[5], rtp[6], rtp[7] = 0x00, 0x01, 0x5F, 0x90 // timestamp 90000
	rtp[8], rtp[9], rtp[10], rtp[11] = 0x11, 0x22, 0x33, 0x44
	copy(rtp[12:], payload)
	err := rtpdump.CreateRTPDump(path, []rtpdump.RTPPacketRecord{{
		PacketUsec: 0,
		Data:       rtp,
	}})
	if err != nil {
		t.Fatalf("创建测试rtpdump失败: %v", err)
	}
}

// TestCameraMultiChannelDistinctSources 验证多通道 INVITE 会分别使用各自配置的视频源并分配独立端口
func TestCameraMultiChannelDistinctSources(t *testing.T) {
	dir := t.TempDir()
	writeTestDump(t, filepath.Join(dir, "a.dump"))
	writeTestDump(t, filepath.Join(dir, "b.dump"))

	logger := log.New(io.Discard, "", 0)
	filesCfg := config.DefaultConfig().Files
	filesCfg.UploadDir = dir
	filesCfg.AllowedExtensions = []string{".dump", ".rtp"}
	fm, err := file.New(filesCfg, logger)
	if err != nil {
		t.Fatalf("初始化文件管理器失败: %v", err)
	}

	// 预留两个接收端 UDP 端口与两个相邻本地发送端口
	recvA, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("创建接收端失败: %v", err)
	}
	defer recvA.Close()
	recvB, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
	if err != nil {
		t.Fatalf("创建接收端失败: %v", err)
	}
	defer recvB.Close()

	basePort := 0
	for attempt := 0; attempt < 20; attempt++ {
		probe, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: 0})
		if err != nil {
			continue
		}
		port := probe.LocalAddr().(*net.UDPAddr).Port
		probe.Close()
		probe2, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.ParseIP("127.0.0.1"), Port: port + 1})
		if err != nil {
			continue
		}
		probe2.Close()
		basePort = port
		break
	}
	if basePort == 0 {
		t.Fatal("未能找到可用的相邻端口")
	}

	cfg := testChannelConfig()
	cfg.Files = filesCfg
	cfg.RTP.LocalPort = basePort
	sim := &CameraSimulator{
		config:      cfg,
		fileManager: fm,
		logger:      logger,
		streams:     make(map[string]*channelStream),
	}
	defer sim.stopAllStreams()

	addrA := recvA.LocalAddr().(*net.UDPAddr)
	addrB := recvB.LocalAddr().(*net.UDPAddr)
	if err := sim.onSIPInvite("call-a@platform", cfg.Channels[0].ID, "127.0.0.1", addrA.Port, 101); err != nil {
		t.Fatalf("通道A启动推流失败: %v", err)
	}
	if err := sim.onSIPInvite("call-b@platform", cfg.Channels[1].ID, "127.0.0.1", addrB.Port, 102); err != nil {
		t.Fatalf("通道B启动推流失败: %v", err)
	}

	sim.mu.RLock()
	entryA := sim.streams["call-a@platform"]
	entryB := sim.streams["call-b@platform"]
	sim.mu.RUnlock()
	if entryA == nil || entryB == nil {
		t.Fatal("两个通道的推流会话应同时存在")
	}
	if filepath.Base(entryA.sourceFile) != "a.dump" || filepath.Base(entryB.sourceFile) != "b.dump" {
		t.Fatalf("通道视频源映射错误: A=%s B=%s", entryA.sourceFile, entryB.sourceFile)
	}
	if entryA.localPort == entryB.localPort {
		t.Fatalf("不同通道应使用不同本地RTP端口: %d", entryA.localPort)
	}
	if sim.ActiveSessionCountForTest() != 2 {
		t.Fatalf("应存在 2 路活跃流，实际: %d", sim.ActiveSessionCountForTest())
	}
	agg, ok := sim.GetRTPStatistics().(AggregatedRTPStatistics)
	if !ok || agg.StreamCount != 2 || len(agg.Channels) != 2 {
		t.Fatalf("聚合统计应包含 2 个通道详情: %+v", sim.GetRTPStatistics())
	}
	if agg.Channels[0].ChannelID != cfg.Channels[0].ID || agg.Channels[0].ChannelName != cfg.Channels[0].Name ||
		filepath.Base(agg.Channels[0].SourceFile) != "a.dump" || agg.Channels[0].LocalPort != entryA.localPort {
		t.Fatalf("通道A统计元数据错误: %+v", agg.Channels[0])
	}
	if agg.Channels[1].ChannelID != cfg.Channels[1].ID || agg.Channels[1].ChannelName != cfg.Channels[1].Name ||
		filepath.Base(agg.Channels[1].SourceFile) != "b.dump" || agg.Channels[1].LocalPort != entryB.localPort {
		t.Fatalf("通道B统计元数据错误: %+v", agg.Channels[1])
	}
	// 嵌入的 rtp.Statistics 字段应平铺到 JSON 顶层，供前端表格读取
	raw, err := json.Marshal(agg.Channels[0])
	if err != nil {
		t.Fatalf("序列化通道统计失败: %v", err)
	}
	var obj map[string]interface{}
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("反序列化通道统计失败: %v", err)
	}
	for _, key := range []string{"channel_id", "channel_name", "source_file", "loop_count", "packets_per_loop", "send_rate", "total_packets_sent"} {
		if _, ok := obj[key]; !ok {
			t.Fatalf("通道统计 JSON 缺少字段 %s: %s", key, string(raw))
		}
	}

	if err := sim.stopStreamByCallID("call-a@platform", "测试结束"); err != nil {
		t.Fatalf("停止通道A失败: %v", err)
	}
	if !sim.hasActiveChannel(cfg.Channels[1].ID) || sim.hasActiveChannel(cfg.Channels[0].ID) {
		t.Fatal("停止通道A后应只保留通道B")
	}
	// 等待片刻确保发送循环已正常退出
	time.Sleep(20 * time.Millisecond)
}

// TestFileListShowsMultipleChannelUsage 验证同一文件被多个通道使用时，文件列表返回全部通道并区分推流中/已配置
func TestFileListShowsMultipleChannelUsage(t *testing.T) {
	dir := t.TempDir()
	writeTestDump(t, filepath.Join(dir, "a.dump"))

	logger := log.New(io.Discard, "", 0)
	filesCfg := config.DefaultConfig().Files
	filesCfg.UploadDir = dir
	filesCfg.AllowedExtensions = []string{".dump", ".rtp"}
	fm, err := file.New(filesCfg, logger)
	if err != nil {
		t.Fatalf("初始化文件管理器失败: %v", err)
	}

	cfg := testChannelConfig()
	cfg.Channels = []config.ChannelConfig{
		{ID: "34020000001320000101", Name: "前门", Source: "a.dump"},
		{ID: "34020000001320000102", Name: "后门", Source: "a.dump"},
	}
	cfg.Files = filesCfg
	resolvedPath, err := fm.ResolveSource("a.dump")
	if err != nil {
		t.Fatalf("解析视频源失败: %v", err)
	}
	sim := &CameraSimulator{
		config:      cfg,
		fileManager: fm,
		logger:      logger,
		streams: map[string]*channelStream{
			"call-a": {channelID: cfg.Channels[0].ID, sourceFile: resolvedPath},
		},
	}
	adapter := &FileManagerAdapter{manager: fm, simulator: sim}

	rawList := adapter.GetFileList()
	items, ok := rawList.([]FileListItem)
	if !ok || len(items) != 1 {
		t.Fatalf("文件列表类型或数量错误: %#v", rawList)
	}
	usages := items[0].UsedByChannels
	if len(usages) != 2 {
		t.Fatalf("应显示 2 个使用通道，实际: %+v", usages)
	}
	if usages[0].ChannelID != cfg.Channels[0].ID || usages[0].ChannelName != "前门" || !usages[0].Active {
		t.Fatalf("正在推流的通道应排在最前且 active=true: %+v", usages[0])
	}
	if usages[1].ChannelID != cfg.Channels[1].ID || usages[1].ChannelName != "后门" || usages[1].Active {
		t.Fatalf("已配置未推流的通道应显示 active=false: %+v", usages[1])
	}

	raw, err := json.Marshal(items[0])
	if err != nil {
		t.Fatalf("序列化文件列表项失败: %v", err)
	}
	var obj map[string]interface{}
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatalf("反序列化文件列表项失败: %v", err)
	}
	if _, ok := obj["used_by_channels"]; !ok {
		t.Fatalf("文件列表 JSON 缺少 used_by_channels: %s", string(raw))
	}
	if _, ok := obj["name"]; !ok {
		t.Fatalf("文件列表 JSON 缺少文件基础字段 name: %s", string(raw))
	}
}

// ActiveSessionCountForTest 测试辅助：统计活跃流数量
func (c *CameraSimulator) ActiveSessionCountForTest() int {
	return c.activeStreamCount()
}
