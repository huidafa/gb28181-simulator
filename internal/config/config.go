package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// Config 系统配置结构
type Config struct {
	Server   ServerConfig    `yaml:"server" json:"server"`
	SIP      SIPConfig       `yaml:"sip" json:"sip"`
	Device   DeviceConfig    `yaml:"device" json:"device"`
	Channels []ChannelConfig `yaml:"channels" json:"channels"`
	RTP      RTPConfig       `yaml:"rtp" json:"rtp"`
	SDP      SDPMediaConfig  `yaml:"sdp" json:"sdp"`
	Files    FilesConfig     `yaml:"files" json:"files"`
}

// ChannelConfig 通道配置：一个设备可包含多个通道，每个通道可指定不同视频源
type ChannelConfig struct {
	ID     string `yaml:"id" json:"id"`         // 通道编码（20 位国标编码）
	Name   string `yaml:"name" json:"name"`     // 通道名称
	Source string `yaml:"source" json:"source"` // 视频源（rtpdump 文件名/文件ID/路径，留空使用默认当前文件）
}

// ServerConfig Web服务器配置
type ServerConfig struct {
	WebPort       int    `yaml:"web_port" json:"web_port"`
	LogLevel      string `yaml:"log_level" json:"log_level"`
	LogMaxSizeMB  int    `yaml:"log_max_size_mb" json:"log_max_size_mb"`   // 后台日志单文件大小上限（MB），<=0 使用默认值
	LogMaxAgeDays int    `yaml:"log_max_age_days" json:"log_max_age_days"` // 轮转日志保留天数，<=0 使用默认值
	DataDir       string `yaml:"data_dir" json:"data_dir"`
	BindAddr      string `yaml:"bind_addr" json:"bind_addr"` // 添加绑定地址配置
}

const (
	// DefaultLogMaxSizeMB 默认单个日志文件大小上限（MB）
	DefaultLogMaxSizeMB = 10
	// DefaultLogMaxAgeDays 默认轮转日志保留天数
	DefaultLogMaxAgeDays = 7
)

// SIPConfig SIP协议配置
type SIPConfig struct {
	DeviceID          string `yaml:"device_id" json:"device_id"`
	PlatformID        string `yaml:"platform_id" json:"platform_id"` // GB28181平台ID
	ServerIP          string `yaml:"server_ip" json:"server_ip"`
	ServerPort        int    `yaml:"server_port" json:"server_port"`
	Domain            string `yaml:"domain" json:"domain"`
	Username          string `yaml:"username" json:"username"`
	Password          string `yaml:"password" json:"password"`
	Expires           int    `yaml:"expires" json:"expires"`
	HeartbeatInterval int    `yaml:"heartbeat_interval" json:"heartbeat_interval"`
	ChannelID         string `yaml:"channel_id" json:"channel_id"` // 通道ID
	Transport         string `yaml:"transport" json:"transport"`   // 传输协议(UDP/TCP)
}

// DeviceConfig 设备信息配置
type DeviceConfig struct {
	Name         string `yaml:"name" json:"name"`
	Manufacturer string `yaml:"manufacturer" json:"manufacturer"`
	Model        string `yaml:"model" json:"model"`
	CivilCode    string `yaml:"civil_code" json:"civil_code"`
	Address      string `yaml:"address" json:"address"`
	Owner        string `yaml:"owner" json:"owner"`
	Parental     int    `yaml:"parental" json:"parental"`
	SafetyWay    int    `yaml:"safety_way" json:"safety_way"`
	RegisterWay  int    `yaml:"register_way" json:"register_way"`
	Secrecy      int    `yaml:"secrecy" json:"secrecy"`
}

// RTPConfig RTP传输配置
type RTPConfig struct {
	LocalPort     int    `yaml:"local_port" json:"local_port"`
	PayloadType   int    `yaml:"payload_type" json:"payload_type"`
	SSRC          uint32 `yaml:"ssrc" json:"ssrc"` // 缺省 SSRC（十进制），0 表示按标准自动生成；会话中优先使用 INVITE 下发的 y=
	MaxPacketSize int    `yaml:"max_packet_size" json:"max_packet_size"`
}

