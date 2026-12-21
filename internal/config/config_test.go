package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestConfigManager_Load(t *testing.T) {
	// 创建临时配置文件
	tmpDir := t.TempDir()
	configFile := filepath.Join(tmpDir, "test_config.yaml")

	configContent := `
server:
  web_port: 8080
  log_level: "info"
  data_dir: "./data"

sip:
  device_id: "34020000001320000001"
  platform_id: "34020000002000000001"
  server_ip: "192.168.1.10"
  server_port: 5060
  domain: "3402000000"
  username: "admin"
  password: "123456"
  expires: 3600
  heartbeat_interval: 60
  channel_id: "34020000001320000001"
  transport: "UDP"

device:
  name: "模拟摄像头01"
  manufacturer: "GoSimulator"
  model: "GS-CAM-001"
  civil_code: "340200"
  address: "测试机房A区"
  owner: "测试部门"
  parental: 0
  safety_way: 0
  register_way: 1
  secrecy: 0

rtp:
  local_port: 6000
  payload_type: 96
  ssrc: 0x12345678
  max_packet_size: 1400

files:
  upload_dir: "./uploads"
  max_file_size: "unlimited"
  allowed_extensions: [".dump", ".rtp"]
`

	if err := os.WriteFile(configFile, []byte(configContent), 0644); err != nil {
		t.Fatalf("创建测试配置文件失败: %v", err)
	}

	// 测试加载配置
	manager, err := New(configFile)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}

	config := manager.GetConfig()

	// 验证配置
	if config.Server.WebPort != 8080 {
		t.Errorf("期望WebPort为8080，实际为%d", config.Server.WebPort)
	}

	if config.SIP.DeviceID != "34020000001320000001" {
		t.Errorf("期望DeviceID为34020000001320000001，实际为%s", config.SIP.DeviceID)
	}

	if config.Device.Name != "模拟摄像头01" {
		t.Errorf("期望设备名称为'模拟摄像头01'，实际为%s", config.Device.Name)
	}
}

func TestConfigValidation(t *testing.T) {
	tests := []struct {
		name          string
		config        *Config
		expectError   bool
		errorContains string
	}{
		{
			name:        "有效配置",
			config:      DefaultConfig(),
			expectError: false,
		},
		{
			name: "无效端口号",
			config: func() *Config {
				cfg := DefaultConfig()
				cfg.Server.WebPort = 0
				return cfg
			}(),
			expectError:   true,
			errorContains: "Web端口号无效",
		},
		{
			name: "设备ID为空",
			config: func() *Config {
				cfg := DefaultConfig()
				cfg.SIP.DeviceID = ""
				return cfg
			}(),
			expectError:   true,
			errorContains: "设备ID不能为空",
		},
		{
			name: "设备ID长度错误",
			config: func() *Config {
				cfg := DefaultConfig()
				cfg.SIP.DeviceID = "123456789" // 长度不足20
				return cfg
			}(),
			expectError:   true,
			errorContains: "设备ID长度必须为20位",
		},
		{
			name: "SIP服务器IP为空",
			config: func() *Config {
				cfg := DefaultConfig()
				cfg.SIP.ServerIP = ""
				return cfg
			}(),
			expectError:   true,
			errorContains: "SIP服务器IP不能为空",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmpDir := t.TempDir()
			_ = filepath.Join(tmpDir, "test_config.yaml")

			manager := &Manager{
				// config:     tt.config,
				// configPath: configFile,
			}

			err := manager.validateConfig(tt.config)

			if tt.expectError {
				if err == nil {
					t.Errorf("期望出现错误，但没有错误")
				} else if tt.errorContains != "" && !containsString(err.Error(), tt.errorContains) {
					t.Errorf("期望错误包含'%s'，实际错误: %s", tt.errorContains, err.Error())
				}
			} else {
				if err != nil {
					t.Errorf("不期望出现错误，但出现了错误: %v", err)
				}
			}
		})
	}
}

func TestConfigComparison(t *testing.T) {
	// 测试SIP配置比较
	sip1 := SIPConfig{
		DeviceID:   "34020000001320000001",
		ServerIP:   "192.168.1.10",
		ServerPort: 5060,
		Domain:     "3402000000",
	}

	sip2 := sip1 // 相同配置
	sip3 := sip1
	sip3.ServerIP = "192.168.1.11" // 不同配置

	if !sip1.Equals(sip2) {
		t.Error("相同的SIP配置应该被认为相等")
	}

	if sip1.Equals(sip3) {
		t.Error("不同的SIP配置不应该被认为相等")
	}

	// 测试设备配置比较
	device1 := DeviceConfig{
		Name:         "摄像头1",
		Manufacturer: "厂商A",
		Model:        "型号A",
	}

	device2 := device1
	device3 := device1
	device3.Name = "摄像头2"

	if !device1.Equals(device2) {
		t.Error("相同的设备配置应该被认为相等")
	}

	if device1.Equals(device3) {
		t.Error("不同的设备配置不应该被认为相等")
	}
}

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()

	// 验证默认配置的有效性
	manager := &Manager{}
	if err := manager.validateConfig(cfg); err != nil {
		t.Errorf("默认配置应该是有效的，但出现错误: %v", err)
	}

	// 验证默认值
	if cfg.Server.WebPort != 8080 {
		t.Errorf("期望默认WebPort为8080，实际为%d", cfg.Server.WebPort)
	}

	if cfg.SIP.DeviceID != "34020000001320000001" {
		t.Errorf("期望默认DeviceID为34020000001320000001，实际为%s", cfg.SIP.DeviceID)
	}

	if len(cfg.Files.AllowedExtensions) == 0 {
		t.Error("默认配置应该包含允许的文件扩展名")
	}

	if cfg.Server.LogMaxSizeMB != DefaultLogMaxSizeMB {
		t.Errorf("期望默认LogMaxSizeMB为%d，实际为%d", DefaultLogMaxSizeMB, cfg.Server.LogMaxSizeMB)
	}
	if cfg.Server.LogMaxAgeDays != DefaultLogMaxAgeDays {
		t.Errorf("期望默认LogMaxAgeDays为%d，实际为%d", DefaultLogMaxAgeDays, cfg.Server.LogMaxAgeDays)
	}
}

