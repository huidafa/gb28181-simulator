# GB28181 模拟摄像头

基于 Go 语言的 GB28181-2016 国标协议模拟摄像头系统。用于在没有真实摄像头的情况下，模拟 IPC（网络摄像机）向 GB28181 视频平台注册、推流，支持 SIP 信令交互与 RTP 视频流发送。

## 功能特性

- **SIP 信令**：支持 REGISTER、KEEPALIVE（心跳）、CATALOG（目录查询）、INVITE/BYE（点播/停止点播）等标准 GB28181 信令
- **多通道**：一个设备可配置多个 GB28181 通道，每个通道可单独指定不同 rtpdump 视频源，支持多通道并发点播
- **RTP 推流**：支持从 `.dump` / `.rtp` 文件读取数据并通过 RTP 发送视频流
- **Web 管理界面**：提供浏览器可视化管理页面，支持配置修改、文件上传、状态监控
- **多平台支持**：可编译为 Windows (x86_64)、Linux (x86_64 / aarch64) 可执行文件
- **文件缩略图**：文件管理列表通过纯 Go 关键帧解码生成首个关键帧 JPEG 缩略图（`pkg/keyframe2img` + `pkg/thumbnail`，无需 cgo/ffmpeg）
- **热更新配置**：支持运行时通过 Web 界面修改配置并即时生效

## 项目结构

```
├── cmd/                  # 程序入口
│   └── main.go           # 程序入口（前台/后台运行、进程管理）
├── config/               # 配置文件
│   └── config.yaml
├── internal/
│   ├── camera/           # 摄像头模拟器核心逻辑
│   ├── config/           # 配置加载与管理
│   ├── file/             # 文件管理（上传、元数据）
│   ├── logger/           # 日志模块
│   ├── rtp/              # RTP 发送器
│   ├── sip/              # SIP 信令代理
│   └── web/              # Web 管理服务器
├── pkg/
│   ├── rtpdump/          # RTP dump 文件解析、归一化与关键帧对齐
│   ├── thumbnail/        # 关键帧提取与 JPEG 缩略图生成
│   └── keyframe2img/     # 纯 Go H.264/H.265 关键帧解码（含第三方声明）
├── web/                  # Web 前端资源
│   ├── static/           # 静态资源（CSS/JS）
│   └── templates/        # HTML 模板
├── data/                 # 运行时数据目录
├── uploads/              # 文件上传目录（运行时文件不入库）
└── logs/                 # 日志目录（运行时生成，不入库）
```

## 快速开始

### 环境要求

- Go 1.24+（源码编译）

### 编译运行

```bash
# 编译
go build -o gb28181-simulator ./cmd

# 前台运行（使用默认配置）
./gb28181-simulator run

# 指定配置文件
./gb28181-simulator run -config config/config.yaml

# 查看版本
./gb28181-simulator -version
```

### 启动方式（参考 Caddy）

命令行支持前台/后台启动与重启管理：

```bash
# 前台运行（输出日志到当前终端）
gb28181-simulator run -config config/config.yaml

# 后台运行（detach，日志写入 logs/gb28181-simulator.log，按天/按大小轮转）
gb28181-simulator start -config config/config.yaml

# 查看运行状态（PID、运行方式、Web 地址）
gb28181-simulator status -config config/config.yaml

# 重启：先优雅停止当前实例，再以后台方式启动
gb28181-simulator restart -config config/config.yaml

# 重启为前台运行
gb28181-simulator restart -foreground -config config/config.yaml

# 停止正在运行的实例（前台/后台均可）
gb28181-simulator stop -config config/config.yaml
```

兼容旧版启动方式：不写子命令时等价于 `run`，例如 `gb28181-simulator -config config/config.yaml`。

运行状态保存在配置文件同目录的 `.gb28181-simulator.state` 中；后台日志在 `logs/gb28181-simulator.log`，支持按天或按大小（`server.log_max_size_mb`，默认 10MB）轮转为 `logs/gb28181-simulator-YYYYMMDD-HHMMSS.mmm.log`，并自动清理超过 `server.log_max_age_days`（默认 7 天）的归档日志。前台运行仍直接输出到终端。
管理页面的“重启设备”会重启 SIP 注册与 RTP 推流服务，Web 管理界面保持在线。

