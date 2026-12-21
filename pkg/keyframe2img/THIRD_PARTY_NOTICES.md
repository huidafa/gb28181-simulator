# Third-party notices

`keyframe2img` is a keyframe-only wrapper and tool built around adapted pure-Go
decoder code. No cgo and no runtime decoder dependency is used. The adapted
packages retain their original licenses in this repository.

## `internal/h264` — adapted from `mgvs/go-openh264`

- Upstream: <https://github.com/mgvs/go-openh264>
- Upstream license: BSD-2-Clause (Cisco Systems copyright and Oleksandr
  Zhabotynskyi notice), reproduced in `internal/h264/LICENSE` and
  `internal/h264/NOTICE`.
- Files in `internal/h264`, `internal/h264/bitstream`, and `internal/h264/nal`
  were copied into this module and modified for keyframe-only operation.
- Modifications by this project:
  - import paths rebased to `keyframe2img/internal/...`;
  - SPS/PPS parsing extended for the VUI colour prefix, scaling-list presence,
    and the second chroma QP offset, so unsupported streams are rejected
    rather than silently decoded with wrong parameters;
  - added a picture-level multi-slice decoder that shares neighbour state and
    defers deblocking until all slices are decoded, with per-macroblock slice
    deblocking parameters;
  - strict Annex-B validation and wrapping into the `DecodeH264` API;
  - removed upstream helpers unused by this module (standalone single-slice
    decode entry point, duplicate Annex-B/NAL parsing helpers, slice-type and
    profile formatting, and unused bitstream reader methods).
- The package documentation comments in a few copied files still describe the
  upstream development phases; the authoritative API for this module is in the
  repository root.

## `internal/hevc` — adapted from `gen2brain/h265`

- Upstream: <https://github.com/gen2brain/h265>, package `hevc`.
- Upstream license: MIT (Copyright (c) 2025 roticv, Copyright (c) 2026
  Karpeles Lab Inc.), reproduced in `internal/hevc/LICENSE`.
- Upstream README states that its decoder is a port of the pure-Rust
  `rust_h265` and `oxideav-h265` decoders and carries their notices.
- Only the pure-Go decoder subset was copied; encoder files, tests, and
  architecture-specific assembly files were not copied. `dsp_noasm.go` was
  made unconditional so the package always uses its generic Go kernels.
- Modifications by this project:
  - keyframe guard errors and checks: reject P/B slices, require the referenced
    VPS to be present, and restrict SPS to 8-bit 4:2:0;
  - frame-size limit mapped to a dedicated error;
  - strict Annex-B validation, single-picture/IRAP enforcement, parameter-set
    ordering checks, cropping/YUV extraction, and RGBA conversion in the
    `DecodeH265` wrapper;
  - removed upstream helpers unused by this module (track player, hvcC config
    parser, Annex-B/HVCC splitting, NAL marshalling and streaming reader,
    profile/SPS formatting, and unrelated prediction/transform helpers).
- The copied package still contains general-purpose DPB/inter machinery because
  the upstream decoder's intra path shares those data structures; this module
  never exposes or exercises inter-frame decoding.

## Test vectors

- `testdata/h264/*` originate from the `mgvs/go-openh264` testdata directory.
- `testdata/h265/*` originate from the `gen2brain/h265` testdata directory, or
  are first-access-unit extracts of those streams. Reference `*_ref.yuv` files
  either come from that repository or were generated with the upstream
  reference decoder for the extracted access units.

## Standards

The implementations follow ITU-T H.264 (ISO/IEC 14496-10) and ITU-T H.265
(ISO/IEC 23008-2), including their Annex-B byte-stream framing, syntax and
decoding-process clauses.