func TestNormalizeLogRotationDefaults(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Server.LogMaxSizeMB = 0
	cfg.Server.LogMaxAgeDays = 0
	normalizeConfig(cfg)
	if cfg.Server.LogMaxSizeMB != DefaultLogMaxSizeMB {
		t.Errorf("日志大小上限为0时应回退默认值%d，实际为%d", DefaultLogMaxSizeMB, cfg.Server.LogMaxSizeMB)
	}
	if cfg.Server.LogMaxAgeDays != DefaultLogMaxAgeDays {
		t.Errorf("日志保留天数为0时应回退默认值%d，实际为%d", DefaultLogMaxAgeDays, cfg.Server.LogMaxAgeDays)
	}

	cfg.Server.LogMaxSizeMB = 25
	cfg.Server.LogMaxAgeDays = 14
	normalizeConfig(cfg)
	if cfg.Server.LogMaxSizeMB != 25 || cfg.Server.LogMaxAgeDays != 14 {
		t.Errorf("显式配置的日志轮转参数不应被覆盖: %d/%d", cfg.Server.LogMaxSizeMB, cfg.Server.LogMaxAgeDays)
	}
}

// TestSDPMediaConfig_Validate 验证 SDP f= 参数的取值范围校验
func TestSDPMediaConfig_Validate(t *testing.T) {
	tests := []struct {
		name    string
		cfg     SDPMediaConfig
		wantErr bool
	}{
		{"全部留空表示不下发", SDPMediaConfig{}, false},
		{"标准视频参数", SDPMediaConfig{VideoCodec: 2, Resolution: "6", FrameRate: 25, BitrateType: 2, BitrateSize: 4096}, false},
		{"分辨率用 WxH", SDPMediaConfig{VideoCodec: 5, Resolution: "2688x1520"}, false},
		{"音频参数", SDPMediaConfig{AudioCodec: 1, AudioBitrate: 8, AudioSampleRate: 1}, false},
		{"视频编码格式越界", SDPMediaConfig{VideoCodec: 6}, true},
		{"分辨率非法", SDPMediaConfig{VideoCodec: 2, Resolution: "1080P"}, true},
		{"帧率越界", SDPMediaConfig{VideoCodec: 2, FrameRate: 100}, true},
		{"码率类型越界", SDPMediaConfig{VideoCodec: 2, BitrateType: 3}, true},
		{"码率大小越界", SDPMediaConfig{VideoCodec: 2, BitrateSize: 100001}, true},
		{"音频编码格式越界", SDPMediaConfig{AudioCodec: 7}, true},
		{"采样率档位越界", SDPMediaConfig{AudioCodec: 1, AudioSampleRate: 18}, true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.cfg.Validate(); (err != nil) != tt.wantErr {
				t.Errorf("Validate() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// TestConfigManager_LoadSDP 验证 sdp 配置段能正确加载
func TestConfigManager_LoadSDP(t *testing.T) {
	tmpDir := t.TempDir()
	configFile := filepath.Join(tmpDir, "sdp_config.yaml")

	configContent := `
server:
  web_port: 8081
  data_dir: "./data"
sip:
  device_id: "34020000001320000001"
  platform_id: "34020000002000000001"
  server_ip: "127.0.0.1"
  server_port: 5060
  domain: "3402000000"
  heartbeat_interval: 60
device:
  name: "模拟摄像头"
  manufacturer: "GoSimulator"
  model: "GS-CAM-001"
  civil_code: "340200"
rtp:
  local_port: 6000
  payload_type: 96
  max_packet_size: 1400
sdp:
  video_codec: 2
  resolution: "6"
  frame_rate: 25
  bitrate_type: 2
  bitrate_size: 4096
  audio_codec: 0
files:
  upload_dir: "./uploads"
  allowed_extensions:
    - .dump
`
	if err := os.WriteFile(configFile, []byte(configContent), 0644); err != nil {
		t.Fatalf("写入临时配置失败: %v", err)
	}

	manager, err := New(configFile)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}

	cfg := manager.GetConfig().SDP
	if cfg.VideoCodec != 2 || cfg.Resolution != "6" || cfg.FrameRate != 25 || cfg.BitrateType != 2 || cfg.BitrateSize != 4096 {
		t.Errorf("sdp 配置加载不正确: %+v", cfg)
	}
}

// containsString 检查字符串是否包含子字符串
func containsString(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr ||
		(len(s) > len(substr) && (s[:len(substr)] == substr ||
			s[len(s)-len(substr):] == substr ||
			containsSubstring(s, substr))))
}

func containsSubstring(s, substr string) bool {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return true
		}
	}
	return false
}
