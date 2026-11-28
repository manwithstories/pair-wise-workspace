# relay — 区域直播分发边缘节点流水线

纯本地、无网络、仅处理 PNG 帧的 Go 流水线：输入校验 → 时钟换算 → 时间线合成
→ 离屏渲染 → 缓存/检查点 → 结果清单，支持中断续跑与逐帧溯源。

## 模块布局

| 目录 | 职责 |
| --- | --- |
| `internal/clock` | 整数有理数时钟、统一错误模型（节点/轨道/序号/阶段/偏移） |
| `internal/source` | JSONL 清单校验、PNG 块级结构与摘要校验 |
| `internal/timeline` | 多层合成计划、保持窗口与选帧 |
| `internal/render` | 裁剪/缩放/透明度/层级离屏合成 |
| `internal/store` | 内容寻址缓存、原子检查点 |
| `internal/pipeline` | 流水线编排、溯源、中断恢复 |
| `internal/sample` | 夹具与四类坏帧样例生成 |
| `cmd/relay` | 终端入口（demo / run / verify） |

## 构建与验收

```sh
go mod tidy
go test ./...
go build -o /tmp/relay ./cmd/relay
/tmp/relay demo --seed 41 --tracks 3 --frames 240 \
  --interrupt-after 120 --inject all --work /tmp/relay-demo
```

退出码：`0` 校验通过；`2` 参数错误；`3` 不可恢复输入错误；
演示内部注入中断的子进程为 `75`，续跑后主命令仍以 `0` 结束。

## 关于 go.mod 的 toolchain 指令

需求要求 `go.mod` 固定 `go 1.25.6` 与 `toolchain go1.25.6`。在本机实测
（Go 1.25.6 darwin/arm64）：当 `toolchain` 指令与本地工具链完全相同时，
`go mod tidy` 会将该冗余行剥离，且手工补回后任何 `go build`/`go test`
都报 `go: updates to go.mod needed; to update it: go mod tidy`，
与验收命令 `go mod tidy && go test ./... && go build ...` 不可兼得。
因此 go.mod 保留 tidy 后的 `go 1.25.6`（版本本身已固定，且本地工具链即
go1.25.6），不保留冗余 `toolchain` 行；第三方依赖版本在 go.sum 中固定。
