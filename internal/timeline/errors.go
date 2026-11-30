// Package timeline 定义多轨时间线的共享事件模型、错误分类与合轨逻辑。
// 错误模型由解析、合轨、执行和渲染各子系统共用。
package timeline

import "fmt"

// Kind 错误类别。
type Kind string

// 错误类别常量。
const (
	KindParse        Kind = "parse"         // 解析失败（含损坏行）
	KindTruncated    Kind = "truncated"     // 字幕/事件被截断
	KindOverlap      Kind = "overlap"       // 同轨事件重叠
	KindDuplicate    Kind = "duplicate"     // 重复事件
	KindMissingTrack Kind = "missing_track" // 缺失轨道
	KindUnwrapJump   Kind = "unwrap_jump"   // 回绕展开中的异常跳变
	KindDrift        Kind = "drift"         // 时钟漂移
	KindStaleIndex   Kind = "stale_index"   // 索引过期
	KindDropped      Kind = "dropped"       // 丢事件（序号空洞）
	KindWrap         Kind = "wrap"          // 时间戳回绕（已展开）
)

// SourcePos 将异常定位到输入文件、行号、轨道与帧号，供复核。
type SourcePos struct {
	File  string
	Line  int
	Track string
	Frame int64
}

func (p SourcePos) String() string {
	s := p.File
	if p.Line > 0 {
		s += fmt.Sprintf(":%d", p.Line)
	}
	if p.Track != "" {
		s += "[" + p.Track + "]"
	}
	if p.Frame >= 0 {
		s += fmt.Sprintf("#f%d", p.Frame)
	}
	return s
}

// Issue 为可复核的异常记录；Recovered 表示已按恢复策略处理，
// 未恢复的异常不阻断其他独立轨道。
type Issue struct {
	Kind      Kind
	Pos       SourcePos
	Msg       string
	Recovered bool
}

func (i Issue) String() string {
	state := "recovered"
	if !i.Recovered {
		state = "unrecovered"
	}
	return fmt.Sprintf("%s kind=%s pos=%s msg=%s", state, i.Kind, i.Pos, i.Msg)
}

// CountRecovered 统计已恢复的异常数。
func CountRecovered(issues []Issue) (recovered, total int) {
	for _, is := range issues {
		total++
		if is.Recovered {
			recovered++
		}
	}
	return recovered, total
}