// FilesConfig 文件管理配置
type FilesConfig struct {
	UploadDir         string   `yaml:"upload_dir" json:"upload_dir"`
	MaxFileSize       string   `yaml:"max_file_size" json:"max_file_size"`
	AllowedExtensions []string `yaml:"allowed_extensions" json:"allowed_extensions"`
}

// SDPMediaConfig SDP 的 f= 媒体描述参数（GB/T 28181-2016 附录 G）
// 各字段为 0 或空表示该参数留空；VideoCodec 与 AudioCodec 均为 0 时不输出 f= 行（f= 为可选字段）
type SDPMediaConfig struct {
	VideoCodec      int    `yaml:"video_codec" json:"video_codec"`             // 视频编码格式：1 MPEG-4/2 H.264/3 SVAC/4 3GP/5 H.265
	Resolution      string `yaml:"resolution" json:"resolution"`               // 分辨率：1 QCIF/2 CIF/3 4CIF/4 D1/5 720P/6 1080P，其余填 WxH
	FrameRate       int    `yaml:"frame_rate" json:"frame_rate"`               // 帧率：0~99
	BitrateType     int    `yaml:"bitrate_type" json:"bitrate_type"`           // 码率类型：1 固定码率(CBR)/2 可变码率(VBR)
	BitrateSize     int    `yaml:"bitrate_size" json:"bitrate_size"`           // 视频码率（kb/s）：0~100000
	AudioCodec      int    `yaml:"audio_codec" json:"audio_codec"`             // 音频编码格式：0 无音频/1 G.711/2 G.723.1/3 G.729/4 G.722.1/5 SVAC/6 AAC
	AudioBitrate    int    `yaml:"audio_bitrate" json:"audio_bitrate"`         // 音频码率档位：1~30
	AudioSampleRate int    `yaml:"audio_sample_rate" json:"audio_sample_rate"` // 采样率档位：1~17
}

// Manager 配置管理器
type Manager struct {
	config     *Config
	configPath string
}

// New 创建新的配置管理器
func New(configPath string) (*Manager, error) {
	manager := &Manager{
		configPath: configPath,
	}

	if err := manager.Load(); err != nil {
		return nil, fmt.Errorf("加载配置失败: %v", err)
	}

	return manager, nil
}

// Load 从文件加载配置
func (m *Manager) Load() error {
	data, err := os.ReadFile(m.configPath)
	if err != nil {
		return fmt.Errorf("读取配置文件失败: %v", err)
	}

	config := &Config{}
	if err := yaml.Unmarshal(data, config); err != nil {
		return fmt.Errorf("解析配置文件失败: %v", err)
	}

	// 验证配置
	normalizeConfig(config)
	if err := m.validateConfig(config); err != nil {
		return fmt.Errorf("配置验证失败: %v", err)
	}

	m.config = config
	return nil
}

// Save 保存配置到文件
func (m *Manager) Save() error {
	data, err := yaml.Marshal(m.config)
	if err != nil {
		return fmt.Errorf("序列化配置失败: %v", err)
	}

	if err := os.WriteFile(m.configPath, data, 0644); err != nil {
		return fmt.Errorf("写入配置文件失败: %v", err)
	}

	return nil
}

// GetConfig 获取当前配置
func (m *Manager) GetConfig() *Config {
	return m.config
}

// UpdateConfig 更新配置
func (m *Manager) UpdateConfig(newConfig *Config) error {
	// 归一化并验证新配置
	normalizeConfig(newConfig)
	if err := m.validateConfig(newConfig); err != nil {
		return fmt.Errorf("新配置验证失败: %v", err)
	}

	// 备份当前配置
	oldConfig := m.config
	m.config = newConfig

	// 保存到文件
	if err := m.Save(); err != nil {
		m.config = oldConfig // 回滚
		return fmt.Errorf("保存配置失败: %v", err)
	}

	return nil
}

// UpdateSIPConfig 更新SIP配置
func (m *Manager) UpdateSIPConfig(sipConfig SIPConfig) error {
	newConfig := *m.config
	newConfig.SIP = sipConfig
	return m.UpdateConfig(&newConfig)
}

// UpdateDeviceConfig 更新设备配置
func (m *Manager) UpdateDeviceConfig(deviceConfig DeviceConfig) error {
	newConfig := *m.config
	newConfig.Device = deviceConfig
	return m.UpdateConfig(&newConfig)
}

