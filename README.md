# RelayForge

RelayForge 把来自不同编码器的 HLS / DASH 清单统一成可核验的分片目录：
解析清单、按固定块流式校验分片、以视频主表示层对齐各码率与音轨、写出
目录与 HLS 主/媒体清单。纯本地运行，不访问任何在线服务。

## 快速开始

```sh
GOTOOLCHAIN=go1.25.6 go mod download
GOTOOLCHAIN=go1.25.6 go mod tidy
GOTOOLCHAIN=go1.25.6 go build ./...
GOTOOLCHAIN=go1.25.6 go test ./...
```

```sh
GOTOOLCHAIN=go1.25.6 go run ./cmd/relayforge demo --case clean   --seed 17 --segments 48 --renditions 3 --queue 4
GOTOOLCHAIN=go1.25.6 go run ./cmd/relayforge demo --case corrupt --seed 17
GOTOOLCHAIN=go1.25.6 go run ./cmd/relayforge demo --case recover --seed 17 --losses 12 --retries 2
```

退出码：`0` 完整产出；`2` 已报告不可恢复素材缺陷（目录仍写出）；`1`
参数、文件或内部错误。

> 注意：`go run` 会把非零退出码统一转成 `1` 并在 stderr 打印
> `exit status 2`。要逐字观察退出码，请先 `go build -o relayforge ./cmd/relayforge`
> 再直接运行二进制；摘要中的 `exit=2` 字段始终反映真实计划退出码。

## 输出字段

| 字段 | 含义 |
| --- | --- |
| `segments` | 对齐后的时段槽数量 |
| `segment_refs` | 实际放入槽中的分片引用总数 |
| `aligned_groups` | 所有表示层都齐且无错位的槽数 |
| `av_sync_max_ms` | 各表示层边界与锚点槽的最大偏差（毫秒） |
| `loss_recovery_rate` | 瞬时丢包恢复率（百分比） |
| `p95_ms` | 分片校验与各阶段耗时的 p95 |
| `queue_peak` | 有界队列观测到的最大深度 |
| `blocked_by` | 首个阻塞依赖 / 不可恢复素材缺陷 |
| `missing_slots` | 缺片保留的空槽数 |
| `catalog_digest` | 输出目录内容摘要 |
| `idempotent_digest` | DAG 二次运行的根摘要（应与首次一致） |

## 目录

```
internal/timebase   纳秒整数时间点、十进制/tick 精确换算、结构化 Fault
internal/manifest    HLS（Eyevinn v0.6.5）与 DASH（encoding/xml）解析、路径与规模限制
internal/align       锚点槽网格、2 ms 容差、缺片不压缩时间线
internal/flow        有界流/背压，固定块分片校验与丢包重试
internal/dag         摘要幂等、确定拓扑序、重试与根因阻塞报告
internal/catalog     目录、HLS 主/媒体清单、时段索引输出
internal/demo        自生成 clean/corrupt/recover 样例
internal/runner      流水线编排与验收摘要
cmd/relayforge       终端入口
```

## 验收样例预期

- clean（48 时段 × 3 表示层：v2/v1 视频 + aac 音轨）：`segments=48 aligned_groups=48`，
  `av_sync_max_ms=0`，`queue_peak<=4`，`p95_ms<=250`，退出码 0。
- corrupt：隔离重复引用、缺片、截断清单、零 timescale 与 3 ms 边界漂移，
  `faults` 按 `code` 计数，退出码 2，目录仍写出。
- recover（12 次瞬时丢包，2 次重试）：`loss_recovery_rate≈91.67`，
  `blocked_by=segment-unrecovered`，退出码 2。

## 关于 toolchain 行

`go.mod` 的 `go` 与 `toolchain` 均固定为 `1.25.6`。Go 1.25.6 自带规则会在
`toolchain` 版本与 `go` 版本完全相同时将其视为冗余并在 `go mod tidy` 时删除。
仓库因此保留 `go.work`（同样固定 `go`/`toolchain`），使工作区始终使用
1.25.6；若删除 `go.work` 后执行 `go mod tidy`，`toolchain` 行会被移除，这是
上游工具行为，不影响编译与测试。