### 发布构建（多平台）

Windows 下执行：

```bat
build_release.bat
```

将自动编译以下平台版本：
- Windows x86_64
- Linux x86_64
- Linux aarch64

编译产物位于 `build/` 目录，并自动复制到 `package/gb28181-simulator-package/` 打包目录。编译产物与打包目录不纳入 Git 仓库（已在 `.gitignore` 中忽略），可通过 GitHub Releases 获取预编译版本。

## 配置说明

配置文件为 `config/config.yaml`，主要配置项如下：

```yaml
server:
  web_port: 8081          # Web 管理界面端口
  log_level: debug        # Gin 运行模式（debug=DebugMode，其他=ReleaseMode）
  log_max_size_mb: 10     # 后台日志单文件大小上限（MB），超过后轮转
  log_max_age_days: 7     # 轮转日志保留天数，超期自动删除
  data_dir: ./data        # 数据目录
  bind_addr: 0.0.0.0     # 监听地址

sip:
  device_id: "34020000001320000001"       # 设备编码（20位国标编码）
  platform_id: "34020000002000000001"     # 上级平台编码
  server_ip: 192.168.1.10                  # SIP 服务器 IP
  server_port: 5060                       # SIP 服务器端口
  domain: "3402000000"                    # SIP 域
  username: admin                         # 认证用户名
  password: "123456"                      # 认证密码
  expires: 3600                           # 注册有效期（秒），设备按其 4/5 自动刷新注册
  heartbeat_interval: 60                  # 心跳间隔（秒）
  channel_id: "34020000001320000011"      # 旧版单通道兼容字段（自动取 channels 首个通道）
  transport: UDP                          # 传输协议（UDP/TCP）

device:
  name: 模拟摄像头01                       # 设备名称
  manufacturer: GoSimulator               # 厂商
  model: GS-CAM-001                       # 型号
  civil_code: "3402000000"               # 行政区划编码
  address: 测试机房A区                     # 安装地址
  owner: 测试部门                          # 所有者

# 多通道配置：每条通道有一个 20 位通道编码，并可通过 source 指定独立视频源
# source 可填 uploads 目录下的文件名（或文件ID/路径），留空则使用文件管理中的默认当前文件
channels:
  - id: "34020000001320000011"
    name: 通道1
    source: ""
  - id: "34020000001320000012"
    name: 通道2
    source: "video2.dump"

rtp:
  local_port: 6000        # RTP 本地基础端口（多通道会话按通道索引依次递增，避免端口冲突）
  payload_type: 96        # RTP 负载类型
  ssrc: 0                 # 缺省 SSRC（0=按标准自动生成；会话优先使用 INVITE 下发的 y=）
  max_packet_size: 1400   # 最大包大小（字节）

# 可选：SDP 应答的 f= 媒体描述（GB/T 28181-2016 附录 G）
# 默认不配置 = 不下发 f= 行（f= 为可选字段）；填写后按
# f=v/编码格式/分辨率/帧率/码率类型/码率大小a/编码格式/码率大小/采样率 结构完整下发
# sdp:
#   video_codec: 2        # 1 MPEG-4 / 2 H.264 / 3 SVAC / 4 3GP / 5 H.265
#   resolution: "6"       # 1 QCIF / 2 CIF / 3 4CIF / 4 D1 / 5 720P / 6 1080P，其他填 WxH（如 2688x1520）
#   frame_rate: 25        # 帧率 0~99
#   bitrate_type: 2       # 1 固定码率 / 2 可变码率
#   bitrate_size: 4096    # 视频码率（kb/s）
#   audio_codec: 0        # 0 无音频（输出 a///）/ 1 G.711 / 2 G.723.1 / 3 G.729 / 4 G.722.1 / 5 SVAC / 6 AAC
#   audio_bitrate: 0      # 音频码率档位 1~30
#   audio_sample_rate: 0  # 采样率档位 1~17

files:
  upload_dir: ./uploads                # 上传目录
  max_file_size: unlimited             # 最大文件大小
  allowed_extensions:                  # 允许的文件扩展名
    - .dump
    - .rtp
```