// UpdateRTPConfig 更新RTP配置
func (m *Manager) UpdateRTPConfig(rtpConfig RTPConfig) error {
	newConfig := *m.config
	newConfig.RTP = rtpConfig
	return m.UpdateConfig(&newConfig)
}

// UpdateChannelsConfig 更新通道配置
func (m *Manager) UpdateChannelsConfig(channels []ChannelConfig) error {
	newConfig := *m.config
	newConfig.Channels = append([]ChannelConfig(nil), channels...)
	if len(newConfig.Channels) > 0 {
		newConfig.SIP.ChannelID = newConfig.Channels[0].ID
	}
	return m.UpdateConfig(&newConfig)
}

// normalizeConfig 补齐通道配置并同步旧的单通道字段（兼容旧版 config.yaml）
func normalizeConfig(cfg *Config) {
	if cfg.Server.LogMaxSizeMB <= 0 {
		cfg.Server.LogMaxSizeMB = DefaultLogMaxSizeMB
	}
	if cfg.Server.LogMaxAgeDays <= 0 {
		cfg.Server.LogMaxAgeDays = DefaultLogMaxAgeDays
	}
	if len(cfg.Channels) == 0 {
		channelID := strings.TrimSpace(cfg.SIP.ChannelID)
		if channelID == "" {
			channelID = strings.TrimSpace(cfg.SIP.DeviceID)
		}
		name := strings.TrimSpace(cfg.Device.Name)
		if name == "" {
			name = channelID
		}
		cfg.Channels = []ChannelConfig{{ID: channelID, Name: name}}
	} else {
		// 复制一份再修改，避免多个 Config 快照共享底层切片互相影响
		copied := make([]ChannelConfig, len(cfg.Channels))
		copy(copied, cfg.Channels)
		cfg.Channels = copied
	}
	for i := range cfg.Channels {
		cfg.Channels[i].ID = strings.TrimSpace(cfg.Channels[i].ID)
		cfg.Channels[i].Name = strings.TrimSpace(cfg.Channels[i].Name)
		cfg.Channels[i].Source = strings.TrimSpace(cfg.Channels[i].Source)
		if cfg.Channels[i].Name == "" {
			cfg.Channels[i].Name = fmt.Sprintf("%s通道%d", cfg.Device.Name, i+1)
		}
	}
	if len(cfg.Channels) > 0 {
		cfg.SIP.ChannelID = cfg.Channels[0].ID
	}
}

