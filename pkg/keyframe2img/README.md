# keyframe2img

将**一个** H.264 或 H.265 关键帧访问单元（Annex-B）解码成一张 RGBA 图片的纯 Go 库和命令行工具。

- 纯 Go，无 cgo，运行时只使用 Go 标准库
- 不依赖 ffmpeg，也不做 P/B 帧、参考帧管理或码流封装
- 输入必须是一个关键帧访问单元，所需参数集必须出现在关键帧 slice 之前：
  - **H.264**：`SPS + PPS + IDR`（I slice，同一帧可含多个 slice）
  - **H.265**：`VPS + SPS + PPS + IDR/IRAP`（I slice，同一帧可含多个 slice）

## 用法

### 命令行

```text
go build -o keyframe2img ./cmd/keyframe2img

keyframe2img -i keyframe.h264 -o keyframe.png
keyframe2img -i keyframe.h265 -o keyframe.png
keyframe2img -i keyframe.h265 -o keyframe.jpg -format jpeg -quality 90
```

参数：

| 参数 | 说明 |
|---|---|
| `-i` | 输入 Annex-B 关键帧文件（必填） |
| `-o` | 输出图片路径（必填） |
| `-codec` | `auto`（默认）、`h264`、`h265` |
| `-format` | `auto`（默认，按扩展名）、`png`、`jpeg` |
| `-quality` | JPEG 质量 1–100，默认 90 |
| `-max-pixels` | 允许的最大编码亮度采样数，默认 64M（约 64 兆像素） |
| `-version` | 打印版本号并退出 |

## 发布产物

仓库的 `dist/` 目录包含可直接使用的发布产物（当前版本 `v0.1.0`）：

```text
dist/
  keyframe2img.exe                               Windows amd64 CLI，可直接运行
  keyframe2img-v0.1.0-windows-amd64.zip          Windows amd64（CLI + 文档 + 许可证）
  keyframe2img-v0.1.0-windows-arm64.zip          Windows arm64
  keyframe2img-v0.1.0-linux-amd64.tar.gz         Linux amd64（可执行位 0755）
  keyframe2img-v0.1.0-linux-arm64.tar.gz         Linux arm64
  keyframe2img-v0.1.0-darwin-amd64.tar.gz        macOS amd64
  keyframe2img-v0.1.0-darwin-arm64.tar.gz        macOS arm64
  keyframe2img-v0.1.0-source.zip                 Go 库源码包（含 cmd、内部实现、测试与向量）
  SHA256SUMS.txt                                 所有发布文件的 SHA-256
```

- 全部 CLI 均在 `CGO_ENABLED=0` 下交叉编译。
- 二进制归档内含 `README.md`、`THIRD_PARTY_NOTICES.md` 和 `licenses/`。
- 源码包解压后可直接 `go test ./...`；作为 Go 库使用时，在宿主模块里通过 `replace keyframe2img => <源码包目录>` 引入，或把模块路径改成自己的仓库地址后发布。
- 重新生成发布产物：

```text
go run ./scripts/release -version v0.1.0
```

### Go 库

```go
package main

import (
	"fmt"
	"image/png"
	"os"

	"keyframe2img"
)

func main() {
	data, err := os.ReadFile("keyframe.h265") // Annex-B: VPS+SPS+PPS+IDR/IRAP
	if err != nil {
		panic(err)
	}

	// 自动识别 H.264 / H.265；也可以调用 DecodeH264 或 DecodeH265。
	img, err := keyframe2img.Decode(data)
	if err != nil {
		panic(err)
	}

	f, err := os.Create("keyframe.png")
	if err != nil {
		panic(err)
	}
	defer f.Close()

	if err := png.Encode(f, img); err != nil {
		panic(err)
	}
	fmt.Println("decoded", img.Bounds().Dx(), "x", img.Bounds().Dy())
}
```

对外 API：

```go
func Decode(data []byte, opts ...Option) (*image.RGBA, error)      // 从参数集自动识别
func DecodeH264(data []byte, opts ...Option) (*image.RGBA, error)
func DecodeH265(data []byte, opts ...Option) (*image.RGBA, error)
func WithMaxPixels(n int) Option                                 // 限制编码尺寸
```

返回的 `*image.RGBA` 是不透明的 8-bit RGBA 图像。错误可用 `errors.Is` 判断：

