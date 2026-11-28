# bcast — 播出整备媒体处理内核

面向电视台播出整备的批量素材核验与再封装内核。纯终端形态，无图形界面依赖。

## 构建与测试

```sh
go mod tidy
go build -o "$TMPDIR/bcast" ./cmd/bcast
go test ./...
```

依赖：Go 1.25.6、FFmpeg 9.x（`brew install ffmpeg pkgconf`）、CGO_ENABLED=1。
绑定库为 go-astiav **v0.43.0**（任务书原定 v0.38.0 仅兼容 FFmpeg n7.0，
无法与 FFmpeg 9.x 共同编译；v0.43.0 是 FFmpeg n9.0 对应绑定）。

## 演示

```sh
"$TMPDIR/bcast" demo --seed 42 \
  --faults duplicate,reorder,burst-loss,bandwidth-saw \
  --retry-cache "$TMPDIR/bcast-cache" --out "$TMPDIR/bcast-out"
```

套件依次执行：normal（干净批次）、faults（重复/乱序/突发丢包/带宽锯齿，
经本地修复记录恢复）、resample-44k（44.1 kHz 归一至 48 kHz）、recover
（mux 注入故障阻塞后从重试缓存续跑，重复输出为 0）、corrupt-loss
（超出修复能力，阻塞于 ingest）、corrupt-codec（未知编码，阻塞于 probe）、
bad-duration（供应商时长不符，阻塞于 probe）。全部符合预期时退出码为 0。

单次运行：`bcast run --seed 42 --faults ... --retry-cache DIR --out DIR`。
退出码：0 成功；2 不可接受素材（未知编码、非单调 PTS、清单不符）；
3 无法恢复或本地 I/O 错误（丢失超修复能力、截断、写失败）。

## 架构

| 包 | 职责 |
| --- | --- |
| `internal/mediatime` | 有理数时间基准（48 kHz 样本 / 90 kHz TS 钟 / 微秒互转） |
| `internal/fault` | 统一错误模型（类型 + 轨道 + 包序号 + 节点） |
| `internal/ingest` | RTP 解析、有界抖动缓冲（去重/重排/回绕/SSRC 冲突）、修复记录 |
| `internal/timeline` | 多轨剪辑点与交叠转场，裁切误差 ≤ 1 个 48 kHz 样本 |
| `internal/audio` | 重采样至 48 kHz 立体声、EBU R128 两遍归一至 -23 LUFS |
| `internal/dag` | 依赖图调度：并发、重试、内容键幂等、断点日志 |
| `internal/packager` | MPEG-TS 再封装（临时文件 + 原子改名，路径越界防护） |
| `internal/manifest` | 交付清单原子写入与重解析核对 |
| `internal/fixture` | 固定种子样例生成（故障注入与修复记录） |
| `cmd/bcast` | 演示入口与 DAG 节点装配 |

流水线节点：ingest → probe → decode → timeline → audio-normalize →
mux → manifest → verify。每个节点以内容键登记在重试缓存的日志中；
重跑时已完成节点整体跳过，不产生重复输出。
