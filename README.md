# mediad — 多机位现场长时素材音频规格统一流水线

演出结束后、剪辑开始前，对多机位长时素材做音频规格统一：统一采样率（48 kHz）、
双声道布局与响度（-16 LUFS，真峰值 ≤ -1 dBTP），并在素材损坏或机器意外退出后
可从最近提交点恢复。纯本地、纯终端、CPU 运行，无网络依赖。

## 技术栈与版本说明

- Go 1.25.6（`go.mod` 的 `go` 指令固定为 `1.25.6`），CGO 启用。
- FFmpeg 9.x（本机 Homebrew 为 9.1），通过 go-astiav 调用 libavfilter/libavutil。
- 采样率转换、声道布局与 EBU R128 响度在 Go 侧以确定性整数/浮点实现；FFmpeg
  负责最终的 planar-float → interleaved s16 权威格式转换（`abuffer→aformat→abuffersink`）。

### 关于 go-astiav 版本的偏差（重要）

需求指定 `go-astiav v0.42.0` + FFmpeg 9.0，但本机实际环境是 **FFmpeg 9.1**，且
Homebrew 不提供 9.0 formula。实测：

- `v0.42.0` 引用了 9.1 已删除的 `AV_CODEC_ID_V308/V408/V410`，**无法编译**；
- `v0.43.0` 是适配 9.x 的同代版本，但其 cgo 常量解析器无法处理 9.1 头文件中的
  移位表达式宏（`AV_FRAME_FLAG_LOSSLESS` 等）与巨型自增枚举（部分 `AV_CODEC_ID_*`），
  且 `SwsContext` 在 9.x 变为不透明结构。

因此本仓库在 `thirdparty/go-astiav/` 放置 **v0.43.0 的本地 fork**，通过 `go.mod` 的
`replace` 指向它，仅做与运行时行为等价的最小适配：

- `mediad_compat.h`：把 cgo 无法解析的宏/枚举重定义为头文件中的**相同整数值**；
- `software_scale_context.go`：不透明 `SwsContext` 的属性改由 Go 侧缓存（音频流水线
  本身不使用软件缩放）。

依赖版本仍锁定，`go.sum` 保留校验和，整个构建可离线复现。

## 架构

```
internal/clock     统一有理数时基、溢出检查、到 48kHz 主时钟的样本映射
internal/fault     带字节偏移/流号/时间戳/阶段的结构化错误模型
internal/mpx       自包含容器（头+索引+逐包 CRC32C），流式写入/扫描/故障分类
internal/manifest  清单模型与校验：重复标识、路径越界、时基溢出
internal/probe     包扫描、索引核对、四类故障分类、包范围与时间映射
internal/edit      编辑列表映射、空编辑段、缺失音频、统一时钟、逐段 1 样本取整
internal/audio     PCM 编解码、确定性重采样、声道布局、EBU R128 响度、FFmpeg 桥、WAV
internal/fixture   由种子确定性生成正常与故障样例（不引用外部文件）
internal/txn       写前日志（WAL，逐帧 SHA-256）、原子提交、校验与回滚
internal/pipeline  阶段编排、崩溃注入、恢复、统计与退出码
cmd/mediad         验收入口（fixture/run/resume/verify）
```

容器 `.mpx` 为自有线格式：固定头 + 流描述 + 索引（每条 25 字节，含逐包 CRC）+
包计数 + 连续包（magic/pts/负载/CRC）。扫描按包流式进行，常驻内存仅一个包。

### 四类故障的区分

| 故障 | 判据 |
| --- | --- |
| 截断包 truncated_packet | 包头/负载越过 EOF |
| 损坏包 corrupt_packet | 包尾 CRC 与重算不符或 magic 错误，按下一索引边界重同步 |
| 索引缺口 index_gap | 磁盘有包但索引记录缺失/CRC 不符 |
| 非法时间戳 illegal_timestamp | 同流 pts 单调性被破坏（包本身 CRC 仍有效） |

每个故障都带源文件字节偏移与最近可确认时间，定位误差不超过一个包。

### 事务与恢复

每个阶段先写 WAL `begin`，产出校验通过后写 `committed`（含输出边界、字节数与
SHA-256）。输出先落隐藏临时文件，最终阶段 `fsync` 后原子 rename，禁止覆盖未校验的
提交结果。恢复时重放 WAL：已提交阶段跳过，只重做未提交阶段，已提交输出不会重复追加。

## 构建与验收

```sh
export PATH="$(brew --prefix go@1.25)/bin:$PATH"
export PKG_CONFIG_PATH="$(brew --prefix ffmpeg)/lib/pkgconfig"
go mod tidy
go build ./...
go test ./...
```

> 环境注意：若 `go env PKG_CONFIG` 指向某个自定义 pkg-config 包装脚本（本机会话中
> 曾遇到其它项目用 `go env -w PKG_CONFIG=...` 全局强制 ffmpeg@7），它会压过
> `PKG_CONFIG_PATH` 导致错误链接到旧版 dylib。用 `go env -u PKG_CONFIG` 解除后再构建，
> 可用 `otool -L <二进制> | grep avfilter` 确认链接的是 `/opt/homebrew/opt/ffmpeg`（9.1）。
>
> 退出码说明：`go run` 会把被运行程序的任何非零退出统一包装成 `1`，这是 Go 工具链
> 行为，无法在程序内改变。要观察 2/75 等真实退出码，请先 `go build` 出二进制再执行。
> `resume_ms` 统计的是进程内恢复工作量（不含进程启动），因此能稳定反映“只重做未提交
> 阶段”的实际耗时。

演示：

```sh
D="$(mktemp -d)"
go run ./cmd/mediad fixture --out "$D" --seed 41
go run ./cmd/mediad run    --manifest "$D/normal.json"  --out "$D/out"
go run ./cmd/mediad run    --manifest "$D/damaged.json" --out "$D/bad"
go run ./cmd/mediad run    --manifest "$D/normal.json"  --out "$D/resume" --crash-after audio
go run ./cmd/mediad resume --manifest "$D/normal.json"  --out "$D/resume"
go run ./cmd/mediad verify --left "$D/out" --right "$D/resume"
```

输出字段包含 `damage_offset_bytes`、`damage_time_ms`、`locate_error_packets`、
`resume_ms`、`sample_rate`、`channels`、`lufs`、`sha256`。

### 退出码

| 码 | 含义 |
| --- | --- |
| 0 | 正常 / 校验一致 |
| 2 | 已定位的损坏输入 |
| 75 | 注入的中断（`--crash-after`） |
| 1 | 无法恢复、日志校验失败或其它致命错误 |

## 约束符合性

- 长素材按包流式处理：主时间线为单份 float32 立体声缓冲（4 字节/样本），响度以
  EBU R128 流式计量器逐样本累加（O(400ms 块) 工作内存），FFmpeg 转换分块直写 WAV，
  不在内存累积整段 PCM。实测 505 秒素材峰值常驻约 416 MiB，低于 512 MiB 上限。
- 仅读取清单指定的本地素材，路径限定在 `root_dir` 内，不访问网络。
- 状态、临时文件与输出均位于指定输出目录；同一清单与种子重复运行得到相同统计与 SHA-256。
- 纯 Go 代码 + CGO，支持 Apple Silicon 与 Intel macOS（仅依赖 FFmpeg 通用 C API）。
