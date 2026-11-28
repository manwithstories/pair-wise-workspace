# archivectl — 冷档案 Matroska/WebM 多码率 HLS 恢复系统

把影视资料馆的 Matroska/WebM 母版恢复为时间覆盖一致的多码率 HLS 副本，
复现回传链路损伤并确认恢复边界，支持中断后续跑。纯本地、无外部服务、不保存密钥。

## 技术栈与依赖偏差

- Go 1.25.6（`go.mod` 的 `go` 指令固定为 1.25.6），支持 darwin arm64 / x86_64
- 转码调用本机 FFmpeg（`brew install ffmpeg`）
- 清单库：需求指定 `github.com/Eyevinn/hls-m3u8 v0.26.0`。**该标签在上游仓库与
  Go 模块代理均不存在**（上游最新仅到 `v0.6.5`，已核对 GitHub tags 与 proxy list），
  因此实际采用最新可用的 **v0.6.5**，API（`NewMasterPlaylist`/`NewMediaPlaylist`/
  `Append`/`Encode`/`DecodeFrom`）与需求用法兼容。

## 架构与数据流

```
EBML 解析 → 时基归一化 → 码率扇出 → 各层独立传输恢复 → 边界扇入校验 → HLS 清单
```

| 包 | 职责 |
|---|---|
| `clock` | 共享有符号纳秒时基；`Timeline` 流式校验负时间/回绕/轨道时长冲突；统一 `Fault` 错误模型 |
| `ebml` | 边界感知 EBML/Matroska 解析；VINT、未知长度父级、截断报首个缺失偏移、流式块读取 |
| `transport` | 定长包/校验组、GF(256) 双校验纠删码（每组最多恢复 2 丢包）、种子化损伤、分层独立恢复 |
| `pipeline` | 三码率 FFmpeg 扇出（固定 GOP/关键帧）、共享时钟扇入边界校验、逐段 SHA-256 |
| `manifest` | hls-m3u8 确定性主/媒体清单渲染与重新解析核验、清单 SHA-256 |
| `internal/selftest` | 端到端引擎、本地媒体夹具、三路径编排、续跑状态 |
| `cmd/archivectl` | 终端入口，仅做参数解析与退出码映射 |

各子系统均有可复用核心与独立测试，共用 `clock` 的时基与错误模型。

## 构建与验收

```sh
brew install ffmpeg
go mod tidy
go build ./...
go test ./...
go run ./cmd/archivectl selftest --seed 19 --out "$TMPDIR/archive-demo"
```

selftest 生成成功（无损伤）、损坏（超限突发）、恢复（预算内损伤）三条路径，打印：

| 指标 | 验收目标 |
|---|---|
| `roundtrip_rate` | ≥ 99.99% |
| `keyframe_hit_rate` | 100% |
| `segment_hash_ok` | 100% |
| `segment_count` | ≥ 6 段（本实现 8 秒母版 → 8 段） |
| `max_boundary_drift_ms` | ≤ 1 ms |
| `recovered_packets` | > 0 |
| `manifest_sha256` | 同输入同种子重复运行一致 |

每段另打印 SHA-256。`--json` 输出单行指标，便于脚本核验。

## 退出码

| 码 | 含义 |
|---|---|
| 0 | 成功 |
| 2 | 输入无效（EBML 截断、负时间、回绕、边界不一致、参数错误） |
| 3 | 不可恢复损坏（超出每校验组 2 丢包预算；已提交片段保留并标记首个失败偏移） |
| 4 | 本地读写失败 |

`archivectl verify --seed <n> --file <segment>` 对单个本地段施加超限损伤，
直接以退出码 3 表达不可恢复边界，且不依赖 FFmpeg。

## 损伤模型与恢复

种子驱动四类链路损伤，相同种子产生逐字节一致的损伤序列：

- 重复包（接收端去重，不重复计数）
- 乱序包（交换仅作用于输出，源数据不被污染）
- 突发丢失（集中在同一校验组，可跨段边界）
- 持续带宽变化（按概率的基线丢包）

每个码率层使用独立但确定的 RNG 种子。GF(256) 上每校验组带 2 个校验包，
单丢包/双丢包分别由一次异或与 2×2 线性求解重建；超过 2 丢包判不可恢复，
锚定首个失败序列，前置完整片段照常提交，续跑不覆盖。

## 内存与本地约束

- EBML 与块载荷均为流式分块读取，传输按校验组处理；内存不随素材总长增长
- 仅读写 `--out` 指定的本地路径，不访问任何在线服务，不保存密钥
- 续跑状态写入 `<out>/resume-state.json`，记录每条已提交路径的指标与每段哈希