// ChannelsEqual 比较两个通道配置列表是否相同
func ChannelsEqual(a, b []ChannelConfig) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// validateConfig 验证配置的有效性
func (m *Manager) validateConfig(config *Config) error {
	// 验证服务器配置
	if config.Server.WebPort <= 0 || config.Server.WebPort > 65535 {
		return fmt.Errorf("Web端口号无效: %d", config.Server.WebPort)
	}

	// 如果BindAddr为空，设置默认值
	if config.Server.BindAddr == "" {
		config.Server.BindAddr = "0.0.0.0"
	}

	// 验证SIP配置
	if config.SIP.DeviceID == "" {
		return fmt.Errorf("设备ID不能为空")
	}
	if len(config.SIP.DeviceID) != 20 {
		return fmt.Errorf("设备ID长度必须为20位")
	}
	if config.SIP.PlatformID == "" {
		return fmt.Errorf("平台ID不能为空")
	}
	if len(config.SIP.PlatformID) < 10 {
		return fmt.Errorf("平台ID长度至少为10位")
	}
	if config.SIP.ServerIP == "" {
		return fmt.Errorf("SIP服务器IP不能为空")
	}
	if config.SIP.ServerPort <= 0 || config.SIP.ServerPort > 65535 {
		return fmt.Errorf("SIP服务器端口号无效: %d", config.SIP.ServerPort)
	}
	if config.SIP.Domain == "" {
		return fmt.Errorf("SIP域不能为空")
	}
	if config.SIP.HeartbeatInterval <= 0 {
		return fmt.Errorf("心跳间隔必须大于0")
	}

	// 验证通道配置
	if len(config.Channels) == 0 {
		return fmt.Errorf("至少需要配置一个通道")
	}
	seenChannels := make(map[string]bool, len(config.Channels))
	for i, ch := range config.Channels {
		if ch.ID == "" {
			return fmt.Errorf("通道%d ID不能为空", i+1)
		}
		if len(ch.ID) != 20 {
			return fmt.Errorf("通道%d ID长度必须为20位: %s", i+1, ch.ID)
		}
		if seenChannels[ch.ID] {
			return fmt.Errorf("通道ID重复: %s", ch.ID)
		}
		seenChannels[ch.ID] = true
		if ch.Name == "" {
			return fmt.Errorf("通道%d 名称不能为空", i+1)
		}
	}

	// 验证设备配置
	if config.Device.Name == "" {
		return fmt.Errorf("设备名称不能为空")
	}
	if config.Device.Manufacturer == "" {
		return fmt.Errorf("设备厂商不能为空")
	}
	if config.Device.Model == "" {
		return fmt.Errorf("设备型号不能为空")
	}
	if config.Device.CivilCode == "" {
		return fmt.Errorf("行政区域代码不能为空")
	}

	// 验证RTP配置
	if config.RTP.LocalPort <= 0 || config.RTP.LocalPort > 65535 {
		return fmt.Errorf("RTP本地端口号无效: %d", config.RTP.LocalPort)
	}
	if config.RTP.PayloadType < 0 || config.RTP.PayloadType > 127 {
		return fmt.Errorf("RTP载荷类型无效: %d", config.RTP.PayloadType)
	}
	if config.RTP.MaxPacketSize <= 0 {
		return fmt.Errorf("最大包大小必须大于0")
	}

	// 验证文件配置
	if config.Files.UploadDir == "" {
		return fmt.Errorf("上传目录不能为空")
	}
	if len(config.Files.AllowedExtensions) == 0 {
		return fmt.Errorf("允许的文件扩展名不能为空")
	}

	// 验证 SDP 媒体描述配置
	if err := config.SDP.Validate(); err != nil {
		return err
	}

	return nil
}

// 配置比较方法

// Equals 比较SIP配置是否相等
func (s SIPConfig) Equals(other SIPConfig) bool {
	return s.DeviceID == other.DeviceID &&
		s.PlatformID == other.PlatformID &&
		s.ServerIP == other.ServerIP &&
		s.ServerPort == other.ServerPort &&
		s.Domain == other.Domain &&
		s.Username == other.Username &&
		s.Password == other.Password &&
		s.Expires == other.Expires &&
		s.HeartbeatInterval == other.HeartbeatInterval &&
		s.ChannelID == other.ChannelID &&
		s.Transport == other.Transport
}

// Equals 比较设备配置是否相等
func (d DeviceConfig) Equals(other DeviceConfig) bool {
	return d.Name == other.Name &&
		d.Manufacturer == other.Manufacturer &&
		d.Model == other.Model &&
		d.CivilCode == other.CivilCode &&
		d.Address == other.Address &&
		d.Owner == other.Owner &&
		d.Parental == other.Parental &&
		d.SafetyWay == other.SafetyWay &&
		d.RegisterWay == other.RegisterWay &&
		d.Secrecy == other.Secrecy
}

// Equals 比较RTP配置是否相等
func (r RTPConfig) Equals(other RTPConfig) bool {
	return r.LocalPort == other.LocalPort &&
		r.PayloadType == other.PayloadType &&
		r.SSRC == other.SSRC &&
		r.MaxPacketSize == other.MaxPacketSize
}

// Equals 比较 SDP 媒体描述配置是否相等
func (s SDPMediaConfig) Equals(other SDPMediaConfig) bool {
	return s == other
}

