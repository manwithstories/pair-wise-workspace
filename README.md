# pairflow — 广播级字幕母版交付流水线

把供应商提供的 SRT / WebVTT 字幕与时间码整理为可复核的广播级交付包：
标准化字幕轨、离屏 PNG 复核帧、JSON 清单。全部逻辑在本地运行，
不调用外部编解码服务，不打开窗口、不申请设备权限。

## 环境

```sh
brew install go@1.25
go version        # go1.25.6 darwin/arm64
go mod tidy
go build ./...
go test ./...
```

`go.mod` 的 `go` 指令为 `1.25.6`；依赖仅 `github.com/disintegration/imaging v1.6.2`。
Go 1.25 的 `go mod tidy` 会删除与 `go` 指令相同的 `toolchain` 行（保留会导致
`go build` 报 “updates to go.mod needed”），因此以 tidy 规范化后的文件为准，
实际工具链仍是 go1.25.6。

## 命令

```sh
# 完整交付
go run ./cmd/audit demo --out /tmp/pairflow-ok --fps 30000/1001 \
  --target-bps 800000 --chunk 8 --slow-consumer-ms 40

# 中断后恢复
go run ./cmd/audit demo --out /tmp/pairflow-run --interrupt-after 40
go run ./cmd/audit demo --out /tmp/pairflow-run --resume \
  --compare /tmp/pairflow-ok/manifest.json

# 损坏样例回放
go run ./cmd/audit selftest --work /tmp/pairflow-cases

# 仅生成样例
go run ./cmd/audit fixtures --out /tmp/pairflow-fixtures
```

退出码：`0` 完成，`2` 输入或完整性错误，`75` 按参数模拟中断且检查点已保留。

## 时间基准

所有数量都是 90 kHz 的整数 tick，运算是整数/有理数，永不使用浮点累加：

| 帧率 | ticks/frame |
|------|-------------|
| 24 | 3750 |
| 25 | 3600 |
| 30 | 3000 |
| 30000/1001 | 3003 |

字幕文本里的时间戳是墙钟时间（`HH:MM:SS,mmm`），直接换算成 tick；
时间码（`HH:MM:SS:FF` / `HH:MM:SS;FF`）按帧号换算，支持 30000/1001 的
drop-frame 规则（每分钟跳过 `00`、`01` 两帧，整十分钟除外）。非法帧号、
被判为 dropped 的标签、倒序或零时长区间都会以源文件、行号（偏移）、
轨道和阶段回报并拒绝提交。

## 模块

```
cmd/audit/            终端适配器：demo / selftest / fixtures
internal/fault/       共享错误模型（源、偏移、轨道、阶段）
internal/clock/       有理数时基、帧率、时间码与 drop-frame
internal/subtitle/    SRT / WebVTT 解析与标准化 VTT 输出
internal/timeline/    多轨确定性合成与排版裁切统计
internal/render/      imaging 离屏帧、PNG SHA-256、像素统计
internal/pipeline/    有界队列、背压、检查点、内容寻址缓存
internal/report/      交付清单、码率偏差、续跑比对
```

### 关键不变量

- **确定性**：轨道按 (start, priority, name, source line) 全序；帧 PNG 使用固定
  压缩级别；变化像素以上一次运行也一致的干净空画布为基准，因此续跑与整跑
  的帧哈希、统计完全一致。
- **有界内存**：队列按 PNG 负载字节计数，达到上限即让生产端阻塞；单帧大于上限
  时仅在空队列中放行，避免死锁的同时峰值仍受上限 + 单帧约束。
- **可恢复**：检查点原子落盘（临时文件 + fsync + rename），自带校验和；每
  `--chunk` 帧刷新一次，也记录时间线刻度、帧序号和产物摘要。截断或位翻转的
  检查点被隔离（`checkpoint.corrupt-*.json`）并从零重建。续跑前缀逐帧核对后
  拼接，得到与全新运行相同的帧哈希。
- **缓存不可绕过来源校验**：缓存以源内容摘要寻址，命中时仍核对规范路径身份、
  负载长度和负载摘要。同路径文件被替换时摘要变、键变，自然未命中；负载损坏
  时条目被失效并触发重算。

## demo 输出字段

```
frames cues target_bps actual_bps delta_pct clipped changed_pixels
manifest_skew_ticks peak_buffer_bytes frame_sha256 cache_hits cache_misses
```

帧数在数十到数百之间（12 秒素材：24 fps→288，30000/1001→360）。`actual_bps`
由交付包总字节数与时间线时长精确计算；`delta_pct` 相对 `--target-bps`。
`manifest_skew_ticks` 为时间线对齐误差，恒为 0（帧边界与清单同基）。
`peak_buffer_bytes` 不超过 `--buffer-bytes`（默认 1 MiB）加单帧大小。
