package subtitle

import (
	"fmt"
	"strings"

	"archive/internal/timeline"
)

// ParseVTT 解析 WebVTT 内容：校验 WEBVTT 头，跳过 NOTE 注释块，
// 支持可选 cue 标识符与时间行后的 cue 设置，时间戳映射到统一时基。
// 损坏 cue 记录为带行号的 Issue 并跳到下一空行处继续。
func ParseVTT(data []byte, file, track string) ([]timeline.Event, []timeline.Issue, error) {
	if len(data) > MaxFileSize {
		return nil, nil, fmt.Errorf("subtitle: 文件超限 %d > %d", len(data), MaxFileSize)
	}
	lines := splitLines(string(data))
	if len(lines) == 0 || !strings.HasPrefix(strings.TrimPrefix(lines[0], "\ufeff"), "WEBVTT") {
		return nil, nil, fmt.Errorf("subtitle: %s 缺少 WEBVTT 头", file)
	}
	var events []timeline.Event
	var issues []timeline.Issue
	var seq int64 // 稠密序号，供丢事件空洞检测

	i := 1
	for i < len(lines) {
		if strings.TrimSpace(lines[i]) == "" {
			i++
			continue
		}
		blockStart := i
		var block []string
		for i < len(lines) && strings.TrimSpace(lines[i]) != "" {
			block = append(block, lines[i])
			i++
		}
		if strings.HasPrefix(strings.TrimSpace(block[0]), "NOTE") {
			continue // 注释块
		}
		ev, issue := parseVTTBlock(block, file, track, blockStart+1)
		if issue != nil {
			issues = append(issues, *issue)
			continue
		}
		seq++
		ev.Seq = seq
		events = append(events, *ev)
		if len(events) > MaxCues {
			return nil, nil, fmt.Errorf("subtitle: 字幕条数超限 %d", MaxCues)
		}
	}
	return events, issues, nil
}

// parseVTTBlock 解析一个 cue 块：可选标识符行、时间行（可带设置）、文本行。
func parseVTTBlock(block []string, file, track string, lineNo int) (*timeline.Event, *timeline.Issue) {
	bad := func(lineOff int, msg string) (*timeline.Event, *timeline.Issue) {
		return nil, &timeline.Issue{
			Kind: timeline.KindParse,
			Pos:  timeline.SourcePos{File: file, Line: lineNo + lineOff, Track: track, Frame: -1},
			Msg:  msg, Recovered: true,
		}
	}
	idx := 0
	if !strings.Contains(block[0], "-->") {
		if len(block) < 2 || !strings.Contains(block[1], "-->") {
			return bad(0, "缺少时间行: "+strings.TrimSpace(block[0]))
		}
		idx = 1 // 首行为 cue 标识符
	}
	start, end, err := parseTimingLine(block[idx], '.')
	if err != nil {
		return bad(idx, "时间行损坏: "+err.Error())
	}
	text := strings.TrimSpace(strings.Join(block[idx+1:], "\n"))
	return &timeline.Event{
		Track: track, Kind: "subtitle", Start: start, End: end, Text: text,
		Pos: timeline.SourcePos{File: file, Line: lineNo, Track: track, Frame: -1},
	}, nil
}
