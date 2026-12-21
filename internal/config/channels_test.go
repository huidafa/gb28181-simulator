package config

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTestConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatalf("写入配置失败: %v", err)
	}
	return path
}

const baseYAML = `
server:
  web_port: 8081
  log_level: info
  data_dir: ./data
sip:
  device_id: "34020000001320000001"
  platform_id: "34020000002000000001"
  server_ip: 127.0.0.1
  server_port: 5060
  domain: "3402000000"
  username: admin
  password: "123456"
  expires: 3600
  heartbeat_interval: 60
  channel_id: "34020000001320000011"
  transport: UDP
device:
  name: 模拟摄像头
  manufacturer: GoSimulator
  model: GS-CAM-001
  civil_code: "3402000000"
  address: 测试
  owner: 测试
rtp:
  local_port: 6000
  payload_type: 96
  max_packet_size: 1400
files:
  upload_dir: ./uploads
  max_file_size: unlimited
  allowed_extensions:
    - .dump
`

// TestConfigManager_LegacyChannelMigration 验证旧版只配置 channel_id 时自动迁移为单通道列表
func TestConfigManager_LegacyChannelMigration(t *testing.T) {
	manager, err := New(writeTestConfig(t, baseYAML))
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	cfg := manager.GetConfig()
	if len(cfg.Channels) != 1 {
		t.Fatalf("应自动生成 1 个通道，实际: %d", len(cfg.Channels))
	}
	if cfg.Channels[0].ID != "34020000001320000011" {
		t.Errorf("迁移通道ID错误: %+v", cfg.Channels[0])
	}
	if cfg.Channels[0].Name != "模拟摄像头" {
		t.Errorf("迁移通道名称应取设备名称: %+v", cfg.Channels[0])
	}
}

// TestConfigManager_MultipleChannels 验证多通道加载、校验与通道更新
func TestConfigManager_MultipleChannels(t *testing.T) {
	yaml := baseYAML + `
channels:
  - id: "34020000001320000011"
    name: 前门
    source: door1.dump
  - id: "34020000001320000012"
    name: 后门
    source: door2.dump
`
	manager, err := New(writeTestConfig(t, yaml))
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}
	cfg := manager.GetConfig()
	if len(cfg.Channels) != 2 {
		t.Fatalf("应加载 2 个通道，实际: %d", len(cfg.Channels))
	}
	if cfg.Channels[1].ID != "34020000001320000012" || cfg.Channels[1].Source != "door2.dump" {
		t.Errorf("第二个通道解析错误: %+v", cfg.Channels[1])
	}
	if cfg.SIP.ChannelID != cfg.Channels[0].ID {
		t.Errorf("SIP.ChannelID 应同步为首个通道: %s", cfg.SIP.ChannelID)
	}

	// 更新通道配置（含视频源切换）
	updated := []ChannelConfig{
		{ID: "34020000001320000011", Name: "前门", Source: "other.dump"},
		{ID: "34020000001320000013", Name: "车库", Source: "garage.dump"},
	}
	if err := manager.UpdateChannelsConfig(updated); err != nil {
		t.Fatalf("更新通道配置失败: %v", err)
	}
	got := manager.GetConfig().Channels
	if !ChannelsEqual(got, updated) {
		t.Errorf("通道配置更新未生效: %+v", got)
	}
	if manager.GetConfig().SIP.ChannelID != updated[0].ID {
		t.Errorf("更新后 SIP.ChannelID 应同步首个通道")
	}
}

// TestConfigManager_DuplicateChannelID 验证重复通道 ID 校验失败
func TestConfigManager_DuplicateChannelID(t *testing.T) {
	yaml := baseYAML + `
channels:
  - id: "34020000001320000011"
    name: 通道1
  - id: "34020000001320000011"
    name: 通道2
`
	if _, err := New(writeTestConfig(t, yaml)); err == nil {
		t.Fatal("重复通道ID应校验失败")
	}
}