```go
keyframe2img.ErrInvalidStream
keyframe2img.ErrNotKeyframe
keyframe2img.ErrMissingParameterSet
keyframe2img.ErrUnsupported
keyframe2img.ErrMultiplePictures
keyframe2img.ErrFrameTooLarge
```

## 输入契约

- 输入按 Annex-B 切分，接受 `00 00 01` / `00 00 00 01` 起始码、前导零和尾随零；按 EBSP→RBSP 去掉 `emulation_prevention_three_byte`。
- **只解码一个访问单元/一张图片**。同一帧的多个 slice 可以出现，但必须按解码顺序完整覆盖整帧且引用兼容的激活参数集。
- 参数集必须在第一个 VCL NAL 之前出现；首 slice 之后再次出现 VPS/SPS/PPS 会被拒绝。
- 自动识别通过参数集 NAL 类型完成；如果同时出现两种编码的参数集特征或完全没有参数集，会报错，此时请改用 `-codec` / 显式的 `DecodeH264`、`DecodeH265`。
- AUD、SEI、filler、EOS/EOB 等非 VCL NAL 校验后跳过。
- 任何不支持的语法都会返回 `ErrUnsupported`，不会用错误的参数勉强出图。

### H.264 支持范围

- 8-bit、4:2:0、渐进式帧（`frame_mbs_only_flag=1`、非场编码、非 MBAFF）
- Baseline / Main / High 常见 8-bit 4:2:0 码流（CAVLC 与 CABAC 两种熵编码）
- H.264 scaling list / CQM（4x4、8x8、SPS/PPS 矩阵及默认 JVT 矩阵回退）
- H.264 未指定 NAL 类型（24–31）按规范忽略
- `I_PCM`（CAVLC 路径）、`I_16x16`、`I_NxN`
- 4x4 / 8x8 / 16x16 亮度帧内预测，4 种色度帧内预测
- 4x4 / 8x8 反变换与反量化、DC Hadamard、色度 QP 映射
- 去块滤波（含 slice 去块偏移、`disable_deblocking_filter_idc` 0/1/2；值为 2 时按规范仅在 slice 边界关闭去块，slice 内宏块边界仍过滤）
- 一帧多 slice（CABAC / CAVLC 均已验证，slice 边界按规范处理：帧内预测/CABAC/CAVLC 上下文不跨 slice，像素去块可跨 slice）
- 裁剪窗口、VUI 中的矩阵系数与 limited/full range
- 每帧的 `mb_qp_delta` 越界检查等畸形码流校验

### H.265 支持范围

- 8-bit、4:2:0、单层（`nuh_layer_id=0`）
- IRAP 类型 16–21（BLA/IDR/CRA）的 I slice；测试覆盖 `IDR_W_RADL`(19)、`IDR_N_LP`(20)、`CRA_NUT`(21) 与 `BLA_W_LP`(16)
- CTU 16/32/64，CU/PU/TU 四叉树，TU 4–32
- 35 种帧内模式、MPM、色度 DM 模式
- CABAC 残差、符号位隐藏、变换跳过、转量化旁路、PCM、缩放矩阵
- 去块滤波、SAO
- WPP（entry point offsets 与上下文同步）、tiles、dependent slice segment、同帧多 slice
- 裁剪窗口（conformance window）、VUI 矩阵系数与 limited/full range
- B 帧/P 帧、非 IRAP 的 I 帧均会被拒绝（`ErrNotKeyframe`）

### 明确不支持

- 10/12-bit、4:2:2、4:4:4、单色（H.265 `chroma_format_idc != 1` 等）
- 隔行/场编码/MBAFF
- H.264 FMO（slice groups）、data partitioning（NAL 类型 2–4）、redundant slices、SI slice、SVC/MVC 扩展
- H.264 CABAC 路径的 `I_PCM`（上游未实现分支）→ `ErrUnsupported`
- H.264 `qpprime_y_zero_transform_bypass_flag`、与 `chroma_qp_index_offset` 不同的第二个色度 QP 偏移
- H.265 保留 IRAP 类型 22/23、非零 `nuh_layer_id`、可伸缩/多视图/3D 层、保留非 VCL NAL（未指定非 VCL 48..63 忽略）
- H.265 范围扩展中上游解码器显式拒绝的工具（如跨分量预测、RDPCM、CABAC bypass alignment）→ `ErrUnsupported`
- 多帧码流：必须只截取一个关键帧 AU（参数集可前置）；首 slice 之后的多余参数集或第二张图片都会被拒绝（无重复参数集的第二帧通常报 `ErrMultiplePictures`）
- HDR 色调映射/色域映射：当前输出是 8-bit 矩阵转换，不做 PQ/HLG tone mapping

