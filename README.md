# metaaudit

广播节目包定时元数据批量审计与多码率对齐工具。纯本地、纯终端，不解码或
重编码音视频负载。

## 能力

- 读取含至少两种码率的本地 HLS 清单与分片；索引缺页以 `#EXT-X-GAP`
  标记，保留序号槽，绝不静默补齐。
- 解析约定封装（`internal/segfile`）中的 WebVTT 字幕、章节标记及
  ID3 / emsg / SEI 时间戳，保留原始字节偏移与回绕前 PTS。
- 全部轨道转换到共享 90 kHz 有理数时钟；回绕、重复时间戳、时间戳回退
  与表示层 discontinuity 写入统一错误模型，并可跨解析/对齐模块追踪。
- 多码率并发扇出，各表示层独立定位并隔离损坏片段；扇入时对应边界差
  超过 1 tick 即阻断发布。
- 截断尾段与 CRC 错误精确报告字节偏移；检查点绑定输入摘要，输入变化
  拒绝续跑；重复恢复不重复写段，完整重跑产出相同校验和。

## 模块

| 包 | 职责 |
| --- | --- |
| `internal/timebase` | 90 kHz 有理数时钟与跨采样率精确换算 |
| `internal/fault` | 跨子系统统一错误记录与跨模块 trace |
| `internal/segfile` | 元数据容器、整文件 CRC、精确偏移定位 |
| `internal/source` | 基于 Eyevinn/hls-m3u8 的输入清单解析与缺页标记 |
| `internal/metadata` | 定时元数据提取、33 bit 回绕/回退/重复检测、WebVTT 解析 |
| `internal/fanout` | 表示层并发独立任务与原子中断名额 |
| `internal/align` | 共享时钟扇入、1 tick 边界容差与阻断 |
| `internal/recover` | 输入摘要绑定的断点日志与幂等提交 |
| `internal/output` | Eyevinn 生成主/分片清单、缺页占位与损坏隔离 |
| `internal/audit` | 输入规范摘要与输出逐文件校验和核验 |
| `internal/fixture` | 自包含故障样例生成（tail/crc/index-gap/pts-reset） |
| `internal/pipeline` | 子系统编排与 demo/resume/verify 生命周期 |
| `cmd/metaaudit` | 终端验收适配器 |

## 构建与测试

```sh
mise install go@1.25.6
mise exec go@1.25.6 -- go mod tidy
mise exec go@1.25.6 -- go mod vendor
mise exec go@1.25.6 -- go build -mod=vendor ./...
mise exec go@1.25.6 -- go test  -mod=vendor ./...
```

## 演示

```sh
# 生成损坏样例并在处理 3 个分片后模拟中断
mise exec go@1.25.6 -- go run -mod=vendor ./cmd/metaaudit demo \
  --root "$TMPDIR/pf-demo" --variants 2 \
  --faults tail,crc,index-gap,pts-reset --interrupt-after 3

# 按表示层检查点恢复
mise exec go@1.25.6 -- go run -mod=vendor ./cmd/metaaudit resume \
  --root "$TMPDIR/pf-demo"

# 确定性重跑并核验校验和
mise exec go@1.25.6 -- go run -mod=vendor ./cmd/metaaudit verify \
  --root "$TMPDIR/pf-demo" --repeat 2

# 独立核验主清单摘要
shasum -a 256 "$TMPDIR/pf-demo/out/master.m3u8"
```

终端会打印 `fault_offset_bytes`、`boundary_skew_ticks`、`resume_ms`、
`segments`、`output_sha256`。正常结果边界差为 0 tick、恢复耗时低于
1000 ms、重复运行摘要相同，且独立 `shasum` 与 `output_sha256` 一致。

## 退出码

- `0`：通过；
- `2`：参数或不可恢复输入错误（含输入变化导致的续跑拒绝）；
- `3`：边界或校验和不符。

## 输出布局

```
out/
  master.m3u8
  v0/index.m3u8, v0/seg*.seg
  v1/index.m3u8, v1/seg*.seg
  quarantine/v*-seg*.seg   # 隔离的损坏/缺页数据
  reports/segments.json    # 逐片段报告与恢复/跳过原因
```
