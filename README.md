# mediasync

可复用的媒体定时元数据处理库与流水线内核。把不同工位导出的字幕、章节标记以及
ID3 / emsg / SEI 定时元数据汇入同一条节目时间线，完成整数刻度校时、多码率 HLS
分片边界对齐、内容寻址缓存、原子检查点与端到端来源追溯。纯本地运行，不解码也不
重编码音视频，样例数据全部由 Go 代码确定性生成。

## 技术栈与依赖

- Go 1.25.6（`go.mod` 固定 `go 1.25.6`，可写 `toolchain go1.25.6`）
- 唯一外部依赖：`github.com/Eyevinn/hls-m3u8 v0.6.5`（HLS 清单解析/生成）
- 其余能力均使用 Go 标准库；依赖已 `vendor`，可离线构建

### macOS 安装 Go 1.25.6

```sh
goarch=$(uname -m); [ "$goarch" = x86_64 ] && goarch=amd64
curl -fLO "https://go.dev/dl/go1.25.6.darwin-${goarch}.pkg"
sudo installer -pkg "go1.25.6.darwin-${goarch}.pkg" -target /
go version
```

## 目录结构

```
cmd/mediasync           参数适配器（fixture / process 子命令）
internal/timebase       有理数时基，90 kHz 整数刻度，零浮点漂移
internal/model          统一事件与结构化错误模型、退出码映射
internal/parse          字幕/章节/ID3/emsg/SEI 分轨解析与源字节偏移
internal/align          多码率分片边界对齐（偏差 ≤ 1 tick）
internal/manifest       基于 hls-m3u8 的 master/media 清单生成
internal/cache          内容寻址缓存与四维指纹强校验
internal/checkpoint     原子检查点与可信前缀回退
internal/provenance     来源记录、恢复决策与独立核验
internal/fixture        确定性样例生成与故障注入
internal/pipeline       增量编排内核（缓存/检查点/中断恢复/幂等）
```

## 构建与测试

```sh
go mod tidy && go mod vendor
GOTOOLCHAIN=local go build -o /tmp/mediasync ./cmd/mediasync
GOTOOLCHAIN=local go test ./...
```

## 演示流程

生成三档码率、60 个分片、10000 条事件的成功样例并处理：

```sh
/tmp/mediasync fixture --seed 7 --renditions 3 --segments 60 \
  --events 10000 --out /tmp/pf-src
/tmp/mediasync process --input /tmp/pf-src --out /tmp/pf-out \
  --checkpoint /tmp/pf-state.json
# 再执行一次相同命令：缓存命中，manifest_sha256 两次完全一致
shasum -a 256 /tmp/pf-out/master.m3u8
```

关键输出字段：

| 字段 | 含义 |
| --- | --- |
| `events` | 参考码率的逻辑事件总数 |
| `aligned_max_skew_ticks` | 同逻辑片段跨码率最大边界偏差，健康输入为 0，上限 1 |
| `source_hash_verified` | 已重读并核验摘要的源轨道数 |
| `cache_hit` / `cache_miss` | 缓存命中/重算次数（命中仍核验四维指纹） |
| `manifest_sha256` | master 与各 media 清单的稳定 64 位十六进制摘要 |

损坏输入（在字节 73 截断的 emsg）：

```sh
/tmp/mediasync fixture --seed 7 --case emsg-truncated \
  --fault-offset 73 --out /tmp/pf-bad
/tmp/mediasync process --input /tmp/pf-bad/src --out /tmp/pf-bad/out \
  --checkpoint /tmp/pf-bad/state.json
# 输出 expected_byte、bad_byte、error_code，退出码 3
```

中断与恢复：

```sh
/tmp/mediasync process --input /tmp/pf-src --out /tmp/pf-out \
  --checkpoint /tmp/pf-state.json --interrupt-after align   # 退出码 75
/tmp/mediasync process --input /tmp/pf-src --out /tmp/pf-out \
  --checkpoint /tmp/pf-state.json --resume                  # 退出码 0
# 输出 resume_ms、cache_hit、manifest_sha256，恢复耗时目标 < 3000ms
```

## 退出码

| 码 | 含义 |
| --- | --- |
| 0 | 成功 |
| 2 | 参数错误（含路径逃逸、输入目录缺失） |
| 3 | 输入损坏（截断帧、零 timescale、非法 SEI 转义、字幕零时长、超长、溢出） |
| 4 | 来源/摘要/检查点校验失败或分片无法对齐 |
| 75 | 已保存检查点并按 `--interrupt-after` 要求中断 |

## 设计要点

- **整数时基**：内部统一 90 kHz，跨时基换算用 `math/big` 整数运算并做半远离零
  舍入，区间结束刻度由精确源结束值推导，禁止浮点累计漂移。
- **边界对齐**：所有码率共享一条节目时间线与同一组分片边界；对应边界偏差超过
  1 tick 即拒绝整组并报告轨道与边界序号。
- **缓存强校验**：缓存键由源摘要、来源标识、解析器版本、时基配置哈希得到，恒为
  hex 文件名；命中仍重读源并核验指纹与结果哈希，任一不符即隔离（`.bad`）重算。
- **原子性**：缓存、检查点、清单全部 temp + fsync + rename 落盘；中断不会让半成品
  清单进入最终目录，损坏检查点被隔离并触发回退。
- **幂等**：相同输入、参数与版本重复运行产出相同 `manifest_sha256`，不会重复追加
  事件或分片。
- **安全约束**：拒绝越界长度、整数溢出、路径逃逸与超过 64 MiB 的单条元数据；先
  校验长度再切片，不预分配超大缓冲。
- **可追溯**：`provenance.json` 记录输入摘要、字节范围、缓存/恢复决策、阶段状态与
  输出摘要，支持脱离流水线独立复算核验。