### 颜色转换约定

- 解码后内部保持紧凑的 8-bit YUV 4:2:0 平面，再转换为不透明 RGBA。
- 色度上采样使用确定性的 4x4 定点双线性插值（色度样本居中于 2x2 亮度区域）。
- YCbCr→RGB 使用 64 位中间量的定点整数运算，四舍五入并钳位到 0..255。
- 矩阵：优先采用 VUI 的 `matrix_coefficients`，支持 BT.709(1)、BT.601(5/6)、BT.2020-NCL(9)；VUI 未声明或为保留值时按输出高度选择：`height >= 720` 用 BT.709，否则用 BT.601。
- 范围：遵循 VUI 的 `video_full_range_flag`，未声明时按 limited range。
- 不应用像素宽高比（SAR）、旋转或裁剪以外的几何变换。

## 目录结构

```text
decode.go, h264.go, h265.go, annexb.go, errors.go, frame.go   公共 API 与输入契约
cmd/keyframe2img/                                              命令行工具
internal/yuv/                                                  8-bit 4:2:0 → RGBA 定点转换
internal/h264/                                                 H.264 解码（改编自 mgvs/go-openh264，BSD-2）
internal/h264/bitstream, internal/h264/nal                      位读取与 NAL 类型
internal/hevc/                                                 H.265 解码（改编自 gen2brain/h265 的纯 Go 解码子集，MIT）
scripts/release/                                               发布构建工具：交叉编译、归档、许可证打包、SHA-256
testdata/                                                      H.264 / H.265 向量及参考 YUV
dist/                                                          预编译 CLI 归档、源码包与 SHA256SUMS.txt
```

第三方来源、许可证与本地修改见 [`THIRD_PARTY_NOTICES.md`](THIRD_PARTY_NOTICES.md)；许可证原文在 `internal/h264/LICENSE`、`internal/h264/NOTICE`、`internal/hevc/LICENSE`。

## 验证

```text
go test ./...
CGO_ENABLED=0 go build ./...
go vet ./...
```

测试分为：

- **逐像素 YUV 对照**：`testdata/` 中的向量与参考解码器输出的 `*_ref.yuv` / `*.yuv` **逐字节比较**。
  - H.264 覆盖 x264 生成的 High/CABAC、Baseline/CAVLC、Main、8x8 变换、High+CAVLC+8x8、多 slice（CABAC 2 slices / CAVLC 4 slices）、去块开/关、裁剪到 158x118、QP 12/40、full-range BT.709、limited BT.601，以及上游基线/主档/高档向量。
  - H.265 覆盖 x265 生成的 Main/WPP、无 WPP、多 slice、SAO 关闭、裁剪 158x118、full-range BT.709、BT.2020、CRA/BLA 独立访问单元；以及上游的 CTU 16/32/64、TU 4–32、依赖 slice、WPP、tiles、PCM、缩放矩阵、符号位隐藏、变换跳过、转量化旁路、约束帧内预测、SAO、去块开/关、720p 等向量。
- **拒绝路径**：缺失/错序参数集、非关键帧、第二张图片、截断、全零/垃圾数据、10/12-bit、4:2:2、4:4:4、单色、保留 NAL 类型、非零 layer id、像素上限等。
- **单元测试**：Annex-B 切分/防竞争字节、YUV→RGBA 定点转换与矩阵/范围选择、CLI PNG/JPEG 输出。
- **模糊测试**：`FuzzDecode` 与 `FuzzSplitter`；种子见 `fuzz_test.go`，已发现并修复的回归输入保存在 `testdata/fuzz/`。

向量生成只用于开发期验证，不参与构建和测试运行；运行 `go test` 不需要 ffmpeg/x264/x265。

## 已知限制与注意

- H.265 包保留了上游解码器的通用数据结构（含当前入口不会走到的帧间/DPB 与加速器扩展结构），但本模块入口强制 IRAP + I slice，测试也覆盖了单帧关键帧路径；已移除本模块不需要的上游封装/调试辅助（容器播放器、hvcC 解析、NAL 拆分与封装、调试格式化函数等）。
- 这是解码器实现，不涉及 H.264/H.265 专利许可；分发或商用前请自行评估相关专利。
