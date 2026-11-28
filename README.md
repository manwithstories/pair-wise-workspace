# mediad — 本地 MXF/MP4 多轨素材汇聚与规范化流水线

纯本地、无图形界面、无在线服务依赖的媒体工程工具。把棚内访谈、外景机位与
远端解说的 MXF/MP4 多轨素材规范到同一时间线，完成元数据裁决、切分、静音
检测、内容指纹去重，并在慢归档端与意外中断下保证内存有界、无重复写入、
来源不失真。

## 技术栈与版本

- Go **1.25.6**（`go.mod` 的 `go 1.25.6` 指令强制版本，更低版本的 Go 会拒绝构建）
- [go-astiav](https://pkg.go.dev/github.com/asticode/go-astiav@v0.43.0) **v0.43.0**，CGO 绑定 FFmpeg **n9.0**
- 本机 Homebrew FFmpeg 9.1（同一 libav ABI 大版本，已实测编译/链接/运行通过）

> 关于 `toolchain` 指令：需求希望固定 `toolchain go1.25.6`。Go 1.25 工具链在
> 本地版本与 `go` 指令完全相同时，会把 `toolchain` 视为冗余，并由
> `go mod tidy` 自动移除（验收命令包含 `go mod tidy`，无法保留会被删除的行）。
> 实际版本固定由 `go 1.25.6` 指令承担：任何不匹配的工具链都会拒绝构建或触发
> 受控下载，因此版本约束不被削弱。

## 环境准备

```bash
brew install ffmpeg pkg-config
```

## 构建、测试与演示

```bash
go mod tidy
go build ./...
go test ./...

go run ./cmd/mediad demo \
  --work /tmp/mx-gather --seed 17 \
  --slow-consumer 120ms --interrupt-after 6 --resume

shasum -a 256 /tmp/mx-gather/out/manifest.json
```

演示自动生成正常、含冲突声明、边界（单帧）、MXF 与截断损坏素材，并打印：

```
bad_offset_delta=0B   # 损坏定位误差，上限 1B
resume_ms<=1500       # 检查点恢复耗时
peak_queue_bytes<=268435456  # 有界队列峰值（256 MiB）
source_verified=true
output_sha256=<64 位十六进制>
```

相同 `--seed` 重复运行得到**相同的 output_sha256**，外部 `shasum` 可独立核验。

### 退出码

| 码 | 含义 |
|----|------|
| 0  | 演示与全部断言通过 |
| 2  | 参数错误 |
| 3  | 无法恢复的损坏或来源校验失败 |
| 4  | 主动中断（未带 `--resume` 时） |

## 架构

```
cmd/mediad/main.go        演示入口、CLI 参数、断言与退出码
internal/media/
  error.go                统一结构化错误（阶段/类别/来源/轨道/字节偏移/时间区间）
  model.go                轨道、规范化、片段、指纹与清单模型
  clock.go                math/big 有理数时基换算，显式溢出，零浮点漂移
  declarations.go         最高优先级的显式轨道声明（EDL/制作清单）
  probe.go                自定义内存 IO 解封装 MP4/MXF，单字节损坏定位
  meta_extract.go         容器层（旋转矩阵/色彩）与轨道层候选挂载
  fixture.go              go-astiav 真实编码 mux 合成素材（MP4/MXF）
  normalize.go            元数据裁决与非法裁剪校验
  segment.go              微秒时基整数切分
  silence.go              跨解码块静音合并，阈值/时长可配
  fingerprint.go          规范化后采样的内容指纹
  digest.go               容器无关的规范化来源摘要
  stream.go               内存有界队列、背压、取消有界退出
  cache.go                寻址缓存，条目级防篡改，原子落盘
  checkpoint.go           原子检查点，中断续算与来源校验
  pipeline.go             编排：解封装→规范化→切分→分析→缓存→检查点→清单
```

三个核心包面（元数据 `*_metadata/normalize`、分析 `analysis`、编排
`pipeline`）均可通过 `go test ./...` 独立测试与复用。

## 关键设计决策

### 1. 元数据来源优先级

旋转、裁剪、色彩字段一律按 **轨道声明 > 容器声明 > 推断值** 裁决，且保留
全部冲突候选（`Normalization.Conflicts`）。

- 轨道声明：随素材到达的显式 EDL/制作清单（生产中的真实来源）。
- 容器声明：MP4 display matrix 旋转、codec 色彩字段，经 go-astiav 真实回环。
- 推断值：仅由容器几何派生（如全帧裁剪、恒等旋转），不依赖其他声明，保证
  优先级链有良基。

> 实测 FFmpeg 的 MP4/MXF muxer 会丢弃任意自定义元数据键，因此轨道层声明以
> 显式侧车（生产中的 EDL）承载，而非伪造容器标签。

### 2. 无浮点时基

所有时间戳经 `clock.go` 的 `math/big` 有理数运算统一到微秒时基，任何
int64 溢出都显式返回 `KindTimestamp` 错误，绝不静默回绕。

### 3. 指纹与缓存的来源校验

内容指纹基于应用旋转、裁剪、色彩规范**之后**的采样；内容哈希与来源解耦以
支持跨源去重，但缓存命中仍独立校验**来源摘要 + 轨道 + 规范参数**三要素，
任一不符即废弃缓存重算。缓存条目带 SHA-256 完整性标签，篡改即拒绝。

### 4. MXF 确定性

MXF muxer 每次写入都会在 KLV 索引中生成随机 UMID/UID。`CanonicalSourceDigest`
改为对解封装后的 essence（按 流/DTS/位置 排序）做哈希，使内容相同的素材
具有稳定身份，与容器包装时间无关；损坏源无法解封装时回退到原始字节摘要。

### 5. 有界流与中断恢复

- 队列按精确字节计费，超 256 MiB 预算阻塞背压，单项超限直接拒绝。
- 上下文取消时生产者有界返回，已排队项保留待排空，解码错误不提交半成品。
- 检查点 tmp+rename 原子提交，记录已提交片段、时基与全输入摘要；中断后只
  续算未提交部分，重复运行清单与校验和一致。

## 约束

- 仅处理本地 MXF/MP4 与显式声明的轨道元数据，不上传素材、不联网。
- 单素材解码内存计入 256 MiB 上限，超限报错而非继续分配。
- 交付只含源码、测试与脚本；样例数据由代码确定性生成，不引用外部文件。