## 使用方法

1. **启动程序**：运行可执行文件后，程序将自动向配置的 SIP 服务器注册设备
2. **打开 Web 界面**：浏览器访问 `http://localhost:8081`
3. **上传视频文件**：通过 Web 界面上传 `.dump` 或 `.rtp` 格式的视频文件
4. **配置通道与视频源**：在“配置管理”的“通道管理与视频源”中维护多个通道编码/名称，并为每个通道选择不同视频源
5. **平台点播**：平台 Catalog 会获取全部通道；每个通道发起 INVITE 时模拟器按该通道配置的视频源推流，多通道可同时点播

## 抓包归一化（多 SSRC / 丢包 / 循环播放）

现场抓包常把同一设备的多个 RTP 会话（不同 SSRC、不同序列号与时间戳空间）
交错记录在同一个文件里；直接发送时，GB28181 平台侧按 INVITE 协商的单个 SSRC
接收并维护单个 RTP 重排窗口，第二路包会被丢弃，导致 PS 流不完整、点播黑屏或
报“取流无数据”。模拟器在加载文件时会自动归一化：

- **主视频流选择**：优先使用平台在 INVITE/SDP 中协商的 SSRC；抓包里没有该
  SSRC 时取包数最多的流，包数并列时固定选择 SSRC 较小者（同一文件结果可复现）；
- **残缺帧**：以 PS pack（`00 00 01 BA`）为帧边界，整帧丢弃序列号不连续或
  缺少 marker 的帧，避免下游 PS 解析器反复重同步；
- **剩余包原样保留**：只做包过滤，不重排、不改写 RTP 头的序列号、时间戳；
  （现场抓包的多 SSRC/残缺帧场景只会丢弃非主 SSRC 包与残缺帧）
- **安全兜底**：如果归一化后没有任何完整帧（例如抓包从 PES 中间开始、PS 头被
  拆包），会回退为原始包列表并打印警告，避免把原本可用的抓包清理成空；
- **首轮原样 / 后续续写**：第一轮按抓包原始 RTP 序号与时间戳发送（保留现场用于问题定位）；
  第二轮及以后从第一轮末包开始逐包递增序号、按轮次叠加时间戳偏移，保证 SRS/平台
  在轮次边界不断流；
- **关键帧对齐**：循环前自动丢弃文件开头首个关键帧之前的残留非关键帧数据
  （H.264 识别 SPS/PPS/IDR，H.265 识别 VPS/SPS/PPS + IRAP/BLA/CRA），
  保证每一轮都从关键帧开始，避免第二轮回到文件头时花屏。

原始文件不会被修改；归一化与关键帧对齐只发生在加载阶段。发送时仅按会话
SDP/配置同步 RTP 头中的 SSRC 与载荷类型（PT），序号、时间戳和载荷保持抓包原值；
文件列表里的包数/丢包率是**原始抓包**统计；发送时可能因过滤或关键帧对齐减少，
以运行日志中的“抓包归一化”记录或发送统计里的 `packets_per_loop` 为准
（原始值见 `packets_per_loop_raw`）。

## 技术栈

- **语言**：Go 1.24
- **Web 框架**：[Gin](https://github.com/gin-gonic/gin)
- **配置管理**：YAML（gopkg.in/yaml.v3）
- **前端**：Bootstrap 5 + jQuery + Font Awesome
- **协议**：GB28181-2016（SIP + RTP）

## 许可证

本项目基于 [MIT License](LICENSE) 开源。

第三方组件声明：

- `pkg/keyframe2img` 中的 H.264/H.265 解码实现分别改编自 [mgvs/go-openh264](https://github.com/mgvs/go-openh264)（BSD-2-Clause）与 [gen2brain/h265](https://github.com/gen2brain/h265)（MIT），详见 `pkg/keyframe2img/THIRD_PARTY_NOTICES.md` 及各目录下的 `LICENSE`/`NOTICE`；H.264/H.265 专利许可需自行评估。
- Web 前端包含 Bootstrap（MIT）、jQuery（MIT）与 Font Awesome Free（代码 MIT / 图标 CC BY 4.0 / 字体 SIL OFL 1.1）。