// Validate 校验 f= 各参数是否在附录 G 规定的取值范围内（0 或空表示留空）
func (s SDPMediaConfig) Validate() error {
	if s.VideoCodec < 0 || s.VideoCodec > 5 {
		return fmt.Errorf("SDP 视频编码格式无效: %d（取值 1~5 或 0 留空）", s.VideoCodec)
	}
	if s.Resolution != "" && !isValidResolution(s.Resolution) {
		return fmt.Errorf("SDP 分辨率无效: %s（取值 1~6 或 WxH，如 2688x1520）", s.Resolution)
	}
	if s.FrameRate < 0 || s.FrameRate > 99 {
		return fmt.Errorf("SDP 帧率无效: %d（取值 0~99）", s.FrameRate)
	}
	if s.BitrateType < 0 || s.BitrateType > 2 {
		return fmt.Errorf("SDP 码率类型无效: %d（1 固定码率/2 可变码率）", s.BitrateType)
	}
	if s.BitrateSize < 0 || s.BitrateSize > 100000 {
		return fmt.Errorf("SDP 码率大小无效: %d（取值 0~100000，单位 kb/s）", s.BitrateSize)
	}
	if s.AudioCodec < 0 || s.AudioCodec > 6 {
		return fmt.Errorf("SDP 音频编码格式无效: %d（取值 0~6）", s.AudioCodec)
	}
	if s.AudioBitrate < 0 || s.AudioBitrate > 30 {
		return fmt.Errorf("SDP 音频码率档位无效: %d（取值 0~30）", s.AudioBitrate)
	}
	if s.AudioSampleRate < 0 || s.AudioSampleRate > 17 {
		return fmt.Errorf("SDP 采样率档位无效: %d（取值 0~17）", s.AudioSampleRate)
	}
	return nil
}

// isValidResolution 校验分辨率：1~6 的数字代码，或 WxH 形式的实际像素尺寸
func isValidResolution(value string) bool {
	if len(value) == 1 && value[0] >= '1' && value[0] <= '6' {
		return true
	}

	parts := strings.Split(strings.ToLower(value), "x")
	if len(parts) != 2 {
		return false
	}
	for _, part := range parts {
		size, err := strconv.Atoi(part)
		if err != nil || size <= 0 || size > 99999 {
			return false
		}
	}
	return true
}

// Equals 比较文件配置是否相等
func (f FilesConfig) Equals(other FilesConfig) bool {
	if f.UploadDir != other.UploadDir || f.MaxFileSize != other.MaxFileSize {
		return false
	}

	if len(f.AllowedExtensions) != len(other.AllowedExtensions) {
		return false
	}

	for i, ext := range f.AllowedExtensions {
		if ext != other.AllowedExtensions[i] {
			return false
		}
	}

	return true
}

// DefaultConfig 返回默认配置
func DefaultConfig() *Config {
	return &Config{
		Server: ServerConfig{
			WebPort:       8080,
			LogLevel:      "info",
			LogMaxSizeMB:  DefaultLogMaxSizeMB,
			LogMaxAgeDays: DefaultLogMaxAgeDays,
			DataDir:       "./data",
			BindAddr:      "0.0.0.0", // 默认绑定到所有网络接口
		},
		SIP: SIPConfig{
			DeviceID:          "34020000001320000001",
			PlatformID:        "34020000002000000001", // GB28181平台ID
			ServerIP:          "192.168.1.10",
			ServerPort:        5060,
			Domain:            "3402000000",
			Username:          "admin",
			Password:          "123456",
			Expires:           3600,
			HeartbeatInterval: 60,
			ChannelID:         "34020000001320000001", // 默认与设备ID相同，兼容旧配置
			Transport:         "UDP",
		},
		Channels: []ChannelConfig{
			{ID: "34020000001320000001", Name: "模拟摄像头01"},
		},
		Device: DeviceConfig{
			Name:         "模拟摄像头01",
			Manufacturer: "GoSimulator",
			Model:        "GS-CAM-001",
			CivilCode:    "340200",
			Address:      "测试机房A区",
			Owner:        "测试部门",
			Parental:     0,
			SafetyWay:    0,
			RegisterWay:  1,
			Secrecy:      0,
		},
		RTP: RTPConfig{
			LocalPort:     6000,
			PayloadType:   96,
			SSRC:          0, // 0 表示按标准自动生成
			MaxPacketSize: 1400,
		},
		SDP: SDPMediaConfig{
			// 全部留零：不下发 f= 行（f= 为可选字段）；对接平台需要时按附录 G 填写
		},
		Files: FilesConfig{
			UploadDir:         "./uploads",
			MaxFileSize:       "unlimited", // 不限制文件大小，只要符合rtpplay标准
			AllowedExtensions: []string{".dump", ".rtp"},
		},
	}
}
